// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/spikes/e05-storage/store"
	"github.com/runlevel-six/familiar/spikes/e05-storage/storetest"
)

var ctx = context.Background()

func opener(every int) storetest.Opener {
	return func(dir string) (store.Store, error) { return Open(dir, Options{CompactEvery: every}) }
}

func init() {
	storetest.Restore = func(backup, dir string) error {
		b, err := os.ReadFile(backup)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "snapshot.json"), b, 0o600)
	}
}

func TestSuite(t *testing.T) {
	t.Run("default compaction", func(t *testing.T) { storetest.Run(t, opener(0)) })
	t.Run("compact every 7", func(t *testing.T) { storetest.Run(t, opener(7)) })
}

func TestCrashHelper(t *testing.T) { storetest.CrashHelper(opener(50)) }

func TestCrash(t *testing.T) { storetest.Crash(t, opener(50), "TestCrashHelper", 300) }

func TestTornAndCorruptTail(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, Options{})
	for range 5 {
		_, _ = s.AppendAudit(ctx, time.Now(), "ok")
	}
	s.Close()
	wal := filepath.Join(dir, "wal.jsonl")
	for _, junk := range []string{
		`{"seq":6,"audit":{"seq":6,"body":"torn`,                  // no newline: torn write
		`{"seq":6,"audit":{"seq":6,"body":"x"}}` + "\tdeadbeef\n", // bad checksum
	} {
		f, _ := os.OpenFile(wal, os.O_APPEND|os.O_WRONLY, 0)
		_, _ = f.WriteString(junk)
		f.Close()
		s, err := Open(dir, Options{})
		if err != nil {
			t.Fatal(err)
		}
		ev, _ := s.AuditSince(ctx, 0, 100)
		if len(ev) != 5 {
			t.Fatalf("%d events after junk tail", len(ev))
		}
		if seq, err := s.AppendAudit(ctx, time.Now(), "next"); err != nil || seq != 6 {
			t.Fatalf("append after recovery: %v %d", err, seq)
		}
		s.Close()
		// Drop "next" again so the second junk case starts from 5 events.
		s, _ = Open(dir, Options{})
		s.Close()
		b, _ := os.ReadFile(wal)
		lines := strings.SplitAfter(string(b), "\n")
		_ = os.WriteFile(wal, []byte(strings.Join(lines[:5], "")), 0o600)
	}
}

func TestCrashBetweenSnapshotAndTruncate(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, Options{})
	for range 10 {
		_, _ = s.AppendAudit(ctx, time.Now(), "e")
	}
	wal := filepath.Join(dir, "wal.jsonl")
	old, _ := os.ReadFile(wal)
	if err := s.Compact(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	_ = os.WriteFile(wal, old, 0o600) // as if the truncate never happened
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ev, _ := s.AuditSince(ctx, 0, 100); len(ev) != 10 {
		t.Fatalf("%d events: records replayed twice or lost", len(ev))
	}
}

func TestMigration(t *testing.T) {
	dir := t.TempDir()
	// A schema-1 snapshot, as an older binary wrote it (no priority field).
	v1 := `{"schema":1,"last_seq":1,"assignments":{"a1":{"id":"a1","state":"queued","version":1,"body":"{}"}}}`
	_ = os.WriteFile(filepath.Join(dir, "snapshot.json"), []byte(v1), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "snapshot.json.tmp"), []byte("half-written"), 0o600) // interrupted earlier attempt
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.GetAssignment(ctx, "a1")
	if err != nil || a.Priority != 0 {
		t.Fatalf("%v %+v", err, a)
	}
	s.Close()
	b, _ := os.ReadFile(filepath.Join(dir, "snapshot.json"))
	if !strings.Contains(string(b), `"schema":2`) {
		t.Fatalf("migrated snapshot not persisted: %s", b)
	}
	_ = os.WriteFile(filepath.Join(dir, "snapshot.json"), []byte(`{"schema":99}`), 0o600)
	if _, err := Open(dir, Options{}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("newer schema: %v", err)
	}
}
