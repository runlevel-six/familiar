// SPDX-License-Identifier: Apache-2.0

// Package storetest is the shared E-05 suite: every store.Store
// implementation must pass it.
package storetest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/spikes/e05-storage/store"
)

// Opener opens (or reopens) a store kept in dir.
type Opener func(dir string) (store.Store, error)

// IntegrityChecker is implemented by stores with a native check.
type IntegrityChecker interface{ IntegrityCheck() error }

var ctx = context.Background()

func open(t *testing.T, o Opener, dir string) store.Store {
	t.Helper()
	s, err := o(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func Run(t *testing.T, o Opener) {
	t.Run("transitions are compare-and-set", func(t *testing.T) { transitions(t, o) })
	t.Run("approval is consumed exactly once", func(t *testing.T) { approvals(t, o) })
	t.Run("leases fence stale holders", func(t *testing.T) { leases(t, o) })
	t.Run("operations are idempotent", func(t *testing.T) { operations(t, o) })
	t.Run("audit is ordered and paged", func(t *testing.T) { audit(t, o) })
	t.Run("state survives reopen", func(t *testing.T) { reopen(t, o) })
	t.Run("backup while writing is consistent and restorable", func(t *testing.T) { backup(t, o) })
}

func transitions(t *testing.T, o Opener) {
	s := open(t, o, t.TempDir())
	defer s.Close()
	if err := s.CreateAssignment(ctx, store.Assignment{ID: "a1", State: "queued", Body: "{}"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAssignment(ctx, store.Assignment{ID: "a1", State: "queued", Body: "{}"}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("duplicate create: %v", err)
	}
	v, err := s.Transition(ctx, "a1", 1, "queued", "admitted")
	if err != nil || v != 2 {
		t.Fatalf("transition: %v %d", err, v)
	}
	if _, err := s.Transition(ctx, "a1", 1, "queued", "running"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale version: %v", err)
	}
	if _, err := s.Transition(ctx, "a1", 2, "queued", "running"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("wrong from-state: %v", err)
	}
	// Concurrent racers on the same version: exactly one wins.
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Transition(ctx, "a1", 2, "admitted", fmt.Sprint("running-", i)); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d transitions won", wins.Load())
	}
	for i := range 5 {
		_ = s.CreateAssignment(ctx, store.Assignment{ID: fmt.Sprint("q", i), State: "queued", Body: "{}"})
	}
	l, err := s.ListByState(ctx, "queued")
	if err != nil || len(l) != 5 || l[0].ID != "q0" {
		t.Fatalf("list: %v %v", err, l)
	}
}

func approvals(t *testing.T, o Opener) {
	s := open(t, o, t.TempDir())
	defer s.Close()
	now := time.Now()
	put := func(id string, exp time.Time) {
		if err := s.PutApproval(ctx, store.Approval{ID: id, Fingerprint: "fp-" + id, ExpiresAt: exp}); err != nil {
			t.Fatal(err)
		}
	}
	put("ap1", now.Add(time.Hour))
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.ConsumeApproval(ctx, "ap1", "fp-ap1", fmt.Sprint("op-", i), now) == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("approval consumed %d times", wins.Load())
	}
	put("ap2", now.Add(time.Hour))
	if err := s.ConsumeApproval(ctx, "ap2", "fp-other", "op", now); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("other fingerprint: %v", err)
	}
	put("ap3", now.Add(-time.Second))
	if err := s.ConsumeApproval(ctx, "ap3", "fp-ap3", "op", now); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expired: %v", err)
	}
	put("ap4", now.Add(time.Hour))
	if err := s.RevokeApproval(ctx, "ap4"); err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumeApproval(ctx, "ap4", "fp-ap4", "op", now); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("revoked: %v", err)
	}
	if err := s.ConsumeApproval(ctx, "nope", "fp", "op", now); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("missing: %v", err)
	}
}

