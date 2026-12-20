// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// ADR-0025: a conversation in app-b asks to see app-a; only the owner's
// approval lets it read app-a's GitHub repositories (as app-a's reads) and
// confirmed notes, and only until the approval is removed.
func TestAccessRequest(t *testing.T) {
	e := brokerEnv(t)
	bs, err := NewBrokerSet([]Broker{{Name: "repo-read", TokenSHA256: hashKey(repoKey), Actions: []string{"repo.read"}}})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Brokers = bs
	reposPolicy(t, e)
	// app-a has a confirmed note and an unconfirmed one.
	if c, b := e.do(e.owner, req{"POST", "/api/knowledge", `{"project":"app-a","class":"internal-shareable","kind":"decision","title":"Sign-in: OIDC via the proxy","body":"Use the shared OIDC provider."}`, e.ownerHdr()}); c != 201 {
		t.Fatalf("note: %d %v", c, b)
	}
	body := `{"id":"c-b","project":"app-b","responsibility":"conversation","context_class":"internal-shareable","objective":"talk",
 "deadline_hours":24,"budget_usd":1,"scope":{"actions":["model.invoke","repo.read"],"resources":["model:*","repo:*"]}}`
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	toks := e.startBoth(t, "c-b", "tmpl-reasoning")
	list := func() []string {
		b, _ := json.Marshal(map[string]string{"execution_token": toks.Broker})
		c, out := e.do(e.svc.BrokerHandler(), req{"POST", "/b/repos", string(b), map[string]string{"Authorization": "Bearer " + repoKey}})
		if c != 200 {
			t.Fatalf("list: %d %v", c, out)
		}
		var ids []string
		for _, r := range out["repos"].([]any) {
			ids = append(ids, r.(map[string]any)["id"].(string))
		}
		return ids
	}
	decide := func() string {
		b, _ := json.Marshal(map[string]any{"execution_token": toks.Broker, "operation_id": "op-" + t.Name(), "action": "repo.read",
			"resource": map[string]any{"id": "repo:app-a"}, "result_class": "public"})
		_, out := e.do(e.svc.BrokerHandler(), req{"POST", "/b/decide", string(b), map[string]string{"Authorization": "Bearer " + repoKey}})
		return out["outcome"].(string)
	}
	notes := func() (n int) {
		_, b := e.wget(toks.Worker, "/w/context")
		for _, k := range b["knowledge"].([]any) {
			if k.(map[string]any)["project"] == "app-a" {
				n++
			}
		}
		return
	}

	// Before: nothing of app-a.
	if ids := list(); len(ids) != 0 {
		t.Fatalf("before: %v", ids)
	}
	if o := decide(); o != "deny" {
		t.Fatalf("read before approval: %s", o)
	}
	if n := notes(); n != 0 {
		t.Fatalf("notes before: %d", n)
	}
	// Its own project, and an unknown one, can't be asked for.
	if c, _ := e.w(toks.Worker, "/w/access-requests", `{"project":"app-b","why":"x"}`); c != 400 {
		t.Fatal("asked for its own project:", c)
	}
	if c, _ := e.w(toks.Worker, "/w/access-requests", `{"project":"nope","why":"x"}`); c != 400 {
		t.Fatal("asked for an unknown project:", c)
	}
	c, b := e.w(toks.Worker, "/w/access-requests", `{"project":"app-a","why":"the owner said: like we did in app-a"}`)
	if c != 201 {
		t.Fatalf("request: %d %v", c, b)
	}
	id := b["id"].(string)
	// The card says what it would read, and what it still couldn't.
	card := b["card"].(string)
	for _, want := range []string{"app-a, app-p", "1 confirmed note", "app-a-deploy (not on GitHub"} {
		if !strings.Contains(card, want) {
			t.Fatalf("card lacks %q:\n%s", want, card)
		}
	}
	if c, _ := e.w(toks.Worker, "/w/access-requests", `{"project":"app-a","why":"again"}`); c != 400 {
		t.Fatal("asked twice:", c)
	}
	// Pending: still nothing.
	if ids := list(); len(ids) != 0 {
		t.Fatalf("pending: %v", ids)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/access-requests/" + id + "/decide", `{"approve":true}`, e.ownerHdr()}); c != 200 {
		t.Fatalf("approve: %d %v", c, b)
	}
	// Approved: app-a's GitHub repositories, read as app-a's; its confirmed note.
	if ids := list(); strings.Join(ids, ",") != "app-a,app-p" {
		t.Fatalf("approved: %v", ids)
	}
	if o := decide(); o != "allow" {
		t.Fatalf("read after approval: %s", o)
	}
	if n := notes(); n != 1 {
		t.Fatalf("notes after approval: %d", n)
	}
	_, ctx := e.wget(toks.Worker, "/w/context")
	var marked int
	for _, r := range ctx["repos"].([]any) {
		if r.(map[string]any)["project"] == "app-a" {
			marked++
		}
	}
	if marked != 3 {
		t.Fatalf("repositories list doesn't name app-a's: %v", ctx["repos"])
	}
	// GIDEON was told.
	h, _ := e.svc.Ctl.History(context.Background(), "c-b", 0, 1000)
	if last := string(h[len(h)-1].Content); !strings.Contains(last, `"kind":"access"`) || !strings.Contains(last, `"outcome":"approved"`) {
		t.Fatalf("not told: %s", last)
	}
	// Removed: nothing again.
	if c, b := e.do(e.owner, req{"POST", "/api/access-requests/" + id + "/remove", `{}`, e.ownerHdr()}); c != 200 {
		t.Fatalf("remove: %d %v", c, b)
	}
	if ids := list(); len(ids) != 0 {
		t.Fatalf("removed: %v", ids)
	}
	if o := decide(); o != "deny" {
		t.Fatalf("read after removal: %s", o)
	}
	if n := notes(); n != 0 {
		t.Fatalf("notes after removal: %d", n)
	}
	// A request left pending when its conversation ends is moot: not listed, not decidable.
	if c, b := e.w(toks.Worker, "/w/access-requests", `{"project":"app-a","why":"again, later"}`); c != 201 {
		t.Fatalf("second request: %d %v", c, b)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/assignments/c-b/cancel", `{}`, e.ownerHdr()}); c != 200 {
		t.Fatalf("end: %d %v", c, b)
	}
	if _, b := e.do(e.owner, req{"GET", "/api/access-requests?status=pending", "", e.ownerHdr()}); len(b["requests"].([]any)) != 0 {
		t.Fatalf("moot request listed: %v", b)
	}
}
