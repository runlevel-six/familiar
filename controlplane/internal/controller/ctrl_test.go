// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var bg = context.Background()

// --- fixtures ---

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// testEffects is the trusted effect policy used in tests.
var testEffects = map[string]EffectPolicy{
	"forge.branch.push":         {Retry: RetryIdempotent, MaxAttempts: 3}, // pushing an exact commit is idempotent
	"forge.pull_request.create": {Retry: RetryIfProvenNotApplied, MaxAttempts: 3},
	"forge.pull_request.merge":  {Retry: RetryIfProvenNotApplied, MaxAttempts: 3}, // merge at expected head: atomic precondition
	"forge.issue.label":         {Retry: RetryIfProvenNotApplied, MaxAttempts: 3},
	"gitops.sync":               {Retry: RetryIfProvenNotApplied, MaxAttempts: 3},
	"storage.volume.delete":     {Retry: RetryNever, MaxAttempts: 1}, // destructive: never automatic
}

type rec struct {
	mu sync.Mutex
	ev []AuditEvent
}

func (r *rec) add(e AuditEvent) { r.mu.Lock(); r.ev = append(r.ev, e); r.mu.Unlock() }
func (r *rec) kinds(op string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.ev {
		if e.Op == op {
			out = append(out, e.Kind)
		}
	}
	return out
}

func newCtrl(t *testing.T, cfg Config) (*Controller, *clock, *rec) {
	t.Helper()
	if cfg.Effects == nil {
		cfg.Effects = testEffects
	}
	if cfg.RetryBase == 0 {
		cfg.RetryBase = time.Second
	}
	c, err := Open(filepath.Join(t.TempDir(), "ctrl.db"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	clk := &clock{t: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)}
	c.Now = clk.now
	r := &rec{}
	c.Audit = r.add
	return c, clk, r
}

func admitAll(string, bool) (bool, time.Duration, string) { return true, 0, "" }
func okCheck(Assignment) error                            { return nil }

func spec(id string) Spec {
	return Spec{ID: id, Origin: "owner", MaxAttempts: 3, Deadline: 24 * time.Hour, BudgetUSD: 5}
}

func state(t *testing.T, c *Controller, id string) State {
	t.Helper()
	a, err := c.Get(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	return State(a.State)
}

func want(t *testing.T, c *Controller, id string, s State) {
	t.Helper()
	if got := state(t, c, id); got != s {
		a, _ := c.Get(bg, id)
		t.Fatalf("%s is %s (%s), want %s", id, got, a.Reason, s)
	}
}

func opIs(t *testing.T, c *Controller, op, status string) {
	t.Helper()
	st, res, _, _ := c.OpStatus(bg, op)
	if st != status {
		t.Fatalf("%s is %s (%s), want %s", op, st, res, status)
	}
}

// fakeBroker's external system is an append-only log; it is NOT idempotent,
// so performing an operation twice shows up as a duplicate.
type fakeBroker struct {
	path      string
	mu        sync.Mutex
	transient map[string]int  // refuse this many attempts before acting (proven not applied)
	ambiguous map[string]bool // perform, then lose the reply
	delayed   map[string]bool // accept, but the effect lands only at commitDelayed()
	pending   map[string]Op
	conflict  map[string]bool // precondition failed (e.g. head moved)
	unknown   map[string]bool // inspection can't tell
}

func newBroker(path string) *fakeBroker {
	return &fakeBroker{path: path, transient: map[string]int{}, ambiguous: map[string]bool{}, delayed: map[string]bool{},
		pending: map[string]Op{}, conflict: map[string]bool{}, unknown: map[string]bool{}}
}

func (b *fakeBroker) write(op Op) {
	f, _ := os.OpenFile(b.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintf(f, "%s\t%s\t%s\n", op.ID, op.Kind, op.Target)
	f.Sync()
	f.Close()
}

func (b *fakeBroker) Execute(_ context.Context, op Op) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.conflict[op.ID]:
		return "", &VerdictError{Verdict{Outcome: Conflict, Evidence: "expected head moved"}}
	case b.transient[op.ID] > 0:
		b.transient[op.ID]--
		return "", &VerdictError{Verdict{Outcome: NotApplied, Proof: ProofFenced, Evidence: "503 before any change; request id expired"}}
	case b.delayed[op.ID]:
		b.pending[op.ID] = op
		return "", errors.New("timeout waiting for response")
	}
	b.write(op)
	if b.ambiguous[op.ID] {
		return "", errors.New("connection reset after request sent")
	}
	return "ok:" + op.ID, nil
}

func (b *fakeBroker) commitDelayed() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, op := range b.pending {
		b.write(op)
		delete(b.pending, id)
		delete(b.delayed, id)
	}
}

func (b *fakeBroker) performed() map[string]int {
	out := map[string]int{}
	f, err := os.Open(b.path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		out[strings.SplitN(sc.Text(), "\t", 2)[0]]++
	}
	return out
}

