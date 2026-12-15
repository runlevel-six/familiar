// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Limits on what one repository may put on disk. Larger files are listed but
// not stored; a repository past the totals is refused, not half-synced.
const (
	maxTarballBytes = 256 << 20 // compressed download
	maxFileBytes    = 1 << 20   // stored per file
	maxRepoBytes    = 512 << 20 // stored per repository
	maxRepoFiles    = 50000
	maxCommits      = 100
)

// github talks to GitHub's REST API. Every call carries one of the owner's
// read-only tokens: the token for the repository's owner when there is one,
// otherwise the default one (any fine-grained token can read public
// repositories, and authenticated calls get 5000 an hour instead of 60).
type github struct {
	api    string // https://api.github.com
	client *http.Client
	tokens map[string]string // owner (lower case) -> token
	def    string            // owner whose token is used for everyone else
	// app (v3, ADR-0020), if set, replaces tokens: the read-only App's
	// installation token for the repository's owner.
	app interface {
		InstallationToken(ctx context.Context, account string) (string, error)
	}
	// onHeaders sees each response's headers with the owner whose token was
	// used, for the expiry and rate-limit metrics.
	onHeaders func(owner string, h http.Header)
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Minute,
		// Tarballs redirect to codeload; nothing else may redirect anywhere.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" || req.URL.Hostname() != "codeload.github.com" {
				return fmt.Errorf("refusing redirect to %s", req.URL.Host)
			}
			// Go drops Authorization on a cross-host redirect; codeload's URL
			// carries its own short-lived token for private repositories.
			return nil
		},
	}
}

func (g *github) tokenFor(owner string) (string, string) {
	o := strings.ToLower(owner)
	if t, ok := g.tokens[o]; ok {
		return o, t
	}
	return g.def, g.tokens[g.def]
}

type apiError struct {
	Status int
	Path   string
}

func (e *apiError) Error() string { return fmt.Sprintf("GitHub %s: HTTP %d", e.Path, e.Status) }

// get calls the API as owner's token. With an etag it may return
// (nil, sameETag, nil) for 304 Not Modified, which GitHub doesn't count
// against the rate limit.
func (g *github) get(ctx context.Context, owner, p, accept, etag string) (*http.Response, error) {
	who, tok := g.tokenFor(owner)
	if g.app != nil {
		t, err := g.app.InstallationToken(ctx, owner)
		if err != nil {
			return nil, fmt.Errorf("no read credential for %s: %w", owner, err)
		}
		who, tok = strings.ToLower(owner), t
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.api+p, nil)
	if err != nil {
		return nil, err
	}
	if accept == "" {
		accept = "application/vnd.github+json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "familiar-repo-read")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	if g.onHeaders != nil && tok != "" {
		g.onHeaders(who, resp.Header)
	}
	if resp.StatusCode == http.StatusNotModified {
		resp.Body.Close()
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		return nil, &apiError{Status: resp.StatusCode, Path: p}
	}
	return resp, nil
}

