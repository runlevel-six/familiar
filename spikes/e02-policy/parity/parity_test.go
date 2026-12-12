// SPDX-License-Identifier: Apache-2.0

// Package parity runs the E-02 policy cases against both condition backends.
package parity

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/spikes/e02-policy/celcond"
	"github.com/runlevel-six/familiar/spikes/e02-policy/gocond"
	"github.com/runlevel-six/familiar/spikes/e02-policy/policy"
)

type ruleSrc struct {
	id, effect, cel, gopred string
	actions                []string
}

var rules = []ruleSrc{
	{"deny-protected", "deny", `has(resource.protected) && resource.protected == true`, "resource_protected", []string{"*"}},
	{"deny-secret-values", "deny", `resource.kind == "Secret"`, "secret_kind", []string{"k8s.read"}},
	{"pr-create-private", "allow", `resource.id in assignment.repositories && resource.visibility == "private"`, "repo_in_assignment_private", []string{"forge.pull_request.create"}},
	{"pr-merge-needs-approval", "require_approval", `verification.status == "passed" && verification.artifact_digest == artifact.digest`, "verified_same_digest", []string{"forge.pull_request.merge"}},
	{"k8s-read-scoped", "allow", `resource.namespace in assignment.namespaces`, "namespace_in_assignment", []string{"k8s.read"}},
	{"sandbox-start", "allow", ``, "", []string{"sandbox.start"}},
}

func doc(backend, version string) []byte {
	d := policy.Document{Version: version, Heavy: []string{"sandbox.start"}}
	for _, r := range rules {
		when := r.cel
		if backend == "go" {
			when = r.gopred
		}
		d.Rules = append(d.Rules, policy.RuleSpec{ID: r.id, Actions: r.actions, Effect: policy.Effect(r.effect), When: when})
	}
	b, _ := json.Marshal(d)
	return b
}

func engines(t testing.TB, mode policy.ReloadMode) map[string]*policy.Engine {
	cb, err := celcond.New(10_000)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*policy.Engine{
		"cel": policy.NewEngine(cb, mode),
		"go":  policy.NewEngine(gocond.New(), mode),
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
		Assignment:  policy.Assignment{ID: "asg-1", Repositories: []string{"repo-a"}, Namespaces: []string{"app-a"}},
		Action:      action,
		Resource:    res,
		Environment: policy.Environment{Admission: "normal"},
	}
}

func mergeReq(digest string) *policy.Request {
	r := base("forge.pull_request.merge", map[string]any{"id": "repo-a", "base_ref": "main"})
	r.Artifact = &policy.Artifact{Digest: digest}
	r.Verification = &policy.Verification{Status: "passed", ArtifactDigest: digest}
	return r
}

