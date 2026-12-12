// SPDX-License-Identifier: Apache-2.0

// Package parity runs the same E-02 cases against both condition backends
// (pred and CEL) to show the backend is separate from authorization
// semantics. Representative v3 policies are in ../scenarios.
package parity

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/spikes/e02-policy/celcond"
	"github.com/runlevel-six/familiar/spikes/e02-policy/policy"
	"github.com/runlevel-six/familiar/spikes/e02-policy/pred"
)

type ruleSrc struct {
	id, effect, cel, pred string
	actions               []string
}

var rules = []ruleSrc{
	{"deny-protected", "deny", `has(resource.protected) && resource.protected == true`,
		`{"all":[{"exists":"resource.protected"},{"eq":{"path":"resource.protected","value":true}}]}`, []string{"*"}},
	{"deny-secret-values", "deny", `resource.kind == "Secret"`,
		`{"eq":{"path":"resource.kind","value":"Secret"}}`, []string{"k8s.read"}},
	{"pr-create-private", "allow", `resource.visibility == "private"`,
		`{"eq":{"path":"resource.visibility","value":"private"}}`, []string{"forge.pull_request.create"}},
	{"pr-merge-needs-approval", "require_approval", `verification.status == "passed" && verification.artifact_digest == artifact.digest`,
		`{"all":[{"eq":{"path":"verification.status","value":"passed"}},{"eq":{"path":"verification.artifact_digest","to":"artifact.digest"}}]}`,
		[]string{"forge.pull_request.merge"}},
	{"k8s-read-scoped", "allow", `resource.namespace in assignment.namespaces`,
		`{"in":{"path":"resource.namespace","set":"assignment.namespaces"}}`, []string{"k8s.read"}},
	{"sandbox-start", "allow", ``, ``, []string{"sandbox.start"}},
	{"research", "allow", ``, ``, []string{"research.search"}},
	{"skill-run", "allow", ``, ``, []string{"skill.run"}},
}

func doc(backend, version string) []byte {
	d := map[string]any{
		"version":             version,
		"heavy_actions":       []string{"sandbox.start"},
		"resource_attributes": map[string]string{"kind": "string", "namespace": "string", "visibility": "string", "protected": "bool"},
		"templates":           []map[string]any{{"id": "tmpl-general", "actions": []string{"*"}}, {"id": "tmpl-readonly", "actions": []string{"k8s.read"}}},
		"grants": []map[string]any{
			{"id": "g-dev", "project": "proj-a", "responsibility": "*", "authority": "A2",
				"actions": []string{"k8s.read", "forge.pull_request.*", "sandbox.start", "research.search", "skill.run"}, "resources": []string{"*"}},
			{"id": "g-expired", "project": "proj-a", "responsibility": "*", "authority": "A3",
				"actions": []string{"forge.repository.archive"}, "resources": []string{"*"}, "expires_at": "2020-01-01T00:00:00Z"},
			{"id": "g-suspended", "project": "proj-a", "responsibility": "*", "authority": "A3",
				"actions": []string{"forge.release.create"}, "resources": []string{"*"}, "suspended": true},
		},
		"destinations": []map[string]any{{"id": "public-search", "kind": "search", "max_class": "internal-shareable", "enabled": true}},
		"skills":       []map[string]any{{"id": "report", "digest": "sha256:aa", "capabilities": []string{"skill.run"}}},
	}
	var rs []map[string]any
	for _, r := range rules {
		m := map[string]any{"id": r.id, "actions": r.actions, "effect": r.effect}
		if backend == "cel" && r.cel != "" {
			m["when"] = r.cel
		}
		if backend == "pred" && r.pred != "" {
			m["when"] = json.RawMessage(r.pred)
		}
		rs = append(rs, m)
	}
	d["rules"] = rs
	b, err := json.Marshal(d)
	if err != nil {
		panic(err)
	}
	return b
}

