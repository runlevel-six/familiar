// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// meta is what the service knows about one session, as a file:
// <data>/sessions/<id>/meta.json. Its transcript is events.jsonl beside it:
// every message from the supervisor, plus the owner's own prompts and
// answers, one JSON object per line. Transcripts never go to git (handoffs
// do) and are deleted after the retention period (90 days, D-step 5).
type meta struct {
	ID          string    `json:"id"`
	Project     string    `json:"project"`
	Item        string    `json:"item"`
	Phase       string    `json:"phase"`
	Created     time.Time `json:"created"`
	Activity    time.Time `json:"activity"`
	ACPSession  string    `json:"acpSession,omitempty"` // Goose's session id
	ClientToken string    `json:"clientToken"`          // the pod's secret; also in its Secret
	Ended       bool      `json:"ended,omitempty"`
}

type store struct {
	dir string

	mu     sync.Mutex
	counts map[string]int // events per session, once read
}

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}$`)

func newStore(dir string) (*store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		return nil, err
	}
	return &store{dir: dir, counts: map[string]int{}}, nil
}

func (s *store) path(id string, f string) string { return filepath.Join(s.dir, "sessions", id, f) }

func (s *store) create(m *meta) error {
	if !idRe.MatchString(m.ID) {
		return fmt.Errorf("bad session id %q", m.ID)
	}
	if err := os.Mkdir(filepath.Join(s.dir, "sessions", m.ID), 0o700); err != nil {
		return err
	}
	return s.save(m)
}

func (s *store) save(m *meta) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path(m.ID, "meta.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(m.ID, "meta.json"))
}

func (s *store) get(id string) (*meta, error) {
	if !idRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(s.path(id, "meta.json"))
	if err != nil {
		return nil, err
	}
	var m meta
	return &m, json.Unmarshal(b, &m)
}

// list returns every session, most recently active first.
func (s *store) list() ([]*meta, error) {
	ents, err := os.ReadDir(filepath.Join(s.dir, "sessions"))
	if err != nil {
		return nil, err
	}
	var out []*meta
	for _, e := range ents {
		if m, err := s.get(e.Name()); err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Activity.After(out[j].Activity) })
	return out, nil
}

// appendEvent adds one line to a session's transcript and returns its index.
func (s *store) appendEvent(id string, raw []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.countLocked(id)
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(s.path(id, "events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if _, err := f.Write(append(compactLine(raw), '\n')); err != nil {
		return 0, err
	}
	s.counts[id] = n + 1
	return n, nil
}

func (s *store) countLocked(id string) (int, error) {
	if n, ok := s.counts[id]; ok {
		return n, nil
	}
	n := 0
	err := s.eachLocked(id, 0, func(int, []byte) { n++ })
	s.counts[id] = n
	return n, err
}

// events calls fn for each transcript line from index from on.
func (s *store) events(id string, from int, fn func(i int, line []byte)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eachLocked(id, from, fn)
}

func (s *store) eachLocked(id string, from int, fn func(int, []byte)) error {
	f, err := os.Open(s.path(id, "events.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for i := 0; sc.Scan(); i++ {
		if i >= from {
			fn(i, sc.Bytes())
		}
	}
	return sc.Err()
}

// expire deletes the sessions whose last activity is older than keep and
// returns their ids, so the caller can remove what is left in the cluster.
func (s *store) expire(keep time.Duration, now time.Time) ([]string, error) {
	all, err := s.list()
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, m := range all {
		if now.Sub(m.Activity) > keep {
			if err := os.RemoveAll(filepath.Join(s.dir, "sessions", m.ID)); err != nil {
				return gone, err
			}
			s.mu.Lock()
			delete(s.counts, m.ID)
			s.mu.Unlock()
			gone = append(gone, m.ID)
		}
	}
	return gone, nil
}

func compactLine(raw []byte) []byte {
	var v json.RawMessage
	if json.Unmarshal(raw, &v) == nil {
		if b, err := json.Marshal(v); err == nil {
			return b
		}
	}
	b, _ := json.Marshal(map[string]string{"raw": string(raw)})
	return b
}
