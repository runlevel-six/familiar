// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

// The owner chooses a class's version (ADR-0026): a new one is offered once,
// new work takes the choice, and work already started keeps its own.
func TestModelClassChoice(t *testing.T) {
	e := brokerEnv(t)
	ctx := context.Background()
	load := func(versions ...string) {
		t.Helper()
		raw, err := os.ReadFile("../policy/testdata/policy.json")
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		vs := []map[string]string{}
		for _, v := range versions {
			vs = append(vs, map[string]string{"id": v, "about": "about " + v})
		}
		doc["models"] = []map[string]any{{"class": "opus", "versions": vs}}
		src, _ := json.Marshal(doc)
		if err := e.svc.Policy.Load(src); err != nil {
			t.Fatal(err)
		}
	}
	class := func() map[string]any {
		t.Helper()
		c, b := e.do(e.owner, req{"GET", "/api/models", "", e.ownerHdr()})
		if c != 200 {
			t.Fatal(c, b)
		}
		return b["classes"].([]any)[0].(map[string]any)
	}
	want := func(active, offer string) {
		t.Helper()
		if m := class(); m["active"] != active || m["offer"] != offer {
			t.Fatalf("active %v offer %v, want %q %q", m["active"], m["offer"], active, offer)
		}
	}
	choose := func(version, newest string) int {
		c, _ := e.do(e.owner, req{"POST", "/api/models/opus", `{"version":"` + version + `","newest":"` + newest + `"}`, e.ownerHdr()})
		return c
	}
	started := func(id, model string) string {
		t.Helper()
		body := `{"id":"` + id + `","project":"app-a","responsibility":"conversation","context_class":"internal-private","objective":"talk","deadline_hours":2,"budget_usd":1,"model":"` + model + `"}`
		if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
			t.Fatal(c, b)
		}
		e.startBoth(t, id, "tmpl-reasoning")
		a, err := e.svc.Ctl.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return a.Model
	}

	load("claude-opus-5-5")
	want("claude-opus-5-5", "")
	load("claude-opus-5-5", "claude-opus-5-6")
	want("claude-opus-5-5", "claude-opus-5-6") // offered, and nothing changed
	if class()["versions"].([]any)[1].(map[string]any)["label"] != "Opus 5.6" {
		t.Fatal(class())
	}
	if m := started("m-old", ""); m != "claude-opus-5-5" {
		t.Fatal("new work before a choice:", m)
	}
	if m := started("m-try", "claude-opus-5-6"); m != "claude-opus-5-6" {
		t.Fatal("tried in one conversation:", m)
	}
	if c := choose("claude-opus-5-7", "claude-opus-5-6"); c != 400 {
		t.Fatal("a version the policy doesn't list:", c)
	}
	if c := choose("claude-opus-5-6", "claude-opus-5-5"); c != 409 {
		t.Fatal("a stale page decided:", c)
	}
	if c := choose("claude-opus-5-5", "claude-opus-5-6"); c != 200 {
		t.Fatal(c)
	}
	want("claude-opus-5-5", "") // kept: not asked again
	if c := choose("claude-opus-5-6", "claude-opus-5-6"); c != 200 {
		t.Fatal(c)
	}
	want("claude-opus-5-6", "")
	if m := started("m-new", ""); m != "claude-opus-5-6" {
		t.Fatal("new work after the choice:", m)
	}
	if a, _ := e.svc.Ctl.Get(ctx, "m-old"); a.Model != "claude-opus-5-5" {
		t.Fatal("work already started moved to", a.Model)
	}
	load("claude-opus-5-5", "claude-opus-5-6", "claude-opus-5-7")
	want("claude-opus-5-6", "claude-opus-5-7") // the next one is offered again
	load("claude-opus-5-5")
	want("claude-opus-5-5", "") // the chosen one was withdrawn: back to one that is offered
}
