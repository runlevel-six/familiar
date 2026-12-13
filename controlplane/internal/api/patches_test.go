// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/history"
)

// Both site reads (history and inventory) for app-a.
func siteReadPolicy(t *testing.T, e *env) {
	t.Helper()
	raw, _ := os.ReadFile("../policy/testdata/v3-policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	for _, x := range doc["templates"].([]any) {
		if m := x.(map[string]any); m["id"] == "tmpl-reasoning" {
			m["actions"] = append(m["actions"].([]any), "history.read", "inventory.read")
		}
	}
	doc["grants"] = append(doc["grants"].([]any), map[string]any{"id": "g-site", "project": "app-a", "responsibility": "*",
		"actions": []string{"history.read", "inventory.read"}, "resources": []string{"history:*", "inventory:*"}, "authority": "A1"})
	doc["rules"] = append(doc["rules"].([]any), map[string]any{"id": "site-read", "actions": []string{"history.read", "inventory.read"}, "effect": "allow"})
	b, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(b); err != nil {
		t.Fatal(err)
	}
}

// seedWorkloads writes days of the same memory profile for several
// workloads (a day is written whole, as the collector does).
func seedWorkloads(t *testing.T, e *env, days int, request float64, workloads ...string) {
	t.Helper()
	st := history.NewStore(e.svc.Ctl.DB())
	today := e.clk.UTC().Truncate(24 * time.Hour)
	for d := 1; d <= days; d++ {
		day := today.AddDate(0, 0, -d).Format("2006-01-02")
		var rows []history.DayRow
		var facts []history.DayFacts
		for _, w := range workloads {
			h := history.New(history.MemV1)
			steps := history.NewSteps(288)
			for i := range 288 {
				h.Add(float64(100<<20 + (i%50)*(1<<20)))
				steps.Set(i)
			}
			rows = append(rows, history.DayRow{Day: day, Workload: w, Container: "c", Revision: "r1", Metric: "mem_ws", Hist: h, Steps: steps, StepSeconds: 300, Query: "q"})
			facts = append(facts, history.DayFacts{Workload: w, Container: "c", Revision: "r1", RequestBytes: &request})
		}
		if err := st.WriteDay(context.Background(), day, rows, facts, 1, 1, e.clk); err != nil {
			t.Fatal(err)
		}
	}
}

// M2.5: each increase and decrease becomes an exact patch of the memory
// request, with the live request and limit and the Argo CD source from the
// inventory; the worker needs both reads and never sees familiar's own.
func TestRightsizingPatches(t *testing.T) {
	e := brokerEnv(t)
	e.clk = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	seedWorkloads(t, e, 10, 1<<30, "workload/shop/Deployment/web", // decrease
		"workload/familiar-v3/Deployment/familiar-control", // excluded, hidden
		"workload/kube-system/StaticPod/etcd-node1")        // no GitOps object
	col := lists(map[string][]string{
		"namespaces": {`{"metadata":{"name":"shop"}}`},
		"deployments": {`{"metadata":{"name":"web","namespace":"shop"},"spec":{"template":{"spec":{"containers":[
			{"name":"c","image":"img/web:1","resources":{"requests":{"memory":"1Gi"},"limits":{"memory":"2Gi"}}}]}}}}`},
		"applications": {`{"metadata":{"name":"shop","namespace":"argocd"},"spec":{"source":{"repoURL":"https://git.example.org/shop-deploy","path":"app"},
			"destination":{"namespace":"shop"}},"status":{"resources":[{"group":"apps","kind":"Deployment","namespace":"shop","name":"web"}]}}`}})
	if c, b := e.do(e.owner, req{"POST", "/api/inventory/collections", col, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	c, b := e.do(e.owner, req{"GET", "/api/resources/patches?days=14", "", e.ownerHdr()})
	if c != 200 {
		t.Fatal(c, b)
	}
	ps := b["patches"].([]any)
	if len(ps) != 1 {
		t.Fatalf("patches: %s", mustJSON(b))
	}
	p := ps[0].(map[string]any)
	if p["workload"] != "workload/shop/Deployment/web" || p["current"] != "1Gi" || p["limit"] != "2Gi" || p["app"] != "shop" ||
		p["repo"] != "https://git.example.org/shop-deploy" || p["path"] != "app" {
		t.Fatalf("patch: %s", mustJSON(p))
	}
	y := p["yaml"].(string)
	if !strings.Contains(y, "kind: Deployment") || !strings.Contains(y, "memory: "+p["request"].(string)) || strings.Contains(y, "limits") {
		t.Fatalf("yaml:\n%s", y)
	}
	// Static pods aren't right-sized at all (kubelet-managed: never scheduled
	// or evicted), so they're neither patched nor listed as skipped; the
	// report keeps their use, excluded with the reason.
	if s := mustJSON(b); strings.Contains(s, "StaticPod") {
		t.Fatalf("a static pod reached the patches: %s", s)
	}
	_, rep := e.do(e.owner, req{"GET", "/api/resources/rightsizing", "", e.ownerHdr()})
	found := false
	for _, x := range rep["proposals"].([]any) {
		p := x.(map[string]any)
		if strings.Contains(p["workload"].(string), "/StaticPod/") {
			found = true
			if p["action"] != "exclude" || p["proposed_bytes"].(float64) != 0 || p["scheduling_delta"].(float64) != 0 ||
				!strings.Contains(mustJSON(p["reasons"]), "static pod") || p["stats"].(map[string]any)["max"].(float64) == 0 {
				t.Fatalf("static pod row: %s", mustJSON(p))
			}
		}
	}
	if !found {
		t.Fatal("the static pod's row (with its use) should stay in the report")
	}
	// Compact report: rows, about a third of the JSON.
	_, full := e.do(e.owner, req{"GET", "/api/resources/rightsizing", "", e.ownerHdr()})
	_, compact := e.do(e.owner, req{"GET", "/api/resources/rightsizing?format=compact", "", e.ownerHdr()})
	if rows := compact["rows"].([]any); len(rows) != len(full["proposals"].([]any)) || len(mustJSON(compact)) >= len(mustJSON(full)) {
		t.Fatalf("compact: %s", mustJSON(compact))
	}

	// Workers: history.read alone isn't enough (patches carry inventory facts).
	historyPolicy(t, e)
	body := `{"id":"pt-hist","project":"app-a","context_class":"internal-private","objective":"x","deadline_hours":1,"budget_usd":1,
	 "scope":{"actions":["model.invoke","history.read","inventory.read"],"resources":["model:*","history:*","inventory:*"]}}`
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	w := e.startBoth(t, "pt-hist", "tmpl-reasoning").Worker
	if c, _ := e.wget(w, "/w/resources/patches"); c != 403 {
		t.Fatal("patches without inventory.read:", c)
	}
	e.do(e.owner, req{"POST", "/api/assignments/pt-hist/cancel", "{}", e.ownerHdr()})
	siteReadPolicy(t, e)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", strings.Replace(body, "pt-hist", "pt-ok", 1), e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	w = e.startBoth(t, "pt-ok", "tmpl-reasoning").Worker
	c, b = e.wget(w, "/w/resources/patches")
	if c != 200 || len(b["patches"].([]any)) != 1 || strings.Contains(mustJSON(b), "familiar-") {
		t.Fatalf("worker patches: %d %s", c, mustJSON(b))
	}
	if c, b := e.wget(w, "/w/resources/patches?action=exclude,increase,decrease"); c != 200 || strings.Contains(mustJSON(b), "familiar-") {
		t.Fatalf("worker skipped list shows familiar's own: %d %s", c, mustJSON(b))
	}
}
