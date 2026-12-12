// SPDX-License-Identifier: Apache-2.0

// Package scenarios exercises representative v3 policies (OD-2 requirement 8)
// with the pred backend. Every "change" in these tests edits only the JSON
// policy document and reloads it into the same compiled engine: no Go code,
// predicate or image changes. The fixture is testdata/v3-policy.json.
package pred_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
)

type doc = map[string]any

func load(t *testing.T) doc {
	t.Helper()
	b, err := os.ReadFile("../testdata/v3-policy.json")
	if err != nil {
		t.Fatal(err)
	}
	var d doc
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// engine loads the fixture after applying config edits.
func engine(t *testing.T, edits ...func(doc)) *policy.Engine {
	t.Helper()
	d := load(t)
	for _, e := range edits {
		e(d)
	}
	b, _ := json.Marshal(d)
	e := policy.NewEngine(pred.New(), policy.FailClosed)
	if err := e.Load(b); err != nil {
		t.Fatalf("load: %v", err)
	}
	return e
}

func find(d doc, list, id string) map[string]any {
	for _, x := range d[list].([]any) {
		m := x.(map[string]any)
		if m["id"] == id {
			return m
		}
	}
	panic(list + "/" + id)
}

func set(list, id, key string, v any) func(doc) {
	return func(d doc) { find(d, list, id)[key] = v }
}

func data(path string, v any) func(doc) {
	return func(d doc) {
		m := d["data"].(map[string]any)
		parts := strings.Split(path, ".")
		for _, p := range parts[:len(parts)-1] {
			m = m[p].(map[string]any)
		}
		m[parts[len(parts)-1]] = v
	}
}

func appendTo(list string, v map[string]any) func(doc) {
	return func(d doc) { d[list] = append(d[list].([]any), v) }
}

func check(t *testing.T, e *policy.Engine, r *policy.Request, want policy.Outcome, reason string) {
	t.Helper()
	d := e.Evaluate(r)
	if d.Outcome != want || !strings.Contains(d.Reason, reason) {
		t.Fatalf("got %s (%s; rule %s; grant %s), want %s (%q)", d.Outcome, d.Reason, d.Rule, d.Grant, want, reason)
	}
}

func f(v float64) *float64 { return &v }

func req(project, responsibility, tmpl, action string, res map[string]any) *policy.Request {
	return &policy.Request{
		Principal:   policy.Principal{ExecutionID: "exec-1", ProjectID: project, Authenticated: true},
		Assignment:  policy.Assignment{ID: "asg-1", ResponsibilityID: responsibility, Actions: []string{"*"}, Resources: []string{"*"}},
		TemplateID:  tmpl,
		Action:      action,
		Resource:    res,
		Environment: policy.Environment{Admission: "normal", MemoryRequestedFrac: f(0.80), MemoryUsedFrac: f(0.60), MetricsAgeSeconds: f(30)},
	}
}

// --- autonomous dependency maintenance ---

func depMerge(paths ...string) *policy.Request {
	p := make([]any, len(paths))
	for i, s := range paths {
		p[i] = s
	}
	r := req("app-a", "dependency-maintenance", "tmpl-builder", "forge.pull_request.merge",
		map[string]any{"id": "repo:app-a", "criticality": "low", "changed_paths": p})
	r.Artifact = &policy.Artifact{Digest: "sha256:abc"}
	r.Verification = &policy.Verification{Status: "passed", ArtifactDigest: "sha256:abc"}
	return r
}

func TestDependencyMaintenance(t *testing.T) {
	a2 := engine(t)
	check(t, a2, depMerge("go.mod", "go.sum"), policy.RequireApproval, "no approval")

	// Promotion to A3 is a grant edit.
	a3 := engine(t, set("grants", "g-deps-app-a", "authority", "A3"))
	check(t, a3, depMerge("go.mod", "go.sum"), policy.Allow, "allowed by rule")
	check(t, a3, depMerge("svc/go.sum"), policy.Allow, "") // base-name match for patterns without "/"
	check(t, a3, depMerge("go.sum", "main.go"), policy.RequireApproval, "")
	check(t, a3, depMerge(), policy.RequireApproval, "") // empty change vouches for nothing

	high := depMerge("go.sum")
	high.Resource["criticality"] = "high"
	check(t, a3, high, policy.RequireApproval, "")

	failed := depMerge("go.sum")
	failed.Verification.Status = "failed"
	check(t, a3, failed, policy.Deny, "denied by rule")
	other := depMerge("go.sum")
	other.Verification.ArtifactDigest = "sha256:other"
	check(t, a3, other, policy.Deny, "denied by rule")
	none := depMerge("go.sum")
	none.Verification = nil
	check(t, a3, none, policy.Deny, "denied by rule")

	// A new ecosystem's lock file is a data edit.
	check(t, a3, depMerge("Cargo.lock"), policy.RequireApproval, "")
	cargo := engine(t, set("grants", "g-deps-app-a", "authority", "A3"),
		data("dependency_files", []any{"go.mod", "go.sum", "Cargo.toml", "Cargo.lock"}))
	check(t, cargo, depMerge("Cargo.lock"), policy.Allow, "")

	// Safety suspension is a grant edit; another repository needs a grant.
	sus := engine(t, set("grants", "g-deps-app-a", "authority", "A3"), set("grants", "g-deps-app-a", "suspended", true))
	check(t, sus, depMerge("go.sum"), policy.Deny, "no grant")
	elsewhere := depMerge("go.sum")
	elsewhere.Resource["id"] = "repo:app-b"
	check(t, a3, elsewhere, policy.Deny, "no grant")

	// Adding a project is a grant edit.
	appB := engine(t, appendTo("grants", map[string]any{"id": "g-deps-app-b", "project": "app-b",
		"responsibility": "dependency-maintenance", "authority": "A2",
		"actions": []any{"forge.pull_request.merge"}, "resources": []any{"repo:app-b"}}))
	rb := depMerge("go.sum")
	rb.Principal.ProjectID, rb.Resource["id"] = "app-b", "repo:app-b"
	check(t, appB, rb, policy.RequireApproval, "")
}

// --- progressive delegation: one grant field moves A0 → A3 ---

func TestProgressiveDelegation(t *testing.T) {
	want := map[string]policy.Outcome{"A0": policy.Deny, "A1": policy.Deny, "A2": policy.RequireApproval, "A3": policy.Allow}
	for auth, out := range want {
		e := engine(t, set("grants", "g-deps-app-a", "authority", auth))
		check(t, e, depMerge("go.sum"), out, "")
	}
	// Preparing a PR needs A1 or above; which authorities may prepare is data.
	create := req("app-a", "dependency-maintenance", "tmpl-builder", "forge.pull_request.create", map[string]any{"id": "repo:app-a"})
	check(t, engine(t, set("grants", "g-deps-app-a", "authority", "A0")), create, policy.Deny, "no rule allows")
	check(t, engine(t, set("grants", "g-deps-app-a", "authority", "A1")), create, policy.Allow, "")
	// Requiring approval for A3 merges too is a data edit (owner tightens).
	tight := engine(t, set("grants", "g-deps-app-a", "authority", "A3"), data("approval_authorities", []any{"A2", "A3"}),
		func(d doc) {
			find(d, "rules", "merge-supervised")["when"] = map[string]any{"in": map[string]any{"path": "grant.authority", "set": "data.approval_authorities"}}
		})
	check(t, tight, depMerge("go.sum"), policy.RequireApproval, "")
	// A task-scoped grant that expired no longer counts.
	exp := engine(t, set("grants", "g-deps-app-a", "authority", "A3"),
		set("grants", "g-deps-app-a", "expires_at", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)))
	check(t, exp, depMerge("go.sum"), policy.Deny, "no grant")
}

