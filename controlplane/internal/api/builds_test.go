// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// buildPolicy adds a public repository for project app-a.
func buildPolicy(t *testing.T, e *env) {
	t.Helper()
	raw, _ := os.ReadFile("../policy/testdata/policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["repos"] = []map[string]any{{"id": "app-a", "project": "app-a", "upstream": "github:example/app-a", "default_branch": "main",
		"context_class": "public", "toolchain": "go"}}
	b, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(b); err != nil {
		t.Fatal(err)
	}
}

const createBuild = `{"id":"b-1","project":"app-a","context_class":"public","objective":"return 404 for unknown stations",
 "deadline_hours":24,"budget_usd":2,"build":{"repo":"app-a","criteria":"GET /station/x returns 404","verify":["go test ./..."]}}`

func TestCreateBuild(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	h := e.ownerHdr()
	for name, body := range map[string]string{
		"unknown repo":  strings.Replace(createBuild, `"repo":"app-a"`, `"repo":"nope"`, 1),
		"private class": strings.Replace(createBuild, `"context_class":"public"`, `"context_class":"internal-private"`, 1),
		"bad branch":    strings.Replace(createBuild, `"repo":"app-a"`, `"repo":"app-a","base_branch":"refs/heads/main"`, 1),
		"no verify":     strings.Replace(createBuild, `"verify":["go test ./..."]`, `"verify":[]`, 1),
		"light":         strings.Replace(createBuild, `"budget_usd":2`, `"budget_usd":2,"light":true`, 1),
		"other project": strings.Replace(strings.Replace(createBuild, `"project":"app-a"`, `"project":"app-b"`, 1), "b-1", "b-x", 1),
	} {
		if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, h}); c != 400 {
			t.Errorf("%s: %d %v", name, c, b)
		}
	}
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", createBuild, h}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	a, _ := e.svc.Ctl.Get(context.Background(), "b-1")
	if strings.Join(a.Scope.Actions, ",") != "model.invoke,forge.fetch,forge.push" || strings.Join(a.Scope.Resources, ",") != "model:*,repo:app-a" {
		t.Fatalf("default scope %+v", a.Scope)
	}
	c, b := e.do(e.owner, req{"GET", "/api/assignments/b-1/build", "", h})
	if c != 200 || b["branch"] != "familiar/b-1" || b["base_branch"] != "main" || b["upstream"] != "github:example/app-a" {
		t.Fatalf("view: %d %v", c, b)
	}
}

// The forge broker learns where a token may push; a verifier token may only
// fetch its candidate while that candidate waits for its verdict.
func TestBuildBinding(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", createBuild, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	toks := e.startBoth(t, "b-1", "tmpl-reasoning")
	bind := func(key, tok string) (int, map[string]any) {
		body, _ := json.Marshal(map[string]string{"token": tok})
		return e.do(e.svc.BrokerHandler(), req{"POST", "/b/build", string(body), map[string]string{"Authorization": "Bearer " + key}})
	}
	if c, _ := bind(modelKey, toks.Broker); c != 403 {
		t.Fatal("a broker without forge.* got a binding:", c)
	}
	if c, _ := bind(forgeKey, toks.Worker); c != 403 {
		t.Fatal("worker-API token accepted as a broker token:", c)
	}
	c, b := bind(forgeKey, toks.Broker)
	if c != 200 || b["push_branch"] != "familiar/b-1" || b["upstream"] != "github:example/app-a" || b["commit"] != nil || b["private"] != nil {
		t.Fatalf("builder binding: %d %v", c, b)
	}

	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	if c, _ := e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"abc"}`, wh}); c != 400 {
		t.Fatal("short commit accepted:", c)
	}
	const commit = "0123456789abcdef0123456789abcdef01234567"
	if c, b := e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + commit + `"}`, wh}); c != 200 {
		t.Fatalf("candidate: %d %v", c, b)
	}
	bl, _ := e.svc.Ctl.GetBuild(context.Background(), "b-1")
	vt, err := e.svc.VerifyToken(context.Background(), bl, "app-a", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := bind(forgeKey, vt); c != 403 {
		t.Fatal("verifier fetched while the builder still runs:", c)
	}
	if c, b := e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh}); c != 200 || b["state"] != "verifying" {
		t.Fatalf("finish: %d %v", c, b)
	}
	if c, _ := bind(forgeKey, toks.Broker); c != 403 {
		t.Fatal("ended execution still bound:", c)
	}
	c, b = bind(forgeKey, vt)
	if c != 200 || b["commit"] != commit || b["push_branch"] != nil {
		t.Fatalf("verifier binding: %d %v", c, b)
	}
	_ = e.svc.Ctl.VerifyDone(context.Background(), "b-1", commit, false, "FAIL", "v")
	if c, _ := bind(forgeKey, vt); c != 403 {
		t.Fatal("verifier token outlived its verdict:", c)
	}
	// The correction's candidate is verifying: the old verifier token still
	// names the old commit.
	toks = e.startBoth(t, "b-1", "tmpl-reasoning")
	wh["Authorization"] = "Bearer " + toks.Worker
	_, _ = e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + strings.Repeat("e", 40) + `"}`, wh})
	if c, b := e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh}); c != 200 || b["state"] != "verifying" {
		t.Fatalf("finish 2: %d %v", c, b)
	}
	if c, _ := bind(forgeKey, vt); c != 403 {
		t.Fatal("old verifier token fetched the new candidate:", c)
	}
}