// Inspect: an in-flight attempt that may still land is "not visible" with
// no proof; once nothing can be in flight, absence is proof.
func (b *fakeBroker) Inspect(_ context.Context, op Op) (Verdict, error) {
	b.mu.Lock()
	_, inflight := b.pending[op.ID]
	unknown := b.unknown[op.ID]
	b.mu.Unlock()
	switch {
	case unknown:
		return Verdict{Outcome: Indeterminate, Evidence: "forge API unavailable"}, nil
	case b.performed()[op.ID] > 0:
		return Verdict{Outcome: Applied, Evidence: "found by operation id"}, nil
	case inflight:
		return Verdict{Outcome: NotApplied, Evidence: "not visible yet"}, nil
	}
	return Verdict{Outcome: NotApplied, Proof: ProofFenced, Evidence: "absent and no attempt can still commit"}, nil
}

func digest(n int) string { return fmt.Sprintf("sha256:%064x", n) }

var testLimits = ArtifactLimits{MaxBytes: 1 << 20, QuotaBytes: 4 << 20, MaxCount: 100}

// stored puts an artifact for the execution and returns its digest.
func stored(t *testing.T, c *Controller, fence int64, content string) string {
	t.Helper()
	a, err := c.PutArtifact(bg, fence, []byte(content), "text/plain", "", testLimits)
	if err != nil {
		t.Fatal(err)
	}
	return a.Digest
}

func startOne(t *testing.T, c *Controller, id, holder string) int64 {
	t.Helper()
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	f, _, err := c.Start(bg, id, holder)
	if err != nil {
		t.Fatalf("start %s: %v", id, err)
	}
	return f
}

func eff(op, kind string) Effect { return Effect{OpID: op, Kind: kind, Target: "repo:app-a"} }

// --- lifecycle ---

func TestHappyPathWithIndependentVerification(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "sandbox-1")
	if err := c.Checkpoint(bg, f, stored(t, c, f, "notes 1")); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordEffect(bg, f, eff("op-pr", "forge.pull_request.create")); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Dispatch(bg, b); err != nil || n != 1 {
		t.Fatalf("dispatch %d %v", n, err)
	}
	_ = c.Finish(bg, f, Verifying, "work done")
	if err := c.Heartbeat(bg, f); !errors.Is(err, ErrFenced) {
		t.Fatalf("heartbeat after finish: %v", err)
	}
	_ = c.Verified(bg, "a1", true, "trusted checks passed")
	want(t, c, "a1", Completed)
	if att, _ := c.Attempts(bg, "op-pr"); strings.Join(att, ",") != "1:applied" {
		t.Fatalf("attempts %v", att)
	}
}

func TestTransitionTable(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, spec("a1"))
	if _, _, err := c.Start(bg, "a1", "h"); !errors.Is(err, ErrTransition) {
		t.Fatalf("start without admission: %v", err)
	}
	if err := c.Verified(bg, "a1", true, "x"); !errors.Is(err, ErrTransition) {
		t.Fatalf("verified while queued: %v", err)
	}
	_, _ = c.Cancel(bg, "a1", "owner")
	if err := c.Resume(bg, "a1", "x", okCheck); !errors.Is(err, ErrTransition) {
		t.Fatalf("terminal reopened: %v", err)
	}
	for from, tos := range transitions {
		if from.Terminal() {
			t.Fatalf("terminal %s has exits %v", from, tos)
		}
		// Requirement 1: cancellation and deadlines from every non-terminal state.
		if !slices.Contains(tos, Cancelled) || !slices.Contains(tos, Failed) {
			t.Errorf("%s can't be cancelled or failed: %v", from, tos)
		}
	}
	for _, s := range []State{Queued, Deferred, Admitted, Running, AwaitingApproval, Suspended, Verifying, Blocked} {
		if _, ok := transitions[s]; !ok {
			t.Errorf("non-terminal %s missing from the table", s)
		}
	}
}

// driveTo puts a fresh assignment in the given state and returns its live
// fence (0 if none).
func driveTo(t *testing.T, c *Controller, clk *clock, id string, s State) int64 {
	t.Helper()
	_ = c.Submit(bg, spec(id))
	switch s {
	case Queued:
		return 0
	case Deferred:
		_, _ = c.Tick(bg, func(string, bool) (bool, time.Duration, string) { return false, time.Hour, "pressure" })
		return 0
	}
	_, _ = c.Tick(bg, admitAll)
	if s == Admitted {
		return 0
	}
	f, _, err := c.Start(bg, id, "sb-"+id)
	if err != nil {
		t.Fatal(err)
	}
	switch s {
	case Running:
		return f
	case AwaitingApproval:
		_ = c.RequestApproval(bg, f, "apr-"+id, "fp", time.Hour)
		return 0
	case Suspended:
		_, _ = c.Suspend(bg, id, "safety")
		return 0
	case Verifying:
		_ = c.Finish(bg, f, Verifying, "done")
		return 0
	case Blocked:
		_ = c.Finish(bg, f, Blocked, "needs owner")
		return 0
	}
	t.Fatalf("driveTo %s", s)
	return 0
}