// --- resource right-sizing ---

func rsPR(action string, ns string, delta float64) *policy.Request {
	return req("site", "right-sizing", "tmpl-investigation", action,
		map[string]any{"id": "deploy:" + ns + "/web", "namespace": ns, "memory_request_delta_frac": delta})
}

func TestRightSizing(t *testing.T) {
	a1 := engine(t)
	check(t, a1, rsPR("gitops.pull_request.create", "app-a", -0.20), policy.Allow, "")
	check(t, a1, rsPR("gitops.pull_request.create", "app-a", -0.40), policy.Deny, "denied by rule")
	check(t, a1, rsPR("gitops.pull_request.create", "app-a", 0.50), policy.Allow, "") // increases allowed
	check(t, a1, rsPR("gitops.pull_request.create", "app-a", 1.50), policy.Deny, "denied by rule")
	check(t, a1, rsPR("gitops.pull_request.create", "rook-ceph", -0.10), policy.Deny, "denied by rule")
	check(t, a1, rsPR("gitops.pull_request.merge", "app-a", -0.10), policy.Deny, "no rule allows") // A1: prepare only

	// Owner widens the step limit (grant parameter) and promotes to supervised execution.
	wider := engine(t, set("grants", "g-rightsize", "params", map[string]any{"max_step_down": 0.5, "max_step_up": 1.0}),
		set("grants", "g-rightsize", "authority", "A2"))
	check(t, wider, rsPR("gitops.pull_request.create", "app-a", -0.40), policy.Allow, "")
	check(t, wider, rsPR("gitops.pull_request.merge", "app-a", -0.40), policy.RequireApproval, "")

	// Protecting another namespace is a data edit.
	prot := engine(t, data("protected_namespaces", []any{"kube-system", "rook-ceph", "familiar-system", "app-a"}))
	check(t, prot, rsPR("gitops.pull_request.create", "app-a", -0.10), policy.Deny, "denied by rule")

	// Missing measurement denies (no recommendation on absent data).
	nodelta := req("site", "right-sizing", "tmpl-investigation", "gitops.pull_request.create",
		map[string]any{"id": "deploy:app-a/web", "namespace": "app-a"})
	check(t, a1, nodelta, policy.Deny, "condition error")

	// Reads: scoped and Secret values never.
	rd := req("site", "right-sizing", "tmpl-investigation", "metrics.query", map[string]any{"id": "prom:container_memory"})
	check(t, a1, rd, policy.Allow, "")
	sec := req("site", "right-sizing", "tmpl-investigation", "k8s.read", map[string]any{"id": "k8s:app-a/Secret/db", "kind": "Secret", "namespace": "app-a"})
	check(t, a1, sec, policy.Deny, "denied by rule")
	// The optimizer can't touch admission policy: no grant covers it, whatever the template.
	adm := req("site", "right-sizing", "tmpl-investigation", "gitops.pull_request.create",
		map[string]any{"id": "policy:admission", "memory_request_delta_frac": 0.0})
	check(t, a1, adm, policy.Deny, "no grant")
}