// A builder that finishes without a candidate waits for the owner instead
// of sitting in verification with nothing to verify.
func TestBuildDoneWithoutCandidate(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	_, _ = e.do(e.owner, req{"POST", "/api/assignments", createBuild, e.ownerHdr()})
	toks := e.startBoth(t, "b-1", "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	if c, b := e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh}); c != 200 || b["state"] != string(controller.Blocked) {
		t.Fatalf("finish: %d %v", c, b)
	}
}

func TestRepoValidation(t *testing.T) {
	e := newEnv(t)
	raw, _ := os.ReadFile("../policy/testdata/policy.json")
	load := func(repos ...map[string]any) error {
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		doc["repos"] = repos
		b, _ := json.Marshal(doc)
		return e.svc.Policy.Load(b)
	}
	good := func(kv ...string) map[string]any {
		r := map[string]any{"id": "app-a", "project": "app-a", "upstream": "github:example/app-a", "default_branch": "main",
			"context_class": "public", "toolchain": "go"}
		for i := 0; i+1 < len(kv); i += 2 {
			r[kv[i]] = kv[i+1]
		}
		return r
	}
	if err := load(good()); err != nil {
		t.Fatal("valid:", err)
	}
	if err := load(good("upstream", "gitea:apps/app-a-deploy", "toolchain", "kustomize", "context_class", "internal-private")); err != nil {
		t.Fatal("gitea repo:", err)
	}
	if err := load(good("signoff", "Pat Maintainer <pat@example.com>")); err != nil {
		t.Fatal("signoff:", err)
	}
	for _, bad := range []string{"pat@example.com", "Pat <pat>", "Pat\nX <pat@example.com>", "<pat@example.com>"} {
		if err := load(good("signoff", bad)); err == nil {
			t.Errorf("signoff %q accepted", bad)
		}
	}
	priv := good("context_class", "internal-private")
	priv["private"] = true
	if err := load(priv); err != nil {
		t.Fatal("private github repo:", err)
	}
	for _, tc := range []string{"node", "python"} {
		if err := load(good("toolchain", tc)); err != nil {
			t.Fatalf("toolchain %s: %v", tc, err)
		}
	}
	withVerify := func(cmds ...string) map[string]any {
		r := good()
		r["verify"] = cmds
		return r
	}
	if err := load(withVerify("python tests/run_all.py")); err != nil {
		t.Fatal("repo verify:", err)
	}
	privGitea := good("upstream", "gitea:apps/app-a-deploy", "toolchain", "kustomize", "context_class", "internal-private")
	privGitea["private"] = true
	for name, repos := range map[string][]map[string]any{
		"unknown project": {good("project", "nope")},
		"not github":      {good("upstream", "gitlab:example/app-a")},
		"gitea url":       {good("upstream", "gitea:https://x/app-a")},
		"url upstream":    {good("upstream", "https://github.com/example/app-a")},
		".git suffix":     {good("upstream", "github:example/app-a.git")},
		"ref branch":      {good("default_branch", "refs/heads/main")},
		"dotdot branch":   {good("default_branch", "a..b")},
		"toolchain":       {good("toolchain", "rust")},
		"class":           {good("context_class", "secret")},
		"duplicate id":    {good(), good("upstream", "github:example/other")},
		"same upstream":   {good(), good("id", "app-a2", "upstream", "github:Example/App-A")},
		"private gitea":   {privGitea},
		"empty verify":    {withVerify("")},
		"two-line verify": {withVerify("go test\nrm -rf /")},
		"nine verifies":   {withVerify("a", "b", "c", "d", "e", "f", "g", "h", "i")},
	} {
		if err := load(repos...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

type fakeProposer struct {
	got []Proposal
	err error
}

func (f *fakeProposer) Propose(_ context.Context, p Proposal) (Opened, error) {
	f.got = append(f.got, p)
	if f.err != nil {
		return Opened{}, f.err
	}
	return Opened{URL: "https://github.example/pull/3", Number: 3, Diff: "+x"}, nil
}

func verifiedBuild(t *testing.T, e *env, id string) string {
	t.Helper()
	body := strings.Replace(createBuild, `"id":"b-1"`, `"id":"`+id+`"`, 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	toks := e.startBoth(t, id, "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	commit := strings.Repeat("d", 40)
	_, _ = e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + commit + `"}`, wh})
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh})
	if err := e.svc.Ctl.VerifyDone(context.Background(), id, commit, true, "ok", "v"); err != nil {
		t.Fatal(err)
	}
	return commit
}

func TestProposeBuilds(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	commit := verifiedBuild(t, e, "b-1")
	e.svc.ProposeBuilds(ctx) // no proposer: waits
	if a, _ := e.svc.Ctl.Get(ctx, "b-1"); a.State != "verifying" {
		t.Fatalf("state %s", a.State)
	}
	fp := &fakeProposer{}
	e.svc.Propose = fp
	e.svc.ProposeBuilds(ctx)
	if len(fp.got) != 1 {
		t.Fatalf("proposals %d", len(fp.got))
	}
	p := fp.got[0]
	if p.Commit != commit || p.Branch != "familiar/b-1" || p.BaseBranch != "main" || p.Upstream != "github:example/app-a" ||
		p.Title != "return 404 for unknown stations" || !strings.Contains(p.Body, "`go test ./...`") || !strings.Contains(p.Body, "GET /station/x returns 404") {
		t.Fatalf("proposal %+v", p)
	}
	a, _ := e.svc.Ctl.Get(ctx, "b-1")
	b, _ := e.svc.Ctl.GetBuild(ctx, "b-1")
	if d, _, _ := e.svc.Ctl.BuildDiff(ctx, "b-1"); d != "+x" {
		t.Fatalf("pull-request diff not kept: %q", d)
	}
	if a.State != "completed" || b.PRURL != "https://github.example/pull/3" {
		t.Fatalf("after: %s %q", a.State, b.PRURL)
	}
	e.svc.ProposeBuilds(ctx)
	if len(fp.got) != 1 {
		t.Fatal("proposed twice")
	}

	verifiedBuild(t, e, "b-2")
	fp.err = ErrHeadMoved
	e.svc.ProposeBuilds(ctx)
	if a, _ := e.svc.Ctl.Get(ctx, "b-2"); a.State != "blocked" {
		t.Fatalf("moved head: %s", a.State)
	}
}

func TestPRTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Make internal/tempest's TestListenSharesThePort portable. On macOS it fails: the second listener's bind": "Make internal/tempest's TestListenSharesThePort portable",
		"return 404 for unknown stations": "return 404 for unknown stations",
		"Fix it\nmore detail":             "Fix it",
		"A very long objective without any sentence break that keeps going and going well past the seventy-two character mark": "A very long objective without any sentence break that keeps going and…",
		"Version 1.2 of the API. Next": "Version 1.2 of the API",
	} {
		if got := prTitle(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

func TestBuildRuntimeAndNoPR(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	goose := strings.Replace(createBuild, `"verify":["go test ./..."]`, `"verify":["go test ./..."],"runtime":"goose","no_pr":true`, 1)
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments", goose, e.ownerHdr()}); c != 400 {
		t.Fatal("runtime accepted while not enabled:", c)
	}
	e.svc.BuildRuntimes = []string{"goose"}
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", goose, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	bl, _ := e.svc.Ctl.GetBuild(ctx, "b-1")
	if bl.Runtime != "goose" || !bl.NoPR {
		t.Fatalf("build %+v", bl)
	}
	toks := e.startBoth(t, "b-1", "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	c, ctxResp := e.do(e.worker, req{"GET", "/w/context", "", wh})
	if c != 200 || ctxResp["build"].(map[string]any)["runtime"] != "goose" {
		t.Fatalf("worker context: %d %v", c, ctxResp["build"])
	}
	// Each repository says whether this conversation's tools can read it
	// (2026-12-20): a GitHub one by the policy's decision, never a Gitea one.
	for _, r := range ctxResp["repos"].([]any) {
		rp := r.(map[string]any)
		if _, ok := rp["readable"].(bool); !ok {
			t.Fatalf("repo without a readable verdict: %v", rp)
		}
		if strings.HasPrefix(rp["upstream"].(string), "gitea:") && (rp["readable"] != false || !strings.Contains(rp["read_note"].(string), "not on GitHub")) {
			t.Fatalf("a Gitea repository read as readable: %v", rp)
		}
	}
	commit := strings.Repeat("f", 40)
	_, _ = e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + commit + `"}`, wh})
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh})
	_ = e.svc.Ctl.VerifyDone(ctx, "b-1", commit, true, "ok", "v")
	fp := &fakeProposer{}
	e.svc.Propose = fp
	e.svc.ProposeBuilds(ctx)
	if a, _ := e.svc.Ctl.Get(ctx, "b-1"); a.State != "completed" || len(fp.got) != 0 {
		t.Fatalf("no-PR build: %s, proposals %d", a.State, len(fp.got))
	}
}

