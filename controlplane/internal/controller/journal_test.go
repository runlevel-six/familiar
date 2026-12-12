// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/db"
)

func openWith(t *testing.T, path string, w Witness) *Controller {
	t.Helper()
	d, err := db.Open(path, db.Options{Migrations: []string{Schema}})
	if err != nil {
		t.Fatal(err)
	}
	c := New(d, Config{Effects: testEffects, RetryBase: time.Second, MaxHeavyRunning: 5})
	c.owned = d
	c.Witness = w
	return c
}

func TestWitnessFollowsEveryWrite(t *testing.T) {
	dir := t.TempDir()
	w := FileWitness{Path: filepath.Join(dir, "witness")}
	c := openWith(t, filepath.Join(dir, "db", "c.db"), w)
	defer c.Close()
	if r, err := c.RecoverIfRestored(bg); err != nil || r.Restored {
		t.Fatalf("fresh database: %+v %v", r, err)
	}
	if hw, ep, ok, _ := w.Load(); !ok || hw != 0 || ep != 1 {
		t.Fatalf("fresh witness %d %d %v", hw, ep, ok)
	}
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	_, _ = c.Live(bg, f) // reads don't move the journal
	var dbhw int64
	_ = c.db.QueryRow(`SELECT hw FROM journal_state`).Scan(&dbhw)
	if hw, _, _, _ := w.Load(); hw != dbhw || hw < 2 {
		t.Fatalf("witness %d, database %d", hw, dbhw)
	}
	// A witness that can't be written stops the write (fail closed).
	c.Witness = failing{}
	if err := c.Submit(bg, spec("a2")); err == nil {
		t.Fatal("write committed without a witness")
	}
	if _, err := c.Get(bg, "a2"); !errors.Is(err, ErrNotFound) {
		t.Fatal("assignment exists after the witness failed")
	}
}

type failing struct{}

func (failing) Load() (int64, int64, bool, error) { return 0, 0, false, nil }
func (failing) Store(int64, int64) error          { return errors.New("disk gone") }

// The ADR-0004 restore drill at store level: everything consequential that
// happened after the backup must not be repeatable or reusable.
func TestRestoreDoesNotResurrect(t *testing.T) {
	dir := t.TempDir()
	w := FileWitness{Path: filepath.Join(dir, "witness")}
	dbPath := filepath.Join(dir, "db", "c.db")
	c := openWith(t, dbPath, w)
	if _, err := c.RecoverIfRestored(bg); err != nil {
		t.Fatal(err)
	}
	_ = c.Submit(bg, spec("a1"))
	f1 := startOne(t, c, "a1", "sandbox-1")
	if err := c.RequestApproval(bg, f1, "apr-1", "fp-1", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := c.Decide(bg, "apr-1", true, "owner"); err != nil {
		t.Fatal(err)
	}
	f2 := startOne(t, c, "a1", "sandbox-2")
	if err := c.RecordEffect(bg, f2, eff("op-1", "forge.pull_request.create")); err != nil {
		t.Fatal(err)
	}
	// Backup now: approval approved-but-unused, execution 2 open, op-1 requested.
	backup := filepath.Join(dir, "backup.db")
	if err := c.owned.Backup(bg, backup); err != nil {
		t.Fatal(err)
	}
	// After the backup: the approval is used, more happens.
	if err := c.ConsumeApproval(bg, "apr-1", "fp-1", "merge-1", f2); err != nil {
		t.Fatal(err)
	}
	_ = c.Submit(bg, spec("a2"))
	c.Close()

	// Restore the backup over the database.
	for _, sfx := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(dbPath + sfx)
	}
	b, _ := os.ReadFile(backup)
	if err := os.WriteFile(dbPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	c = openWith(t, dbPath, w)
	defer c.Close()
	r, err := c.RecoverIfRestored(bg)
	if err != nil || !r.Restored {
		t.Fatalf("restore not detected: %+v %v", r, err)
	}
	if r.Epoch != 2 || r.ApprovalsInvalidated != 1 || r.ExecutionsEnded != 1 || r.OperationsUncertain != 1 ||
		r.AssignmentsSuspended != 1 || len(r.TerminateHolders) != 1 || r.TerminateHolders[0] != "sandbox-2" {
		t.Fatalf("recovery %+v", r)
	}
	if _, ok, _ := c.ApprovalFor(bg, "a1", "fp-1", "merge-1", f2); ok {
		t.Fatal("a used approval came back after the restore")
	}
	if _, err := c.Live(bg, f2); !errors.Is(err, ErrFenced) {
		t.Fatal("execution from before the restore still live")
	}
	if state(t, c, "a1") != Suspended {
		t.Fatalf("a1 is %s", state(t, c, "a1"))
	}
	if e, _ := c.Epoch(bg); e != 2 {
		t.Fatalf("epoch %d", e)
	}
	var hw int64
	_ = c.db.QueryRow(`SELECT hw FROM journal_state`).Scan(&hw)
	if hw <= r.WitnessHW {
		t.Fatalf("journal %d not above witness %d", hw, r.WitnessHW)
	}
	// A second start is normal: the database now matches the witness.
	if r2, err := c.RecoverIfRestored(bg); err != nil || r2.Restored {
		t.Fatalf("second start: %+v %v", r2, err)
	}
}

func TestWitnessMissingOrUnreadable(t *testing.T) {
	dir := t.TempDir()
	w := FileWitness{Path: filepath.Join(dir, "witness")}
	dbPath := filepath.Join(dir, "db", "c.db")
	c := openWith(t, dbPath, w)
	_, _ = c.RecoverIfRestored(bg)
	_ = c.Submit(bg, spec("a1"))
	startOne(t, c, "a1", "s1")
	c.Close()

	_ = os.WriteFile(w.Path, []byte("{garbage"), 0o600)
	c = openWith(t, dbPath, w)
	if _, err := c.RecoverIfRestored(bg); err == nil {
		t.Fatal("started with an unreadable witness")
	}
	c.Close()

	_ = os.Remove(w.Path) // lost witness, used database: treated as a restore
	c = openWith(t, dbPath, w)
	defer c.Close()
	r, err := c.RecoverIfRestored(bg)
	if err != nil || !r.Restored || r.AssignmentsSuspended != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if c.Witness = nil; true {
		if _, err := c.RecoverIfRestored(bg); err == nil {
			t.Fatal("recovery without a witness configured")
		}
	}
}
