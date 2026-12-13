// SPDX-License-Identifier: Apache-2.0

package api

import (
	"strings"
	"testing"
	"time"
)

// M2.3: GIDEON proposes classifications, the owner decides; accepted facts
// shape the right-sizing report and nothing else (S-20).
func TestEndorsements(t *testing.T) {
	e := brokerEnv(t)
	e.clk = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	seedDays(t, e, "workload/shop/Deployment/web", 10, 1<<30)
	action := func() (string, bool) {
		_, b := e.do(e.owner, req{"GET", "/api/resources/rightsizing", "", e.ownerHdr()})
		p := b["proposals"].([]any)[0].(map[string]any)
		return p["action"].(string), p["owner_review"].(bool)
	}
	if a, review := action(); a != "decrease" || !review {
		t.Fatalf("unendorsed: %s review=%v", a, review)
	}

	// Without the inventory grant a worker can't propose.
	w := e.inventoryWorker(t, "end-nogrant", "internal-private")
	prop := `{"subject":"workload/shop/Deployment/web","key":"criticality","value":"low","rationale":"a demo shop"}`
	if c, _ := e.w(w, "/w/inventory/endorsements", prop); c != 403 {
		t.Fatal("proposal without a grant:", c)
	}
	e.do(e.owner, req{"POST", "/api/assignments/end-nogrant/cancel", "{}", e.ownerHdr()})
	inventoryPolicy(t, e)
	w = e.inventoryWorker(t, "end-ok", "internal-private")
	c, b := e.w(w, "/w/inventory/endorsements", prop)
	if c != 201 || b["status"] != "proposed" {
		t.Fatal(c, b)
	}
	id := b["id"].(string)
	for _, bad := range []string{
		`{"subject":"workload/familiar-v3/Deployment/familiar-control","key":"management","value":"managed","rationale":"x"}`,
		`{"subject":"workload/shop/Deployment/web","key":"criticality","value":"trivial","rationale":"x"}`,
		`{"subject":"nonsense","key":"criticality","value":"low","rationale":"x"}`,
		`{"subject":"workload/shop/Deployment/web","key":"grant","value":"admin","rationale":"x"}`,
	} {
		if c, _ := e.w(w, "/w/inventory/endorsements", bad); c != 404 && c != 400 {
			t.Errorf("accepted %s: %d", bad, c)
		}
	}
	// A proposal changes nothing until the owner accepts it.
	if a, review := action(); a != "decrease" || !review {
		t.Fatalf("a proposal took effect: %s %v", a, review)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/endorsements/" + id + "/decide", `{"accept":true}`, e.ownerHdr()}); c != 200 {
		t.Fatal("accept:", c)
	}
	if a, review := action(); a != "decrease" || review {
		t.Fatalf("low criticality: %s review=%v", a, review)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/endorsements/" + id + "/decide", `{"accept":false}`, e.ownerHdr()}); c != 422 {
		t.Fatal("decided twice:", c)
	}
	// The owner's namespace fact applies; the entity's own fact beats it.
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/endorsements", `{"subject":"namespace/shop","key":"management","value":"unmanaged","rationale":"vendor-managed"}`, e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	if a, _ := action(); a != "exclude" {
		t.Fatalf("unmanaged namespace: %s", a)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/endorsements", `{"subject":"workload/shop/Deployment/web","key":"management","value":"managed","rationale":"ours"}`, e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	if a, _ := action(); a != "decrease" {
		t.Fatalf("entity fact should beat its namespace's: %s", a)
	}
	// Observe-only: still proposals, but every one for the owner's review.
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/endorsements", `{"subject":"workload/shop/Deployment/web","key":"management","value":"observe-only","rationale":"watch it"}`, e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	if a, review := action(); a != "decrease" || !review {
		t.Fatalf("observe-only must be proposal-only: %s review=%v", a, review)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/inventory/endorsements/x/decide", `{nope`, e.ownerHdr()}); c != 400 || strings.Count(mustJSON(b), "error") != 1 {
		t.Fatalf("malformed decide: %d %v", c, b)
	}
	// Re-endorsing supersedes; history is kept.
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/endorsements", `{"subject":"workload/shop/Deployment/web","key":"criticality","value":"excluded","rationale":"leave it"}`, e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	_, all := e.do(e.owner, req{"GET", "/api/inventory/endorsements", "", e.ownerHdr()})
	if s := mustJSON(all); !strings.Contains(s, `"status":"superseded"`) {
		t.Fatalf("history: %s", s)
	}
	if a, _ := action(); a != "exclude" {
		t.Fatalf("criticality excluded: %s", a)
	}
	// Endorsement grants nothing: "managed" doesn't make forge actions
	// possible for an assignment.
	body := `{"id":"end-forge","project":"app-a","context_class":"internal-private","objective":"x","deadline_hours":1,"budget_usd":1,
	 "scope":{"actions":["forge.*"],"resources":["*"]}}`
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	_, d := e.decide(t, forgeKey, call(e.startBoth(t, "end-forge", "tmpl-reasoning").Broker, "m1", "forge.pull_request.merge", map[string]any{"id": "repo:app-a"}))
	if d.Outcome == "allow" {
		t.Fatalf("an endorsement granted an action: %+v", d)
	}
}