// GIDEON proposes a build from a conversation; nothing runs until the owner
// approves, and the approval creates an ordinary owner-origin build.
func TestBuildProposalLifecycle(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", create, e.ownerHdr()}); c != 201 {
		t.Fatalf("conversation: %d %v", c, b)
	}
	toks := e.startBoth(t, "deps-1", "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	if c, b := e.do(e.worker, req{"POST", "/w/build-proposals", `{"repo":"nope","objective":"x","criteria":"y"}`, wh}); c != 400 || !strings.Contains(b["error"].(string), "app-a") {
		t.Fatalf("unknown repo: %d %v", c, b)
	}
	c, b := e.do(e.worker, req{"POST", "/w/build-proposals", `{"repo":"app-a","objective":"Return 404 for unknown stations.","criteria":"GET /station/x is 404"}`, wh})
	if c != 201 {
		t.Fatalf("propose: %d %v", c, b)
	}
	pid := b["id"].(string)
	if bs, _ := e.svc.Ctl.ListBuilds(ctx, 10); len(bs) != 0 {
		t.Fatal("a proposal created a build")
	}
	_, pl := e.do(e.owner, req{"GET", "/api/build-proposals?status=pending", "", e.ownerHdr()})
	ps := pl["proposals"].([]any)
	if len(ps) != 1 || len(ps[0].(map[string]any)["verify"].([]any)) != 3 {
		t.Fatalf("pending proposals (default verify for go): %v", ps)
	}
	c, b = e.do(e.owner, req{"POST", "/api/build-proposals/" + pid + "/decide", `{"approve":true,"criteria":"GET /station/x is 404, and /station/known still 200","budget_usd":2}`, e.ownerHdr()})
	if c != 201 || b["build"] != "build-"+pid {
		t.Fatalf("approve: %d %v", c, b)
	}
	a, _ := e.svc.Ctl.Get(ctx, "build-"+pid)
	bl, _ := e.svc.Ctl.GetBuild(ctx, "build-"+pid)
	if a.Origin != "owner:owner1" || a.ContextClass != "public" || a.Project != "app-a" || !strings.Contains(bl.Criteria, "still 200") {
		t.Fatalf("build %+v %+v", a, bl)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/build-proposals/" + pid + "/decide", `{"approve":true}`, e.ownerHdr()}); c != 409 {
		t.Fatal("approved twice:", c)
	}
	_, bl2 := e.do(e.owner, req{"GET", "/api/builds", "", e.ownerHdr()})
	if len(bl2["builds"].([]any)) != 1 {
		t.Fatalf("builds list %v", bl2)
	}
	_, rp := e.do(e.owner, req{"GET", "/api/repos", "", e.ownerHdr()})
	if len(rp["repos"].([]any)) != 1 {
		t.Fatalf("repos %v", rp)
	}
	// Rejection, and the limit of three pending per conversation.
	for i := 0; i < 3; i++ {
		e.do(e.worker, req{"POST", "/w/build-proposals", `{"repo":"app-a","objective":"x","criteria":"y"}`, wh})
	}
	if c, _ := e.do(e.worker, req{"POST", "/w/build-proposals", `{"repo":"app-a","objective":"x","criteria":"y"}`, wh}); c != 400 {
		t.Fatal("fourth pending proposal accepted:", c)
	}
}