// --- destination-specific information handling ---

func transfer(action, dest, class string) *policy.Request {
	r := req("app-a", "design", "tmpl-reasoning", action, map[string]any{"id": "ctx:1"})
	r.DestinationID, r.ContextClass = dest, class
	return r
}

func TestDestinations(t *testing.T) {
	e := engine(t)
	check(t, e, transfer("research.search", "public-search", "public"), policy.Allow, "")
	check(t, e, transfer("research.search", "public-search", "internal-shareable"), policy.Allow, "")
	check(t, e, transfer("research.search", "public-search", "internal-private"), policy.Deny, "exceeds destination")
	check(t, e, transfer("model.invoke", "frontier-api", "internal-private"), policy.Allow, "")
	check(t, e, transfer("model.invoke", "frontier-api", "confidential"), policy.Deny, "exceeds destination")
	check(t, e, transfer("model.invoke", "local-model", "confidential"), policy.Allow, "")
	check(t, e, transfer("model.invoke", "local-model", "restricted"), policy.Deny, "exceeds destination")
	check(t, e, transfer("model.invoke", "frontier-api", ""), policy.Deny, "restricted exceeds")
	check(t, e, transfer("model.invoke", "push-notify", "public"), policy.Deny, "destination not approved")
	check(t, e, transfer("model.invoke", "other-provider", "public"), policy.Deny, "destination not approved")

	// The owner approves a provider for confidential data: a destination edit.
	conf := engine(t, set("destinations", "frontier-api", "max_class", "confidential"))
	check(t, conf, transfer("model.invoke", "frontier-api", "confidential"), policy.Allow, "")
	// Disabling a provider is a destination edit; no fallback to another.
	off := engine(t, set("destinations", "frontier-api", "enabled", false))
	check(t, off, transfer("model.invoke", "frontier-api", "public"), policy.Deny, "destination not approved")
	// Adding a provider is a destination edit.
	add := engine(t, appendTo("destinations", map[string]any{"id": "second-api", "kind": "model", "max_class": "internal-private", "enabled": true}))
	check(t, add, transfer("model.invoke", "second-api", "internal-private"), policy.Allow, "")
}