func TestCancelAndDeadlineFromEveryState(t *testing.T) {
	for _, s := range []State{Queued, Deferred, Admitted, Running, AwaitingApproval, Suspended, Verifying, Blocked} {
		for _, how := range []string{"cancel", "deadline"} {
			t.Run(string(s)+"/"+how, func(t *testing.T) {
				c, clk, _ := newCtrl(t, Config{MaxHeavyRunning: 5})
				b := newBroker(filepath.Join(t.TempDir(), "ext"))
				var inflight int64
				if s == Running {
					// An effect in flight and one not yet sent.
					f := driveTo(t, c, clk, "a1", Running)
					b.delayed["op-sent"] = true
					_ = c.RecordEffect(bg, f, eff("op-sent", "forge.pull_request.create"))
					_, _ = c.Dispatch(bg, b)
					_ = c.RecordEffect(bg, f, eff("op-unsent", "forge.pull_request.create"))
					inflight = f
				} else {
					driveTo(t, c, clk, "a1", s)
				}
				want(t, c, "a1", s)
				var kill []string
				if how == "cancel" {
					var err error
					kill, err = c.Cancel(bg, "a1", "owner")
					if err != nil {
						t.Fatal(err)
					}
					want(t, c, "a1", Cancelled)
				} else {
					clk.add(25 * time.Hour)
					r, err := c.Tick(bg, admitAll)
					if err != nil {
						t.Fatal(err)
					}
					kill = r.Kill
					want(t, c, "a1", Failed)
				}
				if s == Running {
					if len(kill) != 1 {
						t.Fatalf("sandbox not listed for termination: %v", kill)
					}
					if err := c.Heartbeat(bg, inflight); !errors.Is(err, ErrFenced) {
						t.Fatal("worker still live")
					}
					opIs(t, c, "op-unsent", "cancelled")
					// The committed-later effect is reconciled after termination, not presumed undone.
					opIs(t, c, "op-sent", "uncertain")
					b.commitDelayed()
					clk.add(time.Hour)
					_, _ = c.Reconcile(bg, b)
					opIs(t, c, "op-sent", "done")
					if p := b.performed(); p["op-sent"] != 1 || p["op-unsent"] != 0 {
						t.Fatalf("external %v", p)
					}
				}
				if s == AwaitingApproval {
					if err := c.Decide(bg, "apr-a1", true, "owner"); !errors.Is(err, ErrConflict) {
						t.Fatal("approval usable after termination")
					}
				}
				if err := c.Resume(bg, "a1", "x", okCheck); !errors.Is(err, ErrTransition) {
					t.Fatal("terminal assignment resumed")
				}
			})
		}
	}
}

func TestWorkerLossRetriesWithBackoffThenFails(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{LeaseTTL: time.Minute, RetryBase: 10 * time.Second})
	s := spec("a1")
	s.MaxAttempts = 2
	_ = c.Submit(bg, s)
	f1 := startOne(t, c, "a1", "sandbox-1")
	_ = c.RecordEffect(bg, f1, eff("op-1", "forge.pull_request.create"))
	clk.add(2 * time.Minute)
	r, _ := c.Tick(bg, admitAll)
	if r.LeasesExpired != 1 || r.Retried != 1 || len(r.Kill) != 1 || r.Admitted != 0 {
		t.Fatalf("%+v", r) // backoff: not re-admitted at once
	}
	clk.add(11 * time.Second)
	if r, _ = c.Tick(bg, admitAll); r.Admitted != 1 {
		t.Fatalf("after backoff: %+v", r)
	}
	f2, _, _ := c.Start(bg, "a1", "sandbox-2")
	if f2 <= f1 {
		t.Fatal("fence not increasing")
	}
	if err := c.Heartbeat(bg, f1); !errors.Is(err, ErrFenced) {
		t.Fatal("stale worker can renew")
	}
	clk.add(2 * time.Minute)
	if r, _ = c.Tick(bg, admitAll); r.Failed != 1 {
		t.Fatalf("%+v", r)
	}
	want(t, c, "a1", Failed)
}

func TestSandboxStartFailure(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{MaxStartFailures: 3, RetryBase: 10 * time.Second})
	_ = c.Submit(bg, spec("a1"))
	for i := 1; i <= 3; i++ {
		clk.add(time.Hour)
		if r, _ := c.Tick(bg, admitAll); r.Admitted != 1 {
			t.Fatalf("round %d: %+v", i, r)
		}
		if err := c.StartFailed(bg, "a1", "image pull failed"); err != nil {
			t.Fatal(err)
		}
		if i < 3 {
			want(t, c, "a1", Queued)
			if r, _ := c.Tick(bg, admitAll); r.Admitted != 0 {
				t.Fatal("no backoff after start failure")
			}
		}
	}
	want(t, c, "a1", Failed)
}

