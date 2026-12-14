// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// The registry's lifecycle: propose, approve the exact digest, use (pin),
// narrow by declared capabilities, revoke stops new effects, and a revoked
// newest version leaves the previous approved one current.
func TestSkillRegistry(t *testing.T) {
	e := brokerEnv(t)
	ctx := context.Background()
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", depsAssignment, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	toks := e.startBoth(t, "deps-1", "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	propose := func(content string, caps []string) (int, map[string]any) {
		b, _ := json.Marshal(map[string]any{"name": "bump-go-deps", "kind": "runbook", "summary": "Bump Go dependencies safely.", "content": content,
			"capabilities": caps, "tests": "A repo with one outdated module: the PR bumps it and go test passes."})
		return e.do(e.worker, req{"POST", "/w/skills", string(b), wh})
	}
	if c, _ := propose("", nil); c != 400 {
		t.Fatal("empty content accepted:", c)
	}
	if c, b := propose("1. go get -u ./...\n2. go mod tidy\n3. go test ./...", []string{"forge.*"}); c != 201 || b["version"] != float64(1) {
		t.Fatalf("propose: %d %v", c, b)
	}
	if c, _ := propose("another", nil); c != 400 {
		t.Fatal("second pending version accepted")
	}
	// Not usable until approved.
	if c, _ := e.do(e.worker, req{"POST", "/w/skills/use", `{"name":"bump-go-deps"}`, wh}); c != 404 {
		t.Fatal("unapproved skill usable:", c)
	}
	_, list := e.do(e.owner, req{"GET", "/api/skills?status=proposed", "", e.ownerHdr()})
	sk := list["skills"].([]any)[0].(map[string]any)
	if c, _ := e.do(e.owner, req{"POST", "/api/skills/bump-go-deps/1/decide", `{"approve":true,"digest":"sha256:wrong"}`, e.ownerHdr()}); c != 409 {
		t.Fatal("approved another digest:", c)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/skills/bump-go-deps/1/decide", `{"approve":true,"digest":"` + sk["digest"].(string) + `"}`, e.ownerHdr()}); c != 200 {
		t.Fatal("approve:", c)
	}
	c, used := e.do(e.worker, req{"POST", "/w/skills/use", `{"name":"bump-go-deps"}`, wh})
	if c != 200 || !strings.Contains(used["content"].(string), "go mod tidy") {
		t.Fatalf("use: %d %v", c, used)
	}
	// Narrowing: the assignment's scope allows sandbox.start, the pinned
	// runbook declares only forge.*.
	decide := func(action, resource string) decideResp {
		_, d := e.decide(t, forgeKey, map[string]any{"execution_token": toks.Broker, "operation_id": "op-" + action, "action": action,
			"resource": map[string]any{"id": resource}})
		return d
	}
	if d := decide("sandbox.start", "sandbox:x"); d.Outcome != policy.Deny || !strings.Contains(d.Reason, "declared capabilities") {
		t.Fatalf("outside the skill's capabilities: %+v", d)
	}
	if d := decide("forge.pull_request.create", "repo:app-a"); strings.Contains(d.Reason, "skill") {
		t.Fatalf("within the skill's capabilities refused for the skill: %+v", d)
	}
	// Revoked: no new effects at all for the pinned assignment.
	if c, _ := e.do(e.owner, req{"POST", "/api/skills/bump-go-deps/1/revoke", "{}", e.ownerHdr()}); c != 200 {
		t.Fatal("revoke:", c)
	}
	if d := decide("forge.pull_request.create", "repo:app-a"); d.Outcome != policy.Deny || !strings.Contains(d.Reason, "revoked") {
		t.Fatalf("revoked skill still acting: %+v", d)
	}
	if cur, _ := e.svc.Ctl.CurrentSkills(ctx, "app-a"); len(cur) != 0 {
		t.Fatalf("revoked version still current: %v", cur)
	}
	// Versions are immutable: a change is a new version.
	if c, b := propose("1. go get -u ./...\n2. go test ./...", []string{"forge.*"}); c != 201 || b["version"] != float64(2) {
		t.Fatalf("v2: %d %v", c, b)
	}
}
