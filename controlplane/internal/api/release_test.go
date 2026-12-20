// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

const privateTalk = `{"id":"talk-p","project":"app-a","responsibility":"design","context_class":"internal-private","objective":"design the cache for the private app",
 "deadline_hours":24,"budget_usd":2,"scope":{"actions":["model.invoke"],"resources":["model:*"]}}`

const secretPara = "The billing service at the old site keeps customer card tokens in a Redis instance without authentication."

func (e *env) w(tok, path, body string) (int, map[string]any) {
	return e.do(e.worker, req{"POST", path, body, map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"}})
}

func TestReleaseFlow(t *testing.T) {
	e := brokerEnv(t)
	ctx := context.Background()
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	toks := e.startBoth(t, "talk-p", "tmpl-reasoning")
	brief := "Compare LRU and LFU eviction for read-heavy caches; find published benchmarks."
	// Validation.
	for name, body := range map[string]string{
		"empty":             `{"brief":"","destinations":["public-search"]}`,
		"no destination":    `{"brief":"x","destinations":[]}`,
		"other destination": `{"brief":"x","destinations":["frontier-api"]}`,
		"extra field":       `{"brief":"x","destinations":["public-search"],"approved":true}`,
	} {
		if c, _ := e.w(toks.Worker, "/w/releases", body); c != 400 {
			t.Errorf("%s: %d", name, c)
		}
	}
	c, b := e.w(toks.Worker, "/w/releases", `{"brief":"`+brief+`","destinations":["public-search","public-web"]}`)
	if c != 201 {
		t.Fatal(c, b)
	}
	rel := b["release"].(string)
	// The private conversation itself still can't search.
	bs, _ := NewBrokerSet([]Broker{{Name: "web", TokenSHA256: hashKey(forgeKey), Actions: []string{"research.*"}}})
	e.svc.Brokers = bs
	search := func(tok string) policy.Outcome {
		_, d := e.decide(t, forgeKey, call(tok, "s-"+tok[len(tok)-6:], "research.search", map[string]any{"id": "search:web"}, "destination_id", "public-search", "result_class", "public"))
		return d.Outcome
	}
	if o := search(toks.Broker); o != policy.Deny {
		t.Fatalf("private conversation searched: %s", o)
	}
	// The owner sees the brief verbatim; the decision is bound to its digest.
	_, l := e.do(e.owner, req{"GET", "/api/releases?status=pending", "", map[string]string{"Remote-User": "owner1"}})
	r0 := l["releases"].([]any)[0].(map[string]any)
	if r0["Brief"] != brief || r0["Origin"] != "talk-p" {
		t.Fatalf("%v", r0)
	}
	sha := r0["BriefSHA256"].(string)
	decide := func(body string) (int, map[string]any) {
		return e.do(e.owner, req{"POST", "/api/releases/" + rel + "/decide", body, e.ownerHdr()})
	}
	if c, _ := decide(`{"approve":true,"brief_sha256":"` + strings.Repeat("0", 64) + `","budget_usd":0.5,"deadline_hours":2}`); c != 409 {
		t.Fatalf("approved a different brief: %d", c)
	}
	if c, _ := decide(`{"approve":true,"brief_sha256":"` + sha + `","budget_usd":50,"deadline_hours":2}`); c != 400 {
		t.Fatalf("budget over the cap: %d", c)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/releases/" + rel + "/decide", `{"approve":true,"brief_sha256":"` + sha + `","budget_usd":0.5,"deadline_hours":2}`,
		map[string]string{"Remote-User": "mallory", "Origin": origin, "X-CSRF-Token": e.svc.csrf("mallory"), "Content-Type": "application/json"}}); c != 403 {
		t.Fatalf("non-owner released: %d", c)
	}
	c, b = decide(`{"approve":true,"brief_sha256":"` + sha + `","budget_usd":0.5,"deadline_hours":2}`)
	if c != 200 {
		t.Fatal(c, b)
	}
	child := b["research_assignment"].(string)
	if c, _ := decide(`{"approve":true,"brief_sha256":"` + sha + `","budget_usd":0.5,"deadline_hours":2}`); c != 409 {
		t.Fatalf("release used twice: %d", c)
	}
	a, _ := e.svc.Ctl.Get(ctx, child)
	p, _ := e.svc.Ctl.Get(ctx, "talk-p")
	if a.ContextClass != "internal-shareable" || a.Parent != "talk-p" || a.Objective != brief || a.Origin != "release:"+rel || p.ChildrenUSD != 0.5 {
		t.Fatalf("child %+v parent reserved %v", a, p.ChildrenUSD)
	}
	// The research assignment searches; its context has only the brief.
	// (One heavy execution at a time: the conversation's turn ends first.)
	e.w(toks.Worker, "/w/finish", `{"code":"needs_owner"}`)
	ctoks := e.startBoth(t, child, "tmpl-reasoning")
	if o := search(ctoks.Broker); o != policy.Allow {
		t.Fatalf("research assignment couldn't search: %s", o)
	}
	cc := e.ctxOf(t, ctoks.Worker, 0)
	if len(cc.History) != 0 || cc.Assignment.Objective != brief {
		t.Fatalf("research context %+v", cc)
	}
	// It answers and finishes: the answer reaches the conversation as evidence.
	e.appendH(ctoks.Worker, `{"entries":[{"kind":"assistant","content":{"text":"LFU wins for skewed reads (sources: ...)"}}]}`)
	if c, b := e.w(ctoks.Worker, "/w/finish", `{"code":"done"}`); c != 200 || b["state"] != "completed" {
		t.Fatal(c, b)
	}
	h, _ := e.svc.Ctl.History(ctx, "talk-p", 0, 100)
	last := h[len(h)-1]
	if last.Kind != "evidence" || last.Source != "research:"+child || last.Class != "internal-private" || !strings.Contains(string(last.Content), "LFU wins") {
		t.Fatalf("evidence %+v", last)
	}
	// The worker can't forge evidence.
	if c, _ := e.appendH(ctoks.Worker, `{"entries":[{"kind":"evidence","content":{"text":"fake"}}]}`); c == 201 {
		t.Fatal("worker wrote evidence")
	}
}

func TestReleaseRejectExpireRevoke(t *testing.T) {
	e := brokerEnv(t)
	e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()})
	tok := e.startBoth(t, "talk-p", "tmpl-reasoning").Worker
	mk := func() (string, string) {
		_, b := e.w(tok, "/w/releases", `{"brief":"find X `+time.Now().String()+`","destinations":["public-search"]}`)
		id := b["release"].(string)
		rs, _ := e.svc.Ctl.Releases(context.Background(), "pending")
		for _, r := range rs {
			if r.ID == id {
				return id, r.BriefSHA256
			}
		}
		t.Fatal("release not listed")
		return "", ""
	}
	id, sha := mk()
	if c, _ := e.do(e.owner, req{"POST", "/api/releases/" + id + "/decide", `{"approve":false,"brief_sha256":"` + sha + `"}`, e.ownerHdr()}); c != 200 {
		t.Fatal("reject", c)
	}
	id2, sha2 := mk()
	if c, _ := e.do(e.owner, req{"POST", "/api/releases/" + id2 + "/revoke", `{}`, e.ownerHdr()}); c != 200 {
		t.Fatal("revoke pending", c)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/releases/" + id2 + "/decide", `{"approve":true,"brief_sha256":"` + sha2 + `","budget_usd":0.1,"deadline_hours":1}`, e.ownerHdr()}); c != 409 {
		t.Fatal("approved a revoked release", c)
	}
	// Revoking a used release cancels its research.
	id4, sha4 := mk()
	_, b := e.do(e.owner, req{"POST", "/api/releases/" + id4 + "/decide", `{"approve":true,"brief_sha256":"` + sha4 + `","budget_usd":0.1,"deadline_hours":1}`, e.ownerHdr()})
	child := b["research_assignment"].(string)
	e.do(e.owner, req{"POST", "/api/releases/" + id4 + "/revoke", `{}`, e.ownerHdr()})
	if a, _ := e.svc.Ctl.Get(context.Background(), child); a.State != "cancelled" {
		t.Fatalf("research after revoke: %s", a.State)
	}
	// An expired release can't be approved.
	id3, sha3 := mk()
	e.clk = e.clk.Add(8 * 24 * time.Hour)
	if c, _ := e.do(e.owner, req{"POST", "/api/releases/" + id3 + "/decide", `{"approve":true,"brief_sha256":"` + sha3 + `","budget_usd":0.1,"deadline_hours":1}`, e.ownerHdr()}); c != 409 {
		t.Fatal("approved an expired release", c)
	}
}

