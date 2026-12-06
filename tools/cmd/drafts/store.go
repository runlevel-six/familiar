// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/designtoken"
)

const (
	maxDraftBytes = 512 << 10 // one version, as forge-broker accepts
	maxVersions   = 100       // per draft; the oldest go first
	maxDrafts     = 300
)

var (
	repoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}/[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// Version is one saved version of a draft.
type Version struct {
	N       int       `json:"n"`
	SavedAt time.Time `json:"saved_at"`
	Bytes   int       `json:"bytes"`
	SHA256  string    `json:"sha256"`
	Note    string    `json:"note,omitempty"`
}

// Draft is a design document for one repository, with its versions.
type Draft struct {
	Repo     string    `json:"repository"` // owner/name, as given
	Slug     string    `json:"name"`
	Versions []Version `json:"versions"`
	// PR is set once the owner has opened one from this draft.
	PR string `json:"pr,omitempty"`
}

// Path is where the document goes in its repository.
func (d *Draft) Path() string { return "docs/designs/" + d.Slug + ".md" }

// Latest is the newest version.
func (d *Draft) Latest() Version { return d.Versions[len(d.Versions)-1] }

// store keeps drafts on disk: <dir>/<owner>__<repo>/<slug>/{meta.json,v<N>.md}.
// Everything in it was written by the agent: it is data, served escaped.
type store struct {
	dir string
	now func() time.Time

	mu      sync.Mutex
	pending map[string][]byte // key -> parts saved with final=false
}

func key(repo, slug string) string { return strings.ToLower(repo) + "/" + slug }

func (s *store) draftDir(repo, slug string) string {
	return filepath.Join(s.dir, strings.ReplaceAll(strings.ToLower(repo), "/", "__"), slug)
}

func checkNames(repo, slug string) error {
	switch {
	case !repoRe.MatchString(repo) || strings.Contains(repo, ".."):
		return errors.New("repository must be owner/name")
	case !slugRe.MatchString(slug):
		return errors.New("name must be lower case letters, digits and hyphens (it becomes docs/designs/<name>.md)")
	}
	return nil
}

// Save adds markdown to a draft. With final false it is held as a part; with
// final true the held parts plus markdown become a new version.
func (s *store) Save(repo, slug, markdown, note string, final bool) (*Draft, bool, error) {
	if err := checkNames(repo, slug); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(repo, slug)
	buf := append(s.pending[k], markdown...)
	if len(buf) > maxDraftBytes {
		delete(s.pending, k)
		return nil, false, fmt.Errorf("the draft is over %d KiB; parts so far were dropped", maxDraftBytes>>10)
	}
	if !final {
		s.pending[k] = buf
		return nil, false, nil
	}
	delete(s.pending, k)
	if strings.TrimSpace(string(buf)) == "" {
		return nil, false, errors.New("the draft is empty")
	}
	d, err := s.load(repo, slug)
	if errors.Is(err, os.ErrNotExist) {
		if n, _ := s.count(); n >= maxDrafts {
			return nil, false, fmt.Errorf("there are already %d drafts", maxDrafts)
		}
		d, err = &Draft{Repo: repo, Slug: slug}, nil
	}
	if err != nil {
		return nil, false, err
	}
	sum := designtoken.Sum(buf)
	if len(d.Versions) > 0 && d.Latest().SHA256 == sum {
		return d, false, nil // unchanged: no new version
	}
	n := 1
	if len(d.Versions) > 0 {
		n = d.Latest().N + 1
	}
	dir := s.draftDir(repo, slug)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, false, err
	}
	if err := writeFile(filepath.Join(dir, fmt.Sprintf("v%d.md", n)), buf); err != nil {
		return nil, false, err
	}
	d.Versions = append(d.Versions, Version{N: n, SavedAt: s.now().UTC(), Bytes: len(buf), SHA256: sum, Note: note})
	for len(d.Versions) > maxVersions {
		_ = os.Remove(filepath.Join(dir, fmt.Sprintf("v%d.md", d.Versions[0].N)))
		d.Versions = d.Versions[1:]
	}
	return d, true, s.saveMeta(d)
}

func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *store) saveMeta(d *Draft) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(s.draftDir(d.Repo, d.Slug), "meta.json"), b)
}

func (s *store) load(repo, slug string) (*Draft, error) {
	b, err := os.ReadFile(filepath.Join(s.draftDir(repo, slug), "meta.json"))
	if err != nil {
		return nil, err
	}
	var d Draft
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	if len(d.Versions) == 0 || checkNames(d.Repo, d.Slug) != nil {
		return nil, errors.New("corrupt draft metadata")
	}
	return &d, nil
}

// Get returns a draft, or os.ErrNotExist.
func (s *store) Get(repo, slug string) (*Draft, error) {
	if err := checkNames(repo, slug); err != nil {
		return nil, os.ErrNotExist
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(repo, slug)
}

// Content returns version n of a draft (0 = latest).
func (s *store) Content(d *Draft, n int) (Version, []byte, error) {
	if n == 0 {
		n = d.Latest().N
	}
	for _, v := range d.Versions {
		if v.N == n {
			b, err := os.ReadFile(filepath.Join(s.draftDir(d.Repo, d.Slug), fmt.Sprintf("v%d.md", n)))
			return v, b, err
		}
	}
	return Version{}, nil, os.ErrNotExist
}

// SetPR records the PR opened from a draft.
func (s *store) SetPR(d *Draft, url string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.load(d.Repo, d.Slug)
	if err != nil {
		return err
	}
	cur.PR = url
	return s.saveMeta(cur)
}

// List returns every draft, most recently saved first.
func (s *store) List() ([]*Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.list()
}

func (s *store) list() ([]*Draft, error) {
	var out []*Draft
	repos, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	for _, r := range repos {
		if !r.IsDir() {
			continue
		}
		drafts, err := os.ReadDir(filepath.Join(s.dir, r.Name()))
		if err != nil {
			continue
		}
		for _, dd := range drafts {
			repo := strings.Replace(r.Name(), "__", "/", 1)
			if d, err := s.load(repo, dd.Name()); err == nil {
				out = append(out, d)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Latest().SavedAt.After(out[j].Latest().SavedAt) })
	return out, nil
}

func (s *store) count() (int, error) {
	l, err := s.list()
	return len(l), err
}
