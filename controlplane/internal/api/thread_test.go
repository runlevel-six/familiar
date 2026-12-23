// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// threadedBuild: a conversation (deps-1) proposes a build, the owner approves
// it, it is verified and its pull request opened. Returns the build's id and
// a fresh worker header for the conversation.
func threadedBuild(t *testing.T, e *env) (string, map[string]string) {
	t.Helper()
	return threadedBuildOn(t, e, "app-a")
}

// threadedBuildOn: the same, on another of the policy's repositories.
func threadedBuildOn(t *testing.T, e *env, repo string) (string, map[string]string) {
	t.Helper()
	ctx := context.Background()
	conv := strings.Replace(create, `"project":"app-a"`, `"project":"app-a","responsibility":"conversation"`, 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", conv, e.ownerHdr()}); c != 201 {
		t.Fatalf("conversation: %d %v", c, b)
	}
	toks := e.startBoth(t, "deps-1", "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	_, b := e.do(e.worker, req{"POST", "/w/build-proposals", `{"repo":"` + repo + `","objective":"Return 404 for unknown stations.","criteria":"GET /station/x is 404","verify":["make check"]}`, wh})
	pid, _ := b["id"].(string)
	if pid == "" {
		t.Fatalf("proposal refused: %v", b)
	}
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"needs_owner"}`, wh})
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
	if c, b := e.do(e.owner, req{"POST", "/api/assignments/deps-1/messages", `{"text":"The PR's Lint failed."}`, e.ownerHdr()}); c/100 != 2 {
		t.Fatalf("owner reply: %d %v", c, b)
	}
	toks = e.startBoth(t, "deps-1", "tmpl-reasoning")
	wh["Authorization"] = "Bearer " + toks.Worker
	return build, wh
}

// Next steps GIDEON proposes in a conversation (ADR-0021 §4–§5): changes to
// one of its own builds' pull requests, which the owner approves (with edits)
// to start the follow-up; and owner actions, which the owner marks done. Each
// decision is told to the conversation, and the thread lists its builds.
func TestThreadProposals(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	build, wh := threadedBuild(t, e)
	propose := func(body string) (int, map[string]any) {
		return e.do(e.worker, req{"POST", "/w/thread-proposals", body, wh})
	}
	for name, body := range map[string]string{
		"unknown kind":          `{"kind":"merge","title":"x","body":"y"}`,
		"no title":              `{"kind":"owner_action","title":"","body":"y"}`,
		"changes to no build":   `{"kind":"changes","build":"nope-1","title":"x","body":"y"}`,
		"owner action on build": `{"kind":"owner_action","build":"` + build + `","title":"x","body":"y"}`,
	} {
		if c, b := propose(body); c != 400 {
			t.Errorf("%s: %d %v", name, c, b)
		}
	}
	c, b := propose(`{"kind":"changes","build":"` + build + `","title":"Make Lint pass","body":"Restructure args handling in cmd/x.go so gosec G602 no longer fires.","why":"Lint failed: G602 on cmd/x.go:3."}`)
	if c != 201 {
		t.Fatalf("changes: %d %v", c, b)
	}
	changes := b["id"].(string)
	c, b = propose(`{"kind":"owner_action","title":"Pin golangci-lint","body":"In .github/workflows/ci.yml set version: v2.15.0","why":"latest moved to v2.16.0."}`)
	if c != 201 {
		t.Fatalf("owner action: %d %v", c, b)
	}
	action := b["id"].(string)
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"needs_owner"}`, wh})

	_, list := e.do(e.owner, req{"GET", "/api/thread-proposals?status=pending", "", e.ownerHdr()})
	if ps := list["proposals"].([]any); len(ps) != 2 {
		t.Fatalf("pending: %v", ps)
	}
	decide := func(id, body string) (int, map[string]any) {
		return e.do(e.owner, req{"POST", "/api/thread-proposals/" + id + "/decide", body, e.ownerHdr()})
	}
	if c, _ := decide(action, `{"decision":"approve"}`); c != 400 {
		t.Fatal("an owner action was 'approved' instead of done:", c)
	}
	c, b = decide(changes, `{"decision":"approve","body":"Restructure args handling so G602 no longer fires; keep behaviour.","budget_usd":2}`)
	follow, _ := b["build"].(string)
	if c != 200 || b["status"] != "approved" || !strings.HasPrefix(follow, "build-") {
		t.Fatalf("approve changes: %d %v", c, b)
	}
	fb, err := e.svc.Ctl.GetBuild(ctx, follow)
	fa, _ := e.svc.Ctl.Get(ctx, follow)
	if err != nil || fb.Follows != build || !strings.Contains(fa.Objective, "keep behaviour") {
		t.Fatalf("follow-up %+v %v / %q", fb, err, fa.Objective)
	}
	if c, _ := decide(changes, `{"decision":"reject"}`); c != 409 {
		t.Fatal("decided twice:", c)
	}
	if c, b := decide(action, `{"decision":"done"}`); c != 200 || b["status"] != "done" {
		t.Fatalf("done: %d %v", c, b)
	}
	var outcomes []string
	for _, h := range entriesOf(t, e, "deps-1") {
		var m map[string]string
		if h.Kind == "evidence" && json.Unmarshal(h.Content, &m) == nil && m["proposal"] != "" {
			outcomes = append(outcomes, m["kind"]+":"+m["outcome"])
		}
	}
	if strings.Join(outcomes, ",") != "build:approved,changes:approved,owner_action:done" { // the build the thread started with too (2026-12-20)
		t.Fatalf("outcomes told to the conversation: %v", outcomes)
	}
	if a, _ := e.svc.Ctl.Get(ctx, "deps-1"); a.State != "blocked" {
		t.Fatalf("a decision woke the conversation: %s", a.State)
	}
	_, th := e.do(e.owner, req{"GET", "/api/assignments/deps-1/thread", "", e.ownerHdr()})
	bs := th["builds"].([]any)
	if len(bs) != 2 || bs[0].(map[string]any)["assignment"] != build || bs[1].(map[string]any)["follows"] != build {
		t.Fatalf("thread: %v", bs)
	}
}

