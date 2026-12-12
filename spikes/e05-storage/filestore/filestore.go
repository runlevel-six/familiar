// SPDX-License-Identifier: Apache-2.0

// Package filestore implements store.Store with no dependencies: the whole
// state in memory, every transaction appended to a write-ahead log (JSON
// line + CRC32, fsynced before it is applied or acknowledged), and periodic
// snapshots (tmp file, fsync, rename, directory fsync) that truncate the log.
// Recovery loads the snapshot and replays log records after it, dropping a
// torn or corrupt tail. It is v2's tmp+rename pattern extended to
// transactions, built to compare against SQLite.
package filestore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/spikes/e05-storage/store"
)

const SchemaVersion = 2

type lease struct {
	Holder  string `json:"holder"`
	Fence   int64  `json:"fence"`
	Expires int64  `json:"expires_ns"`
}

type state struct {
	Schema      int                         `json:"schema"`
	LastSeq     int64                       `json:"last_seq"` // last WAL record folded into this state
	Assignments map[string]store.Assignment `json:"assignments"`
	Approvals   map[string]store.Approval   `json:"approvals"`
	Leases      map[string]lease            `json:"leases"`
	Operations  map[string]store.Operation  `json:"operations"`
	Audit       []store.AuditEvent          `json:"audit"`
}

// record is one transaction's effect, applied identically live and on replay.
type record struct {
	Seq        int64             `json:"seq"`
	Assignment *store.Assignment `json:"assignment,omitempty"`
	Approval   *store.Approval   `json:"approval,omitempty"`
	LeaseFor   string            `json:"lease_for,omitempty"`
	Lease      *lease            `json:"lease,omitempty"`
	Operation  *store.Operation  `json:"operation,omitempty"`
	Audit      *store.AuditEvent `json:"audit,omitempty"`
}

type Options struct {
	CompactEvery int // records between snapshots (default 1000)
}

type Store struct {
	mu      sync.Mutex
	dir     string
	opt     Options
	st      *state
	wal     *os.File
	pending int   // records since the last snapshot
	broken  error // a failed write makes the store refuse further writes
}

func Open(dir string, o Options) (*Store, error) {
	if o.CompactEvery == 0 {
		o.CompactEvery = 1000
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, opt: o}
	st, err := loadSnapshot(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		return nil, err
	}
	s.st = st
	n, err := s.replay()
	if err != nil {
		return nil, err
	}
	s.pending = n
	if s.st.Schema < SchemaVersion {
		// Migration 1→2 adds Assignment.Priority, default 0: nothing to
		// rewrite. A real migration transforms s.st here. The new snapshot
		// is written atomically, so an interrupted migration reruns.
		s.st.Schema = SchemaVersion
		if err := s.snapshotLocked(); err != nil {
			return nil, err
		}
	} else if s.st.Schema > SchemaVersion {
		return nil, fmt.Errorf("state schema %d is newer than this binary (%d)", s.st.Schema, SchemaVersion)
	}
	return s, nil
}

func newState() *state {
	return &state{Schema: SchemaVersion, Assignments: map[string]store.Assignment{}, Approvals: map[string]store.Approval{},
		Leases: map[string]lease{}, Operations: map[string]store.Operation{}}
}

func loadSnapshot(path string) (*state, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return newState(), nil
	}
	if err != nil {
		return nil, err
	}
	st := newState()
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	if st.Schema == 0 {
		st.Schema = 1
	}
	return st, nil
}

// replay applies WAL records newer than the snapshot. A record that is
// incomplete or fails its checksum ends the log: the file is truncated
// there (a torn final write of a transaction that was never acknowledged).
func (s *Store) replay() (int, error) {
	path := filepath.Join(s.dir, "wal.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return 0, err
	}
	r := bufio.NewReader(f)
	var good int64
	n := 0
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // EOF, possibly mid-line: a torn tail
			break
		}
		rec, ok := decode(line)
		if !ok || rec.Seq != s.st.LastSeq+1 && rec.Seq > s.st.LastSeq {
			break
		}
		good += int64(len(line))
		if rec.Seq <= s.st.LastSeq {
			continue // already in the snapshot (crash between snapshot and truncate)
		}
		apply(s.st, rec)
		n++
	}
	if err := f.Truncate(good); err != nil {
		return 0, err
	}
	if _, err := f.Seek(good, 0); err != nil {
		return 0, err
	}
	if err := f.Sync(); err != nil {
		return 0, err
	}
	s.wal = f
	return n, nil
}

