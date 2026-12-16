// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// policyWithGrant is the test policy plus one grant.
func policyWithGrant(t *testing.T, g map[string]any) []byte {
	t.Helper()
	raw, err := os.ReadFile("../policy/testdata/policy.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["grants"] = append(doc["grants"].([]any), g)
	doc["version"] = "v3-example-general"
	b, _ := json.Marshal(doc)
	return b
}

// ADR-0011 addendum: general conversations (project "_site") and site-wide
// notes. The owner records site notes without any grant (a note grants
// nothing); conversations in the site scope need the policy to grant it;
// what they keep is seen by every project's private contexts, never by
// shareable ones.
func TestGeneralConversationsAndSiteNotes(t *testing.T) {
	e := brokerEnv(t)

	// A site-wide note from the owner: no grant for _site needed.
	note := `{"project":"_site","class":"internal-private","kind":"fact","title":"The OSD disk passed its SMART long test","body":"The long self-test completed without error.","observed":"2026-12-15"}`
	if c, b := e.do(e.owner, req{"POST", "/api/knowledge", note, e.ownerHdr()}); c != 201 || b["Status"] != "accepted" || b["Project"] != "_site" {
		t.Fatalf("owner site note: %d %v", c, b)
	}
	// Still an unknown project for anything else, and not a conversation
	// scope until the policy grants it (no implicit authority, S-20).
	if c, _ := e.do(e.owner, req{"POST", "/api/knowledge", `{"project":"nope","class":"internal-private","kind":"fact","title":"x","body":"y"}`, e.ownerHdr()}); c != 400 {
		t.Fatal("note for an unknown project accepted", c)
	}
	general := `{"id":"g-1","project":"_site","responsibility":"conversation","context_class":"internal-private","objective":"talk","deadline_hours":2,"budget_usd":1}`
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments", general, e.ownerHdr()}); c != 400 {
		t.Fatal("general conversation without a grant", c)
	}

	if err := e.svc.Policy.Load(policyWithGrant(t, map[string]any{"id": "g-general", "project": "_site", "responsibility": "*", "authority": "A1",
		"actions": []string{"model.invoke"}, "resources": []string{"model:*"}})); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.svc.Policy.Projects(), "_site") {
		t.Fatal("granted site scope not listed")
	}

	// A general conversation sees the site note, marked site-wide, and what
	// it proposes lands in the site scope.
	wg := e.newTalk(t, "g-2", "_site", "internal-private")
	c, b := e.wget(wg, "/w/context")
	if c != 200 || b["assignment"].(map[string]any)["project"] != "_site" {
		t.Fatalf("general context: %d %v", c, b["assignment"])
	}
	// The scope's actions reach the worker, which offers no read broker
	// outside them.
	if acts, _ := b["assignment"].(map[string]any)["actions"].([]any); len(acts) != 1 || acts[0] != "model.invoke" {
		t.Fatalf("context actions: %v", b["assignment"])
	}
	ks := b["knowledge"].([]any)
	if len(ks) != 1 || ks[0].(map[string]any)["site"] != true {
		t.Fatalf("general context knowledge: %v", ks)
	}
	c, b = e.w(wg, "/w/knowledge", `{"kind":"preference","title":"Reboots go through the owner","body":"Never reboot the node without asking."}`)
	if c != 201 {
		t.Fatalf("general proposal: %d %v", c, b)
	}
	prop := b["id"].(string)
	e.w(wg, "/w/finish", `{"code":"needs_owner"}`)
	if c, b := e.do(e.owner, req{"GET", "/api/knowledge?project=_site&status=proposed", "", e.ownerHdr()}); c != 200 || len(b["knowledge"].([]any)) != 1 {
		t.Fatalf("site proposals: %d %v", c, b)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/knowledge/" + prop + "/decide", `{"action":"accept"}`, e.ownerHdr()}); c != 200 {
		t.Fatal("accept site proposal", c)
	}

	// Every project's private conversations see both; shareable ones,
	// including a shareable general conversation, see neither.
	for _, p := range []string{"app-a", "site"} {
		wp := e.newTalk(t, "g-priv-"+p, p, "internal-private")
		got := e.ctxKnowledge(t, wp)
		if got["The OSD disk passed its SMART long test"] != "accepted/owner" || got["Reboots go through the owner"] != "accepted/gideon" {
			t.Fatalf("%s private context: %v", p, got)
		}
		if _, b := e.wget(wp, "/w/knowledge?q=smart"); len(b["records"].([]any)) != 1 {
			t.Fatalf("%s search of site notes: %v", p, b)
		}
		e.w(wp, "/w/finish", `{"code":"needs_owner"}`)
	}
	for _, p := range []string{"app-a", "_site"} {
		ws := e.newTalk(t, "g-share-"+p[len(p)-1:], p, "internal-shareable")
		if got := e.ctxKnowledge(t, ws); len(got) != 0 {
			t.Fatalf("%s shareable context saw private site notes: %v", p, got)
		}
		e.w(ws, "/w/finish", `{"code":"needs_owner"}`)
	}
	// The site profile still comes only from an import.
	if c, _ := e.w(wg, "/w/knowledge", `{"kind":"profile","title":"x","body":"y"}`); c == 201 {
		t.Fatal("profile record proposed")
	}
}