func TestResumeRevalidates(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	s := spec("a1")
	s.Deadline = 10 * time.Hour
	_ = c.Submit(bg, s)
	f := startOne(t, c, "a1", "s1")
	_ = c.ReserveSpend(bg, f, 1)
	b.unknown["op-sync"], b.ambiguous["op-sync"] = true, true
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-sync", Kind: "gitops.sync", Target: "app:a"})
	_, _ = c.Dispatch(bg, b)
	for range maxReconcileTries {
		clk.add(time.Hour)
		_, _ = c.Reconcile(bg, b)
	}
	opIs(t, c, "op-sync", "needs_owner")
	want(t, c, "a1", Blocked)
	// The blocker must be resolved first.
	if err := c.Resume(bg, "a1", "owner", okCheck); !errors.Is(err, ErrConflict) {
		t.Fatalf("resumed with unresolved effect: %v", err)
	}
	if err := c.OwnerResolve(bg, "op-sync", true, "owner", "Argo shows synced at rev abc"); err != nil {
		t.Fatal(err)
	}
	// Current authorization is checked (e.g. the grant was revoked meanwhile).
	if err := c.Resume(bg, "a1", "owner", func(Assignment) error { return errors.New("grant g-deps revoked") }); !errors.Is(err, ErrPolicy) {
		t.Fatalf("resumed without authorization: %v", err)
	}
	if err := c.Resume(bg, "a1", "owner", okCheck); err != nil {
		t.Fatal(err)
	}
	// Nothing was reset: spend stands, deadline stands, attempts stand.
	a, _ := c.Get(bg, "a1")
	if a.SpentUSD != 1 || a.Attempt != 1 {
		t.Fatalf("reset on resume: %+v", a)
	}
	f2 := startOne(t, c, "a1", "s2")
	_ = c.Finish(bg, f2, Blocked, "again")
	clk.add(8 * time.Hour) // past the original deadline
	if err := c.Resume(bg, "a1", "owner", okCheck); !errors.Is(err, ErrConflict) {
		t.Fatalf("resumed past the original deadline: %v", err)
	}
}