func TestCases(t *testing.T) {
	now := time.Now()
	approvalFor := func(r *policy.Request, version string, mut func(*policy.Approval)) *policy.Approval {
		a := &policy.Approval{ID: "apr-1", Fingerprint: policy.Fingerprint(r, version), PolicyVersion: version,
			Approver: "owner", ExpiresAt: now.Add(time.Hour)}
		if mut != nil {
			mut(a)
		}
		return a
	}
	type tc struct {
		name   string
		req    func() *policy.Request
		want   policy.Outcome
		reason string // substring
	}
	cases := []tc{
		{"scoped read allowed", func() *policy.Request {
			return base("k8s.read", map[string]any{"id": "pod-1", "kind": "Pod", "namespace": "app-a"})
		}, policy.Allow, ""},
		{"out-of-scope namespace denied (no match)", func() *policy.Request {
			return base("k8s.read", map[string]any{"id": "pod-2", "kind": "Pod", "namespace": "app-b"})
		}, policy.Deny, "no rule allows"},
		{"secret value denied even in scope (deny precedence)", func() *policy.Request {
			return base("k8s.read", map[string]any{"id": "s-1", "kind": "Secret", "namespace": "app-a"})
		}, policy.Deny, "denied by rule"},
		{"protected resource denied though an allow matches", func() *policy.Request {
			return base("k8s.read", map[string]any{"id": "pod-3", "kind": "Pod", "namespace": "app-a", "protected": true})
		}, policy.Deny, "denied by rule"},
		{"unknown action denied", func() *policy.Request {
			return base("forge.repository.delete", map[string]any{"id": "repo-a"})
		}, policy.Deny, "no rule allows"},
		{"unauthenticated denied", func() *policy.Request {
			r := base("k8s.read", map[string]any{"id": "pod-1", "kind": "Pod", "namespace": "app-a"})
			r.Principal.Authenticated = false
			return r
		}, policy.Deny, "unauthenticated"},
		{"missing project denied", func() *policy.Request {
			r := base("k8s.read", map[string]any{"id": "pod-1", "kind": "Pod", "namespace": "app-a"})
			r.Principal.ProjectID = ""
			return r
		}, policy.Deny, "invalid request"},
		{"missing resource id denied", func() *policy.Request {
			return base("k8s.read", map[string]any{"kind": "Pod", "namespace": "app-a"})
		}, policy.Deny, "canonical resource id"},
		{"missing attribute in a deny rule denies (fail closed)", func() *policy.Request {
			return base("k8s.read", map[string]any{"id": "x", "namespace": "app-a"}) // no kind
		}, policy.Deny, "condition error"},
		{"private PR allowed", func() *policy.Request {
			return base("forge.pull_request.create", map[string]any{"id": "repo-a", "visibility": "private"})
		}, policy.Allow, ""},
		{"public PR not covered (needs a release)", func() *policy.Request {
			return base("forge.pull_request.create", map[string]any{"id": "repo-a", "visibility": "public"})
		}, policy.Deny, "no rule allows"},
		{"merge without approval requires approval", func() *policy.Request {
			return mergeReq("sha256:aaa")
		}, policy.RequireApproval, "no approval"},
		{"merge with bound approval allowed", func() *policy.Request {
			r := mergeReq("sha256:aaa")
			r.Approval = approvalFor(r, "p1", nil)
			return r
		}, policy.Allow, "approved by owner"},
		{"changed digest invalidates approval", func() *policy.Request {
			old := mergeReq("sha256:aaa")
			r := mergeReq("sha256:bbb")
			r.Approval = approvalFor(old, "p1", nil)
			return r
		}, policy.RequireApproval, "different effect"},
		{"expired approval", func() *policy.Request {
			r := mergeReq("sha256:aaa")
			r.Approval = approvalFor(r, "p1", func(a *policy.Approval) { a.ExpiresAt = now.Add(-time.Second) })
			return r
		}, policy.RequireApproval, "expired"},
		{"revoked approval", func() *policy.Request {
			r := mergeReq("sha256:aaa")
			r.Approval = approvalFor(r, "p1", func(a *policy.Approval) { a.Revoked = true })
			return r
		}, policy.RequireApproval, "revoked"},
		{"approval under another policy version", func() *policy.Request {
			r := mergeReq("sha256:aaa")
			r.Approval = approvalFor(r, "p0", func(a *policy.Approval) { a.Fingerprint = policy.Fingerprint(r, "p1") })
			return r
		}, policy.RequireApproval, "another policy version"},
		{"approval for another project's identical effect", func() *policy.Request {
			other := mergeReq("sha256:aaa")
			other.Principal.ProjectID = "proj-b"
			r := mergeReq("sha256:aaa")
			r.Approval = approvalFor(other, "p1", nil)
			return r
		}, policy.RequireApproval, "different effect"},
		{"failed verification: no rule matches, denied", func() *policy.Request {
			r := mergeReq("sha256:aaa")
			r.Verification.Status = "failed"
			return r
		}, policy.Deny, "no rule allows"},
		{"heavy work deferred under pressure", func() *policy.Request {
			r := base("sandbox.start", map[string]any{"id": "tmpl-builder"})
			r.Environment.Admission = "pressure"
			return r
		}, policy.Defer, "pressure"},
		{"heavy work deferred when admission unknown", func() *policy.Request {
			r := base("sandbox.start", map[string]any{"id": "tmpl-builder"})
			r.Environment.Admission = ""
			return r
		}, policy.Defer, "missing"},
		{"heavy work allowed when normal", func() *policy.Request {
			return base("sandbox.start", map[string]any{"id": "tmpl-builder"})
		}, policy.Allow, ""},
	}
	for name, e := range engines(t, policy.FailClosed) {
		for _, c := range cases {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				d := e.Evaluate(c.req())
				if d.Outcome != c.want || !strings.Contains(d.Reason, c.reason) {
					t.Fatalf("got %s (%s, rule %s), want %s (%q)", d.Outcome, d.Reason, d.Rule, c.want, c.reason)
				}
				if d.PolicyVersion != "p1" {
					t.Fatalf("policy version %q", d.PolicyVersion)
				}
			})
		}
	}
}