// Resuming a failed conversation (2026-12-18): back to waiting for the owner,
// whose next message runs it. Only a failed conversation.
func TestResumeConversation(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	build, wh := threadedBuild(t, e)
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"cannot_complete","error":"ProtocolError"}`, wh})
	if a, _ := e.svc.Ctl.Get(ctx, "deps-1"); a.State != "failed" {
		t.Fatalf("setup: conversation %s", a.State)
	}
	resume := func(id string) (int, map[string]any) {
		return e.do(e.owner, req{"POST", "/api/assignments/" + id + "/resume", `{}`, e.ownerHdr()})
	}
	if c, _ := resume(build); c != 400 && c != 409 {
		t.Fatal("a build was resumed:", c)
	}
	if c, b := resume("deps-1"); c != 200 || b["state"] != "blocked" {
		t.Fatalf("resume: %d %v", c, b)
	}
	if c, _ := resume("deps-1"); c != 409 {
		t.Fatal("resumed twice:", c)
	}
	a, _ := e.svc.Ctl.Get(ctx, "deps-1")
	if a.State != "blocked" {
		t.Fatalf("after resume: %s", a.State)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/assignments/deps-1/messages", `{"text":"Try again."}`, e.ownerHdr()}); c/100 != 2 {
		t.Fatalf("message after resume: %d %v", c, b)
	}
	if a, _ := e.svc.Ctl.Get(ctx, "deps-1"); a.State != "queued" {
		t.Fatalf("the owner's message didn't queue it: %s", a.State)
	}
}

// Retrying a failed or cancelled build (2026-12-18): the new build copies the
// old one's spec, read on the server, and stays in its conversation's thread.
// A plain retry starts from the base branch; a retried follow-up works on the
// branch it followed again. One live retry at a time; only failed or
// cancelled builds.
func TestRetryBuildStaysInThread(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	h := e.ownerHdr()
	retry := func(of, id string) (int, map[string]any) {
		return e.do(e.owner, req{"POST", "/api/assignments/" + of + "/retry", `{"id":"` + id + `"}`, h})
	}
	build, _ := threadedBuild(t, e)
	if c, b := retry(build, "r-0"); c != 409 {
		t.Fatalf("retry of a completed build: %d %v", c, b)
	}
	if c, _ := retry("nope-1", "r-0"); c != 404 {
		t.Fatal("retry of an unknown build:", c)
	}
	if c, _ := retry(build, "B 1"); c != 400 {
		t.Fatal("bad id:", c)
	}

	// A follow-up that was cancelled, retried: same branch, same follows.
	if c, b := e.do(e.owner, req{"POST", "/api/assignments/" + build + "/changes", `{"id":"fu-1","changes":"Make the lint pass.","budget_usd":2}`, h}); c != 201 {
		t.Fatalf("changes: %d %v", c, b)
	}
	e.do(e.owner, req{"POST", "/api/assignments/fu-1/cancel", "{}", h})
	if c, b := retry("fu-1", "fu-1r"); c != 201 || b["id"] != "fu-1r" {
		t.Fatalf("retry: %d %v", c, b)
	}
	old, _ := e.svc.Ctl.Get(ctx, "fu-1")
	a, _ := e.svc.Ctl.Get(ctx, "fu-1r")
	if a.State != "queued" || a.Objective != old.Objective || a.BudgetUSD != old.BudgetUSD || a.Project != old.Project {
		t.Fatalf("retry %+v", a)
	}
	ob, _ := e.svc.Ctl.GetBuild(ctx, "fu-1")
	rb, _ := e.svc.Ctl.GetBuild(ctx, "fu-1r")
	if rb.Branch != ob.Branch || rb.Follows != build || rb.Repo != ob.Repo || rb.Criteria != ob.Criteria || strings.Join(rb.Verify, ",") != strings.Join(ob.Verify, ",") {
		t.Fatalf("retried follow-up %+v (old %+v)", rb, ob)
	}
	if c, _ := retry("fu-1", "fu-1s"); c != 409 {
		t.Fatal("a second live retry:", c)
	}
	if th, err := e.svc.Ctl.ThreadOf(ctx, "fu-1r"); err != nil || th != "deps-1" {
		t.Fatalf("thread of the retry: %q %v", th, err)
	}

	// A plain build of the thread, cancelled before it ran, retried: from the
	// base branch, and in the thread through retry_of.
	e.do(e.owner, req{"POST", "/api/assignments/fu-1r/cancel", "{}", h})
	if _, err := e.svc.Ctl.DB().ExecContext(ctx, `UPDATE assignments SET state='failed' WHERE id=?`, build); err != nil {
		t.Fatal(err)
	}
	if c, b := retry(build, "r-1"); c != 201 {
		t.Fatalf("plain retry: %d %v", c, b)
	}
	r1, _ := e.svc.Ctl.GetBuild(ctx, "r-1")
	if r1.Branch != "familiar/r-1" || r1.Follows != "" {
		t.Fatalf("plain retry %+v", r1)
	}
	// Continued instead: on the old build's branch, told what it continues.
	e.do(e.owner, req{"POST", "/api/assignments/r-1/cancel", "{}", h})
	if c, b := e.do(e.owner, req{"POST", "/api/assignments/r-1/retry", `{"id":"r-2","resume":true}`, h}); c != 201 {
		t.Fatalf("continue: %d %v", c, b)
	}
	if r2, _ := e.svc.Ctl.GetBuild(ctx, "r-2"); r2.Branch != "familiar/r-1" || r2.Follows != "" {
		t.Fatalf("continued build %+v", r2)
	}
	if es := entriesOf(t, e, "r-2"); len(es) != 1 || !strings.Contains(string(es[0].Content), "continues r-1") {
		t.Fatalf("the continued build isn't told: %+v", es)
	}
	if th, err := e.svc.Ctl.ThreadOf(ctx, "r-1"); err != nil || th != "deps-1" {
		t.Fatalf("thread of the plain retry: %q %v", th, err)
	}
	_, th := e.do(e.owner, req{"GET", "/api/assignments/deps-1/thread", "", h})
	var ids []string
	for _, b := range th["builds"].([]any) {
		ids = append(ids, b.(map[string]any)["assignment"].(string))
	}
	if got := strings.Join(ids, ","); got != build+",fu-1,fu-1r,r-1,r-2" {
		t.Fatalf("thread builds: %s", got)
	}
}

// A build's page and the Builds list say where its pull request is, as the
// watcher last saw it (2026-12-18: a merged one still read "pull request open").
func TestBuildShowsPRStatus(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	build, _ := threadedBuild(t, e)
	if _, err := e.svc.Ctl.DB().ExecContext(ctx, `INSERT INTO forge_watch(assignment_id,head_verdict,merged,base_verdict) VALUES(?,'passed',1,'')
		ON CONFLICT(assignment_id) DO UPDATE SET head_verdict='passed',merged=1,base_verdict=''`, build); err != nil {
		t.Fatal(err)
	}
	c, v := e.do(e.owner, req{"GET", "/api/assignments/" + build + "/build", "", e.ownerHdr()})
	if c != 200 || v["merged"] != true || v["head_verdict"] != "passed" {
		t.Fatalf("build view: %d merged=%v head=%v", c, v["merged"], v["head_verdict"])
	}
	c, l := e.do(e.owner, req{"GET", "/api/builds", "", e.ownerHdr()})
	var found bool
	for _, x := range l["builds"].([]any) {
		if b := x.(map[string]any); b["assignment"] == build {
			found = b["merged"] == true && b["head_verdict"] == "passed"
		}
	}
	if c != 200 || !found {
		t.Fatalf("builds list: %d %v", c, l)
	}
}

// GIDEON hears that the owner approved its build and that the build's pull
// request opened (2026-12-20: it told the owner the build was still waiting
// for approval while its pull request was already open).
func TestConversationHearsApprovalAndPROpened(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	threadedBuildOn(t, e, "app-a")
	hist, err := e.svc.Ctl.History(context.Background(), "deps-1", 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var approved, opened bool
	for _, h := range hist {
		if h.Kind != "evidence" {
			continue
		}
		s := string(h.Content)
		approved = approved || (strings.Contains(s, `"kind":"build"`) && strings.Contains(s, `"outcome":"approved"`))
		opened = opened || strings.Contains(s, `"forge":"pr_opened"`)
	}
	if !approved || !opened {
		t.Fatalf("approval heard %t, PR opened heard %t", approved, opened)
	}
}