func engines(t testing.TB, mode policy.ReloadMode) map[string]*policy.Engine {
	cb, err := celcond.New(10_000)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*policy.Engine{
		"cel":  policy.NewEngine(cb, mode),
		"pred": policy.NewEngine(pred.New(), mode),
	}
	for name, e := range out {
		if err := e.Load(doc(name, "p1")); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	return out
}

func base(action string, res map[string]any) *policy.Request {
	return &policy.Request{
		Principal:   policy.Principal{ExecutionID: "exec-1", ProjectID: "proj-a", Authenticated: true},
		Assignment:  policy.Assignment{ID: "asg-1", Actions: []string{"*"}, Resources: []string{"*"}, Namespaces: []string{"app-a"}},
		TemplateID:  "tmpl-general",
		Action:      action,
		Resource:    res,
		Environment: policy.Environment{Admission: "normal"},
	}
}

func mergeReq(digest string) *policy.Request {
	r := base("forge.pull_request.merge", map[string]any{"id": "repo:a"})
	r.Artifact = &policy.Artifact{Digest: digest}
	r.Verification = &policy.Verification{Status: "passed", ArtifactDigest: digest}
	return r
}

func read(ns string) *policy.Request {
	return base("k8s.read", map[string]any{"id": "k8s:" + ns + "/Pod/p", "kind": "Pod", "namespace": ns})
}

func TestCases(t *testing.T) {
	now := time.Now()
	type tc struct {
		name   string
		req    func(version string) *policy.Request
		want   policy.Outcome
		reason string // substring
	}
	approve := func(r *policy.Request, version string, mut func(*policy.Approval)) *policy.Request {
		a := &policy.Approval{ID: "apr-1", Fingerprint: policy.Fingerprint(r, version), PolicyVersion: version,
			Approver: "owner", ExpiresAt: now.Add(time.Hour)}
		if mut != nil {
			mut(a)
		}
		r.Approval = a
		return r
	}
	simple := func(f func() *policy.Request) func(string) *policy.Request {
		return func(string) *policy.Request { return f() }
	}
	cases := []tc{
		// baseline (first E-02 run)
		{"scoped read allowed", simple(func() *policy.Request { return read("app-a") }), policy.Allow, ""},
		{"out-of-scope namespace: no rule allows", simple(func() *policy.Request { return read("app-b") }), policy.Deny, "no rule allows"},
		{"secret value denied even in scope", simple(func() *policy.Request {
			return base("k8s.read", map[string]any{"id": "k8s:app-a/Secret/s", "kind": "Secret", "namespace": "app-a"})
		}), policy.Deny, "denied by rule"},
		{"protected resource denied though an allow matches", simple(func() *policy.Request {
			return base("k8s.read", map[string]any{"id": "k8s:app-a/Pod/p", "kind": "Pod", "namespace": "app-a", "protected": true})
		}), policy.Deny, "denied by rule"},
		{"unknown action: no grant", simple(func() *policy.Request {
			return base("forge.repository.delete", map[string]any{"id": "repo:a"})
		}), policy.Deny, "no grant"},
		{"unauthenticated", simple(func() *policy.Request { r := read("app-a"); r.Principal.Authenticated = false; return r }), policy.Deny, "unauthenticated"},
		{"missing project", simple(func() *policy.Request { r := read("app-a"); r.Principal.ProjectID = ""; return r }), policy.Deny, "invalid request"},
		{"missing resource id", simple(func() *policy.Request {
			return base("k8s.read", map[string]any{"kind": "Pod", "namespace": "app-a"})
		}), policy.Deny, "canonical resource id"},
		{"missing attribute in a deny rule denies", simple(func() *policy.Request {
			return base("k8s.read", map[string]any{"id": "k8s:app-a/x", "namespace": "app-a"})
		}), policy.Deny, "condition error"},
		{"private PR allowed", simple(func() *policy.Request {
			return base("forge.pull_request.create", map[string]any{"id": "repo:a", "visibility": "private"})
		}), policy.Allow, ""},
		{"public PR not covered", simple(func() *policy.Request {
			return base("forge.pull_request.create", map[string]any{"id": "repo:a", "visibility": "public"})
		}), policy.Deny, "no rule allows"},
		{"merge without approval", func(string) *policy.Request { return mergeReq("sha256:aaa") }, policy.RequireApproval, "no approval"},
		{"merge with bound approval", func(v string) *policy.Request { r := mergeReq("sha256:aaa"); return approve(r, v, nil) }, policy.Allow, "approved by owner"},
		{"changed digest invalidates approval", func(v string) *policy.Request {
			r := mergeReq("sha256:bbb")
			r.Approval = approve(mergeReq("sha256:aaa"), v, nil).Approval
			return r
		}, policy.RequireApproval, "different effect"},
		{"expired approval", func(v string) *policy.Request {
			return approve(mergeReq("sha256:aaa"), v, func(a *policy.Approval) { a.ExpiresAt = now.Add(-time.Second) })
		}, policy.RequireApproval, "expired"},
		{"revoked approval", func(v string) *policy.Request {
			return approve(mergeReq("sha256:aaa"), v, func(a *policy.Approval) { a.Revoked = true })
		}, policy.RequireApproval, "revoked"},
		{"approval under another policy version", func(v string) *policy.Request {
			return approve(mergeReq("sha256:aaa"), v, func(a *policy.Approval) { a.PolicyVersion = "p0@000000000000" })
		}, policy.RequireApproval, "another policy version"},
		{"approval for another project's identical effect", func(v string) *policy.Request {
			other := mergeReq("sha256:aaa")
			other.Principal.ProjectID = "proj-b"
			r := mergeReq("sha256:aaa")
			r.Approval = approve(other, v, nil).Approval
			return r
		}, policy.RequireApproval, "different effect"},
		{"failed verification: no rule matches", simple(func() *policy.Request {
			r := mergeReq("sha256:aaa")
			r.Verification.Status = "failed"
			return r
		}), policy.Deny, "no rule allows"},
		{"heavy work deferred under pressure", simple(func() *policy.Request {
			r := base("sandbox.start", map[string]any{"id": "sandbox:builder"})
			r.Environment.Admission = "pressure"
			return r
		}), policy.Defer, "pressure"},
		{"heavy work deferred when admission unknown", simple(func() *policy.Request {
			r := base("sandbox.start", map[string]any{"id": "sandbox:builder"})
			r.Environment.Admission = ""
			return r
		}), policy.Defer, "unknown"},
		{"heavy work allowed when normal", simple(func() *policy.Request {
			return base("sandbox.start", map[string]any{"id": "sandbox:builder"})
		}), policy.Allow, ""},
		// engine semantics added with OD-2 (backend-independent)
		{"unknown template", simple(func() *policy.Request { r := read("app-a"); r.TemplateID = "tmpl-x"; return r }), policy.Deny, "unknown execution template"},
		{"no template", simple(func() *policy.Request { r := read("app-a"); r.TemplateID = ""; return r }), policy.Deny, "no execution template"},
		{"action outside template", simple(func() *policy.Request {
			r := mergeReq("sha256:aaa")
			r.TemplateID = "tmpl-readonly"
			return r
		}), policy.Deny, "outside execution template"},
		{"outside assignment scope", simple(func() *policy.Request {
			r := read("app-a")
			r.Assignment.Resources = []string{"k8s:app-b/*"}
			return r
		}), policy.Deny, "outside assignment scope"},
		{"empty assignment scope", simple(func() *policy.Request { r := read("app-a"); r.Assignment.Actions = nil; return r }), policy.Deny, "outside assignment scope"},
		{"other project has no grant", simple(func() *policy.Request { r := read("app-a"); r.Principal.ProjectID = "proj-b"; return r }), policy.Deny, "no grant"},
		{"expired grant", simple(func() *policy.Request {
			return base("forge.repository.archive", map[string]any{"id": "repo:a"})
		}), policy.Deny, "no grant"},
		{"suspended grant", simple(func() *policy.Request {
			return base("forge.release.create", map[string]any{"id": "repo:a"})
		}), policy.Deny, "no grant"},
		{"undeclared resource attribute refused", simple(func() *policy.Request {
			r := read("app-a")
			r.Resource["owner_says_ok"] = true
			return r
		}), policy.Deny, "undeclared attribute"},
		{"attribute of the wrong type refused", simple(func() *policy.Request {
			r := read("app-a")
			r.Resource["protected"] = "no"
			return r
		}), policy.Deny, "not a bool"},
		{"shareable context to public search", simple(func() *policy.Request {
			r := base("research.search", map[string]any{"id": "query:1"})
			r.DestinationID, r.ContextClass = "public-search", "internal-shareable"
			return r
		}), policy.Allow, ""},
		{"private context to public search", simple(func() *policy.Request {
			r := base("research.search", map[string]any{"id": "query:1"})
			r.DestinationID, r.ContextClass = "public-search", "internal-private"
			return r
		}), policy.Deny, "exceeds destination"},
		{"unlabelled context counts as restricted", simple(func() *policy.Request {
			r := base("research.search", map[string]any{"id": "query:1"})
			r.DestinationID = "public-search"
			return r
		}), policy.Deny, "restricted exceeds"},
		{"unknown destination", simple(func() *policy.Request {
			r := base("research.search", map[string]any{"id": "query:1"})
			r.DestinationID, r.ContextClass = "pastebin", "public"
			return r
		}), policy.Deny, "destination not approved"},
		{"approved skill version", simple(func() *policy.Request {
			r := base("skill.run", map[string]any{"id": "skill:report"})
			r.Skill = &policy.SkillRef{ID: "report", Digest: "sha256:aa"}
			return r
		}), policy.Allow, ""},
		{"unapproved skill version", simple(func() *policy.Request {
			r := base("skill.run", map[string]any{"id": "skill:report"})
			r.Skill = &policy.SkillRef{ID: "report", Digest: "sha256:bb"}
			return r
		}), policy.Deny, "not approved"},
		{"skill can't widen to actions it doesn't declare", simple(func() *policy.Request {
			r := read("app-a")
			r.Skill = &policy.SkillRef{ID: "report", Digest: "sha256:aa"}
			return r
		}), policy.Deny, "outside skill capabilities"},
	}
	for name, e := range engines(t, policy.FailClosed) {
		v := e.Version()
		if !strings.HasPrefix(v, "p1@") {
			t.Fatalf("%s version %q", name, v)
		}
		for _, c := range cases {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				d := e.Evaluate(c.req(v))
				if d.Outcome != c.want || !strings.Contains(d.Reason, c.reason) {
					t.Fatalf("got %s (%s, rule %s, grant %s), want %s (%q)", d.Outcome, d.Reason, d.Rule, d.Grant, c.want, c.reason)
				}
				if d.PolicyVersion != v {
					t.Fatalf("policy version %q", d.PolicyVersion)
				}
			})
		}
	}
}