func leases(t *testing.T, o Opener) {
	s := open(t, o, t.TempDir())
	defer s.Close()
	now := time.Now()
	f1, err := s.AcquireLease(ctx, "a1", "worker-1", time.Minute, now)
	if err != nil || f1 <= 0 {
		t.Fatalf("acquire: %v %d", err, f1)
	}
	if _, err := s.AcquireLease(ctx, "a1", "worker-2", time.Minute, now); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("live lease taken: %v", err)
	}
	if err := s.RecordOperation(ctx, store.Operation{ID: "op1", AssignmentID: "a1", Payload: "merge pr 7"}); err != nil {
		t.Fatal(err)
	}
	// worker-1 stalls; its lease expires; worker-2 takes over with a higher fence.
	later := now.Add(2 * time.Minute)
	f2, err := s.AcquireLease(ctx, "a1", "worker-2", time.Minute, later)
	if err != nil || f2 <= f1 {
		t.Fatalf("takeover: %v %d", err, f2)
	}
	if err := s.CompleteOperation(ctx, "op1", "stale", f1, later); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale fence accepted: %v", err)
	}
	if err := s.CompleteOperation(ctx, "op1", "merged", f2, later); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteOperation(ctx, "op1", "again", f2, later); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("completed twice: %v", err)
	}
	if op, _ := s.GetOperation(ctx, "op1"); op.Status != "done" || op.Result != "merged" {
		t.Fatalf("op %+v", op)
	}
	// An expired current fence can't complete either (revocation by expiry).
	_ = s.RecordOperation(ctx, store.Operation{ID: "op2", AssignmentID: "a1", Payload: "x"})
	if err := s.CompleteOperation(ctx, "op2", "late", f2, later.Add(time.Hour)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expired fence accepted: %v", err)
	}
}

func operations(t *testing.T, o Opener) {
	s := open(t, o, t.TempDir())
	defer s.Close()
	op := store.Operation{ID: "op1", AssignmentID: "a1", Payload: "create pr"}
	for range 3 {
		if err := s.RecordOperation(ctx, op); err != nil {
			t.Fatalf("idempotent record: %v", err)
		}
	}
	op.Payload = "create a different pr"
	if err := s.RecordOperation(ctx, op); !errors.Is(err, store.ErrExists) {
		t.Fatalf("payload change: %v", err)
	}
}

func audit(t *testing.T, o Opener) {
	s := open(t, o, t.TempDir())
	defer s.Close()
	for i := range 25 {
		if seq, err := s.AppendAudit(ctx, time.Now(), fmt.Sprint("e", i)); err != nil || seq != int64(i+1) {
			t.Fatalf("append: %v %d", err, seq)
		}
	}
	page, err := s.AuditSince(ctx, 10, 10)
	if err != nil || len(page) != 10 || page[0].Seq != 11 || page[9].Body != "e19" {
		t.Fatalf("page: %v %+v", err, page)
	}
}

func reopen(t *testing.T, o Opener) {
	dir := t.TempDir()
	s := open(t, o, dir)
	_ = s.CreateAssignment(ctx, store.Assignment{ID: "a1", State: "queued", Body: `{"x":1}`})
	_, _ = s.Transition(ctx, "a1", 1, "queued", "awaiting_approval")
	_ = s.PutApproval(ctx, store.Approval{ID: "ap", Fingerprint: "fp", ExpiresAt: time.Now().Add(time.Hour)})
	_, _ = s.AppendAudit(ctx, time.Now(), "hello")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, o, dir)
	defer s.Close()
	a, err := s.GetAssignment(ctx, "a1")
	if err != nil || a.State != "awaiting_approval" || a.Version != 2 || a.Body != `{"x":1}` {
		t.Fatalf("after reopen: %v %+v", err, a)
	}
	if err := s.ConsumeApproval(ctx, "ap", "fp", "op", time.Now()); err != nil {
		t.Fatalf("approval after reopen: %v", err)
	}
	if ev, _ := s.AuditSince(ctx, 0, 10); len(ev) != 1 || ev[0].Body != "hello" {
		t.Fatalf("audit after reopen: %+v", ev)
	}
}

// RestoreFunc turns a backup file into a store directory that Opener opens.
type RestoreFunc func(backup, dir string) error

