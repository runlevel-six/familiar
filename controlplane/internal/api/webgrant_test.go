// SPDX-License-Identifier: Apache-2.0
package api

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// A project whose policy grants no web research (2026-12-23: GIDEON was
// offered search there, and every call was refused): the form is told, the
// worker is told, and a brief that couldn't be researched is refused before
// the owner is asked to release it.
func TestNoWebGrantIsSaidUpFront(t *testing.T) {
	e := brokerEnv(t)
	projects := func() []any {
		t.Helper()
		c, b := e.do(e.owner, req{"GET", "/api/projects", "", e.ownerHdr()})
		if c != 200 {
			t.Fatal(c, b)
		}
		return b["web"].([]any)
	}
	conv := func(id, class string) string {
		t.Helper()
		body := `{"id":"` + id + `","project":"app-a","responsibility":"conversation","context_class":"` + class + `","objective":"talk","deadline_hours":2,"budget_usd":1}`
		if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
			t.Fatal(c, b)
		}
		return e.startBoth(t, id, "tmpl-reasoning").Worker
	}
	if !slices.Contains(projects(), any("app-a")) {
		t.Fatal("app-a's research grant isn't listed")
	}
	if w := e.ctxOf(t, conv("w-1", "internal-shareable"), 0).Web; !w.Search {
		t.Fatalf("granted, but not offered: %+v", w)
	}

	raw, err := os.ReadFile("../policy/testdata/policy.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	for _, g := range doc["grants"].([]any) {
		g := g.(map[string]any)
		g["actions"] = slices.DeleteFunc(g["actions"].([]any), func(a any) bool { return strings.HasPrefix(a.(string), "research.") })
		if len(g["actions"].([]any)) == 0 {
			g["actions"] = []any{"model.invoke"}
		}
	}
	src, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(src); err != nil {
		t.Fatal(err)
	}
	if p := projects(); len(p) != 0 {
		t.Fatal("still listed:", p)
	}
	if w := e.ctxOf(t, conv("w-2", "internal-shareable"), 0).Web; w.Search || w.Fetch {
		t.Fatalf("offered without a grant: %+v", w)
	}
	private := conv("w-3", "internal-private")
	if w := e.ctxOf(t, private, 0).Web; w.Search {
		t.Fatalf("briefs offered without a grant: %+v", w)
	}
	c, b := e.w(private, "/w/releases", `{"brief":"Compare public feed readers.","destinations":["public-search"]}`)
	if c != 400 || !strings.Contains(b["error"].(string), "web research") {
		t.Fatalf("brief accepted: %d %v", c, b)
	}
}
