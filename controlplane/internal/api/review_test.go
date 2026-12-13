// SPDX-License-Identifier: Apache-2.0

package api

// Tests for the independent review of c0b3211
// (docs/v3/reviews/2026-12-13-independent-review.md).

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// IR-05: one reservation never covers two upstream calls.
func TestReservationsAreSingleUse(t *testing.T) {
	e, tok := spendEnv(t, "5")
	allowed := func(tok, op string) bool {
		_, d := e.decide(t, gateKey, modelCall(tok, op, 0.1))
		return d.Outcome == policy.Allow
	}
	if !allowed(tok, "op-a") {
		t.Fatal("first reservation refused")
	}
	if allowed(tok, "op-a") {
		t.Fatal("replay while reserved allowed")
	}
	e.post(t, gateKey, "/b/settle", `{"operation_id":"op-a","charged_usd":0.01}`)
	if allowed(tok, "op-a") {
		t.Fatal("replay after settlement allowed")
	}
	var mu sync.Mutex
	n := 0
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if allowed(tok, "op-dup") {
				mu.Lock()
				n++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if n != 1 {
		t.Fatalf("%d of 10 concurrent duplicates allowed", n)
	}
	// Another assignment can't take over an operation id.
	other := strings.Replace(strings.Replace(convo, "talk-1", "talk-2", 1), `"context_class":"internal-shareable"`, `"context_class":"internal-private"`, 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", other, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	if allowed(e.startTemplate(t, "talk-2", "tmpl-reasoning"), "op-dup") {
		t.Fatal("another assignment reused an operation id")
	}
}

// IR-01: revocation fences research at once, and a revoked release
// authorizes nothing even if its research somehow survived.
func TestRevocationFencesResearch(t *testing.T) {
	e := brokerEnv(t)
	ctx := context.Background()
	e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()})
	toks := e.startBoth(t, "talk-p", "tmpl-reasoning")
	_, b := e.w(toks.Worker, "/w/releases", `{"brief":"compare eviction policies","destinations":["public-search"]}`)
	rel := b["release"].(string)
	rs, _ := e.svc.Ctl.Releases(ctx, "pending")
	_, b = e.do(e.owner, req{"POST", "/api/releases/" + rel + "/decide", `{"approve":true,"brief_sha256":"` + rs[0].BriefSHA256 + `","budget_usd":0.5,"deadline_hours":2}`, e.ownerHdr()})
	child := b["research_assignment"].(string)
	e.w(toks.Worker, "/w/finish", `{"code":"needs_owner"}`)
	ctoks := e.startBoth(t, child, "tmpl-reasoning")
	bs, _ := NewBrokerSet([]Broker{{Name: "web", TokenSHA256: hashKey(forgeKey), Actions: []string{"research.*"}}})
	e.svc.Brokers = bs
	search := func(op string) decideResp {
		_, d := e.decide(t, forgeKey, call(ctoks.Broker, op, "research.search", map[string]any{"id": "search:web"}, "destination_id", "public-search", "result_class", "public"))
		return d
	}
	if d := search("s1"); d.Outcome != policy.Allow {
		t.Fatalf("before revocation: %+v", d)
	}
	// Simulate the old crash window: the release revoked, its research left
	// running. The independent check still refuses every call.
	if _, err := e.svc.Ctl.DB().ExecContext(ctx, `UPDATE releases SET status='revoked' WHERE id=?`, rel); err != nil {
		t.Fatal(err)
	}
	if d := search("s2"); d.Outcome != policy.Deny || d.Reason != "release no longer in force" {
		t.Fatalf("revoked release still authorized research: %+v", d)
	}
	if _, err := e.svc.Ctl.DB().ExecContext(ctx, `UPDATE releases SET status='used' WHERE id=?`, rel); err != nil {
		t.Fatal(err)
	}
	// Revocation proper: release and research end in one step.
	if c, _ := e.do(e.owner, req{"POST", "/api/releases/" + rel + "/revoke", `{}`, e.ownerHdr()}); c != 200 {
		t.Fatal("revoke", c)
	}
	if a, _ := e.svc.Ctl.Get(ctx, child); a.State != "cancelled" {
		t.Fatalf("research after revocation: %s", a.State)
	}
	if d := search("s3"); d.Outcome != policy.Deny {
		t.Fatalf("research acted after revocation: %+v", d)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/releases/" + rel + "/revoke", `{}`, e.ownerHdr()}); c != 200 {
		t.Fatal("revoking again isn't a no-op", c)
	}
}