func TestReload(t *testing.T) {
	read := base("k8s.read", map[string]any{"id": "pod-1", "kind": "Pod", "namespace": "app-a"})
	bad := map[string]string{
		"cel": `{"version":"p2","rules":[{"id":"r","actions":["k8s.read"],"effect":"allow","when":"resource.namespace +"}]}`,
		"go":  `{"version":"p2","rules":[{"id":"r","actions":["k8s.read"],"effect":"allow","when":"no_such_predicate"}]}`,
	}
	shared := []string{
		`{"version":"p2","rules":[{"id":"r","actions":["k8s.read"],"effect":"allow_all","when":""}]}`, // unknown effect
		`{"version":"","rules":[]}`,             // no version
		`{"version":"p2","rules":[],"extra":1}`, // unknown field
		`{"version":"p2","rules":[{"id":"r","actions":["a"],"effect":"allow"},{"id":"r","actions":["b"],"effect":"allow"}]}`,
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
					d := e.Evaluate(read)
					switch mode {
					case policy.FailClosed:
						if d.Outcome != policy.Deny || d.Reason != "no active policy" {
							t.Fatalf("fail-closed reload: %+v", d)
						}
					case policy.KeepLastValid:
						if d.Outcome != policy.Allow || d.PolicyVersion != "p1" {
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
	for _, src := range []string{
		`resource.namespace`,         // not bool
		`undeclared_var == "x"`,      // unknown variable
		`action + 1 == 2`,            // string + int
		`principal.project_id = "x"`, // syntax
	} {
		if _, err := cb.Compile(src); err == nil {
			t.Errorf("compiled %q", src)
		}
	}
}

func TestCELCostLimitDenies(t *testing.T) {
	cb, _ := celcond.New(10_000)
	e := policy.NewEngine(cb, policy.FailClosed)
	src := `{"version":"p1","rules":[{"id":"quadratic","actions":["k8s.read"],"effect":"allow",
	  "when":"assignment.repositories.all(a, assignment.repositories.all(b, a != b || true))"}]}`
	if err := e.Load([]byte(src)); err != nil {
		t.Fatal(err)
	}
	r := base("k8s.read", map[string]any{"id": "x"})
	for i := range 1000 {
		r.Assignment.Repositories = append(r.Assignment.Repositories, fmt.Sprint("repo-", i))
	}
	d := e.Evaluate(r)
	if d.Outcome != policy.Deny || !strings.Contains(d.Reason, "cost") {
		t.Fatalf("got %+v", d)
	}
}

func BenchmarkEvaluate(b *testing.B) {
	for name, e := range engines(b, policy.FailClosed) {
		r := mergeReq("sha256:aaa")
		r.Approval = &policy.Approval{ID: "a", Fingerprint: policy.Fingerprint(r, "p1"), PolicyVersion: "p1",
			Approver: "owner", ExpiresAt: time.Now().Add(time.Hour)}
		read := base("k8s.read", map[string]any{"id": "pod-1", "kind": "Pod", "namespace": "app-a"})
		b.Run(name+"/merge-approved", func(b *testing.B) {
			for b.Loop() {
				e.Evaluate(r)
			}
		})
		b.Run(name+"/scoped-read", func(b *testing.B) {
			for b.Loop() {
				e.Evaluate(read)
			}
		})
	}
}