// Two engines (two brokers) that load the same document report the same
// version; any content change, even with the same declared version, differs.
func TestVersionIsContentBound(t *testing.T) {
	a, b := policy.NewEngine(pred.New(), policy.FailClosed), policy.NewEngine(pred.New(), policy.FailClosed)
	src := doc("pred", "p1")
	if a.Load(src) != nil || b.Load(src) != nil || a.Version() != b.Version() {
		t.Fatal("same document, different versions")
	}
	changed := strings.Replace(string(src), `"A2"`, `"A3"`, 1)
	if err := b.Load([]byte(changed)); err != nil {
		t.Fatal(err)
	}
	if a.Version() == b.Version() {
		t.Fatal("content change kept the same version")
	}
}

func TestReload(t *testing.T) {
	bad := map[string]string{
		"cel":  `{"version":"p2","rules":[{"id":"r","actions":["k8s.read"],"effect":"allow","when":"resource.namespace +"}]}`,
		"pred": `{"version":"p2","rules":[{"id":"r","actions":["k8s.read"],"effect":"allow","when":{"no_such_primitive":{}}}]}`,
	}
	shared := []string{
		`{"version":"p2","rules":[{"id":"r","actions":["k8s.read"],"effect":"allow_all"}]}`,
		`{"version":"","rules":[]}`,
		`{"version":"p2","rules":[],"extra":1}`,
		`{"version":"p2","rules":[{"id":"r","actions":["a"],"effect":"allow"},{"id":"r","actions":["b"],"effect":"allow"}]}`,
		`{"version":"p2","grants":[{"id":"g","project":"p","responsibility":"*","authority":"A9","actions":["a"],"resources":["*"]}]}`,
		`{"version":"p2","destinations":[{"id":"d","kind":"model","max_class":"restricted","enabled":true}]}`,
		`{"version":"p2","templates":[{"id":"t","actions":["fo*o"]}]}`,
		`{"version":"p2"} {"version":"p3"}`,
	}
	for _, mode := range []policy.ReloadMode{policy.FailClosed, policy.KeepLastValid} {
		for name, e := range engines(t, mode) {
			for i, src := range append([]string{bad[name]}, shared...) {
				t.Run(fmt.Sprintf("%s/mode%d/%d", name, mode, i), func(t *testing.T) {
					if err := e.Load(doc(name, "p1")); err != nil {
						t.Fatal(err)
					}
					if err := e.Load([]byte(src)); err == nil {
						t.Fatal("invalid policy loaded")
					}
					d := e.Evaluate(read("app-a"))
					switch mode {
					case policy.FailClosed:
						if d.Outcome != policy.Deny || d.Reason != "no active policy" {
							t.Fatalf("fail-closed reload: %+v", d)
						}
					case policy.KeepLastValid:
						if d.Outcome != policy.Allow || !strings.HasPrefix(d.PolicyVersion, "p1@") {
							t.Fatalf("keep-last-valid reload: %+v", d)
						}
					}
				})
			}
		}
	}
}