// Red-team F-2: a forge answer the control plane cannot read is a failure,
// and failures are retried with a growing pause, not every tick.
func TestProposeUnreadableAnswerBacksOff(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	verifiedBuild(t, e, "b-1")
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		// Over the read limit: the JSON never closes.
		_, _ = io.WriteString(w, `{"url":"https://x/pulls/1","number":1,"diff":"`+strings.Repeat("a", 3<<20)+`"}`)
	}))
	defer srv.Close()
	e.svc.Propose = &ForgeProposer{URL: srv.URL, Key: "k", HTTP: srv.Client()}
	for i := 0; i < 5; i++ {
		e.svc.ProposeBuilds(ctx)
	}
	if calls != 1 {
		t.Fatalf("forge called %d times in five ticks; want 1 and then a pause", calls)
	}
	if b, _ := e.svc.Ctl.GetBuild(ctx, "b-1"); b.PRURL != "" {
		t.Fatalf("an unreadable answer was taken as opened: %q", b.PRURL)
	}
}

// Red-team F-1: the broker's description of a cut diff is kept and shown.
func TestProposeKeepsDiffInfo(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	verifiedBuild(t, e, "b-1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"url":"https://x/pulls/1","number":1,"diff":"+x\n","diff_info":{"bytes":900000,"sha256":"ab","truncated":true,`+
			`"files":[{"name":"a.go","add":1,"del":0},{"name":".github/workflows/evil.yml","add":3,"del":0}],"files_complete":true}}`)
	}))
	defer srv.Close()
	e.svc.Propose = &ForgeProposer{URL: srv.URL, Key: "k", HTTP: srv.Client()}
	e.svc.ProposeBuilds(ctx)
	code, m := e.do(e.owner, req{"GET", "/api/assignments/b-1/build", "", e.ownerHdr()})
	raw, _ := json.Marshal(m)
	if code != 200 || !strings.Contains(string(raw), `"truncated":true`) || !strings.Contains(string(raw), ".github/workflows/evil.yml") {
		t.Fatalf("build view: %d %.400s", code, raw)
	}
}