// --- skill execution ---

func skillRun(digest string) *policy.Request {
	r := req("site", "right-sizing", "tmpl-investigation", "skill.run", map[string]any{"id": "skill:rightsizing-report"})
	r.Skill = &policy.SkillRef{ID: "rightsizing-report", Digest: digest}
	return r
}

func TestSkills(t *testing.T) {
	e := engine(t)
	check(t, e, skillRun("sha256:1111"), policy.Allow, "")
	check(t, e, skillRun("sha256:2222"), policy.Deny, "not approved")
	// A skill can only narrow: it can't do what the template forbids.
	mod := skillRun("sha256:1111")
	mod.Action, mod.Resource = "gitops.pull_request.create", map[string]any{"id": "deploy:app-a/web", "memory_request_delta_frac": -0.1, "namespace": "app-a"}
	check(t, e, mod, policy.Deny, "outside skill capabilities")

	// Approving a new version and revoking the old are registry edits.
	upd := engine(t, appendTo("skills", map[string]any{"id": "rightsizing-report", "digest": "sha256:2222",
		"capabilities": []any{"skill.run", "k8s.read", "metrics.query"}}), set("skills", "rightsizing-report", "revoked", true))
	// set() finds the first entry with that id: the old version.
	check(t, upd, skillRun("sha256:2222"), policy.Allow, "")
	check(t, upd, skillRun("sha256:1111"), policy.Deny, "revoked")
}

// --- dynamic resource admission ---

func build() *policy.Request {
	return req("app-a", "dependency-maintenance", "tmpl-builder", "sandbox.start", map[string]any{"id": "sandbox:builder"})
}

func TestAdmission(t *testing.T) {
	e := engine(t)
	check(t, e, build(), policy.Allow, "")

	hot := build()
	hot.Environment.MemoryRequestedFrac = f(0.94)
	check(t, e, hot, policy.Defer, "deferred by rule")
	used := build()
	used.Environment.MemoryUsedFrac = f(0.90)
	check(t, e, used, policy.Defer, "")
	stale := build()
	stale.Environment.MetricsAgeSeconds = f(600)
	check(t, e, stale, policy.Defer, "")
	missing := build()
	missing.Environment.MemoryUsedFrac = nil
	check(t, e, missing, policy.Defer, "")
	pressure := build()
	pressure.Environment.Admission = "pressure"
	check(t, e, pressure, policy.Defer, "admission state")

	// Thresholds are data.
	looser := engine(t, data("admission.max_memory_requested_frac", 0.96))
	check(t, looser, hot, policy.Allow, "")
}

// --- validation before activation (OD-2 requirement 7) ---