func encode(rec *record) []byte {
	b, _ := json.Marshal(rec)
	return fmt.Appendf(b, "\t%08x\n", crc32.ChecksumIEEE(b))
}

func decode(line []byte) (*record, bool) {
	line = bytes.TrimSuffix(line, []byte("\n"))
	i := bytes.LastIndexByte(line, '\t')
	if i < 0 {
		return nil, false
	}
	sum, err := strconv.ParseUint(string(line[i+1:]), 16, 32)
	if err != nil || uint32(sum) != crc32.ChecksumIEEE(line[:i]) {
		return nil, false
	}
	var rec record
	if json.Unmarshal(line[:i], &rec) != nil {
		return nil, false
	}
	return &rec, true
}

func apply(st *state, r *record) {
	if r.Assignment != nil {
		st.Assignments[r.Assignment.ID] = *r.Assignment
	}
	if r.Approval != nil {
		st.Approvals[r.Approval.ID] = *r.Approval
	}
	if r.Lease != nil {
		st.Leases[r.LeaseFor] = *r.Lease
	}
	if r.Operation != nil {
		st.Operations[r.Operation.ID] = *r.Operation
	}
	if r.Audit != nil {
		st.Audit = append(st.Audit, *r.Audit)
	}
	st.LastSeq = r.Seq
}

// commit makes rec durable, then applies it. Caller holds mu and has
// validated rec against the current state.
func (s *Store) commit(rec *record) error {
	if s.broken != nil {
		return s.broken
	}
	rec.Seq = s.st.LastSeq + 1
	if _, err := s.wal.Write(encode(rec)); err != nil {
		s.broken = fmt.Errorf("store broken after failed write: %w", err)
		return s.broken
	}
	if err := s.wal.Sync(); err != nil {
		// After a failed fsync the page cache state is unknown; never retry.
		s.broken = fmt.Errorf("store broken after failed fsync: %w", err)
		return s.broken
	}
	apply(s.st, rec)
	s.pending++
	if s.pending >= s.opt.CompactEvery {
		if err := s.snapshotLocked(); err != nil {
			s.broken = err
			return nil // the record itself is durable
		}
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s *Store) snapshotLocked() error {
	b, err := json.Marshal(s.st)
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(s.dir, "snapshot.json"), b); err != nil {
		return err
	}
	// Records up to LastSeq are in the snapshot; a crash before this
	// truncate is handled by replay skipping them.
	if err := s.wal.Truncate(0); err != nil {
		return err
	}
	if _, err := s.wal.Seek(0, 0); err != nil {
		return err
	}
	s.pending = 0
	return s.wal.Sync()
}

func (s *Store) locked(f func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return f()
}

func (s *Store) CreateAssignment(_ context.Context, a store.Assignment) error {
	return s.locked(func() error {
		if _, ok := s.st.Assignments[a.ID]; ok {
			return store.ErrExists
		}
		a.Version = 1
		return s.commit(&record{Assignment: &a})
	})
}

func (s *Store) Transition(_ context.Context, id string, version int64, from, to string) (int64, error) {
	var nv int64
	err := s.locked(func() error {
		a, ok := s.st.Assignments[id]
		if !ok || a.Version != version || a.State != from {
			return store.ErrConflict
		}
		a.State, a.Version = to, a.Version+1
		nv = a.Version
		return s.commit(&record{Assignment: &a})
	})
	return nv, err
}

func (s *Store) GetAssignment(_ context.Context, id string) (store.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.st.Assignments[id]
	if !ok {
		return a, store.ErrNotFound
	}
	return a, nil
}

