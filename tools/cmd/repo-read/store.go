// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/promtext"
)

// allowlist is what repo-read may hold: every public, non-fork repository of
// each owner in Owners (looked up again each refresh, so new ones arrive by
// themselves), plus each repository in Repos, public or private.
type allowlist struct {
	Owners []string
	Repos  []string
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// parseAllowlist reads lines "owner <name>" and "repo <owner>/<name>";
// blank lines and # comments are ignored.
func parseAllowlist(r io.Reader) (allowlist, error) {
	var a allowlist
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 {
			return a, fmt.Errorf("line %d: want \"owner <name>\" or \"repo <owner>/<name>\"", n)
		}
		switch f[0] {
		case "owner":
			if !nameRE.MatchString(f[1]) {
				return a, fmt.Errorf("line %d: bad owner %q", n, f[1])
			}
			a.Owners = append(a.Owners, strings.ToLower(f[1]))
		case "repo":
			o, r, ok := strings.Cut(f[1], "/")
			if !ok || !nameRE.MatchString(o) || !nameRE.MatchString(r) || r == "." || r == ".." {
				return a, fmt.Errorf("line %d: bad repository %q", n, f[1])
			}
			a.Repos = append(a.Repos, strings.ToLower(f[1]))
		default:
			return a, fmt.Errorf("line %d: unknown kind %q", n, f[0])
		}
	}
	if err := sc.Err(); err != nil {
		return a, err
	}
	if len(a.Owners) == 0 && len(a.Repos) == 0 {
		return a, errors.New("the allowlist is empty")
	}
	return a, nil
}

type repoState struct {
	Name        string // owner/name as GitHub spells it
	Private     bool
	Description string
	Branch      string
	SHA         string
	etag        string
	dir         string
	Synced      time.Time
	Files       []fileEntry
	Commits     []commit
	Err         string
}

type store struct {
	gh      *github
	allow   allowlist
	dataDir string
	log     *slog.Logger
	metrics *promtext.Registry
	now     func() time.Time

	mu    sync.RWMutex
	repos map[string]*repoState // lower-case owner/name
	// fromOwner remembers each owner's last good listing, so a failed lookup
	// doesn't drop its repositories.
	fromOwner map[string][]string
	// policy (v3, ADR-0020), if set, replaces allow: the repositories to
	// hold, each mapped to whether it must be public. lastPolicy keeps the
	// last good answer, so a failed lookup drops nothing.
	policy     func(ctx context.Context) (map[string]bool, error)
	lastPolicy map[string]bool
	// policyFailed: the last listing failed (the control plane restarting,
	// say), so the next refresh comes sooner than the usual interval.
	policyFailed bool

	// privateReads records when content from each private repository was
	// last returned to the designer (D49). The drafts page shows it so the
	// owner knows what a conversation may have drawn on before publishing.
	// Kept in memory: started says from when it is complete.
	readsMu      sync.Mutex
	privateReads map[string]time.Time
	started      time.Time
}

// notePrivate records a read of a private repository's content.
func (s *store) notePrivate(name string) {
	s.readsMu.Lock()
	s.privateReads[name] = s.now()
	s.readsMu.Unlock()
}

type privateRead struct {
	Repository string    `json:"repository"`
	LastRead   time.Time `json:"last_read"`
}

// recentPrivateReads lists private repositories read since since, newest first.
func (s *store) recentPrivateReads(since time.Time) []privateRead {
	s.readsMu.Lock()
	defer s.readsMu.Unlock()
	out := []privateRead{}
	for name, t := range s.privateReads {
		if !t.Before(since) {
			out = append(out, privateRead{name, t})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastRead.After(out[j].LastRead) })
	return out
}

func newStore(gh *github, allow allowlist, dataDir string, log *slog.Logger, m *promtext.Registry) *store {
	return &store{gh: gh, allow: allow, dataDir: dataDir, log: log, metrics: m, now: time.Now,
		repos: map[string]*repoState{}, fromOwner: map[string][]string{},
		privateReads: map[string]time.Time{}, started: time.Now()}
}

func (s *store) get(name string) (*repoState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.repos[strings.ToLower(strings.TrimSpace(name))]
	return r, ok
}

