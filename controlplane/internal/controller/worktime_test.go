package controller

import (
	"strings"
	"testing"
	"time"
)

// ADR-0022 §2: two clocks. Work time counts only while the work holds
// compute; the approval's lifetime runs from the owner's last action.

// A day-long lease: these tests move the clock by hours without heartbeats.
var twoClocks = Config{ApprovalLifetime: 30 * 24 * time.Hour, BuildWorkTime: 9 * time.Hour, LeaseTTL: 24 * time.Hour}

func ownerBuild(id string) Spec {
	s := buildSpec(id)
	s.Origin = "owner:jase"
	s.Deadline = 6 * time.Hour // what the front door still asks for
	return s
}

func ownerConversation(id string) Spec {
	s := spec(id)
	s.Origin, s.Responsibility, s.Deadline = "owner:jase", "conversation", 7*24*time.Hour
	return s
}

func get(t *testing.T, c *Controller, id string) Assignment {
	t.Helper()
	a, err := c.Get(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// The blind test's build waited all night for a verifier that never came,
// and its 6-hour deadline failed it (2026-12-18). Waiting spends neither
// clock now: only its hour of running counts.
func TestWaitingDoesNotSpendWorkTime(t *testing.T) {
	c, clk, _ := newCtrl(t, twoClocks)
	if err := c.Submit(bg, ownerBuild("b1")); err != nil {
		t.Fatal(err)
	}
	if a := get(t, c, "b1"); a.DeadlineNS != clk.now().Add(30*24*time.Hour).UnixNano() || a.WorkLimitNS != int64(9*time.Hour) {
		t.Fatalf("deadline %d, work limit %d: want the approval's lifetime and 9h", a.DeadlineNS, a.WorkLimitNS)
	}
	f := startOne(t, c, "b1", "sandbox-1")
	clk.add(time.Hour)
	if a := get(t, c, "b1"); a.WorkUsedNS != int64(time.Hour) {
		t.Fatalf("work used while running: %s", time.Duration(a.WorkUsedNS))
	}
	_, _ = c.SubmitCandidate(bg, f, commitA, nil)
	if err := c.Finish(bg, f, Verifying, "worker: done"); err != nil {
		t.Fatal(err)
	}
	_ = c.SetVerifyPod(bg, "b1", commitA, "v-1") // a check runs, slowly
	clk.add(20 * time.Hour)
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	want(t, c, "b1", Verifying)
	if a := get(t, c, "b1"); a.WorkUsedNS != int64(time.Hour) {
		t.Fatalf("work used after waiting: %s, want 1h", time.Duration(a.WorkUsedNS))
	}
}

// A build that has run its work time stops, keeps its saved work, and waits
// for the owner; more time resumes it, and the clock goes on from where it
// stopped.
func TestWorkTimeSuspendsAndMoreTimeResumes(t *testing.T) {
	c, clk, _ := newCtrl(t, twoClocks)
	_ = c.Submit(bg, ownerBuild("b1"))
	startOne(t, c, "b1", "sandbox-1")
	clk.add(9 * time.Hour)
	r, err := c.Tick(bg, admitAll)
	if err != nil {
		t.Fatal(err)
	}
	want(t, c, "b1", Suspended)
	a := get(t, c, "b1")
	if !strings.HasPrefix(a.Reason, WorkTimeSuspension) || !strings.Contains(a.Reason, "9h") || r.WorkTimeHit != 1 || len(r.Kill) != 1 {
		t.Fatalf("reason %q, report %+v", a.Reason, r)
	}
	if _, err := c.RaiseWorkTime(bg, "b1", 9*time.Hour, 72*time.Hour); err == nil {
		t.Fatal("the same work time was accepted as a raise")
	}
	resumed, err := c.RaiseWorkTime(bg, "b1", 12*time.Hour, 72*time.Hour)
	if err != nil || !resumed {
		t.Fatalf("raise: resumed %t, %v", resumed, err)
	}
	want(t, c, "b1", Queued)
	clk.add(time.Second)
	startOne(t, c, "b1", "sandbox-2")
	clk.add(2 * time.Hour)
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	want(t, c, "b1", Running)
	if a := get(t, c, "b1"); a.WorkUsedNS != int64(11*time.Hour) {
		t.Fatalf("work used %s, want 11h", time.Duration(a.WorkUsedNS))
	}
}

// When the approval's lifetime lapses, the owner's conversation expires
// (cancelled, not failed), and the owner can resume it.
func TestApprovalLifetimeExpiresAndResumes(t *testing.T) {
	c, clk, _ := newCtrl(t, twoClocks)
	_ = c.Submit(bg, ownerConversation("talk"))
	clk.add(30*24*time.Hour + time.Minute)
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	want(t, c, "talk", Cancelled)
	if a := get(t, c, "talk"); a.Reason != ExpiredReason+"no owner action for 30 days" {
		t.Fatalf("reason %q", a.Reason)
	}
	if err := c.ResumeConversation(bg, "talk", "owner:jase"); err != nil {
		t.Fatal(err)
	}
	want(t, c, "talk", Blocked)
	if a := get(t, c, "talk"); a.DeadlineNS != clk.now().Add(30*24*time.Hour).UnixNano() {
		t.Fatal("a resumed conversation didn't get a fresh lifetime")
	}
}

// Each owner action starts the lifetime again.
func TestOwnerActionExtendsTheLifetime(t *testing.T) {
	c, clk, _ := newCtrl(t, twoClocks)
	_ = c.Submit(bg, ownerConversation("talk"))
	clk.add(20 * 24 * time.Hour)
	if _, err := c.OwnerMessage(bg, "talk", "jase", []byte(`{"text":"still here"}`), DefaultHistoryLimits); err != nil {
		t.Fatal(err)
	}
	clk.add(20 * 24 * time.Hour)
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	if st := state(t, c, "talk"); st.Terminal() {
		t.Fatalf("the conversation ended 20 days after the owner's message: %s", st)
	}
}

// Scheduled and triggered work keeps its wall-clock deadline, and fails at
// it as before.
func TestScheduledWorkStillFailsAtItsDeadline(t *testing.T) {
	c, clk, _ := newCtrl(t, twoClocks)
	s := spec("nightly")
	s.Origin, s.Deadline = "responsibility:backup-check", time.Hour
	_ = c.Submit(bg, s)
	clk.add(2 * time.Hour)
	if _, err := c.Tick(bg, admitAll); err != nil {
		t.Fatal(err)
	}
	want(t, c, "nightly", Failed)
}

// Work already running when migration 26 ran has no start time: leaving
// running charges it nothing, rather than the time since 1970.
func TestRunningBeforeTheMigrationIsNotCharged(t *testing.T) {
	c, clk, _ := newCtrl(t, twoClocks)
	_ = c.Submit(bg, ownerBuild("b1"))
	f := startOne(t, c, "b1", "sandbox-1")
	if _, err := c.db.Exec(`UPDATE assignments SET active_since_ns=0 WHERE id='b1'`); err != nil {
		t.Fatal(err)
	}
	clk.add(time.Minute)
	_, _ = c.SubmitCandidate(bg, f, commitA, nil)
	if err := c.Finish(bg, f, Verifying, "worker: done"); err != nil {
		t.Fatal(err)
	}
	if a := get(t, c, "b1"); a.WorkUsedNS != 0 {
		t.Fatalf("charged %s", time.Duration(a.WorkUsedNS))
	}
}