func (g *github) getJSON(ctx context.Context, owner, p string, v any) error {
	resp, err := g.get(ctx, owner, p, "", "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(v)
}

type repoMeta struct {
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	Fork          bool   `json:"fork"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
	Description   string `json:"description"`
}

// publicRepos lists an owner's public, non-fork repositories. The users
// endpoint answers for organisations too, and lists only public ones.
func (g *github) publicRepos(ctx context.Context, owner string) ([]repoMeta, error) {
	var all []repoMeta
	for page := 1; page <= 20; page++ {
		var batch []repoMeta
		p := fmt.Sprintf("/users/%s/repos?type=owner&per_page=100&page=%d", url.PathEscape(owner), page)
		if err := g.getJSON(ctx, owner, p, &batch); err != nil {
			return nil, err
		}
		for _, r := range batch {
			if !r.Private && !r.Fork {
				all = append(all, r)
			}
		}
		if len(batch) < 100 {
			return all, nil
		}
	}
	return all, nil
}

func (g *github) repo(ctx context.Context, full string) (repoMeta, error) {
	var m repoMeta
	err := g.getJSON(ctx, ownerOf(full), "/repos/"+full, &m)
	return m, err
}

// headSHA returns the branch's commit. etag makes an unchanged branch a free
// 304, reported as ("", etag, nil).
func (g *github) headSHA(ctx context.Context, full, branch, etag string) (sha, newETag string, err error) {
	resp, err := g.get(ctx, ownerOf(full), "/repos/"+full+"/commits/"+url.PathEscape(branch), "application/vnd.github.sha", etag)
	if err != nil {
		return "", "", err
	}
	if resp == nil {
		return "", etag, nil
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return "", "", err
	}
	sha = strings.TrimSpace(string(b))
	if !isSHA(sha) {
		return "", "", fmt.Errorf("unexpected commit id %q", sha)
	}
	return sha, resp.Header.Get("ETag"), nil
}

type commit struct {
	SHA     string `json:"sha"`
	Date    string `json:"date"`
	Author  string `json:"author"`
	Message string `json:"message"`
}

func (g *github) commits(ctx context.Context, full, sha string) ([]commit, error) {
	var raw []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
				Date string `json:"date"`
			} `json:"author"`
		} `json:"commit"`
		Author *struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	if err := g.getJSON(ctx, ownerOf(full), fmt.Sprintf("/repos/%s/commits?sha=%s&per_page=%d", full, sha, maxCommits), &raw); err != nil {
		return nil, err
	}
	out := make([]commit, 0, len(raw))
	for _, r := range raw {
		c := commit{SHA: r.SHA, Date: r.Commit.Author.Date, Author: r.Commit.Author.Name, Message: r.Commit.Message}
		if r.Author != nil && r.Author.Login != "" {
			c.Author = r.Author.Login
		}
		out = append(out, c)
	}
	return out, nil
}

type fileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Stored bool   `json:"-"`
	Binary bool   `json:"binary,omitempty"`
	// Skipped says why a file isn't readable ("too large").
	Skipped string `json:"skipped,omitempty"`
}

// download fetches the tarball of sha and unpacks its regular files into dir
// (which must not exist). Symlinks, hard links and devices are never
// created; every path is checked to stay inside dir.
func (g *github) download(ctx context.Context, full, sha, dir string) ([]fileEntry, error) {
	resp, err := g.get(ctx, ownerOf(full), "/repos/"+full+"/tarball/"+sha, "", "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return unpack(io.LimitReader(resp.Body, maxTarballBytes+1), dir)
}

var errTooBig = errors.New("repository is over repo-read's size limits")

func unpack(r io.Reader, dir string) ([]fileEntry, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	var files []fileEntry
	var total int64
	top := ""
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		// GitHub's tarballs put everything under one "owner-repo-sha/" folder;
		// anything outside the first entry's folder is skipped.
		i := strings.IndexByte(h.Name, '/')
		if i <= 0 {
			continue
		}
		if top == "" {
			top = h.Name[:i]
		} else if h.Name[:i] != top {
			continue
		}
		rel, ok := cleanRel(h.Name[i+1:])
		if !ok {
			continue
		}
		if len(files) >= maxRepoFiles {
			return nil, errTooBig
		}
		fe := fileEntry{Path: rel, Size: h.Size}
		if h.Size > maxFileBytes {
			fe.Skipped = "too large"
			files = append(files, fe)
			continue
		}
		if total += h.Size; total > maxRepoBytes {
			return nil, errTooBig
		}
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(tr, maxFileBytes))
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(dst, b, 0o440); err != nil {
			return nil, err
		}
		fe.Stored, fe.Binary = true, isBinary(b)
		files = append(files, fe)
	}
}

// cleanRel accepts a relative slash path that stays inside its root.
func cleanRel(p string) (string, bool) {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) || strings.Contains(p, "\\") {
		return "", false
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", false
	}
	return c, true
}

func isBinary(b []byte) bool {
	if len(b) > 8000 {
		b = b[:8000]
	}
	for _, c := range b {
		if c == 0 {
			return true
		}
	}
	return false
}

func isSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func ownerOf(full string) string {
	o, _, _ := strings.Cut(full, "/")
	return o
}

// parseExpiry reads GitHub-Authentication-Token-Expiration, sent with every
// response to a token that expires ("2026-12-31 00:00:00 UTC" or with a
// numeric zone).
func parseExpiry(v string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05 MST"} {
		if t, err := time.Parse(layout, strings.TrimSpace(v)); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