func (s *store) all() []*repoState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*repoState, 0, len(s.repos))
	for _, r := range s.repos {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// desired returns the repositories to hold now, each mapped to whether it
// came only from an owner's public listing (and so must be public).
func (s *store) desired(ctx context.Context) map[string]bool {
	if s.policy != nil {
		want, err := s.policy(ctx)
		s.policyFailed = err != nil
		if err != nil {
			s.log.Warn("policy listing failed; keeping the last one", "err", err.Error())
			return s.lastPolicy
		}
		s.lastPolicy = want
		return want
	}
	want := map[string]bool{}
	for _, o := range s.allow.Owners {
		list, err := s.gh.publicRepos(ctx, o)
		if err != nil {
			s.log.Warn("owner listing failed; keeping the last one", "owner", o, "err", err.Error())
			list = nil
			for _, n := range s.fromOwner[o] {
				list = append(list, repoMeta{FullName: n})
			}
		} else {
			names := make([]string, 0, len(list))
			for _, r := range list {
				names = append(names, r.FullName)
			}
			s.fromOwner[o] = names
		}
		for _, r := range list {
			want[strings.ToLower(r.FullName)] = true
		}
	}
	for _, r := range s.allow.Repos {
		want[r] = false
	}
	return want
}

// syncAll brings every allowed repository up to date and drops the rest.
func (s *store) syncAll(ctx context.Context) {
	want := s.desired(ctx)
	failing := 0
	for name, publicOnly := range want {
		if err := s.syncOne(ctx, name, publicOnly); err != nil {
			failing++
			s.metrics.Inc("repo_read_sync_errors_total")
			s.log.Warn("sync failed", "repository", name, "err", err.Error())
		}
	}
	s.mu.Lock()
	for k, r := range s.repos {
		if _, ok := want[k]; !ok {
			delete(s.repos, k)
			if r.dir != "" {
				_ = os.RemoveAll(r.dir)
			}
			s.log.Info("dropped", "repository", r.Name)
		}
	}
	n := len(s.repos)
	s.mu.Unlock()
	s.metrics.Set("repo_read_repositories", float64(n))
	s.metrics.Set("repo_read_repositories_failing", float64(failing))
	s.metrics.Set("repo_read_last_sync_timestamp_seconds", float64(s.now().Unix()))
}

func (s *store) syncOne(ctx context.Context, key string, publicOnly bool) error {
	prev, _ := s.get(key)
	fail := func(err error) error {
		s.mu.Lock()
		if prev != nil {
			cp := *prev
			cp.Err = err.Error()
			s.repos[key] = &cp
		} else {
			// Never synced: listed with its error so the agent can say why.
			s.repos[key] = &repoState{Name: key, Err: err.Error()}
		}
		s.mu.Unlock()
		return err
	}
	meta, err := s.gh.repo(ctx, key)
	if err != nil {
		return fail(err)
	}
	if publicOnly && meta.Private {
		// Became private since the owner's listing: not in scope by that route.
		s.mu.Lock()
		if prev != nil {
			delete(s.repos, key)
			_ = os.RemoveAll(prev.dir)
		}
		s.mu.Unlock()
		return nil
	}
	etag := ""
	if prev != nil && prev.Branch == meta.DefaultBranch && prev.Err == "" {
		etag = prev.etag
	}
	sha, newETag, err := s.gh.headSHA(ctx, key, meta.DefaultBranch, etag)
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == http.StatusConflict {
		// GitHub answers 409 for a repository with no commits yet: listed,
		// nothing to read, and not a failure.
		s.mu.Lock()
		if prev != nil && prev.dir != "" {
			_ = os.RemoveAll(prev.dir)
		}
		s.repos[key] = &repoState{Name: meta.FullName, Private: meta.Private, Description: meta.Description,
			Branch: meta.DefaultBranch, Synced: s.now(), Err: "empty repository: no commits yet"}
		s.mu.Unlock()
		return nil
	}
	if err != nil {
		return fail(err)
	}
	if sha == "" || (prev != nil && sha == prev.SHA && prev.Err == "") {
		s.mu.Lock()
		cp := *prev
		cp.Private, cp.Description, cp.Synced, cp.Err = meta.Private, meta.Description, s.now(), ""
		if newETag != "" {
			cp.etag = newETag
		}
		s.repos[key] = &cp
		s.mu.Unlock()
		return nil
	}
	dir := filepath.Join(s.dataDir, strings.ReplaceAll(key, "/", "__"), sha)
	tmp := dir + ".partial"
	_ = os.RemoveAll(tmp)
	files, err := s.gh.download(ctx, key, sha, tmp)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return fail(err)
	}
	_ = os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.RemoveAll(tmp)
		return fail(err)
	}
	commits, err := s.gh.commits(ctx, key, sha)
	if err != nil {
		s.log.Warn("commit log failed; serving files without it", "repository", key, "err", err.Error())
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	st := &repoState{Name: meta.FullName, Private: meta.Private, Description: meta.Description,
		Branch: meta.DefaultBranch, SHA: sha, etag: newETag, dir: dir, Synced: s.now(), Files: files, Commits: commits}
	s.mu.Lock()
	s.repos[key] = st
	s.mu.Unlock()
	if prev != nil && prev.dir != "" && prev.dir != dir {
		_ = os.RemoveAll(prev.dir)
	}
	s.log.Info("synced", "repository", meta.FullName, "commit", sha, "files", len(files), "private", meta.Private)
	return nil
}

// run syncs now and then every interval until ctx ends.
func (s *store) run(ctx context.Context, every time.Duration) {
	for {
		c, cancel := context.WithTimeout(ctx, 30*time.Minute)
		s.syncAll(c)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.nextWait(every)):
		}
	}
}

// retryAfterFailure: how soon a failed policy listing is tried again.
const retryAfterFailure = 30 * time.Second

func (s *store) nextWait(every time.Duration) time.Duration {
	if s.policyFailed && every > retryAfterFailure {
		return retryAfterFailure
	}
	return every
}
