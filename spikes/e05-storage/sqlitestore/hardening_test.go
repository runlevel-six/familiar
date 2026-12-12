// SPDX-License-Identifier: Apache-2.0

package sqlitestore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/spikes/e05-storage/store"
)

var bg = context.Background()

func each(t *testing.T, f func(t *testing.T, driver string)) {
	for name, d := range drivers {
		t.Run(name, func(t *testing.T) { f(t, d) })
	}
}

func mustOpen(t *testing.T, path string, o Options) *Store {
	t.Helper()
	s, err := Open(path, o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Requirement 5: restoring an older database must not let a consumed or
// revoked approval be used, must not blindly repeat an operation that may
// have completed, and must fence every lease issued before.
func TestRestoreDoesNotResurrect(t *testing.T) {
	each(t, func(t *testing.T, d string) {
		dir := t.TempDir()
		now := time.Now()
		s := mustOpen(t, filepath.Join(dir, "live.db"), Options{Driver: d})
		_ = s.CreateAssignment(bg, store.Assignment{ID: "a1", State: "running", Body: "{}"})
		for _, id := range []string{"consume-me", "revoke-me"} {
			_ = s.PutApproval(bg, store.Approval{ID: id, Fingerprint: "fp", ExpiresAt: now.Add(time.Hour)})
		}
		f1, _ := s.AcquireLease(bg, "a1", "w1", time.Hour, now)
		_ = s.RecordOperation(bg, store.Operation{ID: "op-merge", AssignmentID: "a1", Payload: "merge pr 7"})

		backup := filepath.Join(dir, "backup.db")
		if err := s.Backup(bg, backup); err != nil {
			t.Fatal(err)
		}
		// After the backup: the approval is used, the other revoked, the merge happens.
		if err := s.ConsumeApproval(bg, "consume-me", "fp", "op-merge", now); err != nil {
			t.Fatal(err)
		}
		if err := s.RevokeApproval(bg, "revoke-me"); err != nil {
			t.Fatal(err)
		}
		if err := s.CompleteOperation(bg, "op-merge", "merged", f1, now); err != nil {
			t.Fatal(err)
		}
		f2, _ := s.AcquireLease(bg, "a1", "w1", time.Hour, now)
		// The control plane reports (high-water, epoch) to the audit sink.
		witness, _ := s.HighWater(bg)
		wEpoch, _ := s.Epoch(bg)
		s.Close()

		// Disaster: the live database is lost; restore the older backup.
		restored := filepath.Join(dir, "restored.db")
		b, _ := os.ReadFile(backup)
		_ = os.WriteFile(restored, b, 0o600)
		r := mustOpen(t, restored, Options{Driver: d})
		defer r.Close()

		hw, _ := r.HighWater(bg)
		if hw >= witness {
			t.Fatalf("restored high-water %d not below witness %d", hw, witness)
		}
		rep, err := r.RecoverIfRestored(bg, witness, wEpoch)
		if err != nil || !rep.Restored {
			t.Fatalf("recovery: %v %+v", err, rep)
		}
		if rep.ApprovalsInvalidated != 2 || rep.OperationsUncertain != 1 || rep.AssignmentsSuspended != 1 {
			t.Fatalf("report %+v", rep)
		}
		if err := r.ConsumeApproval(bg, "consume-me", "fp", "op-again", now); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("consumed approval reusable after restore: %v", err)
		}
		if err := r.ConsumeApproval(bg, "revoke-me", "fp", "op-x", now); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("revoked approval usable after restore: %v", err)
		}
		f3, err := r.AcquireLease(bg, "a1", "w2", time.Hour, now)
		if err != nil || f3 <= f2 {
			t.Fatalf("fence after restore %d not above pre-restore %d (%v)", f3, f2, err)
		}
		// The merge is uncertain: plain completion (a blind retry path) is refused...
		if err := r.CompleteOperation(bg, "op-merge", "merged again", f3, now); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("uncertain operation completed blindly: %v", err)
		}
		// ...a stale fence can't resolve it...
		if err := r.ResolveUncertain(bg, "op-merge", true, "observed merged", f2, now); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("stale fence resolved: %v", err)
		}
		// ...the reconciler, having looked at the forge, records what happened.
		if err := r.ResolveUncertain(bg, "op-merge", true, "observed merged at abc123", f3, now); err != nil {
			t.Fatal(err)
		}
		if op, _ := r.GetOperation(bg, "op-merge"); op.Status != "done" {
			t.Fatalf("op %+v", op)
		}
		if a, _ := r.GetAssignment(bg, "a1"); a.State != "suspended" {
			t.Fatalf("assignment %+v", a)
		}
		if hw2, _ := r.HighWater(bg); hw2 <= witness {
			t.Fatalf("journal seq %d reused (witness %d)", hw2, witness)
		}
		// Recovery runs once; a later start with the same witness is a no-op.
		if rep, _ := r.RecoverIfRestored(bg, witness, wEpoch); rep.Restored {
			t.Fatal("recovered twice")
		}
		if err := r.IntegrityCheck(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestForeignKeysOnEveryConnection(t *testing.T) {
	each(t, func(t *testing.T, d string) {
		s := mustOpen(t, filepath.Join(t.TempDir(), "db"), Options{Driver: d, ReadConns: 3})
		defer s.Close()
		if err := s.LoadInventory(bg, 3, 2, 1, time.Now()); err != nil {
			t.Fatal(err)
		}
		err := s.Exec(bg, `INSERT INTO inv_workloads(id,application_id,namespace,kind,name,mem_request_bytes,observed_ns) VALUES('x','no-such-app','ns','Deployment','x',1,1)`)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
			t.Fatalf("orphan workload accepted: %v", err)
		}
		if err := s.DeleteApplication(bg, "app-00000"); err == nil {
			t.Fatal("application with workloads deleted (RESTRICT not enforced)")
		}
		// Every read connection has the pragmas too (hold several at once).
		var wg sync.WaitGroup
		var mu sync.Mutex
		bad := []string{}
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				conn, err := s.ro.Conn(bg)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				for q, want := range map[string]int{`PRAGMA foreign_keys`: 1, `PRAGMA query_only`: 1, `PRAGMA temp_store`: 2} {
					var v int
					if err := conn.QueryRowContext(bg, q).Scan(&v); err != nil || v != want {
						mu.Lock()
						bad = append(bad, fmt.Sprintf("%s=%d (%v)", q, v, err))
						mu.Unlock()
					}
				}
				time.Sleep(10 * time.Millisecond)
			}()
		}
		wg.Wait()
		if len(bad) > 0 {
			t.Fatalf("read connections: %v", bad)
		}
		var sync_ int
		_ = s.db.QueryRow(`PRAGMA synchronous`).Scan(&sync_)
		if sync_ != 2 {
			t.Fatalf("synchronous=%d, want 2 (FULL)", sync_)
		}
		var jm string
		_ = s.db.QueryRow(`PRAGMA journal_mode`).Scan(&jm)
		if jm != "wal" {
			t.Fatalf("journal_mode=%s", jm)
		}
		if st, _ := s.Stats(bg); st.AutoVacuum != 2 {
			t.Fatalf("auto_vacuum=%d, want 2 (incremental)", st.AutoVacuum)
		}
		// Readers can't write.
		if _, err := s.ro.Exec(`DELETE FROM audit`); err == nil {
			t.Fatal("read pool wrote")
		}
	})
}