// X-3: a private GitHub repository's binding and pull request say so, and
// only theirs do.
func TestPrivateRepoBindingAndProposal(t *testing.T) {
	e := brokerEnv(t)
	raw, _ := os.ReadFile("../policy/testdata/policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["repos"] = []map[string]any{{"id": "app-a", "project": "app-a", "upstream": "github:example/app-a", "default_branch": "main",
		"context_class": "internal-private", "toolchain": "go", "private": true}}
	pb, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(pb); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(createBuild, `"context_class":"public"`, `"context_class":"internal-private"`, 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	toks := e.startBoth(t, "b-1", "tmpl-reasoning")
	tb, _ := json.Marshal(map[string]string{"token": toks.Broker})
	c, b := e.do(e.svc.BrokerHandler(), req{"POST", "/b/build", string(tb), map[string]string{"Authorization": "Bearer " + forgeKey}})
	if c != 200 || b["private"] != true {
		t.Fatalf("private binding: %d %v", c, b)
	}
	a, _ := e.svc.Ctl.Get(context.Background(), "b-1")
	bl, _ := e.svc.Ctl.GetBuild(context.Background(), "b-1")
	repo, _ := e.svc.Policy.Repo("app-a")
	if p := e.svc.proposal(a, bl, repo, nil); !p.Private {
		t.Fatalf("private proposal %+v", p)
	}
	repo.Private = false
	if p := e.svc.proposal(a, bl, repo, nil); p.Private {
		t.Fatal("public proposal marked private")
	}
	j, _ := json.Marshal(e.svc.proposal(a, bl, repo, nil))
	if strings.Contains(string(j), "private") {
		t.Fatalf("public proposal carries the field (an older broker refuses unknown fields): %s", j)
	}
}

