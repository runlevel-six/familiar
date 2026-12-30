package controller

import (
	"strings"
	"testing"
	"time"
)

// ADR-0022 §3: Familiar's faults park the owner's work with the reason;
// they retry only when a retry could turn out differently.

var shortLease = Config{ApprovalLifetime: 30 * 24 * time.Hour, BuildWorkTime: 9 * time.Hour, LeaseTTL: time.Minute}

func TestTransientFault(t *testing.T) {
	for reason, want := range map[string]bool{
		"pod: create pod: status 422: ValidatingAdmissionPolicy denied the request":           false, // 2026-12-18
		"pod: create pod: status 403: forbidden":                                              false,
		"no builder template configured":                                                      false,
		"pod: create pod: status 503: the server is currently unable":                         true,
		"pod: create pod: status 429: too many requests":                                      true,
		`token secret: Post "https://kubernetes.default.svc/…": dial tcp: connection refused`: true,
		"something nobody has seen":                                                           false, // unknown: treated as a refusal (owner)
	} {
		if transientFault(reason) != want {
			t.Errorf("%q: transient=%t", reason, !want)
		}
	}
}

func reasonOf(t *testing.T, c *Controller, id string) string { t.Helper(); return get(t, c, id).Reason }

// The blind test's builds were refused by the admission policy three times
// and failed (2026-12-18). A refusal repeats until someone changes something:
// the build waits for the owner at the first one, with the reason.
func TestRefusedStartWaitsAtOnce(t *testing.T) {
	c, _, _ := newCtrl(t, shortLease)
	_ = c.Submit(bg, ownerBuild("b1"))
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	if err := c.StartFailed(bg, "b1", "pod: create pod: status 422: denied by policy"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "b1", Blocked)
	if r := reasonOf(t, c, "b1"); !strings.HasPrefix(r, FaultReason) || !strings.Contains(r, "status 422") {
		t.Fatalf("reason %q", r)
	}
	if _, err := c.OwnerMessage(bg, "b1", "jase", []byte(`{"text":"fixed, try again"}`), DefaultHistoryLimits); err != nil {
		t.Fatal(err)
	}
	want(t, c, "b1", Queued)
}

// A transient fault retries (no model money spent yet), then waits.
func TestTransientStartRetriesThenWaits(t *testing.T) {
	c, clk, _ := newCtrl(t, shortLease)
	_ = c.Submit(bg, ownerBuild("b1"))
	for i := 1; i <= 3; i++ {
		clk.add(time.Hour) // past any backoff
		if _, err := c.Tick(bg, admitAll); err != nil {
			t.Fatal(err)
		}
		if err := c.StartFailed(bg, "b1", "pod: create pod: status 503: unavailable"); err != nil {
			t.Fatal(err)
		}
		if i < 3 {
			want(t, c, "b1", Queued)
		}
	}
	want(t, c, "b1", Blocked)
	if r := reasonOf(t, c, "b1"); !strings.Contains(r, "couldn't start 3 times") {
		t.Fatalf("reason %q", r)
	}
}

// Scheduled work still fails after three start failures.
func TestScheduledStartStillFails(t *testing.T) {
	c, clk, _ := newCtrl(t, shortLease)
	s := spec("nightly")
	s.Origin = "responsibility:backup-check"
	_ = c.Submit(bg, s)
	for i := 0; i < 3; i++ {
		clk.add(time.Hour)
		_, _ = c.Tick(bg, admitAll)
		_ = c.StartFailed(bg, "nightly", "pod: create pod: status 422: denied")
	}
	want(t, c, "nightly", Failed)
}

// A build pod stops at its lifetime every two hours. A run that saved its
// work continues from it, however often that happens: no attempts spent.
func TestLostRunWithProgressContinues(t *testing.T) {
	c, clk, _ := newCtrl(t, shortLease)
	_ = c.Submit(bg, ownerBuild("b1"))
	for i := 0; i < 4; i++ {
		clk.add(time.Hour)
		f := startOne(t, c, "b1", "sandbox")
		// The builder's 5-minute save: its record so far (and the branch).
		if _, err := c.AppendWorkerHistory(bg, f, []HistoryEntry{{Kind: "tool_call", Content: []byte(`{"tool":"bash","args":"go test ./..."}`)}}, DefaultHistoryLimits); err != nil {
			t.Fatal(err)
		}
		clk.add(2 * time.Minute) // its lease runs out
		if _, err := c.Tick(bg, admitAll); err != nil {
			t.Fatal(err)
		}
		if st := state(t, c, "b1"); st != Queued && st != Admitted { // re-queued, and admitted in the same pass
			t.Fatalf("run %d: %s (%s)", i, st, reasonOf(t, c, "b1"))
		}
	}
	var why string
	_ = c.db.QueryRow(`SELECT reason FROM events WHERE assignment_id='b1' AND to_state='queued' ORDER BY seq DESC LIMIT 1`).Scan(&why)
	if r := why; !strings.Contains(r, "continuing from there") {
		t.Fatalf("reason %q", r)
	}
}

// A run that saved nothing is tried once more (it repeats model work), then
// the build waits for the owner.
func TestLostRunWithoutProgressRetriesOnceThenWaits(t *testing.T) {
	c, clk, _ := newCtrl(t, shortLease)
	_ = c.Submit(bg, ownerBuild("b1"))
	for i := 0; i < 2; i++ {
		clk.add(time.Hour)
		startOne(t, c, "b1", "sandbox")
		clk.add(2 * time.Minute)
		if _, err := c.Tick(bg, admitAll); err != nil {
			t.Fatal(err)
		}
	}
	want(t, c, "b1", Blocked)
	if r := reasonOf(t, c, "b1"); !strings.HasPrefix(r, FaultReason+"its run stopped twice") {
		t.Fatalf("reason %q", r)
	}
}