func (s *Store) ListByState(_ context.Context, state string) ([]store.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Assignment
	for _, a := range s.st.Assignments { // full scan: no indexes
		if a.State == state {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Store) PutApproval(_ context.Context, a store.Approval) error {
	return s.locked(func() error {
		if _, ok := s.st.Approvals[a.ID]; ok {
			return store.ErrExists
		}
		a.Status = "pending"
		return s.commit(&record{Approval: &a})
	})
}

func (s *Store) ConsumeApproval(_ context.Context, id, fp, opID string, now time.Time) error {
	return s.locked(func() error {
		a, ok := s.st.Approvals[id]
		if !ok || a.Status != "pending" || a.Fingerprint != fp || !now.Before(a.ExpiresAt) {
			return store.ErrConflict
		}
		a.Status, a.ConsumedBy = "consumed", opID
		return s.commit(&record{Approval: &a})
	})
}

func (s *Store) RevokeApproval(_ context.Context, id string) error {
	return s.locked(func() error {
		a, ok := s.st.Approvals[id]
		if !ok || a.Status != "pending" {
			return store.ErrConflict
		}
		a.Status = "revoked"
		return s.commit(&record{Approval: &a})
	})
}

func (s *Store) AcquireLease(_ context.Context, aid, holder string, ttl time.Duration, now time.Time) (int64, error) {
	var fence int64
	err := s.locked(func() error {
		l, ok := s.st.Leases[aid]
		if ok && l.Holder != holder && l.Expires > now.UnixNano() {
			return store.ErrConflict
		}
		fence = l.Fence + 1
		return s.commit(&record{LeaseFor: aid, Lease: &lease{Holder: holder, Fence: fence, Expires: now.Add(ttl).UnixNano()}})
	})
	return fence, err
}

func (s *Store) RecordOperation(_ context.Context, op store.Operation) error {
	return s.locked(func() error {
		if old, ok := s.st.Operations[op.ID]; ok {
			if old.AssignmentID != op.AssignmentID || old.Payload != op.Payload {
				return store.ErrExists
			}
			return nil
		}
		op.Status, op.Result = "requested", ""
		return s.commit(&record{Operation: &op})
	})
}

func (s *Store) CompleteOperation(_ context.Context, id, result string, fence int64, now time.Time) error {
	return s.locked(func() error {
		op, ok := s.st.Operations[id]
		if !ok || op.Status != "requested" {
			return store.ErrConflict
		}
		l, ok := s.st.Leases[op.AssignmentID]
		if !ok || l.Fence != fence || l.Expires <= now.UnixNano() {
			return store.ErrConflict
		}
		op.Status, op.Result = "done", result
		return s.commit(&record{Operation: &op})
	})
}

func (s *Store) GetOperation(_ context.Context, id string) (store.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.st.Operations[id]
	if !ok {
		return op, store.ErrNotFound
	}
	return op, nil
}

func (s *Store) AppendAudit(_ context.Context, at time.Time, body string) (int64, error) {
	var seq int64
	err := s.locked(func() error {
		seq = int64(len(s.st.Audit)) + 1
		return s.commit(&record{Audit: &store.AuditEvent{Seq: seq, At: at.UTC(), Body: body}})
	})
	return seq, err
}

func (s *Store) AuditSince(_ context.Context, seq int64, limit int) ([]store.AuditEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, _ := slices.BinarySearchFunc(s.st.Audit, seq+1, func(e store.AuditEvent, t int64) int { return int(e.Seq - t) })
	end := min(i+limit, len(s.st.Audit))
	return slices.Clone(s.st.Audit[i:end]), nil
}

// Backup writes the in-memory state as a snapshot, under the lock, so it is
// consistent. Restoring = placing it as snapshot.json with an empty WAL.
func (s *Store) Backup(_ context.Context, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(s.st)
	if err != nil {
		return err
	}
	return writeAtomic(path, b)
}

// Compact forces a snapshot (tests, and measuring snapshot cost).
func (s *Store) Compact() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wal == nil {
		return errors.New("closed")
	}
	err := s.wal.Close()
	s.wal = nil
	return err
}
