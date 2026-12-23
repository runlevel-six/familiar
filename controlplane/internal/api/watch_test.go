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
)

type fakeWatcher struct {
	pr      PRWatch
	logs    map[int64]string
	release map[string][]CheckRun
	asks    int
}

func (f *fakeWatcher) Watch(_ context.Context, upstream string, number int, _ bool) (PRWatch, error) {
	f.asks++
	if upstream != "github:example/app-a" || number != 3 {
		return PRWatch{}, os.ErrNotExist
	}
	return f.pr, nil
}

func (f *fakeWatcher) ReleaseStatus(_ context.Context, _, tag string, _ bool) ([]CheckRun, error) {
	return f.release[tag], nil
}

func (f *fakeWatcher) CILog(_ context.Context, _ string, checkRun int64, _ bool) (string, bool, error) {
	return f.logs[checkRun], false, nil
}

// ciPolicy grants forge.ci.read on app-a to conversations (as the site's
// policy does after ADR-0021).
func ciPolicy(t *testing.T, e *env) {
	t.Helper()
	raw, _ := os.ReadFile("../policy/testdata/policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["repos"] = []map[string]any{{"id": "app-a", "project": "app-a", "upstream": "github:example/app-a", "default_branch": "main",
		"context_class": "public", "toolchain": "go"}}
	for _, tm := range doc["templates"].([]any) {
		if m := tm.(map[string]any); m["id"] == "tmpl-reasoning" {
			m["actions"] = append(m["actions"].([]any), CIReadAction)
		}
	}
	doc["grants"] = append(doc["grants"].([]any), map[string]any{"id": "g-ci", "project": "app-a", "responsibility": "*", "authority": "A1",
		"actions": []string{CIReadAction}, "resources": []string{"repo:app-a"}})
	doc["rules"] = append(doc["rules"].([]any), map[string]any{"id": "ci-read", "actions": []string{CIReadAction}, "effect": "allow"})
	b, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(b); err != nil {
		t.Fatal(err)
	}
}

