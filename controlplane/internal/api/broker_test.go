// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/identity"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

const forgeKey = "forge-broker-key-0123456789abcdef"
const modelKey = "model-broker-key-0123456789abcdef"

func hashKey(k string) string { s := sha256.Sum256([]byte(k)); return hex.EncodeToString(s[:]) }

func brokerEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	bs, err := NewBrokerSet([]Broker{
		{Name: "forge", TokenSHA256: hashKey(forgeKey), Actions: []string{"forge.*", "sandbox.start"}},
		{Name: "model", TokenSHA256: hashKey(modelKey), Actions: []string{"model.invoke"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Brokers = bs
	return e
}

const depsAssignment = `{"id":"deps-1","project":"app-a","responsibility":"dependency-maintenance","context_class":"internal-private","objective":"bump deps",
 "deadline_hours":24,"budget_usd":2,"scope":{"actions":["forge.*","sandbox.start"],"resources":["repo:app-a","sandbox:*"]}}`

// startTemplate starts an execution and returns its broker token.
func (e *env) startTemplate(t *testing.T, id, template string) string {
	t.Helper()
	return e.startBoth(t, id, template).Broker
}

func (e *env) startBoth(t *testing.T, id, template string) ExecTokens {
	t.Helper()
	if _, err := e.svc.Ctl.Tick(context.Background(), func(string, bool) (bool, time.Duration, string) { return true, 0, "" }); err != nil {
		t.Fatal(err)
	}
	toks, _, err := e.svc.StartExecution(context.Background(), id, "sandbox-1", template, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return toks
}

func (e *env) decide(t *testing.T, key string, body map[string]any) (int, decideResp) {
	t.Helper()
	b, _ := json.Marshal(body)
	code, m := e.do(e.svc.BrokerHandler(), req{"POST", "/b/decide", string(b), map[string]string{"Authorization": "Bearer " + key}})
	var d decideResp
	raw, _ := json.Marshal(m)
	_ = json.Unmarshal(raw, &d)
	return code, d
}

var (
	artifact = "sha256:" + strings.Repeat("ab", 32)
	repoRes  = map[string]any{"id": "repo:app-a", "kind": "repository", "criticality": "high", "changed_paths": []string{"main.go"}}
)

func call(tok, op, action string, res map[string]any, extra ...any) map[string]any {
	m := map[string]any{"execution_token": tok, "operation_id": op, "action": action, "resource": res}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i].(string)] = extra[i+1]
	}
	return m
}

func TestBrokerDecisions(t *testing.T) {
	e := brokerEnv(t)
	ctx := context.Background()
	if code, b := e.do(e.owner, req{"POST", "/api/assignments", depsAssignment, e.ownerHdr()}); code != 201 {
		t.Fatalf("%d %v", code, b)
	}
	if code, b := e.do(e.owner, req{"POST", "/api/assignments", strings.Replace(strings.Replace(depsAssignment, "deps-1", "other-1", 1), `"project":"app-a"`, `"project":"site"`, 1), e.ownerHdr()}); code != 201 {
		t.Fatalf("%d %v", code, b)
	}
	tok := e.startTemplate(t, "deps-1", "tmpl-builder")
	mismatch, _ := e.svc.Tokens.Sign(identity.Claims{Fence: 1, Assignment: "other-1", Project: "site", Template: "tmpl-builder", Audience: identity.AudBroker, Expires: e.clk.Add(time.Hour).Unix()}, e.clk)
	gateTok, _ := e.svc.Tokens.Sign(identity.Claims{Fence: 1, Assignment: "deps-1", Project: "app-a", Template: "tmpl-builder", Audience: identity.AudControl, Expires: e.clk.Add(time.Hour).Unix()}, e.clk)

	type want struct {
		code    int
		outcome policy.Outcome
		reason  string
	}
	cases := []struct {
		name string
		key  string
		body map[string]any
		want want
	}{
		{"no broker key", "", call(tok, "op-1", "forge.pull_request.create", repoRes), want{401, "", ""}},
		{"worker token as broker key", tok, call(tok, "op-1", "forge.pull_request.create", repoRes), want{401, "", ""}},
		{"model broker asks about forge", modelKey, call(tok, "op-1", "forge.pull_request.create", repoRes), want{403, "", ""}},
		{"principal in body", forgeKey, call(tok, "op-1", "forge.pull_request.create", repoRes, "principal", map[string]any{"project_id": "site"}), want{400, "", ""}},
		{"verification claimed in body", forgeKey, call(tok, "op-1", "forge.pull_request.merge", repoRes, "verification", map[string]any{"status": "passed"}), want{400, "", ""}},
		{"no operation id", forgeKey, call(tok, "", "forge.pull_request.create", repoRes), want{400, "", ""}},
		{"malformed action", forgeKey, call(tok, "op-1", "forge.*", repoRes), want{400, "", ""}},
		{"malformed digest", forgeKey, call(tok, "op-1", "forge.pull_request.merge", repoRes, "artifact_digest", "abc"), want{400, "", ""}},
		{"forged execution token", forgeKey, call(tok[:len(tok)-3]+"AAA", "op-1", "forge.pull_request.create", repoRes), want{200, policy.Deny, "invalid execution token"}},
		{"worker-API token presented to a broker", forgeKey, call(gateTok, "op-1", "forge.pull_request.create", repoRes), want{200, policy.Deny, "invalid execution token"}},
		{"token naming another assignment", forgeKey, call(mismatch, "op-1", "forge.pull_request.create", repoRes), want{200, policy.Deny, "execution not live"}},
		{"undeclared resource attribute", forgeKey, call(tok, "op-1", "forge.pull_request.create", map[string]any{"id": "repo:app-a", "owner_approved": true}), want{200, policy.Deny, "invalid resource"}},
		{"outside assignment scope", forgeKey, call(tok, "op-1", "forge.pull_request.create", map[string]any{"id": "repo:app-b"}), want{200, policy.Deny, "outside assignment scope"}},
		{"create allowed", forgeKey, call(tok, "op-1", "forge.pull_request.create", repoRes), want{200, policy.Allow, "allowed by rule"}},
		{"heavy action with admission unknown", forgeKey, call(tok, "op-2", "sandbox.start", map[string]any{"id": "sandbox:x"}), want{200, policy.Defer, "admission"}},
		{"merge without verification", forgeKey, call(tok, "op-3", "forge.pull_request.merge", repoRes, "artifact_digest", artifact), want{200, policy.Deny, "denied by rule"}},
	}
	for _, c := range cases {
		code, d := e.decide(t, c.key, c.body)
		if code != c.want.code || d.Outcome != c.want.outcome || !strings.Contains(d.Reason, c.want.reason) {
			t.Errorf("%s: %d %+v, want %+v", c.name, code, d, c.want)
		}
	}

	// The trusted verifier records a pass; the merge now needs the owner.
	if err := e.svc.Ctl.RecordVerification(ctx, "deps-1", artifact, "passed", "verifier"); err != nil {
		t.Fatal(err)
	}
	merge := call(tok, "merge-1", "forge.pull_request.merge", repoRes, "artifact_digest", artifact)
	_, d := e.decide(t, forgeKey, merge)
	if d.Outcome != policy.RequireApproval || d.Approval == "" || d.Fingerprint == "" {
		t.Fatalf("merge: %+v", d)
	}
	apr := d.Approval
	// Parked: the execution's token is dead for brokers and for the worker API.
	if _, d := e.decide(t, forgeKey, call(tok, "op-9", "forge.pull_request.create", repoRes)); d.Outcome != policy.Deny || d.Reason != "execution not live" {
		t.Fatalf("parked execution still decides: %+v", d)
	}
	code, body := e.do(e.owner, req{"GET", "/api/approvals?status=pending", "", map[string]string{"Remote-User": "owner1"}})
	list, _ := body["approvals"].([]any)
	if code != 200 || len(list) != 1 || !strings.Contains(list[0].(map[string]any)["Summary"].(string), `"action":"forge.pull_request.merge"`) {
		t.Fatalf("owner can't see the exact effect: %d %v", code, body)
	}
	if code, _ := e.do(e.owner, req{"POST", "/api/approvals/" + apr + "/decide", `{"approve":true,"fingerprint":"` + d.Fingerprint + `"}`, e.ownerHdr()}); code != 200 {
		t.Fatalf("approve: %d", code)
	}

	// A new attempt (new token) performs the approved operation.
	tok2 := e.startTemplate(t, "deps-1", "tmpl-builder")
	merge["execution_token"] = tok2
	if _, d := e.decide(t, forgeKey, merge); d.Outcome != policy.Allow || d.Approval != apr {
		t.Fatalf("approved merge: %+v", d)
	}
	// The same logical operation retried (e.g. after an uncertain outcome): still allowed.
	if _, d := e.decide(t, forgeKey, merge); d.Outcome != policy.Allow {
		t.Fatalf("retry of the same operation: %+v", d)
	}
	// The old (parked) execution's token can't use the approval.
	merge["execution_token"] = tok
	if _, d := e.decide(t, forgeKey, merge); d.Outcome != policy.Deny {
		t.Fatalf("old token used the approval: %+v", d)
	}
	// A different operation with the same effect needs a new approval.
	merge["execution_token"], merge["operation_id"] = tok2, "merge-2"
	if _, d := e.decide(t, forgeKey, merge); d.Outcome != policy.RequireApproval || d.Approval == apr {
		t.Fatalf("approval reused by another operation: %+v", d)
	}
	if !strings.Contains(e.auditW.String(), `"kind":"approval.consumed"`) || !strings.Contains(e.auditW.String(), `"actor":"broker:forge"`) {
		t.Fatal("decisions or consumption not audited")
	}
}

func TestApprovalDoesNotSurvivePolicyChange(t *testing.T) {
	e := brokerEnv(t)
	ctx := context.Background()
	e.do(e.owner, req{"POST", "/api/assignments", depsAssignment, e.ownerHdr()})
	tok := e.startTemplate(t, "deps-1", "tmpl-builder")
	_ = e.svc.Ctl.RecordVerification(ctx, "deps-1", artifact, "passed", "verifier")
	merge := call(tok, "merge-1", "forge.pull_request.merge", repoRes, "artifact_digest", artifact)
	_, d := e.decide(t, forgeKey, merge)
	if d.Outcome != policy.RequireApproval {
		t.Fatalf("%+v", d)
	}
	e.do(e.owner, req{"POST", "/api/approvals/" + d.Approval + "/decide", `{"approve":true,"fingerprint":"` + d.Fingerprint + `"}`, e.ownerHdr()})

	// The owner edits the policy (any change is a new version).
	doc, _ := os.ReadFile("../policy/testdata/v3-policy.json")
	if err := e.svc.Policy.Load([]byte(strings.Replace(string(doc), `"v3-example-1"`, `"v3-example-2"`, 1))); err != nil {
		t.Fatal(err)
	}
	merge["execution_token"] = e.startTemplate(t, "deps-1", "tmpl-builder")
	if _, d2 := e.decide(t, forgeKey, merge); d2.Outcome != policy.RequireApproval || d2.Approval == d.Approval {
		t.Fatalf("approval survived a policy change: %+v", d2)
	}
}

func TestBrokerSetValidation(t *testing.T) {
	for name, bs := range map[string][]Broker{
		"unbounded actions": {{Name: "x1", TokenSHA256: hashKey("a"), Actions: []string{"*"}}},
		"no actions":        {{Name: "x1", TokenSHA256: hashKey("a")}},
		"plaintext key":     {{Name: "x1", TokenSHA256: "secret", Actions: []string{"forge.*"}}},
		"duplicate key":     {{Name: "x1", TokenSHA256: hashKey("a"), Actions: []string{"forge.*"}}, {Name: "x2", TokenSHA256: hashKey("a"), Actions: []string{"model.invoke"}}},
		"bad name":          {{Name: "X 1", TokenSHA256: hashKey("a"), Actions: []string{"forge.*"}}},
	} {
		if _, err := NewBrokerSet(bs); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// T-06/S-16: what model-gate sends (see model-gate/authorize.go) is decided
// by the assignment's class against the destination's ceiling; a broker can
// raise the class but not lower it, and a model call must name a model
// destination.
func TestModelDestinationAndClass(t *testing.T) {
	e := brokerEnv(t)
	research := func(id, class string) string {
		return `{"id":"` + id + `","project":"app-a","responsibility":"research","context_class":"` + class + `","objective":"read up",
 "deadline_hours":1,"budget_usd":1,"light":true,"scope":{"actions":["model.invoke"],"resources":["model:*"]}}`
	}
	gate := func(tok, model string, extra ...any) map[string]any {
		return call(tok, "req-1:"+model, "model.invoke", map[string]any{"id": "model:" + model}, append([]any{"destination_id", "frontier-api"}, extra...)...)
	}
	for _, c := range []struct {
		name, class string
		body        func(tok string) map[string]any
		want        policy.Outcome
		reason      string
	}{
		{"shareable context", "internal-shareable", func(tok string) map[string]any { return gate(tok, "claude-opus-5-5") }, policy.Allow, ""},
		{"private context at its ceiling", "internal-private", func(tok string) map[string]any { return gate(tok, "claude-opus-5-5") }, policy.Allow, ""},
		{"confidential context", "confidential", func(tok string) map[string]any { return gate(tok, "claude-opus-5-5") }, policy.Deny, "exceeds destination"},
		{"broker raises the class", "internal-shareable", func(tok string) map[string]any { return gate(tok, "claude-opus-5-5", "context_class", "restricted") }, policy.Deny, "exceeds destination"},
		{"broker can't lower the class", "confidential", func(tok string) map[string]any { return gate(tok, "claude-opus-5-5", "context_class", "public") }, policy.Deny, "exceeds destination"},
		{"invented class from a broker", "public", func(tok string) map[string]any { return gate(tok, "claude-opus-5-5", "context_class", "harmless") }, policy.Deny, "exceeds destination"},
		{"no destination", "public", func(tok string) map[string]any {
			return call(tok, "req-1", "model.invoke", map[string]any{"id": "model:claude-opus-5-5"})
		}, policy.Deny, "transfer action without a destination"},
		{"non-model destination", "public", func(tok string) map[string]any {
			return call(tok, "req-1", "model.invoke", map[string]any{"id": "model:claude-opus-5-5"}, "destination_id", "public-search")
		}, policy.Deny, "denied by rule"},
		{"confidential context to the local model", "confidential", func(tok string) map[string]any {
			return call(tok, "req-1", "model.invoke", map[string]any{"id": "model:local-a"}, "destination_id", "local-model")
		}, policy.Allow, ""},
		{"restricted context: no eligible model", "restricted", func(tok string) map[string]any {
			return call(tok, "req-1", "model.invoke", map[string]any{"id": "model:local-a"}, "destination_id", "local-model")
		}, policy.Deny, "exceeds destination"},
		{"unknown destination", "public", func(tok string) map[string]any {
			return call(tok, "req-1", "model.invoke", map[string]any{"id": "model:claude-opus-5-5"}, "destination_id", "local-gpu")
		}, policy.Deny, "destination not approved"},
	} {
		id := "r-" + regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(c.name, "-")
		if code, b := e.do(e.owner, req{"POST", "/api/assignments", research(id, c.class), e.ownerHdr()}); code != 201 {
			t.Fatalf("%s: create %d %v", c.name, code, b)
		}
		tok := e.startTemplate(t, id, "tmpl-reasoning")
		bs, _ := NewBrokerSet([]Broker{{Name: "model-gate", TokenSHA256: hashKey("gate-key-0123456789abcdef"), Actions: []string{"model.invoke"}}})
		e.svc.Brokers = bs
		code, d := e.decide(t, "gate-key-0123456789abcdef", c.body(tok))
		if code != 200 || d.Outcome != c.want || !strings.Contains(d.Reason, c.reason) {
			t.Errorf("%s: %d %+v, want %s (%s)", c.name, code, d, c.want, c.reason)
		}
	}
}

// Review findings 2, 3, 9: an approval is not replayed by a later
// execution under the same operation id, doesn't survive a rise in the
// context's class, and isn't revived by reverting the policy.
func TestApprovalReplayAndRevival(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, id string) (*env, map[string]any, decideResp) {
		e := brokerEnv(t)
		e.do(e.owner, req{"POST", "/api/assignments", strings.Replace(depsAssignment, "deps-1", id, 1), e.ownerHdr()})
		_ = e.svc.Ctl.RecordVerification(ctx, id, artifact, "passed", "verifier")
		merge := call(e.startTemplate(t, id, "tmpl-builder"), "merge-1", "forge.pull_request.merge", repoRes, "artifact_digest", artifact)
		_, d := e.decide(t, forgeKey, merge)
		if d.Outcome != policy.RequireApproval {
			t.Fatalf("%+v", d)
		}
		if c, _ := e.do(e.owner, req{"POST", "/api/approvals/" + d.Approval + "/decide", `{"approve":true,"fingerprint":"` + d.Fingerprint + `"}`, e.ownerHdr()}); c != 200 {
			t.Fatal(c)
		}
		merge["execution_token"] = e.startTemplate(t, id, "tmpl-builder")
		return e, merge, d
	}

	t.Run("replay across executions of one assignment", func(t *testing.T) {
		e, merge, _ := setup(t, "rep-3")
		if _, d2 := e.decide(t, forgeKey, merge); d2.Outcome != policy.Allow {
			t.Fatalf("%+v", d2)
		}
		// Park the execution through another approval, approve, resume: the
		// new execution replays merge-1.
		other := call(merge["execution_token"].(string), "merge-x", "forge.pull_request.merge", map[string]any{"id": "repo:app-a", "kind": "repository", "criticality": "high", "changed_paths": []string{"other.go"}}, "artifact_digest", artifact)
		_, d3 := e.decide(t, forgeKey, other)
		if d3.Outcome != policy.RequireApproval {
			t.Fatalf("%+v", d3)
		}
		e.do(e.owner, req{"POST", "/api/approvals/" + d3.Approval + "/decide", `{"approve":true,"fingerprint":"` + d3.Fingerprint + `"}`, e.ownerHdr()})
		merge["execution_token"] = e.startTemplate(t, "rep-3", "tmpl-builder")
		if _, d4 := e.decide(t, forgeKey, merge); d4.Outcome == policy.Allow {
			t.Fatalf("consumed approval replayed by a later execution: %+v", d4)
		}
	})

	t.Run("class rise", func(t *testing.T) {
		e, merge, d := setup(t, "rep-4")
		if _, err := e.svc.Ctl.RaiseClass(ctx, "rep-4", "confidential"); err != nil {
			t.Fatal(err)
		}
		if _, d2 := e.decide(t, forgeKey, merge); d2.Outcome != policy.RequireApproval || d2.Approval == d.Approval {
			t.Fatalf("approval survived a class rise: %+v", d2)
		}
	})

	t.Run("policy revert", func(t *testing.T) {
		e, merge, d := setup(t, "rep-5")
		doc, _ := os.ReadFile("../policy/testdata/v3-policy.json")
		_ = e.svc.Policy.Load([]byte(strings.Replace(string(doc), `"v3-example-1"`, `"v3-example-2"`, 1)))
		if n, err := e.svc.Ctl.InvalidatePolicyApprovals(ctx, e.svc.Policy.Version()); err != nil || n != 1 {
			t.Fatalf("invalidated %d %v", n, err)
		}
		_ = e.svc.Policy.Load(doc) // byte-identical revert
		if _, d2 := e.decide(t, forgeKey, merge); d2.Outcome != policy.RequireApproval || d2.Approval == d.Approval {
			t.Fatalf("approval revived by a policy revert: %+v", d2)
		}
	})
}

// A changed brokers file replaces the whole set: the new broker is known and
// a removed one isn't (no restart needed to add a broker).
func TestBrokerSetReplace(t *testing.T) {
	a, _ := NewBrokerSet([]Broker{{Name: "model", TokenSHA256: hashKey(modelKey), Actions: []string{"model.invoke"}}})
	b, _ := NewBrokerSet([]Broker{{Name: "forge", TokenSHA256: hashKey(forgeKey), Actions: []string{"forge.*"}}})
	if a.identify(modelKey) == nil || a.identify(forgeKey) != nil {
		t.Fatal("before")
	}
	a.Replace(b)
	if a.identify(forgeKey) == nil || a.identify(modelKey) != nil {
		t.Fatal("after replace")
	}
	if n := a.Names(); len(n) != 1 || n[0] != "forge" {
		t.Fatalf("names: %v", n)
	}
}
