// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
)

// withResponsibilities loads the test policy plus the given responsibilities.
func withResponsibilities(t *testing.T, e *env, rs ...map[string]any) {
	t.Helper()
	if err := e.svc.Policy.Load(policyWith(t, rs...)); err != nil {
		t.Fatal(err)
	}
}

func policyWith(t *testing.T, rs ...map[string]any) []byte {
	t.Helper()
	raw, err := os.ReadFile("../policy/testdata/policy.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["responsibilities"] = rs
	b, _ := json.Marshal(doc)
	return b
}

func resp(id, every, offset string, extra ...any) map[string]any {
	r := map[string]any{"id": id, "project": "app-a", "objective": "Check the dependency report and summarize changes.",
		"context_class": "internal-private", "every": every, "offset": offset, "actions": []string{"model.invoke"},
		"resources": []string{"model:*"}, "budget_usd": 0.5, "deadline_hours": 1}
	for i := 0; i+1 < len(extra); i += 2 {
		r[extra[i].(string)] = extra[i+1]
	}
	return r
}

func (e *env) runsOf(t *testing.T, id string) []controller.Run {
	t.Helper()
	runs, err := e.svc.Ctl.RunsByOrigin(context.Background(), "responsibility:"+id, 50)
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// At 03:01 on a daily-at-03:00 responsibility: one run, named for its period,
// however often the scheduler passes and across a restart; a run that ended
// early isn't repeated in the same period; the next period gets its own.
func TestResponsibilityOncePerPeriod(t *testing.T) {
	e := newEnv(t)
	withResponsibilities(t, e, resp("deps-report", "24h", "3h"))
	e.clk = time.Date(2026, 12, 14, 3, 1, 0, 0, time.UTC)
	ctx := context.Background()
	for range 3 {
		e.svc.RunResponsibilities(ctx)
	}
	runs := e.runsOf(t, "deps-report")
	if len(runs) != 1 || runs[0].ID != "deps-report-20261214-0300" || runs[0].State != "queued" {
		t.Fatalf("runs: %+v", runs)
	}
	a, _ := e.svc.Ctl.Get(ctx, runs[0].ID)
	if a.Responsibility != "deps-report" || a.Project != "app-a" || a.ContextClass != "internal-private" || a.BudgetUSD != 0.5 {
		t.Fatalf("assignment: %+v", a)
	}
	if !strings.Contains(e.auditW.String(), `"outcome":"responsibility:deps-report"`) {
		t.Fatal("creation not audited")
	}
	// A restart forgets the in-memory period; the trigger still deduplicates.
	e.svc.sched = schedule{}
	e.svc.RunResponsibilities(ctx)
	if _, err := e.svc.Ctl.Cancel(ctx, runs[0].ID, "test"); err != nil {
		t.Fatal(err)
	}
	e.svc.sched = schedule{}
	e.clk = e.clk.Add(30 * time.Minute)
	e.svc.RunResponsibilities(ctx)
	if n := len(e.runsOf(t, "deps-report")); n != 1 {
		t.Fatalf("%d runs in one period", n)
	}
	if strings.Contains(e.auditW.String(), "responsibility.refused") {
		t.Fatal("an ended run's period was tried again")
	}
	e.clk = time.Date(2026, 12, 15, 3, 0, 5, 0, time.UTC)
	e.svc.RunResponsibilities(ctx)
	if runs := e.runsOf(t, "deps-report"); len(runs) != 2 || runs[0].ID != "deps-report-20261215-0300" {
		t.Fatalf("next period: %+v", runs)
	}
}

// A period whose run would overlap a live one is skipped and audited, once.
func TestResponsibilitySkipsWhileLive(t *testing.T) {
	e := newEnv(t)
	withResponsibilities(t, e, resp("hourly", "1h", ""))
	e.clk = time.Date(2026, 12, 14, 10, 0, 1, 0, time.UTC)
	ctx := context.Background()
	e.svc.RunResponsibilities(ctx)
	e.clk = e.clk.Add(time.Hour)
	e.svc.RunResponsibilities(ctx)
	e.svc.RunResponsibilities(ctx)
	if runs := e.runsOf(t, "hourly"); len(runs) != 1 {
		t.Fatalf("overlapping runs: %+v", runs)
	}
	if n := strings.Count(e.auditW.String(), `"kind":"responsibility.skipped"`); n != 1 {
		t.Fatalf("skips audited %d times", n)
	}
}

// Downtime across a period's start: the late period isn't replayed.
func TestResponsibilityMissedPeriodNotReplayed(t *testing.T) {
	e := newEnv(t)
	withResponsibilities(t, e, resp("daily", "24h", "3h"))
	e.clk = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) // 7 h late; catch-up is 6 h
	e.svc.RunResponsibilities(context.Background())
	if runs := e.runsOf(t, "daily"); len(runs) != 0 {
		t.Fatalf("late period replayed: %+v", runs)
	}
	if !strings.Contains(e.auditW.String(), `"kind":"responsibility.missed"`) {
		t.Fatal("missed period not audited")
	}
}

// Suspended responsibilities don't run; none run without an active policy.
func TestResponsibilitySuspendedAndNoPolicy(t *testing.T) {
	e := newEnv(t)
	withResponsibilities(t, e, resp("paused", "1h", "", "suspended", true))
	e.clk = time.Date(2026, 12, 14, 10, 0, 1, 0, time.UTC)
	e.svc.RunResponsibilities(context.Background())
	if c, _ := e.do(e.owner, req{"POST", "/api/responsibilities/paused/run", "", e.ownerHdr()}); c != 409 {
		t.Fatal("owner run of a suspended responsibility:", c)
	}
	e2 := newEnv(t)
	e2.svc.Policy = policy.NewEngine(pred.New(), policy.FailClosed) // nothing active
	e2.svc.RunResponsibilities(context.Background())
	if len(e.runsOf(t, "paused"))+len(e2.runsOf(t, "paused")) != 0 {
		t.Fatal("a run without an eligible responsibility")
	}
}

func TestResponsibilityOwnerRunAndList(t *testing.T) {
	e := newEnv(t)
	withResponsibilities(t, e, resp("deps-report", "24h", "3h"))
	e.clk = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	c, b := e.do(e.owner, req{"POST", "/api/responsibilities/deps-report/run", "", e.ownerHdr()})
	if c != 201 || b["id"] != "deps-report-now-20261214-120000" {
		t.Fatal(c, b)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/responsibilities/deps-report/run", "", e.ownerHdr()}); c != 409 || b["id"] != "deps-report-now-20261214-120000" {
		t.Fatal("second run beside a live one:", c, b)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/responsibilities/nope/run", "", e.ownerHdr()}); c != 404 {
		t.Fatal("unknown responsibility:", c)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/responsibilities/deps-report/run", "", with(e.ownerHdr(), "X-CSRF-Token", "")}); c != 403 {
		t.Fatal("run without CSRF token:", c)
	}
	c, b = e.do(e.owner, req{"GET", "/api/responsibilities", "", e.ownerHdr()})
	rs := b["responsibilities"].([]any)
	r := rs[0].(map[string]any)
	if c != 200 || len(rs) != 1 || r["next_run"] != "2026-12-15T03:00:00Z" || len(r["runs"].([]any)) != 1 {
		t.Fatal(c, b)
	}
}

// A responsibility grants nothing: its run's scope names forge actions, but
// no grant covers them for it, so the broker is refused.
func TestResponsibilityGrantsNothing(t *testing.T) {
	e := brokerEnv(t)
	withResponsibilities(t, e, resp("merger", "24h", "", "actions", []string{"forge.*", "model.invoke"}, "resources", []string{"*"}))
	e.clk = time.Date(2026, 12, 14, 0, 1, 0, 0, time.UTC)
	e.svc.RunResponsibilities(context.Background())
	toks := e.startBoth(t, "merger-20261214-0000", "tmpl-reasoning")
	_, d := e.decide(t, forgeKey, call(toks.Broker, "m1", "forge.pull_request.merge", map[string]any{"id": "repo:app-a"}))
	if d.Outcome == policy.Allow {
		t.Fatalf("a responsibility's scope granted an action: %+v", d)
	}
}

func TestResponsibilityValidation(t *testing.T) {
	bad := map[string]map[string]any{
		"unknown project":     resp("x1", "24h", "", "project", "nope"),
		"too frequent":        resp("x1", "30m", ""),
		"offset past period":  resp("x1", "24h", "24h"),
		"reserved id":         resp("conversation", "24h", ""),
		"deadline > period":   resp("x1", "1h", "", "deadline_hours", 2),
		"no budget":           resp("x1", "24h", "", "budget_usd", 0),
		"budget over cap":     resp("x1", "24h", "", "budget_usd", 101),
		"bad class":           resp("x1", "24h", "", "context_class", "secret"),
		"empty objective":     resp("x1", "24h", "", "objective", ""),
		"empty actions":       resp("x1", "24h", "", "actions", []string{}),
		"id too long for ids": resp(strings.Repeat("a", 41), "24h", ""),
	}
	for name, r := range bad {
		pe := policy.NewEngine(pred.New(), policy.FailClosed)
		if err := pe.Load(policyWith(t, r)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	pe := policy.NewEngine(pred.New(), policy.FailClosed)
	if err := pe.Load(policyWith(t, resp("x1", "24h", "3h"), resp("x1", "12h", ""))); err == nil {
		t.Error("duplicate id accepted")
	}
	if err := pe.Load(policyWith(t, resp("x1", "24h", "3h"), resp("x2", "1h", ""))); err != nil {
		t.Error("valid responsibilities refused:", err)
	}
}

func TestPeriod(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	for _, c := range []struct {
		now, every, offset, want string
	}{
		{"2026-12-14T03:00:00Z", "24h", "3h", "2026-12-14T03:00:00Z"},
		{"2026-12-14T02:59:59Z", "24h", "3h", "2026-12-13T03:00:00Z"},
		{"2026-12-14T10:30:00Z", "1h", "0s", "2026-12-14T10:00:00Z"},
		{"2026-12-14T10:30:00Z", "168h", "0s", "2026-12-10T00:00:00Z"}, // weeks start Thursday (the epoch's weekday)
	} {
		ev, _ := time.ParseDuration(c.every)
		off, _ := time.ParseDuration(c.offset)
		if got := period(at(c.now), ev, off); !got.Equal(at(c.want)) {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

// A passing failure doesn't lose the period: the next pass creates the run.
func TestResponsibilityTransientFailureRetries(t *testing.T) {
	e := newEnv(t)
	withResponsibilities(t, e, resp("weekly", "168h", "0s"))
	e.clk = time.Date(2026, 12, 10, 0, 1, 0, 0, time.UTC) // a Thursday: the period just began
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	e.svc.RunResponsibilities(gone)
	if n := len(e.runsOf(t, "weekly")); n != 0 {
		t.Fatalf("%d runs from a cancelled pass", n)
	}
	e.clk = e.clk.Add(5 * time.Second)
	e.svc.RunResponsibilities(context.Background())
	if n := len(e.runsOf(t, "weekly")); n != 1 {
		t.Fatalf("the period was lost after a passing failure: %d runs", n)
	}
}

// A scheduled run waits for the owner up to three days, never past half its
// period; an alert check doesn't hold back the next alert.
func TestParkTime(t *testing.T) {
	e := newEnv(t)
	withResponsibilities(t, e, resp("weekly", "168h", "0h"), resp("daily", "24h", "3h"))
	for origin, want := range map[string]time.Duration{"responsibility:weekly": 72 * time.Hour, "responsibility:daily": 12 * time.Hour,
		"responsibility:gone": 0, "owner:jase": 0} {
		if got := e.svc.ParkTime(origin); got != want {
			t.Errorf("%s: %v, want %v", origin, got, want)
		}
	}
}

// A restart past the catch-up window doesn't call a period missed that ran.
func TestARunThatHappenedIsNotMissed(t *testing.T) {
	e := newEnv(t)
	withResponsibilities(t, e, resp("deps-report", "24h", "3h"))
	e.clk = time.Date(2026, 12, 14, 3, 1, 0, 0, time.UTC)
	e.svc.RunResponsibilities(context.Background())
	e.svc.sched.forget("deps-report") // a restart
	e.clk = e.clk.Add(20 * time.Hour)
	e.svc.RunResponsibilities(context.Background())
	if strings.Contains(e.auditW.String(), "responsibility.missed") {
		t.Fatal("a period that ran was reported missed")
	}
}