func TestFailedVerificationRequeuesAndVoidsApprovals(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	_ = c.RequestApproval(bg, f, "apr-1", "fp-artifact-v1", time.Hour)
	_ = c.Decide(bg, "apr-1", true, "owner")
	f = startOne(t, c, "a1", "s2")
	_ = c.Finish(bg, f, Verifying, "done")
	if err := c.Verified(bg, "a1", false, "tests fail"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "a1", Queued)
	// The approval was for the old artifact: void now.
	f = startOne(t, c, "a1", "s3")
	if err := c.RecordEffect(bg, f, Effect{OpID: "op-m", Kind: "forge.pull_request.merge", Target: "repo:a", ApprovalID: "apr-1", Fingerprint: "fp-artifact-v1"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approval survived a correction: %v", err)
	}
	_ = c.Finish(bg, f, Verifying, "fixed")
	_ = c.Verified(bg, "a1", false, "still failing")
	f = startOne(t, c, "a1", "s4")
	_ = c.Finish(bg, f, Verifying, "fixed again")
	if err := c.Verified(bg, "a1", false, "still failing"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "a1", Failed) // corrections bounded (2)
}

// --- effects: retry and reconciliation ---

func TestTransientFailureRetriesSameOperation(t *testing.T) {
	c, clk, audit := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	_ = c.RequestApproval(bg, f, "apr-1", "fp-merge", time.Hour)
	_ = c.Decide(bg, "apr-1", true, "owner")
	f = startOne(t, c, "a1", "s2")
	b.transient["op-merge"] = 2
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-merge", Kind: "forge.pull_request.merge", Target: "repo:a", ApprovalID: "apr-1", Fingerprint: "fp-merge"})
	for range 3 {
		_ = c.Heartbeat(bg, f)
		_, _ = c.Dispatch(bg, b)
		clk.add(10 * time.Second) // past the backoff
	}
	opIs(t, c, "op-merge", "done")
	att, _ := c.Attempts(bg, "op-merge")
	if strings.Join(att, ",") != "1:not_applied/fenced,2:not_applied/fenced,3:applied" {
		t.Fatalf("attempts %v", att)
	}
	if b.performed()["op-merge"] != 1 {
		t.Fatal("merged more than once")
	}
	// One logical operation, one approval, consumed once and continued.
	var st, by string
	_ = c.db.QueryRow(`SELECT status, consumed_by FROM approvals WHERE id='apr-1'`).Scan(&st, &by)
	if st != "consumed" || by != "op-merge" {
		t.Fatalf("approval %s by %s", st, by)
	}
	if k := audit.kinds("op-merge"); len(k) != 6 {
		t.Fatalf("audit %v", k) // 3 attempts + 3 outcomes
	}
}

func TestDelayedEffectIsNotRetried(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	b.delayed["op-pr"] = true
	_ = c.RecordEffect(bg, f, eff("op-pr", "forge.pull_request.create"))
	_, _ = c.Dispatch(bg, b)
	opIs(t, c, "op-pr", "uncertain")
	// Not visible yet, and an attempt may still commit: no proof, no retry.
	clk.add(time.Minute)
	_ = c.Heartbeat(bg, f)
	_, _ = c.Reconcile(bg, b)
	_, _ = c.Dispatch(bg, b)
	opIs(t, c, "op-pr", "uncertain")
	b.commitDelayed()
	clk.add(time.Minute)
	_, _ = c.Reconcile(bg, b)
	opIs(t, c, "op-pr", "done")
	if b.performed()["op-pr"] != 1 {
		t.Fatal("delayed effect duplicated")
	}
}

func TestAmbiguousReplyReconciledApplied(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	b.ambiguous["op-merge"] = true
	_ = c.RecordEffect(bg, f, eff("op-merge", "forge.pull_request.merge"))
	_, _ = c.Dispatch(bg, b)
	opIs(t, c, "op-merge", "uncertain")
	_, _ = c.Reconcile(bg, b)
	opIs(t, c, "op-merge", "done")
	if b.performed()["op-merge"] != 1 {
		t.Fatal("repeated")
	}
}

func TestIndeterminateIsBoundedThenOwner(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	b.ambiguous["op-x"], b.unknown["op-x"] = true, true
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-x", Kind: "gitops.sync", Target: "app:a"})
	_, _ = c.Dispatch(bg, b)
	for i := 1; i <= maxReconcileTries; i++ {
		if i > 1 {
			if n, _ := c.Reconcile(bg, b); n != 0 {
				t.Fatalf("re-inspected before backoff (round %d)", i)
			}
			clk.add(time.Minute)
			_ = c.Heartbeat(bg, f)
		}
		if n, _ := c.Reconcile(bg, b); n != 1 {
			t.Fatalf("inspection %d didn't run", i)
		}
		if i < maxReconcileTries {
			opIs(t, c, "op-x", "uncertain")
		}
	}
	opIs(t, c, "op-x", "needs_owner")
	want(t, c, "a1", Blocked)
	if b.performed()["op-x"] != 1 {
		t.Fatal("re-executed while indeterminate")
	}
}

func TestConflictIsNotRetried(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	b.conflict["op-merge"] = true
	_ = c.RecordEffect(bg, f, eff("op-merge", "forge.pull_request.merge"))
	_, _ = c.Dispatch(bg, b)
	clk.add(time.Hour)
	_, _ = c.Dispatch(bg, b)
	opIs(t, c, "op-merge", "conflict")
	if _, _, n, _ := c.OpStatus(bg, "op-merge"); n != 1 {
		t.Fatalf("%d attempts", n)
	}
	want(t, c, "a1", Blocked)
}

func TestDestructiveNeverRetriedAutomatically(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	b.transient["op-del"] = 1
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-del", Kind: "storage.volume.delete", Target: "pvc:app-a/scratch"})
	_, _ = c.Dispatch(bg, b)
	clk.add(time.Hour)
	_ = c.Heartbeat(bg, f)
	_, _ = c.Dispatch(bg, b)
	opIs(t, c, "op-del", "failed")
	if b.performed()["op-del"] != 0 {
		t.Fatal("destructive effect retried")
	}
}

func TestRetryBudgetExhausted(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	b.transient["op-pr"] = 10
	_ = c.RecordEffect(bg, f, eff("op-pr", "forge.pull_request.create"))
	for range 6 {
		_ = c.Heartbeat(bg, f)
		_, _ = c.Dispatch(bg, b)
		clk.add(30 * time.Second) // past the backoff, within the lease
	}
	st, res, n, _ := c.OpStatus(bg, "op-pr")
	if st != "failed" || n != 3 || !strings.Contains(res, "exhausted") {
		t.Fatalf("%s %d %s", st, n, res)
	}
}

func TestRevocationBetweenAttempts(t *testing.T) {
	t.Run("approval revoked", func(t *testing.T) {
		c, clk, _ := newCtrl(t, Config{})
		b := newBroker(filepath.Join(t.TempDir(), "ext"))
		_ = c.Submit(bg, spec("a1"))
		f := startOne(t, c, "a1", "s1")
		_ = c.RequestApproval(bg, f, "apr-1", "fp", time.Hour)
		_ = c.Decide(bg, "apr-1", true, "owner")
		f = startOne(t, c, "a1", "s2")
		b.transient["op-merge"] = 1
		_ = c.RecordEffect(bg, f, Effect{OpID: "op-merge", Kind: "forge.pull_request.merge", Target: "repo:a", ApprovalID: "apr-1", Fingerprint: "fp"})
		_, _ = c.Dispatch(bg, b) // attempt 1 consumes the approval, refused before effect
		if err := c.RevokeApproval(bg, "apr-1", "owner"); err != nil {
			t.Fatal(err)
		}
		clk.add(time.Minute)
		_ = c.Heartbeat(bg, f)
		_, _ = c.Dispatch(bg, b)
		opIs(t, c, "op-merge", "conflict")
		want(t, c, "a1", Blocked)
		if b.performed()["op-merge"] != 0 {
			t.Fatal("performed after revocation")
		}
	})
	t.Run("approval expired", func(t *testing.T) {
		c, clk, _ := newCtrl(t, Config{})
		b := newBroker(filepath.Join(t.TempDir(), "ext"))
		_ = c.Submit(bg, spec("a1"))
		f := startOne(t, c, "a1", "s1")
		_ = c.RequestApproval(bg, f, "apr-1", "fp", 10*time.Minute)
		_ = c.Decide(bg, "apr-1", true, "owner")
		f = startOne(t, c, "a1", "s2")
		b.transient["op-merge"] = 1
		_ = c.RecordEffect(bg, f, Effect{OpID: "op-merge", Kind: "forge.pull_request.merge", Target: "repo:a", ApprovalID: "apr-1", Fingerprint: "fp"})
		_, _ = c.Dispatch(bg, b)
		for range 10 { // the approval's 10 minutes pass; the worker stays live
			clk.add(time.Minute)
			_ = c.Heartbeat(bg, f)
		}
		_, _ = c.Dispatch(bg, b)
		opIs(t, c, "op-merge", "conflict")
	})
	t.Run("grant revoked (revalidation)", func(t *testing.T) {
		c, clk, _ := newCtrl(t, Config{})
		b := newBroker(filepath.Join(t.TempDir(), "ext"))
		revoked := false
		c.Revalidate = func(context.Context, Op) error {
			if revoked {
				return errors.New("grant g-deps-app-a suspended")
			}
			return nil
		}
		_ = c.Submit(bg, spec("a1"))
		f := startOne(t, c, "a1", "s1")
		b.transient["op-pr"] = 1
		_ = c.RecordEffect(bg, f, eff("op-pr", "forge.pull_request.create"))
		_, _ = c.Dispatch(bg, b)
		revoked = true
		clk.add(time.Minute)
		_ = c.Heartbeat(bg, f)
		_, _ = c.Dispatch(bg, b)
		opIs(t, c, "op-pr", "conflict")
		if b.performed()["op-pr"] != 0 {
			t.Fatal("performed after grant revocation")
		}
	})
}

func TestConcurrentDispatchersAttemptOnce(t *testing.T) {
	c, _, _ := newCtrl(t, Config{MaxHeavyRunning: 30})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	for i := range 20 {
		id := fmt.Sprint("a", i)
		_ = c.Submit(bg, spec(id))
	}
	_, _ = c.Tick(bg, admitAll)
	for i := range 20 {
		id := fmt.Sprint("a", i)
		f, _, _ := c.Start(bg, id, "s")
		_ = c.RecordEffect(bg, f, eff("op-"+id, "forge.pull_request.create"))
	}
	var wg sync.WaitGroup
	var total atomic.Int32
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := c.Dispatch(bg, b)
			if err != nil {
				t.Error(err)
			}
			total.Add(int32(n))
		}()
	}
	wg.Wait()
	p := b.performed()
	for i := range 20 {
		op := fmt.Sprint("op-a", i)
		if p[op] != 1 {
			t.Errorf("%s performed %d times", op, p[op])
		}
		if _, _, n, _ := c.OpStatus(bg, op); n != 1 {
			t.Errorf("%s %d attempts", op, n)
		}
	}
	if total.Load() != 20 {
		t.Fatalf("applied %d", total.Load())
	}
}

