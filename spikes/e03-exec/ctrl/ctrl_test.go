// SPDX-License-Identifier: Apache-2.0

package ctrl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

func newCtrl(t *testing.T, cfg Config) (*Controller, *clock) {
	t.Helper()
	c, err := Open(filepath.Join(t.TempDir(), "ctrl.db"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	clk := &clock{t: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)}
	c.Now = clk.now
	return c, clk
}

func admitAll(string, bool) (bool, time.Duration, string) { return true, 0, "" }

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

// fakeBroker's external system is an append-only log file; it is NOT
// idempotent, so executing an operation twice shows up as a duplicate line.
type fakeBroker struct {
	path      string
	mu        sync.Mutex
	ambiguous map[string]bool // perform, then return an ambiguous error
	refuse    map[string]bool // don't perform; definite failure
	unknown   map[string]bool // Inspect can't tell
}

func newBroker(path string) *fakeBroker {
	return &fakeBroker{path: path, ambiguous: map[string]bool{}, refuse: map[string]bool{}, unknown: map[string]bool{}}
}

func (b *fakeBroker) Execute(_ context.Context, op Op) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refuse[op.ID] {
		return "", fmt.Errorf("refused: %w", ErrNotPerformed)
	}
	f, err := os.OpenFile(b.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(f, "%s\t%s\t%s\n", op.ID, op.Kind, op.Target)
	f.Sync()
	f.Close()
	if b.ambiguous[op.ID] {
		return "", errors.New("connection reset after request sent")
	}
	return "ok:" + op.ID, nil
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

func (b *fakeBroker) Inspect(_ context.Context, op Op) (bool, bool, string, error) {
	if b.unknown[op.ID] {
		return false, false, "", nil
	}
	n := b.performed()[op.ID]
	return n > 0, true, fmt.Sprintf("seen %d", n), nil
}

func digest(n int) string { return fmt.Sprintf("sha256:%064x", n) }

// run drives an assignment to an execution: tick, start.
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

// --- cases ---

func TestHappyPathWithIndependentVerification(t *testing.T) {
	c, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	if err := c.Submit(bg, spec("a1")); err != nil {
		t.Fatal(err)
	}
	f := startOne(t, c, "a1", "sandbox-1")
	if err := c.Checkpoint(bg, f, digest(1)); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordEffect(bg, f, Effect{OpID: "op-pr", Kind: "forge.pull_request.create", Target: "repo:app-a", Artifact: digest(2), RetrySafe: true}); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Dispatch(bg, b); err != nil || n != 1 {
		t.Fatalf("dispatch %d %v", n, err)
	}
	if err := c.Finish(bg, f, Verifying, "work done"); err != nil {
		t.Fatal(err)
	}
	// The worker can't verify itself: its fence is closed.
	if err := c.Heartbeat(bg, f); !errors.Is(err, ErrFenced) {
		t.Fatalf("heartbeat after finish: %v", err)
	}
	if err := c.Verified(bg, "a1", true, "trusted checks passed"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "a1", Completed)
	ev, _ := c.Events(bg, "a1")
	if strings.Join(ev, ",") != ">queued,queued>admitted,admitted>running,running>verifying,verifying>completed" {
		t.Fatalf("events %v", ev)
	}
}

func TestIllegalTransitionsRefused(t *testing.T) {
	c, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, spec("a1"))
	if _, _, err := c.Start(bg, "a1", "h"); !errors.Is(err, ErrTransition) {
		t.Fatalf("start without admission: %v", err) // queued -> running is not an edge
	}
	if err := c.Verified(bg, "a1", true, "x"); !errors.Is(err, ErrTransition) {
		t.Fatalf("verified while queued: %v", err)
	}
	_, _ = c.Cancel(bg, "a1", "owner")
	if err := c.Resume(bg, "a1", "x"); !errors.Is(err, ErrTransition) {
		t.Fatalf("resume a cancelled assignment: %v", err)
	}
	for from, tos := range transitions {
		if from.Terminal() {
			t.Fatalf("terminal state %s has outgoing edges %v", from, tos)
		}
	}
}

func TestApprovalWaitHoldsNoWorker(t *testing.T) {
	c, clk := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f1 := startOne(t, c, "a1", "sandbox-1")
	_ = c.Checkpoint(bg, f1, digest(7))
	if err := c.RequestApproval(bg, f1, "apr-1", "fp-merge-abc", time.Hour); err != nil {
		t.Fatal(err)
	}
	want(t, c, "a1", AwaitingApproval)
	// No live worker: the parked execution's fence is dead, and the heavy
	// slot is free for other work during the wait.
	if err := c.Heartbeat(bg, f1); !errors.Is(err, ErrFenced) {
		t.Fatalf("parked worker still live: %v", err)
	}
	_ = c.Submit(bg, spec("other"))
	if r, _ := c.Tick(bg, admitAll); r.Admitted != 1 {
		t.Fatalf("heavy slot not freed during approval wait: %+v", r)
	}
	g, _, _ := c.Start(bg, "other", "sandbox-2")
	_ = c.Finish(bg, g, Failed, "irrelevant")

	clk.add(10 * time.Minute)
	if err := c.Decide(bg, "apr-1", true, "owner"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "a1", Queued)
	f2 := startOne(t, c, "a1", "sandbox-3")
	a, _ := c.Get(bg, "a1")
	if f2 <= f1 || a.Attempt != 2 || a.Checkpoint != digest(7) {
		t.Fatalf("resume: fence %d>%d attempt %d checkpoint %s", f2, f1, a.Attempt, a.Checkpoint)
	}
	// The approval binds to the exact effect.
	if err := c.RecordEffect(bg, f2, Effect{OpID: "op-merge", Kind: "forge.pull_request.merge", Target: "repo:app-a", ApprovalID: "apr-1", Fingerprint: "fp-other"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approval used for another effect: %v", err)
	}
	if err := c.RecordEffect(bg, f2, Effect{OpID: "op-merge", Kind: "forge.pull_request.merge", Target: "repo:app-a", ApprovalID: "apr-1", Fingerprint: "fp-merge-abc"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Dispatch(bg, b); n != 1 {
		t.Fatal("not dispatched")
	}
	// Consumed atomically with the effect: a second effect can't reuse it.
	if err := c.RecordEffect(bg, f2, Effect{OpID: "op-merge-2", Kind: "forge.pull_request.merge", Target: "repo:app-a", ApprovalID: "apr-1", Fingerprint: "fp-merge-abc"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approval reused: %v", err)
	}
}

func TestApprovalExpiryAndRejectionBlock(t *testing.T) {
	c, clk := newCtrl(t, Config{})
	for _, id := range []string{"a1", "a2"} {
		_ = c.Submit(bg, spec(id))
		f := startOne(t, c, id, "h-"+id)
		_ = c.RequestApproval(bg, f, "apr-"+id, "fp", time.Hour)
	}
	if err := c.Decide(bg, "apr-a2", false, "owner"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "a2", Blocked)
	clk.add(2 * time.Hour)
	if r, _ := c.Tick(bg, admitAll); r.ApprovalsExpired != 1 {
		t.Fatalf("%+v", r)
	}
	want(t, c, "a1", Blocked)
	if err := c.Decide(bg, "apr-a1", true, "owner"); !errors.Is(err, ErrConflict) {
		t.Fatalf("late approval accepted: %v", err)
	}
	// Blocked is not terminal: the owner can resume it.
	if err := c.Resume(bg, "a1", "owner re-approved the plan"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "a1", Queued)
}

func TestCancellationFencesEffects(t *testing.T) {
	c, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "sandbox-1")
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-done", Kind: "forge.branch.push", Target: "repo:app-a", RetrySafe: true})
	_, _ = c.Dispatch(bg, b) // committed before the cancel
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-pending", Kind: "forge.pull_request.create", Target: "repo:app-a", RetrySafe: true})

	kill, err := c.Cancel(bg, "a1", "owner cancelled")
	if err != nil || len(kill) != 1 || kill[0] != "sandbox-1" {
		t.Fatalf("cancel: %v %v", err, kill)
	}
	want(t, c, "a1", Cancelled)
	if err := c.Heartbeat(bg, f); !errors.Is(err, ErrFenced) {
		t.Fatalf("worker not fenced: %v", err)
	}
	if err := c.RecordEffect(bg, f, Effect{OpID: "op-late", Kind: "forge.pull_request.create", Target: "repo:app-a"}); !errors.Is(err, ErrFenced) {
		t.Fatalf("effect after cancel: %v", err)
	}
	if n, _ := c.Dispatch(bg, b); n != 0 {
		t.Fatal("cancelled effect dispatched")
	}
	if st, _, _, _ := c.OpStatus(bg, "op-pending"); st != "cancelled" {
		t.Fatalf("pending op %s", st)
	}
	// The committed effect is recorded as done, not presumed undone.
	if st, _, _, _ := c.OpStatus(bg, "op-done"); st != "done" {
		t.Fatalf("committed op %s", st)
	}
	if p := b.performed(); p["op-pending"] != 0 || p["op-done"] != 1 {
		t.Fatalf("external %v", p)
	}
}

func TestLeaseLossRetriesThenFails(t *testing.T) {
	c, clk := newCtrl(t, Config{LeaseTTL: time.Minute})
	s := spec("a1")
	s.MaxAttempts = 2
	_ = c.Submit(bg, s)
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	f1 := startOne(t, c, "a1", "sandbox-1")
	_ = c.RecordEffect(bg, f1, Effect{OpID: "op-1", Kind: "forge.pull_request.create", Target: "repo:app-a"})
	clk.add(2 * time.Minute) // worker hangs
	r, _ := c.Tick(bg, admitAll)
	if r.LeasesExpired != 1 || r.Retried != 1 || len(r.Kill) != 1 {
		t.Fatalf("%+v", r)
	}
	// The stale worker's intent is abandoned, not dispatched under a dead fence.
	if n, _ := c.Dispatch(bg, b); n != 0 {
		t.Fatal("dispatched for a dead fence")
	}
	if st, _, _, _ := c.OpStatus(bg, "op-1"); st != "abandoned" {
		t.Fatalf("op %s", st)
	}
	if err := c.Heartbeat(bg, f1); !errors.Is(err, ErrFenced) {
		t.Fatal("stale worker can renew")
	}
	f2, _, _ := c.Start(bg, "a1", "sandbox-2")
	// The new attempt may re-request the same effect id.
	if err := c.RecordEffect(bg, f2, Effect{OpID: "op-1", Kind: "forge.pull_request.create", Target: "repo:app-a"}); err != nil {
		t.Fatal(err)
	}
	clk.add(2 * time.Minute)
	r, _ = c.Tick(bg, admitAll)
	if r.Failed != 1 {
		t.Fatalf("%+v", r)
	}
	want(t, c, "a1", Failed)
}

func TestDeadline(t *testing.T) {
	c, clk := newCtrl(t, Config{})
	s := spec("a1")
	s.Deadline = time.Hour
	_ = c.Submit(bg, s)
	f := startOne(t, c, "a1", "sandbox-1")
	clk.add(30 * time.Minute)
	_ = c.Heartbeat(bg, f)
	clk.add(31 * time.Minute)
	r, _ := c.Tick(bg, admitAll)
	if r.DeadlinesHit != 1 || len(r.Kill) != 1 {
		t.Fatalf("%+v", r)
	}
	want(t, c, "a1", Failed)
	if err := c.Heartbeat(bg, f); !errors.Is(err, ErrFenced) {
		t.Fatal("worker live after deadline")
	}
}

func TestTriggerDedupeCooldownRateLimit(t *testing.T) {
	c, clk := newCtrl(t, Config{OriginLimit: 3, OriginWindow: time.Hour})
	tspec := func(id string) Spec {
		s := spec(id)
		s.Origin = "responsibility:ceph-health"
		return s
	}
	// 100 duplicate alerts while the first is live: one assignment.
	var ids = map[string]bool{}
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
	f := startOne(t, c, "t0", "sandbox-1")
	_ = c.Finish(bg, f, Verifying, "diagnosed")
	_ = c.Verified(bg, "t0", true, "report checked")
	// Within the cooldown after it ends: still suppressed.
	clk.add(time.Hour)
	if _, created, _ := c.Trigger(bg, "alert:CephSlowOps:osd.1", 6*time.Hour, tspec("again")); created {
		t.Fatal("repeat inside cooldown")
	}
	clk.add(6 * time.Hour)
	if id, created, err := c.Trigger(bg, "alert:CephSlowOps:osd.1", 6*time.Hour, tspec("later")); !created || err != nil || id != "later" {
		t.Fatalf("after cooldown: %v %v %v", id, created, err)
	}
	// Distinct fingerprints from one origin are rate limited (loop guard).
	_, _, _ = c.Trigger(bg, "alert:a", time.Hour, tspec("x1"))
	_, _, _ = c.Trigger(bg, "alert:b", time.Hour, tspec("x2"))
	if _, _, err := c.Trigger(bg, "alert:c", time.Hour, tspec("x3")); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("rate limit: %v", err)
	}
}

func TestAdmissionBackpressureAndDefer(t *testing.T) {
	c, clk := newCtrl(t, Config{MaxHeavyRunning: 1})
	for i := range 3 {
		_ = c.Submit(bg, spec(fmt.Sprint("h", i)))
	}
	light := spec("light")
	light.Light = true
	_ = c.Submit(bg, light)
	r, _ := c.Tick(bg, admitAll)
	if r.Admitted != 2 { // one heavy + the light one
		t.Fatalf("%+v", r)
	}
	want(t, c, "h1", Queued)
	f, _, _ := c.Start(bg, "h0", "s0")
	_ = c.Finish(bg, f, Failed, "x")
	// Pressure: admission defers, the timer re-queues later, no idle loop.
	pressure := func(string, bool) (bool, time.Duration, string) { return false, 10 * time.Minute, "memory pressure" }
	r, _ = c.Tick(bg, pressure)
	if r.Deferred != 2 {
		t.Fatalf("%+v", r)
	}
	want(t, c, "h1", Deferred)
	r, _ = c.Tick(bg, admitAll)
	if r.Woken != 0 || r.Admitted != 0 {
		t.Fatalf("woke early: %+v", r)
	}
	clk.add(11 * time.Minute)
	r, _ = c.Tick(bg, admitAll)
	if r.Woken != 2 || r.Admitted != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestChildBudgetBounded(t *testing.T) {
	c, _ := newCtrl(t, Config{MaxHeavyRunning: 10})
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
	// Concurrent children can't jointly over-reserve.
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
		t.Fatalf("%d children admitted with budget 10 at 1 each", ok.Load())
	}
	// The parent's own spend competes with its children's reservations.
	pf := startOne(t, c, "parent", "sp")
	if err := c.ReserveSpend(bg, pf, 0.5); !errors.Is(err, ErrBudget) {
		t.Fatalf("parent overspent with children reserved: %v", err)
	}
	// A child spends 0.3 of its 1 and finishes: 0.7 returns to the parent.
	var cid string
	for i := range 20 {
		if a, err := c.Get(bg, fmt.Sprint("c", i)); err == nil && a.Parent == "parent" {
			cid = a.ID
			break
		}
	}
	cf := startOne(t, c, cid, "sc")
	if err := c.ReserveSpend(bg, cf, 0.3); err != nil {
		t.Fatal(err)
	}
	if err := c.ReserveSpend(bg, cf, 0.8); !errors.Is(err, ErrBudget) {
		t.Fatalf("child overspent: %v", err)
	}
	_ = c.Finish(bg, cf, Failed, "done")
	a, _ := c.Get(bg, "parent")
	if a.ChildrenUSD != 9 || a.SpentUSD < 0.29 || a.SpentUSD > 0.31 {
		t.Fatalf("parent after child: reserved %.2f spent %.2f", a.ChildrenUSD, a.SpentUSD)
	}
	if err := c.ReserveSpend(bg, pf, 0.5); err != nil {
		t.Fatalf("returned budget unusable: %v", err)
	}
}

func TestAmbiguousEffectsReconciledNotRepeated(t *testing.T) {
	c, _ := newCtrl(t, Config{})
	b := newBroker(filepath.Join(t.TempDir(), "ext"))
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	b.ambiguous["op-merge"] = true // the merge happens, the reply is lost
	b.refuse["op-label"] = true    // definitely not done
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-merge", Kind: "forge.pull_request.merge", Target: "repo:app-a"})
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-label", Kind: "forge.issue.label", Target: "repo:app-a", RetrySafe: false})
	_, _ = c.Dispatch(bg, b)
	if st, _, _, _ := c.OpStatus(bg, "op-merge"); st != "uncertain" {
		t.Fatalf("merge %s", st)
	}
	if st, _, _, _ := c.OpStatus(bg, "op-label"); st != "failed" {
		t.Fatalf("label %s", st)
	}
	// Dispatch never retries an uncertain or failed effect.
	_, _ = c.Dispatch(bg, b)
	if n, _ := c.Reconcile(bg, b); n != 1 {
		t.Fatalf("reconciled %d", n)
	}
	if st, res, _, _ := c.OpStatus(bg, "op-merge"); st != "done" || !strings.Contains(res, "reconciled") {
		t.Fatalf("merge %s %s", st, res)
	}
	if p := b.performed(); p["op-merge"] != 1 || p["op-label"] != 0 {
		t.Fatalf("external %v", p)
	}
	// Unknown external state: owner decides; the assignment is blocked.
	b.unknown["op-x"] = true
	b.ambiguous["op-x"] = true
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-x", Kind: "gitops.sync", Target: "app:app-a"})
	_, _ = c.Dispatch(bg, b)
	_, _ = c.Reconcile(bg, b)
	if st, _, _, _ := c.OpStatus(bg, "op-x"); st != "needs_owner" {
		t.Fatalf("op-x %s", st)
	}
	want(t, c, "a1", Blocked)
}

func TestHistoryDataPolicy(t *testing.T) {
	c, _ := newCtrl(t, Config{})
	_ = c.Submit(bg, spec("a1"))
	f := startOne(t, c, "a1", "s1")
	bad := []Effect{
		{OpID: "op-1", Kind: "forge.pull_request.create", Target: "the repo with my notes about the outage"}, // free text
		{OpID: "op-2", Kind: "Forge PR!", Target: "repo:a"},
		{OpID: "op-3", Kind: "forge.pull_request.create", Target: "repo:a", Artifact: "diff --git a/x b/x"}, // content, not a digest
		{OpID: strings.Repeat("x", 101), Kind: "forge.pull_request.create", Target: "repo:a"},
		{OpID: "op-5", Kind: "forge.pull_request.create", Target: strings.Repeat("a", 201)},
	}
	for i, e := range bad {
		if err := c.RecordEffect(bg, f, e); !errors.Is(err, ErrPolicy) {
			t.Errorf("bad effect %d accepted: %v", i, err)
		}
	}
	if err := c.Checkpoint(bg, f, "PROMPT: you are GIDEON..."); !errors.Is(err, ErrPolicy) {
		t.Fatalf("raw checkpoint accepted: %v", err)
	}
	// An operation id can't be reused for a different effect.
	_ = c.RecordEffect(bg, f, Effect{OpID: "op-ok", Kind: "forge.pull_request.create", Target: "repo:a"})
	if err := c.RecordEffect(bg, f, Effect{OpID: "op-ok", Kind: "forge.pull_request.merge", Target: "repo:a"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("op id reuse: %v", err)
	}
}
