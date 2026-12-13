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

// buildPolicy adds a public repository for project app-a.
func buildPolicy(t *testing.T, e *env) {
	t.Helper()
	raw, _ := os.ReadFile("../policy/testdata/v3-policy.json")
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
	if c != 200 || b["push_branch"] != "familiar/b-1" || b["upstream"] != "github:example/app-a" || b["commit"] != nil {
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
	raw, _ := os.ReadFile("../policy/testdata/v3-policy.json")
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
	for name, repos := range map[string][]map[string]any{
		"unknown project": {good("project", "nope")},
		"not github":      {good("upstream", "gitlab:example/app-a")},
		"url upstream":    {good("upstream", "https://github.com/example/app-a")},
		".git suffix":     {good("upstream", "github:example/app-a.git")},
		"ref branch":      {good("default_branch", "refs/heads/main")},
		"dotdot branch":   {good("default_branch", "a..b")},
		"toolchain":       {good("toolchain", "rust")},
		"class":           {good("context_class", "secret")},
		"duplicate id":    {good(), good("upstream", "github:example/other")},
		"same upstream":   {good(), good("id", "app-a2", "upstream", "github:Example/App-A")},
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

func (f *fakeProposer) Propose(_ context.Context, p Proposal) (string, error) {
	f.got = append(f.got, p)
	if f.err != nil {
		return "", f.err
	}
	return "https://github.example/pull/3", nil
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
