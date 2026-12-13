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

// seedHistory writes three days of memory for a workload and one of
// familiar's own, the way the collector would.
func seedHistory(t *testing.T, e *env) {
	t.Helper()
	st := history.NewStore(e.svc.Ctl.DB())
	today := e.clk.UTC().Truncate(24 * time.Hour)
	for d := 1; d <= 3; d++ {
		day := today.AddDate(0, 0, -d).Format("2006-01-02")
		var rows []history.DayRow
		for _, w := range []string{"workload/shop/Deployment/web", "workload/familiar-v3/Deployment/familiar-control"} {
			h := history.New(history.MemV1)
			steps := history.NewSteps(288)
			for i := range 288 {
				h.Add(float64(100<<20 + i*(1<<18)))
				steps.Set(i)
			}
			rows = append(rows, history.DayRow{Day: day, Workload: w, Container: "c", Revision: "r1", Metric: "mem_ws", Hist: h, Steps: steps, StepSeconds: 300, Query: "q"})
		}
		req := float64(256 << 20)
		facts := []history.DayFacts{{Workload: "workload/shop/Deployment/web", Container: "c", Revision: "r1", RequestBytes: &req}}
		if err := st.WriteDay(context.Background(), day, rows, facts, 10, 1000, e.clk); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResourceUsage(t *testing.T) {
	e := brokerEnv(t)
	seedHistory(t, e)
	c, b := e.do(e.owner, req{"GET", "/api/resources/usage?days=3", "", e.ownerHdr()})
	if c != 200 {
		t.Fatal(c, b)
	}
	us := b["usage"].([]any)
	if len(us) != 2 {
		t.Fatalf("owner sees %d", len(us))
	}
	var web map[string]any
	for _, x := range us {
		if m := x.(map[string]any); m["workload"] == "workload/shop/Deployment/web" {
			web = m
		}
	}
	mem := web["memory_working_set_bytes"].(map[string]any)
	if web["days_with_data"] != 3.0 || web["coverage"] != 1.0 || mem["max"].(float64) < 170<<20 || web["memory_request_bytes"] != float64(256<<20) {
		t.Fatalf("web: %v", web)
	}
	if web["memory_limit_bytes"] != nil || web["restarts"] != nil {
		t.Fatalf("unavailable facts must be null, not zero: %v", web)
	}
	if c, b := e.do(e.owner, req{"GET", "/api/resources/collections", "", e.ownerHdr()}); c != 200 || len(b["days"].([]any)) != 3 {
		t.Fatal(c, b)
	}
	if c, _ := e.do(e.owner, req{"GET", "/api/resources/usage?days=0", "", e.ownerHdr()}); c != 400 {
		t.Fatal("days=0:", c)
	}

	// Workers: denied without the policy's grant.
	w := e.inventoryWorker(t, "res-nogrant", "internal-private")
	if c, _ := e.wget(w, "/w/resources/usage"); c != 403 {
		t.Fatal("read without a grant:", c)
	}
	e.do(e.owner, req{"POST", "/api/assignments/res-nogrant/cancel", "{}", e.ownerHdr()})
	historyPolicy(t, e)
	body := `{"id":"res-ok","project":"app-a","context_class":"internal-private","objective":"x","deadline_hours":1,"budget_usd":1,
	 "scope":{"actions":["model.invoke","history.read"],"resources":["model:*","history:*"]}}`
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	w = e.startBoth(t, "res-ok", "tmpl-reasoning").Worker
	c, b = e.wget(w, "/w/resources/usage?days=3")
	if c != 200 || len(b["usage"].([]any)) != 1 || strings.Contains(mustJSON(b), "familiar-") {
		t.Fatalf("worker view: %d %s", c, mustJSON(b))
	}
	if c, b := e.wget(w, "/w/resources/rightsizing?days=3"); c != 200 || strings.Contains(mustJSON(b), "familiar-") || len(b["proposals"].([]any)) != 1 {
		t.Fatalf("worker report: %d %s", c, mustJSON(b))
	}
	e.do(e.owner, req{"POST", "/api/assignments/res-ok/cancel", "{}", e.ownerHdr()})
	body = strings.Replace(strings.Replace(body, "res-ok", "res-share", 1), "internal-private", "internal-shareable", 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	w = e.startBoth(t, "res-share", "tmpl-reasoning").Worker
	if c, _ := e.wget(w, "/w/resources/usage"); c != 403 {
		t.Fatal("shareable read:", c)
	}
}

func historyPolicy(t *testing.T, e *env) {
	t.Helper()
	raw, _ := os.ReadFile("../policy/testdata/v3-policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	for _, x := range doc["templates"].([]any) {
		if m := x.(map[string]any); m["id"] == "tmpl-reasoning" {
			m["actions"] = append(m["actions"].([]any), "history.read")
		}
	}
	doc["grants"] = append(doc["grants"].([]any), map[string]any{"id": "g-history", "project": "app-a", "responsibility": "*",
		"actions": []string{"history.read"}, "resources": []string{"history:*"}, "authority": "A1"})
	doc["rules"] = append(doc["rules"].([]any), map[string]any{"id": "history-read", "actions": []string{"history.read"}, "effect": "allow"})
	b, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(b); err != nil {
		t.Fatal(err)
	}
}

func seedDays(t *testing.T, e *env, workload string, days int, request float64) {
	t.Helper()
	st := history.NewStore(e.svc.Ctl.DB())
	today := e.clk.UTC().Truncate(24 * time.Hour)
	for d := 1; d <= days; d++ {
		day := today.AddDate(0, 0, -d).Format("2006-01-02")
		h := history.New(history.MemV1)
		steps := history.NewSteps(288)
		for i := range 288 {
			h.Add(float64(100<<20 + (i%50)*(1<<20)))
			steps.Set(i)
		}
		rows := []history.DayRow{{Day: day, Workload: workload, Container: "c", Revision: "r1", Metric: "mem_ws", Hist: h, Steps: steps, StepSeconds: 300, Query: "q"}}
		facts := []history.DayFacts{{Workload: workload, Container: "c", Revision: "r1", RequestBytes: &request}}
		if err := st.WriteDay(context.Background(), day, rows, facts, 1, 1, e.clk); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRightsizingReport(t *testing.T) {
	e := brokerEnv(t)
	e.clk = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	seedDays(t, e, "workload/shop/Deployment/web", 10, 1<<30) // 1 GiB request, peak ~150 MiB
	get := func() map[string]any {
		c, b := e.do(e.owner, req{"GET", "/api/resources/rightsizing?days=14", "", e.ownerHdr()})
		if c != 200 {
			t.Fatal(c, b)
		}
		return b
	}
	b := get()
	p := b["proposals"].([]any)[0].(map[string]any)
	if p["action"] != "decrease" || p["owner_review"] != true || p["proposed_bytes"].(float64) < 0.7*(1<<30)-1 {
		t.Fatalf("proposal: %v", p)
	}
	if p["target_bytes"].(float64) > 256<<20 {
		t.Fatalf("target should follow the evidence (~150 MiB × margins): %v", p["target_bytes"])
	}
	if c, b := e.do(e.owner, req{"GET", "/api/resources/rightsizing?action=increase,decrease", "", e.ownerHdr()}); c != 200 || len(b["proposals"].([]any)) != 1 {
		t.Fatalf("action filter: %v", b)
	}
	// Short history defers.
	e2 := brokerEnv(t)
	e2.clk = e.clk
	seedDays(t, e2, "workload/shop/Deployment/new", 3, 1<<30)
	c, b2 := e2.do(e2.owner, req{"GET", "/api/resources/rightsizing", "", e2.ownerHdr()})
	if c != 200 || b2["proposals"].([]any)[0].(map[string]any)["action"] != "defer" {
		t.Fatalf("short history: %v", b2)
	}
	// Familiar's own workloads are excluded.
	e3 := brokerEnv(t)
	e3.clk = e.clk
	seedDays(t, e3, "workload/familiar-v3/Deployment/familiar-control", 10, 1<<30)
	_, b3 := e3.do(e3.owner, req{"GET", "/api/resources/rightsizing", "", e3.ownerHdr()})
	if b3["proposals"].([]any)[0].(map[string]any)["action"] != "exclude" {
		t.Fatalf("familiar's workload: %v", b3)
	}
	// The owner's policy data changes the method (Q1): with min_days 30,
	// ten days defer.
	raw, _ := os.ReadFile("../policy/testdata/v3-policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["data"].(map[string]any)["rightsizing"] = map[string]any{"min_days": 30}
	nb, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(nb); err != nil {
		t.Fatal(err)
	}
	if a := get()["proposals"].([]any)[0].(map[string]any)["action"]; a != "defer" {
		t.Fatalf("min_days from the policy ignored: %v", a)
	}
	if c, b := e.do(e.owner, req{"GET", "/api/resources/rightsizing?action=increase,decrease", "", e.ownerHdr()}); c != 200 || len(b["proposals"].([]any)) != 0 {
		t.Fatalf("a deferred proposal passed the action filter: %v", b)
	}
}

// Physical risk apart from scheduling headroom (T-19): cutting requests
// below the aggregate working set's observed peak is called out.
func TestRightsizingPhysicalCheck(t *testing.T) {
	for _, c := range []struct {
		peak float64
		warn bool
	}{{900 << 20, true}, {500 << 20, false}} {
		e := brokerEnv(t)
		e.clk = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
		seedDays(t, e, "workload/shop/Deployment/web", 10, 1<<30)
		st := history.NewStore(e.svc.Ctl.DB())
		day := e.clk.Truncate(24*time.Hour).AddDate(0, 0, -2)
		pts := []history.ClusterPoint{{TS: day.Add(time.Hour), Metric: "requests_mem", Max: 1.1 * (1 << 30)},
			{TS: day.Add(time.Hour), Metric: "workload_mem_ws", Max: c.peak}}
		if err := st.WriteCluster(context.Background(), day.Format("2006-01-02"), pts, 1, 1, e.clk); err != nil {
			t.Fatal(err)
		}
		_, b := e.do(e.owner, req{"GET", "/api/resources/rightsizing", "", e.ownerHdr()})
		got, _ := b["summary"].(map[string]any)["physical_check"].(string)
		if strings.HasPrefix(got, "requests after these proposals would be below") != c.warn {
			t.Fatalf("peak %v: %q (summary %v)", c.peak, got, b["summary"])
		}
	}
}