// A build waiting in verifying with no check started for 30 minutes waits
// for the owner, with the reason; one whose check is running keeps waiting.
func TestVerifyWatchdog(t *testing.T) {
	cfg := twoClocks
	cfg.MaxHeavyRunning = 2
	c, clk, _ := newCtrl(t, cfg)
	for _, id := range []string{"b1", "b2"} {
		_ = c.Submit(bg, ownerBuild(id))
		f := startOne(t, c, id, "sandbox-"+id)
		_, _ = c.SubmitCandidate(bg, f, commitA, nil)
		if err := c.Finish(bg, f, Verifying, "worker: done"); err != nil {
			t.Fatal(err)
		}
	}
	_ = c.SetVerifyPod(bg, "b2", commitA, "v-2")
	clk.add(29 * time.Minute)
	_, _ = c.Tick(bg, admitAll)
	want(t, c, "b1", Verifying)
	clk.add(2 * time.Minute)
	r, err := c.Tick(bg, admitAll)
	if err != nil {
		t.Fatal(err)
	}
	want(t, c, "b1", Blocked)
	want(t, c, "b2", Verifying)
	if r.Watchdog != 1 || !strings.Contains(reasonOf(t, c, "b1"), "no check started") {
		t.Fatalf("report %+v, reason %q", r, reasonOf(t, c, "b1"))
	}
}

// notes returns the resume notes recorded for an assignment, oldest first.
func notes(t *testing.T, c *Controller, id string) []string {
	t.Helper()
	rows, err := c.db.Query(`SELECT content FROM history WHERE assignment_id=? AND kind='evidence' AND source='control-plane' ORDER BY seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		if strings.Contains(s, `"resume":true`) {
			out = append(out, s)
		}
	}
	return out
}

// ADR-0022 §4: each stop leaves a note of where the run stopped, what was
// saved and what was lost, for the next run (and the owner) to read.
func TestResumeNotes(t *testing.T) {
	c, clk, _ := newCtrl(t, shortLease)
	_ = c.Submit(bg, ownerBuild("b1"))
	clk.add(time.Hour)
	f := startOne(t, c, "b1", "sandbox")
	clk.add(30 * time.Second)
	_, _ = c.AppendWorkerHistory(bg, f, []HistoryEntry{{Kind: "tool_call", Content: []byte(`{"tool":"bash"}`)}}, DefaultHistoryLimits)
	clk.add(2 * time.Minute)
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	ns := notes(t, c, "b1")
	if len(ns) != 1 || !strings.Contains(ns[0], "last saved at") || !strings.Contains(ns[0], "2m before it stopped") ||
		!strings.Contains(ns[0], "branch familiar/") || !strings.Contains(ns[0], "continues from the saved work") {
		t.Fatalf("after a lost run with progress: %v", ns)
	}
	// A run that saves nothing: the note says so.
	clk.add(time.Hour)
	if st := state(t, c, "b1"); st == Queued {
		startOne(t, c, "b1", "sandbox-2")
	} else {
		_, _, _ = c.Start(bg, "b1", "sandbox-2")
	}
	clk.add(2 * time.Minute)
	_, _ = c.Tick(bg, admitAll)
	if ns = notes(t, c, "b1"); len(ns) != 2 || !strings.Contains(ns[1], "saved nothing") || !strings.Contains(ns[1], "tried once more") {
		t.Fatalf("after a lost run without progress: %v", ns)
	}
}

func TestResumeNoteAtWorkTime(t *testing.T) {
	c, clk, _ := newCtrl(t, twoClocks)
	_ = c.Submit(bg, ownerBuild("b1"))
	startOne(t, c, "b1", "sandbox-1")
	clk.add(9 * time.Hour)
	_, _ = c.Tick(bg, admitAll)
	if ns := notes(t, c, "b1"); len(ns) != 1 || !strings.Contains(ns[0], "work time of 9h") || !strings.Contains(ns[0], "saved nothing") {
		t.Fatalf("%v", ns)
	}
}

// Home groups work by what it needs (ADR-0023 §1).
func TestWaitClass(t *testing.T) {
	for _, c := range []struct {
		a    Assignment
		want string
	}{
		{Assignment{State: "running"}, WaitWorking},
		{Assignment{State: "verifying"}, WaitWorking},
		{Assignment{State: "deferred"}, WaitWaiting},
		{Assignment{State: "suspended", Reason: WorkTimeSuspension + "it has worked 9h"}, WaitNeedsYou},
		{Assignment{State: "suspended", Reason: BudgetSuspension + "the next call needs $0.20"}, WaitNeedsYou},
		{Assignment{State: "blocked", Reason: FaultReason + "it couldn't start", Build: true}, WaitFamiliar},
		{Assignment{State: "blocked", Reason: "step limit", Build: true}, WaitNeedsYou},
		{Assignment{State: "blocked", Reason: "worker: answered", Responsibility: "conversation"}, WaitYourTurn},
		{Assignment{State: "cancelled", Reason: ExpiredReason + "no owner action for 30 days"}, WaitDone},
	} {
		if got := WaitClass(c.a); got != c.want {
			t.Errorf("%s %q build=%t: %s, want %s", c.a.State, c.a.Reason, c.a.Build, got, c.want)
		}
	}
}