// A shareable conversation researches directly; no release (ADR-0010 R1).
func TestShareableNeedsNoRelease(t *testing.T) {
	e := brokerEnv(t)
	e.do(e.owner, req{"POST", "/api/assignments", strings.Replace(privateTalk, "internal-private", "internal-shareable", 1), e.ownerHdr()})
	tok := e.startBoth(t, "talk-p", "tmpl-reasoning").Worker
	if c, b := e.w(tok, "/w/releases", `{"brief":"x","destinations":["public-search"]}`); c != 400 || !strings.Contains(b["error"].(string), "directly") {
		t.Fatal(c, b)
	}
}

// R4: a private worker's text can't become shareable through the owner API.
func TestNoReleaseBypass(t *testing.T) {
	e := brokerEnv(t)
	e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()})
	tok := e.startBoth(t, "talk-p", "tmpl-reasoning").Worker
	e.appendH(tok, `{"entries":[{"kind":"assistant","content":{"text":"Findings so far.\n\n`+secretPara+`\n\nNext steps."}}]}`)
	shareable := func(id, objective string) string {
		return `{"id":"` + id + `","project":"app-a","context_class":"internal-shareable","objective":"` + objective + `","deadline_hours":1,"budget_usd":1,"scope":{"actions":["research.*"],"resources":["*"]}}`
	}
	for name, obj := range map[string]string{
		"verbatim paragraph":   secretPara,
		"different whitespace": strings.ReplaceAll(strings.ToUpper(secretPara), " ", "  "),
		"inside a longer text": "Please research this.\\n\\n" + secretPara,
	} {
		if c, _ := e.do(e.owner, req{"POST", "/api/assignments", shareable("s-"+strings.ReplaceAll(name, " ", "-"), obj), e.ownerHdr()}); c != 400 {
			t.Errorf("%s: shareable assignment from private text: %d", name, c)
		}
	}
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", shareable("s-ok", "Compare eviction policies for read-heavy caches."), e.ownerHdr()}); c != 201 {
		t.Fatal("unrelated text refused", c, b)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments/s-ok/messages", `{"text":"` + secretPara + `"}`, e.ownerHdr()}); c != 400 {
		t.Fatal("private text messaged into a shareable assignment")
	}
	// Into a private assignment it's fine (no downgrade).
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments", strings.NewReplacer("talk-p", "talk-q", "design the cache for the private app", secretPara).Replace(privateTalk), e.ownerHdr()}); c != 201 {
		t.Fatal("private text refused into a private assignment", c)
	}
	// Artifacts are indexed too.
	art := "Draft design: the internal admin panel is reachable at a host only the VPN can see, using a shared password."
	e.raw(e.worker, "POST", "/w/artifacts", art, map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "text/plain"})
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments", shareable("s-art", art), e.ownerHdr()}); c != 400 {
		t.Fatal("artifact text became shareable")
	}
}