func TestInventoryDrift(t *testing.T) {
	e := brokerEnv(t)
	e.clk = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	col := func(deploys ...string) string {
		m := map[string][]string{"namespaces": {`{"metadata":{"name":"shop"}}`, `{"metadata":{"name":"db"}}`, `{"metadata":{"name":"familiar-v3"}}`}}
		for _, d := range deploys {
			m["deployments"] = append(m["deployments"], `{"metadata":{"name":"`+d+`","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"c","image":"i"}]}}}}`)
		}
		return lists(m)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", col("web", "old"), e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	for _, b := range []string{
		`{"subject":"namespace/shop","key":"criticality","value":"medium","rationale":"x"}`,
		`{"subject":"workload/shop/Deployment/old","key":"criticality","value":"low","rationale":"x"}`,
		`{"subject":"workload/gone/Deployment/never","key":"management","value":"managed","rationale":"x"}`,
		`{"subject":"workload/familiar-v3/Deployment/familiar-control","key":"protected","value":"true","rationale":"x"}`,
	} {
		if c, _ := e.do(e.owner, req{"POST", "/api/inventory/endorsements", b, e.ownerHdr()}); c != 201 {
			t.Fatal(c, b)
		}
	}
	e.clk = e.clk.Add(time.Hour)
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", col("web"), e.ownerHdr()}); c != 201 { // "old" is gone
		t.Fatal(c)
	}
	_, d := e.do(e.owner, req{"GET", "/api/inventory/drift", "", e.ownerHdr()})
	s := mustJSON(d)
	if !strings.Contains(s, `"subject":"workload/gone/Deployment/never"`) || !strings.Contains(mustJSON(d["endorsed_but_stale"]), "workload/shop/Deployment/old") {
		t.Fatalf("drift: %s", s)
	}
	un := mustJSON(d["unclassified_namespaces"])
	if !strings.Contains(un, `"db"`) || strings.Contains(un, `"shop"`) {
		t.Fatalf("unclassified: %s", un)
	}
	// Workers: same gate as the inventory, familiar's namespaces left out.
	inventoryPolicy(t, e)
	w := e.inventoryWorker(t, "drift-w", "internal-private")
	c, wd := e.wget(w, "/w/inventory/drift")
	if c != 200 || strings.Contains(mustJSON(wd), "familiar-") {
		t.Fatalf("worker drift: %d %s", c, mustJSON(wd))
	}
}

// Proposals don't pile up: a new one replaces the pending one for the same
// subject and key, one repeating the accepted value is refused, and
// accepting closes the other pending values for that key (found in the
// owner's first review of them: two runs proposed overlapping sets).
func TestEndorsementProposalsDontPileUp(t *testing.T) {
	e := brokerEnv(t)
	inventoryPolicy(t, e)
	w := e.inventoryWorker(t, "pile", "internal-private")
	prop := func(key, value string) (int, map[string]any) {
		return e.w(w, "/w/inventory/endorsements", `{"subject":"namespace/shop","key":"`+key+`","value":"`+value+`","rationale":"r"}`)
	}
	pending := func() []string {
		_, b := e.do(e.owner, req{"GET", "/api/inventory/endorsements?status=proposed", "", e.ownerHdr()})
		var out []string
		for _, x := range b["endorsements"].([]any) {
			m := x.(map[string]any)
			out = append(out, m["key"].(string)+"="+m["value"].(string))
		}
		return out
	}
	if c, _ := prop("criticality", "high"); c != 201 {
		t.Fatal(c)
	}
	c, b := prop("criticality", "protected")
	if c != 201 {
		t.Fatal(c, b)
	}
	if c, _ := prop("management", "observe-only"); c != 201 {
		t.Fatal(c)
	}
	if p := strings.Join(pending(), ","); p != "criticality=protected,management=observe-only" && p != "management=observe-only,criticality=protected" {
		t.Fatalf("pending: %s", p)
	}
	// An older duplicate (made before this rule) is closed by accepting.
	if _, err := e.svc.Ctl.DB().Exec(`INSERT INTO inventory_endorsements(id,subject,key,value,rationale,status,source,assignment_id,decided_by,created_ns,updated_ns)
		VALUES('end-old','namespace/shop','criticality','low','r','proposed','execution:1','pile','',1,1)`); err != nil {
		t.Fatal(err)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/endorsements/" + b["id"].(string) + "/decide", `{"accept":true}`, e.ownerHdr()}); c != 200 {
		t.Fatal("accept:", c)
	}
	if p := strings.Join(pending(), ","); p != "management=observe-only" {
		t.Fatalf("after accepting criticality: %s", p)
	}
	if c, _ := prop("criticality", "protected"); c != 422 {
		t.Fatal("re-proposing the accepted value:", c)
	}
}
