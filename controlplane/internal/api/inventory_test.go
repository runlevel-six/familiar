// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func lists(m map[string][]string) string {
	out := map[string]json.RawMessage{}
	for k, objs := range m {
		out[k] = json.RawMessage(`{"items":[` + strings.Join(objs, ",") + `]}`)
	}
	b, _ := json.Marshal(map[string]any{"source": "kubectl@test", "lists": out})
	return string(b)
}

// Every kind, so the collection is complete; extra workloads by name.
func clusterLists(workloads ...string) string {
	m := map[string][]string{
		"namespaces": {`{"metadata":{"name":"shop"}}`}, "statefulsets": {}, "daemonsets": {}, "cronjobs": {}, "ingresses": {},
		"persistentvolumeclaims": {}, "storageclasses": {}, "pods": {}, "applications": {},
		"services": {`{"metadata":{"name":"web","namespace":"shop"},"spec":{"selector":{"app":"web"}}}`},
	}
	for _, w := range workloads {
		m["deployments"] = append(m["deployments"], `{"metadata":{"name":"`+w+`","namespace":"shop"},"spec":{"template":{"metadata":{"labels":{"app":"`+w+`"}},
		  "spec":{"containers":[{"name":"c","image":"img/`+w+`:1","env":[{"name":"TOKEN","value":"hunter2"}]}]}}}}`)
	}
	return lists(m)
}

func (e *env) entities(t *testing.T, query string) []map[string]any {
	t.Helper()
	c, b := e.do(e.owner, req{"GET", "/api/inventory?" + query, "", e.ownerHdr()})
	if c != 200 {
		t.Fatal(c, b)
	}
	var out []map[string]any
	for _, x := range b["entities"].([]any) {
		out = append(out, x.(map[string]any))
	}
	return out
}

func TestInventoryCollectionsAndStaleness(t *testing.T) {
	e := newEnv(t)
	e.clk = time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	c, b := e.do(e.owner, req{"POST", "/api/inventory/collections", clusterLists("web", "worker"), e.ownerHdr()})
	if c != 201 || b["complete"] != true {
		t.Fatal(c, b)
	}
	ws := e.entities(t, "kind=workload")
	if len(ws) != 2 || ws[0]["stale"] != false || ws[0]["status"] != "observed" {
		t.Fatalf("workloads: %v", ws)
	}
	_, rb := e.do(e.owner, req{"GET", "/api/inventory/relations?id=workload/shop/Deployment/web", "", e.ownerHdr()})
	found := false
	for _, x := range rb["relations"].([]any) {
		r := x.(map[string]any)
		found = found || (r["from"] == "service/shop/web" && r["rel"] == "selects" && r["status"] == "inferred")
	}
	if !found {
		t.Fatalf("relations: %v", rb)
	}
	// A collection that didn't read the deployments list (here: only
	// namespaces, as a read-only identity might be limited) claims nothing
	// about workloads.
	e.clk = e.clk.Add(time.Hour)
	partial := lists(map[string][]string{"namespaces": {`{"metadata":{"name":"shop"}}`}})
	if c, b := e.do(e.owner, req{"POST", "/api/inventory/collections", partial, e.ownerHdr()}); c != 201 || b["complete"] != false {
		t.Fatal(c, b)
	}
	for _, w := range e.entities(t, "kind=workload") {
		if w["stale"] != false {
			t.Fatalf("a collection that didn't read deployments marked %v stale", w["id"])
		}
	}
	// One that read deployments without "worker": stale, kept, with its
	// history. Its image too: no workload list shows it any more.
	e.clk = e.clk.Add(time.Hour)
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", clusterLists("web"), e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	stale := map[string]bool{}
	for _, w := range e.entities(t, "") {
		stale[w["id"].(string)] = w["stale"].(bool)
	}
	if stale["workload/shop/Deployment/web"] || !stale["workload/shop/Deployment/worker"] || !stale["image/img/worker:1"] || stale["image/img/web:1"] || stale["namespace/shop"] {
		t.Fatalf("stale: %v", stale)
	}
	// An image a Deployment and a CronJob share isn't stale after a
	// collection that read only CronJobs (and found none): the deployments
	// list, which would show it, wasn't read.
	e.clk = e.clk.Add(time.Hour)
	both := lists(map[string][]string{
		"deployments": {`{"metadata":{"name":"web","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"c","image":"img/shared:1"}]}}}}`},
		"cronjobs": {`{"metadata":{"name":"nightly","namespace":"shop"},"spec":{"schedule":"0 3 * * *",
	  "jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"n","image":"img/shared:1"}]}}}}}}`}})
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", both, e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	e.clk = e.clk.Add(time.Hour)
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", lists(map[string][]string{"cronjobs": {}}), e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	for _, x := range e.entities(t, "kind=image") {
		if x["id"] == "image/img/shared:1" && x["stale"] != false {
			t.Fatal("a CronJob-only collection made a Deployment's image stale")
		}
	}
	if c, b := e.do(e.owner, req{"GET", "/api/inventory/collections", "", e.ownerHdr()}); c != 200 || len(b["collections"].([]any)) != 5 {
		t.Fatal(c, b)
	}
	if !strings.Contains(e.auditW.String(), `"kind":"inventory.collected"`) {
		t.Fatal("collection not audited")
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// Only the projection is stored, whoever collected; Secrets and unknown
// kinds are refused; the owner alone collects and reads.
func TestInventoryBoundaries(t *testing.T) {
	e := newEnv(t)
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", clusterLists("web"), e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	_, all := e.do(e.owner, req{"GET", "/api/inventory", "", e.ownerHdr()})
	if s := mustJSON(all); strings.Contains(s, "hunter2") || strings.Contains(s, "TOKEN") {
		t.Fatal("an env value was stored")
	}
	for _, body := range []string{
		lists(map[string][]string{"secrets": {`{"metadata":{"name":"s","namespace":"shop"},"data":{"k":"aHVudGVyMg=="}}`}}),
		lists(map[string][]string{"configmaps": {}}),
		`{"source":"kubectl@test","lists":{}}`,
		`{"source":"bad source!","lists":{"namespaces":{"items":[]}}}`,
	} {
		if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", body, e.ownerHdr()}); c != 400 {
			t.Errorf("accepted %.60s: %d", body, c)
		}
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", clusterLists("web"), with(e.ownerHdr(), "X-CSRF-Token", "")}); c != 403 {
		t.Error("collection without CSRF:", c)
	}
	if c, _ := e.do(e.owner, req{"GET", "/api/inventory", "", with(e.ownerHdr(), "Remote-User", "someone")}); c != 403 && c != 401 {
		t.Error("another user read the inventory:", c)
	}
	// A real cluster's lists are megabytes, above the API's usual 64 KiB.
	var many []string
	for i := range 2000 {
		many = append(many, fmt.Sprintf(`{"metadata":{"name":"ns-%04d-%s"}}`, i, strings.Repeat("x", 40)))
	}
	big := lists(map[string][]string{"namespaces": many})
	if len(big) < 100<<10 {
		t.Fatal("fixture too small")
	}
	if c, b := e.do(e.owner, req{"POST", "/api/inventory/collections", big, e.ownerHdr()}); c != 201 {
		t.Fatal("large collection:", c, b)
	}
}