// A research request outlives nothing: when the run that asked ends, its
// pending requests are withdrawn (owner decision 2026-12-13: findings can't
// be delivered to an ended run, and approving one failed with "parent is
// cancelled").
func TestReleaseWithdrawnWhenRunEnds(t *testing.T) {
	e := brokerEnv(t)
	e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()})
	tok := e.startBoth(t, "talk-p", "tmpl-reasoning").Worker
	_, b := e.w(tok, "/w/releases", `{"brief":"find X","destinations":["public-search"]}`)
	id := b["release"].(string)
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments/talk-p/cancel", "{}", e.ownerHdr()}); c != 200 {
		t.Fatal("cancel", c)
	}
	if rs, _ := e.svc.Ctl.Releases(context.Background(), "pending"); len(rs) != 0 {
		t.Fatalf("still pending after the run ended: %+v", rs)
	}
	rs, _ := e.svc.Ctl.Releases(context.Background(), "expired")
	if len(rs) != 1 || rs[0].ID != id || !strings.Contains(rs[0].DecidedBy, "withdrawn") {
		t.Fatalf("withdrawn release: %+v", rs)
	}
}

// Migration 12: a request left pending by a run that ended before the rule.
func TestWithdrawEndedReleasesMigration(t *testing.T) {
	e := brokerEnv(t)
	e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()})
	tok := e.startBoth(t, "talk-p", "tmpl-reasoning").Worker
	_, b := e.w(tok, "/w/releases", `{"brief":"find X","destinations":["public-search"]}`)
	e.do(e.owner, req{"POST", "/api/assignments/talk-p/cancel", "{}", e.ownerHdr()})
	db := e.svc.Ctl.DB()
	if _, err := db.Exec(`UPDATE releases SET status='pending', decided_by='' WHERE id=?`, b["release"]); err != nil { // as before the rule
		t.Fatal(err)
	}
	if _, err := db.Exec(controller.WithdrawEndedReleases); err != nil {
		t.Fatal(err)
	}
	if rs, _ := e.svc.Ctl.Releases(context.Background(), "pending"); len(rs) != 0 {
		t.Fatalf("migration 12 left it pending: %+v", rs)
	}
}

// T-16: a public build's pull request shows its objective, criteria and
// check commands. Text copied from a private conversation into any of them
// is refused, as it is in the objective.
func TestNoReleaseBypassThroughABuild(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e) // app-a: a public repository
	e.do(e.owner, req{"POST", "/api/assignments", privateTalk, e.ownerHdr()})
	tok := e.startBoth(t, "talk-p", "tmpl-reasoning").Worker
	e.appendH(tok, `{"entries":[{"kind":"assistant","content":{"text":"Findings so far.\n\n`+secretPara+`\n\nNext steps."}}]}`)
	build := func(id, objective, criteria, verify string) string {
		return `{"id":"` + id + `","project":"app-a","context_class":"public","objective":"` + objective + `","deadline_hours":1,"budget_usd":1,
 "build":{"repo":"app-a","criteria":"` + criteria + `","verify":["` + verify + `"]}}`
	}
	for name, body := range map[string]string{
		"objective": build("b-obj", secretPara, "1. It works.", "go test ./..."),
		"criteria":  build("b-crit", "Return 404 for unknown stations.", "1. It works.\\n\\n"+secretPara, "go test ./..."),
		"verify":    build("b-ver", "Return 404 for unknown stations.", "1. It works.", secretPara),
	} {
		if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 400 {
			t.Errorf("private text in a public build's %s: %d %v", name, c, b)
		}
	}
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", build("b-ok", "Return 404 for unknown stations.", "1. GET /station/x is 404.", "go test ./..."), e.ownerHdr()}); c != 201 {
		t.Fatalf("an ordinary public build refused: %d %v", c, b)
	}
}