func TestInvalidDocumentsNeverActivate(t *testing.T) {
	rule := func(when any) func(doc) {
		return func(d doc) {
			find(d, "rules", "observe")["when"] = when
		}
	}
	cases := map[string]func(doc){
		"unknown primitive":     rule(map[string]any{"regex": map[string]any{"path": "resource.id", "value": ".*"}}),
		"unknown fact path":     rule(map[string]any{"eq": map[string]any{"path": "resource.owner", "value": "x"}}),
		"cmp on a string":       rule(map[string]any{"cmp": map[string]any{"path": "resource.kind", "op": ">", "value": 1.0}}),
		"eq on a list":          rule(map[string]any{"eq": map[string]any{"path": "resource.changed_paths", "value": "x"}}),
		"value type mismatch":   rule(map[string]any{"eq": map[string]any{"path": "resource.protected", "value": "yes"}}),
		"path type mismatch":    rule(map[string]any{"eq": map[string]any{"path": "resource.kind", "to": "environment.metrics_age_seconds"}}),
		"both path and value":   rule(map[string]any{"eq": map[string]any{"path": "resource.kind", "to": "action", "value": "x"}}),
		"unknown parameter key": rule(map[string]any{"eq": map[string]any{"path": "resource.kind", "value": "x", "ignore_case": true}}),
		"bad cmp op":            rule(map[string]any{"cmp": map[string]any{"path": "environment.metrics_age_seconds", "op": "~", "value": 1.0}}),
		"bad glob":              rule(map[string]any{"all_match": map[string]any{"path": "resource.changed_paths", "patterns": []any{"[a-"}}}),
		"bad class value":       rule(map[string]any{"class_at_most": map[string]any{"path": "context.class", "value": "secret-ish"}}),
		"two keys in a node":    rule(map[string]any{"true": map[string]any{}, "not": map[string]any{"true": map[string]any{}}}),
		"empty all":             rule(map[string]any{"all": []any{}}),
		"object data path":      rule(map[string]any{"cmp": map[string]any{"path": "data.admission", "op": ">", "value": 1.0}}),
		"unknown named cond":    rule(map[string]any{"ref": "nope"}),
		"self-referencing cond": func(d doc) {
			d["conditions"].(map[string]any)["loop"] = map[string]any{"not": map[string]any{"ref": "loop"}}
		},
		"broken unused cond":      func(d doc) { d["conditions"].(map[string]any)["unused"] = map[string]any{"eq": map[string]any{}} },
		"undeclared grant param":  set("grants", "g-rightsize", "params", map[string]any{"max_step_sideways": 1.0}),
		"grant param wrong type":  set("grants", "g-rightsize", "params", map[string]any{"max_step_down": "lots"}),
		"bad authority":           set("grants", "g-rightsize", "authority", "A4"),
		"grant without project":   set("grants", "g-rightsize", "project", ""),
		"restricted destination":  set("destinations", "local-model", "max_class", "restricted"),
		"skill digest not sha256": set("skills", "rightsizing-report", "digest", "latest"),
		"pattern with inner star": set("templates", "tmpl-builder", "actions", []any{"forge.*.merge"}),
		"mixed data list":         data("low_criticality", []any{"low", 1.0}),
		"bad attribute type":      func(d doc) { d["resource_attributes"].(map[string]any)["kind"] = "regex" },
		"too many nodes": rule(func() any {
			var l []any
			for range pred.MaxNodes + 1 {
				l = append(l, map[string]any{"true": map[string]any{}})
			}
			return map[string]any{"all": l}
		}()),
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			d := load(t)
			edit(d)
			b, _ := json.Marshal(d)
			e := policy.NewEngine(pred.New(), policy.FailClosed)
			if err := e.Load(b); err == nil {
				t.Fatal("invalid document activated")
			}
			got := e.Evaluate(depMerge("go.sum"))
			if got.Outcome != policy.Deny {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// The short-circuit guard works, and an unguarded missing fact still denies.
func TestGuardsAndErrors(t *testing.T) {
	e := engine(t, func(d doc) {
		find(d, "rules", "observe")["when"] = map[string]any{"any": []any{
			map[string]any{"eq": map[string]any{"path": "resource.kind", "value": "Pod"}},
			map[string]any{"eq": map[string]any{"path": "resource.namespace", "value": "app-a"}}}}
	})
	r := req("site", "right-sizing", "tmpl-investigation", "k8s.read", map[string]any{"id": "k8s:x", "kind": "Pod", "namespace": "app-b"})
	check(t, e, r, policy.Allow, "") // first branch true: second not reached
	r2 := req("site", "right-sizing", "tmpl-investigation", "k8s.read", map[string]any{"id": "k8s:x", "namespace": "app-a"})
	check(t, e, r2, policy.Deny, "condition error") // kind missing, reached first: error denies
}