// IR-02: consent given under one policy doesn't carry over to another;
// research always runs under the current policy.
func TestReleasesFollowThePolicy(t *testing.T) {
	e := brokerEnv(t)
	ctx := context.Background()
	e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()})
	toks := e.startBoth(t, "talk-p", "tmpl-reasoning")
	_, b := e.w(toks.Worker, "/w/releases", `{"brief":"compare eviction policies","destinations":["public-search"]}`)
	rel := b["release"].(string)
	rs, _ := e.svc.Ctl.Releases(ctx, "pending")
	doc, _ := os.ReadFile("../policy/testdata/v3-policy.json")
	// Policy B: same rules, public-search disabled.
	b2 := strings.Replace(strings.Replace(string(doc), `"v3-example-1"`, `"v3-example-2"`, 1),
		`{"id": "public-search", "kind": "search", "max_class": "internal-shareable", "enabled": true}`,
		`{"id": "public-search", "kind": "search", "max_class": "internal-shareable", "enabled": false}`, 1)
	if err := e.svc.Policy.Load([]byte(b2)); err != nil {
		t.Fatal(err)
	}
	c, out := e.do(e.owner, req{"POST", "/api/releases/" + rel + "/decide", `{"approve":true,"brief_sha256":"` + rs[0].BriefSHA256 + `","budget_usd":0.5,"deadline_hours":2}`, e.ownerHdr()})
	if c != 409 || !strings.Contains(out["error"].(string), "policy changed") {
		t.Fatalf("release from the old policy approved: %d %v", c, out)
	}
	if r, _ := e.svc.Ctl.Releases(ctx, "expired"); len(r) != 1 {
		t.Fatal("stale release not expired")
	}
	// A new request under B is approvable, but B forbids the search itself.
	_, b = e.w(toks.Worker, "/w/releases", `{"brief":"compare eviction policies again","destinations":["public-search"]}`)
	rel2 := b["release"].(string)
	rs, _ = e.svc.Ctl.Releases(ctx, "pending")
	_, out = e.do(e.owner, req{"POST", "/api/releases/" + rel2 + "/decide", `{"approve":true,"brief_sha256":"` + rs[0].BriefSHA256 + `","budget_usd":0.5,"deadline_hours":2}`, e.ownerHdr()})
	child := out["research_assignment"].(string)
	e.w(toks.Worker, "/w/finish", `{"code":"needs_owner"}`)
	ctoks := e.startBoth(t, child, "tmpl-reasoning")
	bs, _ := NewBrokerSet([]Broker{{Name: "web", TokenSHA256: hashKey(forgeKey), Actions: []string{"research.*"}}})
	e.svc.Brokers = bs
	_, d := e.decide(t, forgeKey, call(ctoks.Broker, "s1", "research.search", map[string]any{"id": "search:web"}, "destination_id", "public-search", "result_class", "public"))
	if d.Outcome != policy.Deny || !strings.Contains(d.Reason, "destination not approved") {
		t.Fatalf("research used a destination the current policy disabled: %+v", d)
	}
}

// IR-03: what keeps private text out of shareable work is authority, not
// the fingerprint. A paraphrase passes the fingerprint, yet a private worker
// still has no way to create or message shareable work.
func TestPrivateWorkerHasNoPathToShareableWork(t *testing.T) {
	e := brokerEnv(t)
	e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()})
	toks := e.startBoth(t, "talk-p", "tmpl-reasoning")
	paraphrase := "Card tokens for billing sit in an unauthenticated Redis at the old site."
	if hit, _ := e.svc.Ctl.ContainsPrivateText(context.Background(), paraphrase); hit {
		t.Fatal("test premise: the paraphrase shouldn't match")
	}
	body := `{"id":"leak-1","project":"app-a","context_class":"internal-shareable","objective":"` + paraphrase + `","deadline_hours":1,"budget_usd":1}`
	for name, try := range map[string]func() int{
		"worker token on the owner API": func() int {
			c, _ := e.do(e.owner, req{"POST", "/api/assignments", body, map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}})
			return c
		},
		"broker token on the owner API": func() int {
			c, _ := e.do(e.owner, req{"POST", "/api/assignments", body, map[string]string{"Authorization": "Bearer " + toks.Broker, "Content-Type": "application/json"}})
			return c
		},
		"assignment creation on the worker API": func() int {
			c, _ := e.w(toks.Worker, "/api/assignments", body)
			return c
		},
		"owner message kind from a worker": func() int {
			c, _ := e.appendH(toks.Worker, `{"entries":[{"kind":"user","content":{"text":"`+paraphrase+`"}}]}`)
			return c
		},
		"a release that names a shareable class": func() int {
			c, _ := e.w(toks.Worker, "/w/releases", `{"brief":"x","destinations":["public-search"],"class":"internal-shareable"}`)
			return c
		},
	} {
		if c := try(); c == 200 || c == 201 {
			t.Errorf("%s: %d", name, c)
		}
	}
	if _, err := e.svc.Ctl.Get(context.Background(), "leak-1"); err == nil {
		t.Fatal("shareable assignment exists")
	}
}