// X-1, X-2: a repository's own verification commands replace its
// toolchain's defaults.
func TestRepoDefaultVerify(t *testing.T) {
	if got := defaultVerify(policy.Repo{Toolchain: "node"}); len(got) == 0 || got[0] != "npm ci" {
		t.Fatalf("node defaults %v", got)
	}
	if got := defaultVerify(policy.Repo{Toolchain: "python"}); len(got) == 0 || got[0] != "python -m venv "+PythonVenv {
		t.Fatalf("python defaults %v", got)
	}
	own := []string{"python tests/run_all.py"}
	if got := defaultVerify(policy.Repo{Toolchain: "python", Verify: own}); len(got) != 1 || got[0] != own[0] {
		t.Fatalf("repo's own %v", got)
	}
	for _, tc := range policy.Toolchains {
		if len(DefaultVerify[tc]) == 0 {
			t.Errorf("toolchain %s has no default verification", tc)
		}
	}
}

// Asking for changes on a completed build's pull request (ADR-0014
// amendment, 2026-12-17): a follow-up build on the same branch, with the
// same repository, criteria and checks; one live build per branch; the
// verified follow-up is proposed from that branch, so the open pull
// request is the one it updates.
func TestRequestChanges(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	h := e.ownerHdr()
	verifiedBuild(t, e, "b-1")
	ask := func(of, body string) (int, map[string]any) {
		return e.do(e.owner, req{"POST", "/api/assignments/" + of + "/changes", body, h})
	}
	const changes = `{"id":"b-1c","changes":"Make the lint pass.","budget_usd":3}`
	if c, b := ask("b-1", changes); c != 409 {
		t.Fatalf("changes before the pull request: %d %v", c, b)
	}
	fp := &fakeProposer{}
	e.svc.Propose = fp
	e.svc.ProposeBuilds(ctx)
	for name, body := range map[string]string{
		"no text":    `{"id":"b-1c","changes":"  ","budget_usd":3}`,
		"no budget":  `{"id":"b-1c","changes":"x","budget_usd":0}`,
		"bad id":     `{"id":"B 1","changes":"x","budget_usd":3}`,
		"over limit": `{"id":"b-1c","changes":"x","budget_usd":101}`,
	} {
		if c, b := ask("b-1", body); c != 400 {
			t.Errorf("%s: %d %v", name, c, b)
		}
	}
	if c, _ := ask("nope", changes); c != 404 {
		t.Fatal("unknown build:", c)
	}
	c, b := ask("b-1", changes)
	if c != 201 || b["branch"] != "familiar/b-1" {
		t.Fatalf("changes: %d %v", c, b)
	}
	fb, err := e.svc.Ctl.GetBuild(ctx, "b-1c")
	if err != nil || fb.Branch != "familiar/b-1" || fb.Follows != "b-1" || fb.Repo != "app-a" || fb.Criteria != "GET /station/x returns 404" ||
		strings.Join(fb.Verify, ",") != "go test ./..." || fb.PRURL != "" {
		t.Fatalf("follow-up build %+v %v", fb, err)
	}
	a, _ := e.svc.Ctl.Get(ctx, "b-1c")
	if a.State != "queued" || a.BudgetUSD != 3 || !strings.Contains(a.Objective, "Make the lint pass.") ||
		!strings.Contains(a.Objective, "https://github.example/pull/3") || !strings.HasSuffix(a.Objective, "return 404 for unknown stations") {
		t.Fatalf("follow-up %+v", a)
	}
	if c, _ := ask("b-1", strings.Replace(changes, "b-1c", "b-1d", 1)); c != 409 {
		t.Fatal("a second live build on the branch:", c)
	}
	// It pushes to the branch it follows.
	toks := e.startBoth(t, "b-1c", "tmpl-reasoning")
	body, _ := json.Marshal(map[string]string{"token": toks.Broker})
	if c, b := e.do(e.svc.BrokerHandler(), req{"POST", "/b/build", string(body), map[string]string{"Authorization": "Bearer " + forgeKey}}); c != 200 || b["push_branch"] != "familiar/b-1" {
		t.Fatalf("binding: %d %v", c, b)
	}
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	commit := strings.Repeat("f", 40)
	_, _ = e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + commit + `"}`, wh})
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh})
	if err := e.svc.Ctl.VerifyDone(ctx, "b-1c", commit, true, "ok", "v"); err != nil {
		t.Fatal(err)
	}
	e.svc.ProposeBuilds(ctx)
	if p := fp.got[len(fp.got)-1]; p.Branch != "familiar/b-1" || p.Commit != commit {
		t.Fatalf("proposal %+v", p)
	}
	if a, _ := e.svc.Ctl.Get(ctx, "b-1c"); a.State != "completed" {
		t.Fatalf("follow-up after: %s", a.State)
	}
	// A follow-up of the follow-up keeps the first objective, not a nest of them.
	if c, b := ask("b-1c", strings.Replace(changes, "b-1c", "b-1e", 1)); c != 201 {
		t.Fatalf("second round: %d %v", c, b)
	}
	a, _ = e.svc.Ctl.Get(ctx, "b-1e")
	if strings.Count(a.Objective, "The original objective:") != 1 || !strings.HasSuffix(a.Objective, "return 404 for unknown stations") {
		t.Fatalf("second round objective %q", a.Objective)
	}
}