func TestRequeueKeepsCompletedEffects(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{LeaseTTL: time.Minute})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	_ = c.RecordEffect(bg, f, eff("op-push", "forge.branch.push"))
	_, _ = c.Dispatch(bg, b)
	clk.add(2 * time.Minute) // worker lost after the push
	_, _ = c.Tick(bg, admitAll)
	clk.add(time.Hour)
	f2 := startOne(t, c, "a1", "s2")
	// The new attempt replays its plan: the done push is not repeated; the
	// same id with different inputs is refused.
	if err := c.RecordEffect(bg, f2, eff("op-push", "forge.branch.push")); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordEffect(bg, f2, Effect{OpID: "op-push", Kind: "forge.branch.push", Target: "repo:other"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("op id reused for other inputs: %v", err)
	}
	_ = c.RecordEffect(bg, f2, eff("op-pr", "forge.pull_request.create"))
	_, _ = c.Dispatch(bg, b)
	if p := b.performed(); p["op-push"] != 1 || p["op-pr"] != 1 {
		t.Fatalf("external %v", p)
	}
}

func TestRetryContinuesAfterWorkerReplaced(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{LeaseTTL: time.Minute})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	b.transient["op-pr"] = 1
	_ = c.RecordEffect(bg, f, eff("op-pr", "forge.pull_request.create"))
	_, _ = c.Dispatch(bg, b) // proven not applied; retry pending
	clk.add(2 * time.Minute) // the worker is lost too
	_, _ = c.Tick(bg, admitAll)
	_, _ = c.Dispatch(bg, b) // no live execution: the retry waits, not abandoned
	opIs(t, c, "op-pr", "requested")
	clk.add(time.Hour)
	startOne(t, c, "a1", "s2")
	_, _ = c.Dispatch(bg, b) // continues the same logical operation
	opIs(t, c, "op-pr", "done")
	if att, _ := c.Attempts(bg, "op-pr"); len(att) != 2 {
		t.Fatalf("attempts %v", att)
	}
}