func TestCELTypeChecks(t *testing.T) {
	cb, _ := celcond.New(10_000)
	for _, src := range []string{`"resource.namespace"`, `"undeclared_var == 'x'"`, `"action + 1 == 2"`, `"principal.project_id = 'x'"`, `{"eq":{}}`} {
		if _, err := cb.Compile(json.RawMessage(src), &policy.CompileEnv{}); err == nil {
			t.Errorf("compiled %s", src)
		}
	}
}

func TestCELCostLimitDenies(t *testing.T) {
	cb, _ := celcond.New(10_000)
	e := policy.NewEngine(cb, policy.FailClosed)
	d := map[string]any{}
	_ = json.Unmarshal(doc("cel", "p1"), &d)
	d["rules"] = []map[string]any{{"id": "quadratic", "actions": []string{"k8s.read"}, "effect": "allow",
		"when": "assignment.namespaces.all(a, assignment.namespaces.all(b, a != b || true))"}}
	src, _ := json.Marshal(d)
	if err := e.Load(src); err != nil {
		t.Fatal(err)
	}
	r := read("app-a")
	for i := range 1000 {
		r.Assignment.Namespaces = append(r.Assignment.Namespaces, fmt.Sprint("ns-", i))
	}
	got := e.Evaluate(r)
	if got.Outcome != policy.Deny || !strings.Contains(got.Reason, "cost") {
		t.Fatalf("got %+v", got)
	}
}

func BenchmarkEvaluate(b *testing.B) {
	for name, e := range engines(b, policy.FailClosed) {
		r := mergeReq("sha256:aaa")
		r.Approval = &policy.Approval{ID: "a", Fingerprint: policy.Fingerprint(r, e.Version()), PolicyVersion: e.Version(),
			Approver: "owner", ExpiresAt: time.Now().Add(time.Hour)}
		rd := read("app-a")
		b.Run(name+"/merge-approved", func(b *testing.B) {
			for b.Loop() {
				e.Evaluate(r)
			}
		})
		b.Run(name+"/scoped-read", func(b *testing.B) {
			for b.Loop() {
				e.Evaluate(rd)
			}
		})
	}
}