// fillUntilError appends large audit rows until a write fails.
func fillUntilError(s *Store) (int, error) {
	big := strings.Repeat("x", 32<<10)
	for i := 0; ; i++ {
		if _, err := s.AppendAudit(bg, time.Now(), big); err != nil {
			return i, err
		}
		if i > 1_000_000 {
			return i, errors.New("never filled")
		}
	}
}

func checkAfterFull(t *testing.T, s *Store, before int) {
	t.Helper()
	ev, err := s.AuditSince(bg, 0, 1_000_000)
	if err != nil || len(ev) != before {
		t.Fatalf("after full: %v, %d rows, want %d", err, len(ev), before)
	}
	for i, e := range ev {
		if e.Seq != int64(i+1) {
			t.Fatalf("gap at %d", i)
		}
	}
	if err := s.IntegrityCheck(); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseFull(t *testing.T) {
	each(t, func(t *testing.T, d string) {
		path := filepath.Join(t.TempDir(), "db")
		s := mustOpen(t, path, Options{Driver: d, MaxPageCount: 400}) // ~1.6 MiB
		n, err := fillUntilError(s)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "full") {
			t.Fatalf("expected SQLITE_FULL, got %v after %d rows", err, n)
		}
		// The failed transaction left nothing behind; earlier rows intact.
		checkAfterFull(t, s, n)
		s.Close()
		// More room: writes resume.
		s = mustOpen(t, path, Options{Driver: d, MaxPageCount: 4000})
		defer s.Close()
		if _, err := s.AppendAudit(bg, time.Now(), "after"); err != nil {
			t.Fatal(err)
		}
	})
}