func entriesOf(t *testing.T, e *env, id string) []controller.HistoryEntry {
	t.Helper()
	h, err := e.svc.Ctl.History(context.Background(), id, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The watcher (ADR-0021 §2–§3): a build's pull request is looked at; what
// changes goes into the conversation that proposed it, and only an event to
// act on wakes it. The conversation may read the log of a check that failed
// there, if policy grants forge.ci.read, and of no other check.
func TestWatchReportsIntoTheThread(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	conv := strings.Replace(create, `"project":"app-a"`, `"project":"app-a","responsibility":"conversation"`, 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", conv, e.ownerHdr()}); c != 201 {
		t.Fatalf("conversation: %d %v", c, b)
	}
	toks := e.startBoth(t, "deps-1", "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	_, b := e.do(e.worker, req{"POST", "/w/build-proposals", `{"repo":"app-a","objective":"Return 404 for unknown stations.","criteria":"GET /station/x is 404"}`, wh})
	pid := b["id"].(string)
	if c, _ := e.do(e.worker, req{"POST", "/w/finish", `{"code":"needs_owner"}`, wh}); c != 200 {
		t.Fatal("conversation turn didn't end")
	}
	if c, b := e.do(e.owner, req{"POST", "/api/build-proposals/" + pid + "/decide", `{"approve":true,"budget_usd":2}`, e.ownerHdr()}); c != 201 {
		t.Fatalf("approve: %d %v", c, b)
	}
	build := "build-" + pid
	btoks := e.startBoth(t, build, "tmpl-reasoning")
	bh := map[string]string{"Authorization": "Bearer " + btoks.Worker, "Content-Type": "application/json"}
	head := strings.Repeat("d", 40)
	_, _ = e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + head + `"}`, bh})
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, bh})
	if err := e.svc.Ctl.VerifyDone(ctx, build, head, true, "ok", "v"); err != nil {
		t.Fatal(err)
	}
	e.svc.Propose = &fakeProposer{}
	e.svc.ProposeBuilds(ctx)
	if a, _ := e.svc.Ctl.Get(ctx, build); a.State != "completed" {
		t.Fatalf("build %s", a.State)
	}
	if th, _ := e.svc.Ctl.ThreadOf(ctx, build); th != "deps-1" {
		t.Fatalf("thread %q", th)
	}
	fw := &fakeWatcher{logs: map[int64]string{9: "cmd/x.go:3: G602"}}
	e.svc.Watcher = fw
	clock := time.Now()
	e.svc.Ctl.Now = func() time.Time { return clock }
	look := func(pr PRWatch) {
		fw.pr = pr
		clock = clock.Add(3 * time.Minute)
		e.svc.WatchPass(ctx)
	}
	forge := func() []string {
		var out []string
		for _, h := range entriesOf(t, e, "deps-1") {
			var c map[string]any
			if h.Kind == "evidence" && json.Unmarshal(h.Content, &c) == nil && c["forge"] != nil && c["forge"] != "pr_opened" { // the watcher's own events
				out = append(out, c["forge"].(string))
			}
		}
		return out
	}
	state := func() string { a, _ := e.svc.Ctl.Get(ctx, "deps-1"); return a.State }

	look(PRWatch{State: "open", Head: head, Checks: []CheckRun{{ID: 9, Name: "Lint", Status: "in_progress"}}})
	if len(forge()) != 0 || state() != "blocked" {
		t.Fatalf("pending checks reported %v / woke %s", forge(), state())
	}
	look(PRWatch{State: "open", Head: head, Checks: []CheckRun{{ID: 9, Name: "Lint", Status: "completed", Conclusion: "failure"},
		{ID: 10, Name: "Test", Status: "completed", Conclusion: "success"}}})
	if f := forge(); len(f) != 1 || f[0] != "checks_failed" || state() != "queued" {
		t.Fatalf("failed checks: %v, conversation %s", f, state())
	}
	calls := fw.asks
	e.svc.WatchPass(ctx) // not due yet: no second look within WatchEvery
	if fw.asks != calls {
		t.Fatal("looked again before WatchEvery")
	}

	// The conversation reads the failed check's log, only with the grant,
	// only that check, and only its own build's.
	ci := func(body string) (int, map[string]any) {
		return e.do(e.worker, req{"POST", "/w/ci-log", body, wh})
	}
	toks = e.startBoth(t, "deps-1", "tmpl-reasoning")
	wh["Authorization"] = "Bearer " + toks.Worker
	if c, b := ci(`{"build":"` + build + `","check_run":9}`); c != 403 {
		t.Fatalf("no grant, but read: %d %v", c, b)
	}
	ciPolicy(t, e)
	if c, b := ci(`{"build":"` + build + `","check_run":9}`); c != 200 || b["log"] != "cmd/x.go:3: G602" || b["check"] != "Lint" {
		t.Fatalf("ci log: %d %v", c, b)
	}
	if c, _ := ci(`{"build":"` + build + `","check_run":10}`); c != 404 {
		t.Fatal("a passing check's log was served:", c)
	}
	if c, _ := ci(`{"build":"nope-1","check_run":9}`); c != 404 {
		t.Fatal("another build's check was served:", c)
	}
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"needs_owner"}`, wh})

	// A fix (new head) passes; the merge is reported; the merge commit's
	// checks finishing wakes the thread for the next step, and ends the watch.
	fix, merge := strings.Repeat("e", 40), strings.Repeat("f", 40)
	look(PRWatch{State: "open", Head: fix, Checks: []CheckRun{{ID: 11, Name: "Lint", Status: "completed", Conclusion: "success"}}})
	look(PRWatch{State: "closed", Merged: true, Head: fix, MergeCommit: merge, BaseChecks: []CheckRun{{ID: 12, Name: "Lint", Status: "queued"}}})
	if f := forge(); strings.Join(f, ",") != "checks_failed,checks_passed,merged" || state() != "blocked" {
		t.Fatalf("after merge: %v, conversation %s", f, state())
	}
	// They fail first (a flaky test, 2026-12-23): reported, and no tag. The
	// watch goes on, so a re-run that passes is seen.
	look(PRWatch{State: "closed", Merged: true, Head: fix, MergeCommit: merge, BaseChecks: []CheckRun{{ID: 12, Name: "Lint", Status: "completed", Conclusion: "failure"}}})
	if f := forge(); f[len(f)-1] != "base_checks_failed" {
		t.Fatalf("failed base checks: %v", f)
	}
	n := len(forge())
	look(fw.pr) // the same failure isn't news
	look(PRWatch{State: "closed", Merged: true, Head: fix, MergeCommit: merge, BaseChecks: []CheckRun{{ID: 12, Name: "Lint", Status: "in_progress"}}})
	if len(forge()) != n {
		t.Fatalf("a re-run in progress was reported: %v", forge())
	}
	look(PRWatch{State: "closed", Merged: true, Head: fix, MergeCommit: merge, BaseChecks: []CheckRun{{ID: 12, Name: "Lint", Status: "completed", Conclusion: "success"}}})
	if f := forge(); f[len(f)-1] != "base_checks_passed" || state() != "queued" {
		t.Fatalf("base checks: %v, conversation %s", f, state())
	}
	var verdict string
	if err := e.svc.Ctl.DB().QueryRowContext(ctx, `SELECT base_verdict FROM forge_watch WHERE assignment_id=?`, build).Scan(&verdict); err != nil || verdict != "passed" {
		t.Fatalf("still recorded as %q (%v): the build couldn't be tagged", verdict, err)
	}
	calls = fw.asks
	look(fw.pr)
	if fw.asks != calls {
		t.Fatal("a finished watch was looked at again")
	}
}

func TestPRNumberAndVerdict(t *testing.T) {
	for url, n := range map[string]int{"https://github.com/o/r/pull/12": 12, "https://git.example/apps/x-deploy/pulls/3": 3, "https://x/y": 0} {
		if got := prNumber(url); got != n {
			t.Errorf("prNumber(%q) = %d", url, got)
		}
	}
	if v, _ := verdict(nil); v != "" {
		t.Error("no checks is not a verdict")
	}
	if v, _ := verdict([]CheckRun{{Status: "completed", Conclusion: "skipped"}}); v != "" {
		t.Error("only skipped checks is not a verdict")
	}
	if v, f := verdict([]CheckRun{{Status: "completed", Conclusion: "success"}, {ID: 3, Status: "completed", Conclusion: "timed_out"}}); v != "failed" || len(f) != 1 || f[0].ID != 3 {
		t.Errorf("timed out: %s %v", v, f)
	}
}