func backup(t *testing.T, o Opener) {
	s := open(t, o, t.TempDir())
	defer s.Close()
	for i := range 200 {
		_, _ = s.AppendAudit(ctx, time.Now(), fmt.Sprint("pre-", i))
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // keep writing during the backup
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				_, _ = s.AppendAudit(ctx, time.Now(), fmt.Sprint("during-", i))
			}
		}
	}()
	bdir := t.TempDir()
	bfile := bdir + "/backup"
	err := s.Backup(ctx, bfile)
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	restored := t.TempDir()
	if err := Restore(bfile, restored); err != nil {
		t.Fatal(err)
	}
	r := open(t, o, restored)
	defer r.Close()
	if ic, ok := r.(IntegrityChecker); ok {
		if err := ic.IntegrityCheck(); err != nil {
			t.Fatal(err)
		}
	}
	ev, err := r.AuditSince(ctx, 0, 1_000_000)
	if err != nil || len(ev) < 200 {
		t.Fatalf("restored audit: %v %d", err, len(ev))
	}
	for i, e := range ev { // a consistent prefix: no gaps
		if e.Seq != int64(i+1) {
			t.Fatalf("gap at %d: seq %d", i, e.Seq)
		}
	}
	if _, err := r.AppendAudit(ctx, time.Now(), "after restore"); err != nil {
		t.Fatalf("restored store not writable: %v", err)
	}
}

// Restore is set by each implementation's test (backup file → store dir).
var Restore RestoreFunc

// --- crash test: a child process writes, acknowledges, and is SIGKILLed ---

const helperEnv = "E05_CRASH_HELPER_DIR"

// CrashHelper is called from the implementation's TestCrashHelper; it only
// acts inside the child process.
func CrashHelper(o Opener) {
	dir := os.Getenv(helperEnv)
	if dir == "" {
		return
	}
	s, err := o(dir)
	if err != nil {
		fmt.Println("open failed:", err)
		os.Exit(2)
	}
	now := time.Now()
	for i := 0; ; i++ {
		id := strconv.Itoa(i)
		if err := s.PutApproval(ctx, store.Approval{ID: id, Fingerprint: "fp", ExpiresAt: now.Add(time.Hour)}); err != nil {
			fmt.Println("err", err)
			os.Exit(3)
		}
		if err := s.ConsumeApproval(ctx, id, "fp", "op-"+id, now); err != nil {
			fmt.Println("err", err)
			os.Exit(3)
		}
		if _, err := s.AppendAudit(ctx, now, "ack-"+id); err != nil {
			fmt.Println("err", err)
			os.Exit(3)
		}
		// Acknowledged only after all three transactions returned.
		fmt.Fprintf(os.Stdout, "ack %d\n", i)
	}
}

// Crash runs the helper test in a child, kills it with SIGKILL after `acks`
// acknowledgements, reopens the store and checks every acknowledged
// transaction is present and consistent.
func Crash(t *testing.T, o Opener, helperTest string, acks int) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^"+helperTest+"$")
	cmd.Env = append(os.Environ(), helperEnv+"="+dir)
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(out)
	last := -1
	for sc.Scan() {
		line := sc.Text()
		if n, ok := strings.CutPrefix(line, "ack "); ok {
			last, _ = strconv.Atoi(n)
			if last+1 >= acks {
				_ = cmd.Process.Signal(syscall.SIGKILL)
				break
			}
		} else if strings.HasPrefix(line, "err") || strings.HasPrefix(line, "open failed") {
			t.Fatalf("helper: %s", line)
		}
	}
	_ = cmd.Wait()
	if last+1 < acks {
		t.Fatalf("helper acknowledged only %d", last+1)
	}
	s := open(t, o, dir)
	defer s.Close()
	if ic, ok := s.(IntegrityChecker); ok {
		if err := ic.IntegrityCheck(); err != nil {
			t.Fatal(err)
		}
	}
	ev, err := s.AuditSince(ctx, 0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i, e := range ev {
		if e.Seq != int64(i+1) {
			t.Fatalf("audit gap at %d", i)
		}
		seen[e.Body] = true
	}
	for i := 0; i <= last; i++ {
		if !seen["ack-"+strconv.Itoa(i)] {
			t.Fatalf("acknowledged audit %d lost (last ack %d, %d events)", i, last, len(ev))
		}
		// Its approval is consumed and can't be consumed again.
		if err := s.ConsumeApproval(ctx, strconv.Itoa(i), "fp", "again", time.Now()); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("approval %d consumable after crash: %v", i, err)
		}
	}
	t.Logf("killed after %d acknowledged iterations; %d audit events recovered", last+1, len(ev))
	if _, err := s.AppendAudit(ctx, time.Now(), "after crash"); err != nil {
		t.Fatalf("not writable after crash: %v", err)
	}
}