// TestDiskFullENOSPC needs a small filesystem: E05_ENOSPC_DIR (e.g. a tmpfs
// with size=24m in a Linux container). It fills the filesystem for real.
func TestDiskFullENOSPC(t *testing.T) {
	root := os.Getenv("E05_ENOSPC_DIR")
	if root == "" {
		t.Skip("set E05_ENOSPC_DIR to a small filesystem")
	}
	each(t, func(t *testing.T, d string) {
		dir, err := os.MkdirTemp(root, "enospc-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		// Reserve space we can give back after the disk fills.
		filler := filepath.Join(dir, "filler")
		// Larger than the WAL can grow to (the first write after freeing
		// space checkpoints the WAL into the database file).
		if err := os.WriteFile(filler, make([]byte, 8<<20), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "db")
		s := mustOpen(t, path, Options{Driver: d})
		closed := false
		defer func() {
			if !closed {
				s.Close()
			}
		}()
		n, ferr := fillUntilError(s)
		t.Logf("disk full after %d rows: %v", n, ferr)
		if ferr == nil {
			t.Fatal("never filled")
		}
		free := func() int64 {
			var st syscall.Statfs_t
			_ = syscall.Statfs(dir, &st)
			return int64(st.Bavail) * int64(st.Bsize)
		}
		sizes := func() string {
			var out []string
			for _, f := range []string{"db", "db-wal", "db-shm"} {
				if fi, err := os.Stat(filepath.Join(dir, f)); err == nil {
					out = append(out, fmt.Sprintf("%s=%d", f, fi.Size()))
				}
			}
			return strings.Join(out, " ")
		}
		t.Logf("full: free=%d %s", free(), sizes())
		_ = os.Remove(filler)
		t.Logf("filler removed: free=%d", free())
		// Committed data is intact and readable while full.
		checkAfterFull(t, s, n)
		rows := n
		if _, err := s.AppendAudit(bg, time.Now(), "after"); err != nil {
			// Record whether the open store recovers by itself, or needs a
			// reopen (the control plane's supervisor then restarts it).
			t.Logf("same handle after space freed: %v; free=%d %s; reopening", err, free(), sizes())
		} else {
			rows++
			t.Logf("same handle recovered once space was freed")
		}
		s.Close()
		closed = true
		s2 := mustOpen(t, path, Options{Driver: d})
		defer s2.Close()
		checkAfterFull(t, s2, rows)
		if _, err := s2.AppendAudit(bg, time.Now(), "after reopen"); err != nil {
			t.Fatalf("no recovery after reopen: %v", err)
		}
	})
}

func TestFileModes(t *testing.T) {
	old := umask(0o022) // a permissive umask must not leak into the files
	defer umask(old)
	each(t, func(t *testing.T, d string) {
		dir := filepath.Join(t.TempDir(), "state")
		path := filepath.Join(dir, "familiar.db")
		s := mustOpen(t, path, Options{Driver: d})
		defer s.Close()
		_, _ = s.AppendAudit(bg, time.Now(), "x")
		_ = s.Backup(bg, filepath.Join(dir, "backup.db"))
		for _, f := range []string{"familiar.db", "familiar.db-wal", "familiar.db-shm", "backup.db"} {
			fi, err := os.Stat(filepath.Join(dir, f))
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("%s mode %v", f, fi.Mode().Perm())
			}
		}
		if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
			t.Errorf("dir mode %v", fi.Mode().Perm())
		}
	})
}

func TestRetentionReclaimsSpace(t *testing.T) {
	each(t, func(t *testing.T, d string) {
		s := mustOpen(t, filepath.Join(t.TempDir(), "db"), Options{Driver: d})
		defer s.Close()
		old := time.Now().Add(-100 * 24 * time.Hour)
		body := strings.Repeat("e", 500)
		_ = s.Exec(bg, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<20000)
			INSERT INTO audit(at_ns,body) SELECT ?, ? FROM n`, old.UnixNano(), body)
		for range 100 {
			_, _ = s.AppendAudit(bg, time.Now(), body)
		}
		_, _, _, _ = s.Checkpoint(bg)
		before, _ := s.Stats(bg)
		n, err := s.PruneAudit(bg, time.Now().Add(-90*24*time.Hour), 1000)
		if err != nil || n != 20000 {
			t.Fatalf("pruned %d: %v", n, err)
		}
		_, _, _, _ = s.Checkpoint(bg)
		after, _ := s.Stats(bg)
		if after.DBBytes*4 > before.DBBytes {
			t.Fatalf("space not reclaimed: %d -> %d bytes", before.DBBytes, after.DBBytes)
		}
		t.Logf("db %d -> %d bytes, free pages %d", before.DBBytes, after.DBBytes, after.FreePages)
		if ev, _ := s.AuditSince(bg, 0, 1000); len(ev) != 100 {
			t.Fatalf("%d recent rows kept", len(ev))
		}
		// Sequence numbers are never reused after pruning.
		if seq, _ := s.AppendAudit(bg, time.Now(), "next"); seq != 20101 {
			t.Fatalf("seq %d", seq)
		}
	})
}