// A repository with a maintainer's sign-off: its pull requests end with
// that sign-off as their last paragraph (the squash-merge message), and
// one without names none (ADR-0014 amendment, 2026-12-17).
func TestProposalSignOff(t *testing.T) {
	e := newEnv(t)
	a := controller.Assignment{ID: "b-1", Objective: "Add X."}
	b := controller.Build{BuildSpec: controller.BuildSpec{Criteria: "x", Verify: []string{"go test ./..."}}, Candidate: strings.Repeat("a", 40)}
	p := e.svc.proposal(a, b, policy.Repo{Upstream: "github:example/app-a", SignOff: "Pat Maintainer <pat@example.com>"}, nil)
	paras := strings.Split(strings.TrimSpace(p.Body), "\n\n")
	if last := paras[len(paras)-1]; last != "Signed-off-by: Pat Maintainer <pat@example.com>" {
		t.Fatalf("last paragraph %q", last)
	}
	if p := e.svc.proposal(a, b, policy.Repo{Upstream: "github:example/app-a"}, nil); strings.Contains(p.Body, "Signed-off-by") {
		t.Fatal("a sign-off nobody configured")
	}
}

// A Gitea repository (a deploy repository) is never read in a conversation:
// GIDEON is told so, with the reason (2026-12-20).
func TestGiteaRepoNotReadableHere(t *testing.T) {
	e := newEnv(t)
	ok, why := e.svc.readableHere(controller.Assignment{}, workerCtx{}, projectRepo{ID: "app-a-deploy", Upstream: "gitea:apps/app-a-deploy"})
	if ok || !strings.Contains(why, "not on GitHub") {
		t.Fatalf("readable %t, %q", ok, why)
	}
}

// A build may not carry a placeholder (2026-12-20); ordinary text that
// mentions placeholders, or HTML, is fine.
func TestPlaceholderIn(t *testing.T) {
	for text, want := range map[string]bool{
		"port: <websecure container port>":                                      true,
		"If the objective still has the placeholder AUTHELIA_ISSUER_URL, stop.": true,
		"Issuer: TBD": true,
		"Replace the placeholder with the real host.":                    true,
		"Show placeholder text in the emoji field: 'Or type any emoji'.": false,
		"Render <div class=card> for each board.":                        false,
		"Set WISHBONE_OIDC_ISSUER to https://auth.example.org.":          false,
	} {
		if (placeholderIn(text) != "") != want {
			t.Errorf("%q: placeholder %t", text, !want)
		}
	}
}