func TestEffectPolicyIsTrustedConfig(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	if err := c.RecordEffect(bg, f, eff("op-1", "forge.repository.delete")); !errors.Is(err, ErrPolicy) {
		t.Fatalf("unknown effect kind accepted: %v", err)
	}
}

// --- earlier cases, adapted ---

func TestApprovalWaitHoldsNoWorker(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f1 := startOne(t, c, "a1", "sandbox-1")
	cp := stored(t, c, f1, "notes 7")
	if err := c.Checkpoint(bg, f1, cp); err != nil {
		t.Fatal(err)
	}
	if err := c.Checkpoint(bg, f1, digest(8)); !errors.Is(err, ErrPolicy) {
		t.Fatalf("checkpoint of an artifact never stored: %v", err)
	}
	if err := c.RequestApproval(bg, f1, "apr-1", "fp-merge-abc", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := c.Heartbeat(bg, f1); !errors.Is(err, ErrFenced) {
		t.Fatal("parked worker still live")
	}
	_ = c.Submit(bg, spec("other"))
	if r, _ := c.Tick(bg, admitAll); r.Admitted != 1 {
		t.Fatalf("heavy slot not freed: %+v", r)
	}
	g, _, _ := c.Start(bg, "other", "sandbox-2")
	_ = c.Finish(bg, g, Failed, "irrelevant")
	clk.add(10 * time.Minute)
	_ = c.Decide(bg, "apr-1", true, "owner")
	f2 := startOne(t, c, "a1", "sandbox-3")
	a, _ := c.Get(bg, "a1")
	if f2 <= f1 || a.Attempt != 2 || a.Checkpoint != cp {
		t.Fatalf("resume: %d %d %+v", f2, f1, a)
	}
	if err := c.RecordEffect(bg, f2, Effect{OpID: "op-merge", Kind: "forge.pull_request.merge", Target: "repo:app-a", ApprovalID: "apr-1", Fingerprint: "fp-other"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approval for another effect: %v", err)
	}
	_ = c.RecordEffect(bg, f2, Effect{OpID: "op-merge", Kind: "forge.pull_request.merge", Target: "repo:app-a", ApprovalID: "apr-1", Fingerprint: "fp-merge-abc"})
	if n, _ := c.Dispatch(bg, b); n != 1 {
		t.Fatal("not dispatched")
	}
	if err := c.RecordEffect(bg, f2, Effect{OpID: "op-merge-2", Kind: "forge.pull_request.merge", Target: "repo:app-a", ApprovalID: "apr-1", Fingerprint: "fp-merge-abc"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approval reused: %v", err)
	}
}

func TestApprovalExpiryAndRejectionBlock(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{MaxHeavyRunning: 2})
	for _, id := range []string{"a1", "a2"} {
		_ = c.Submit(bg, spec(id))
		f := startOne(t, c, id, "h-"+id)
		_ = c.RequestApproval(bg, f, "apr-"+id, "fp", time.Hour)
	}
	_ = c.Decide(bg, "apr-a2", false, "owner")
	want(t, c, "a2", Blocked)
	clk.add(2 * time.Hour)
	if r, _ := c.Tick(bg, admitAll); r.ApprovalsExpired != 1 {
		t.Fatalf("%+v", r)
	}
	want(t, c, "a1", Blocked)
	if err := c.Decide(bg, "apr-a1", true, "owner"); !errors.Is(err, ErrConflict) {
		t.Fatal("late approval accepted")
	}
	if err := c.Resume(bg, "a1", "owner re-planned", okCheck); err != nil {
		t.Fatal(err)
	}
}

func TestTriggerDedupeCooldownRateLimit(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{OriginLimit: 3, OriginWindow: time.Hour})
	tspec := func(id string) Spec { s := spec(id); s.Origin = "responsibility:ceph-health"; return s }
	ids := map[string]bool{}
	for i := range 100 {
		id, _, err := c.Trigger(bg, "alert:CephSlowOps:osd.1", 6*time.Hour, tspec(fmt.Sprint("t", i)))
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	if len(ids) != 1 {
		t.Fatalf("%d assignments for one incident", len(ids))
	}
	f := startOne(t, c, "t0", "s1")
	_ = c.Finish(bg, f, Verifying, "diagnosed")
	_ = c.Verified(bg, "t0", true, "ok")
	clk.add(time.Hour)
	if _, created, _ := c.Trigger(bg, "alert:CephSlowOps:osd.1", 6*time.Hour, tspec("again")); created {
		t.Fatal("repeat inside cooldown")
	}
	clk.add(6 * time.Hour)
	if id, created, err := c.Trigger(bg, "alert:CephSlowOps:osd.1", 6*time.Hour, tspec("later")); !created || err != nil || id != "later" {
		t.Fatalf("after cooldown: %v %v %v", id, created, err)
	}
	_, _, _ = c.Trigger(bg, "alert:a", time.Hour, tspec("x1"))
	_, _, _ = c.Trigger(bg, "alert:b", time.Hour, tspec("x2"))
	if _, _, err := c.Trigger(bg, "alert:c", time.Hour, tspec("x3")); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("rate limit: %v", err)
	}
}

func TestAdmissionBackpressureAndDefer(t *testing.T) {
	c, clk, _ := newCtrl(t, Config{MaxHeavyRunning: 1})
	for i := range 3 {
		_ = c.Submit(bg, spec(fmt.Sprint("h", i)))
	}
	light := spec("light")
	light.Light = true
	_ = c.Submit(bg, light)
	if r, _ := c.Tick(bg, admitAll); r.Admitted != 2 {
		t.Fatalf("%+v", r)
	}
	f, _, _ := c.Start(bg, "h0", "s0")
	_ = c.Finish(bg, f, Failed, "x")
	pressure := func(string, bool) (bool, time.Duration, string) { return false, 10 * time.Minute, "memory pressure" }
	if r, _ := c.Tick(bg, pressure); r.Deferred != 2 {
		t.Fatalf("%+v", r)
	}
	if r, _ := c.Tick(bg, admitAll); r.Woken != 0 {
		t.Fatalf("woke early: %+v", r)
	}
	clk.add(11 * time.Minute)
	if r, _ := c.Tick(bg, admitAll); r.Woken != 2 || r.Admitted != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestChildBudgetBounded(t *testing.T) {
	c, _, _ := newCtrl(t, Config{MaxHeavyRunning: 30})
	p := spec("parent")
	p.BudgetUSD = 10
	_ = c.Submit(bg, p)
	child := func(id string, usd float64) error {
		s := spec(id)
		s.ParentID, s.Origin, s.BudgetUSD = "parent", "parent", usd
		return c.Submit(bg, s)
	}
	if err := child("big", 11); !errors.Is(err, ErrBudget) {
		t.Fatalf("child above parent: %v", err)
	}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if child(fmt.Sprint("c", i), 1) == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 10 {
		t.Fatalf("%d children admitted", ok.Load())
	}
	pf := startOne(t, c, "parent", "sp")
	if err := c.ReserveSpend(bg, pf, 0.5); !errors.Is(err, ErrBudget) {
		t.Fatalf("parent overspent: %v", err)
	}
	var cid string
	for i := range 20 {
		if a, err := c.Get(bg, fmt.Sprint("c", i)); err == nil {
			cid = a.ID
			break
		}
	}
	cf, _, err := c.Start(bg, cid, "sc")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.ReserveSpend(bg, cf, 0.3)
	if err := c.ReserveSpend(bg, cf, 0.8); !errors.Is(err, ErrBudget) {
		t.Fatalf("child overspent: %v", err)
	}
	_ = c.Finish(bg, cf, Failed, "done")
	a, _ := c.Get(bg, "parent")
	if a.ChildrenUSD != 9 || a.SpentUSD < 0.29 || a.SpentUSD > 0.31 {
		t.Fatalf("parent: %+v", a)
	}
	if err := c.ReserveSpend(bg, pf, 0.5); err != nil {
		t.Fatalf("returned budget unusable: %v", err)
	}
}

func TestHistoryDataPolicy(t *testing.T) {
	c, _, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	for i, e := range []Effect{
		{OpID: "op-1", Kind: "forge.pull_request.create", Target: "the repo with my notes about the outage"},
		{OpID: "op-2", Kind: "Forge PR!", Target: "repo:a"},
		{OpID: "op-3", Kind: "forge.pull_request.create", Target: "repo:a", Artifact: "diff --git a/x b/x"},
		{OpID: strings.Repeat("x", 101), Kind: "forge.pull_request.create", Target: "repo:a"},
		{OpID: "op-5", Kind: "forge.pull_request.create", Target: strings.Repeat("a", 201)},
	} {
		if err := c.RecordEffect(bg, f, e); !errors.Is(err, ErrPolicy) {
			t.Errorf("bad effect %d accepted: %v", i, err)
		}
	}
	if err := c.Checkpoint(bg, f, "PROMPT: you are GIDEON..."); !errors.Is(err, ErrPolicy) {
		t.Fatalf("raw checkpoint: %v", err)
	}
}
