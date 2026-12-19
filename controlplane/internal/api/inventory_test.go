// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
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
		"persistentvolumeclaims": {}, "storageclasses": {}, "pods": {}, "applications": {}, "networkpolicies": {}, "ciliumnetworkpolicies": {},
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

// inventoryPolicy grants inventory.read in app-a (what a site policy PR
// would add): the template may do it, a grant covers it, a rule allows it.
func inventoryPolicy(t *testing.T, e *env) {
	t.Helper()
	raw, err := os.ReadFile("../policy/testdata/policy.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	for _, x := range doc["templates"].([]any) {
		if m := x.(map[string]any); m["id"] == "tmpl-reasoning" {
			m["actions"] = append(m["actions"].([]any), "inventory.read")
		}
	}
	doc["grants"] = append(doc["grants"].([]any), map[string]any{"id": "g-inventory", "project": "app-a", "responsibility": "*",
		"actions": []string{"inventory.read"}, "resources": []string{"inventory:*"}, "authority": "A1"})
	doc["rules"] = append(doc["rules"].([]any), map[string]any{"id": "inventory-read", "actions": []string{"inventory.read"}, "effect": "allow"})
	b, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(b); err != nil {
		t.Fatal(err)
	}
}

func (e *env) inventoryWorker(t *testing.T, id, class string) string {
	t.Helper()
	body := `{"id":"` + id + `","project":"app-a","context_class":"` + class + `","objective":"x","deadline_hours":1,"budget_usd":1,
	 "scope":{"actions":["model.invoke","inventory.read"],"resources":["model:*","inventory:*"]}}`
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatal(c, b)
	}
	return e.startBoth(t, id, "tmpl-reasoning").Worker
}

// Workers read the inventory only when the policy allows it, only in
// private work, and never familiar's own namespaces.
func TestInventoryWorkerReads(t *testing.T) {
	e := brokerEnv(t)
	col := lists(map[string][]string{
		"namespaces": {`{"metadata":{"name":"shop"}}`, `{"metadata":{"name":"familiar-v3"}}`},
		"deployments": {`{"metadata":{"name":"web","namespace":"shop"},"spec":{"template":{"spec":{"containers":[{"name":"c","image":"img/web:1"}]}}}}`,
			`{"metadata":{"name":"familiar-control","namespace":"familiar-v3"},"spec":{"template":{"spec":{"containers":[{"name":"c","image":"img/web:1"}]}}}}`}})
	if c, _ := e.do(e.owner, req{"POST", "/api/inventory/collections", col, e.ownerHdr()}); c != 201 {
		t.Fatal(c)
	}
	// The default policy has no grant: refused, and audited.
	w := e.inventoryWorker(t, "inv-nogrant", "internal-private")
	if c, b := e.wget(w, "/w/inventory"); c != 403 {
		t.Fatal("read without a grant:", c, b)
	}
	if !strings.Contains(e.auditW.String(), `"action":"inventory.read"`) {
		t.Fatal("refusal not audited")
	}
	e.do(e.owner, req{"POST", "/api/assignments/inv-nogrant/cancel", "{}", e.ownerHdr()})

	inventoryPolicy(t, e)
	w = e.inventoryWorker(t, "inv-private", "internal-private")
	c, b := e.wget(w, "/w/inventory")
	if c != 200 {
		t.Fatal(c, b)
	}
	s := mustJSON(b)
	if !strings.Contains(s, "workload/shop/Deployment/web") || strings.Contains(s, "familiar-v3") || strings.Contains(s, "familiar-control") {
		t.Fatalf("worker view: %s", s)
	}
	if c, b := e.wget(w, "/w/inventory/relations?id=image/img/web:1"); c != 200 || strings.Contains(mustJSON(b), "familiar-") {
		t.Fatalf("relations leak familiar's namespaces: %d %v", c, b)
	}
	if c, _ := e.wget(w, "/w/inventory/relations?id=workload/familiar-v3/Deployment/familiar-control"); c != 404 {
		t.Fatal("a hidden entity's relations:", c)
	}
	// ADR-0024 §4: neighbours, one or two relations out; images aren't walked
	// through (the shared image would lead into familiar's namespace), and
	// familiar's own stay hidden.
	c, b = e.wget(w, "/w/inventory/neighbors?id=workload/shop/Deployment/web&depth=2")
	if c != 200 || !strings.Contains(mustJSON(b), "namespace/shop") || strings.Contains(mustJSON(b), "familiar-") {
		t.Fatalf("neighbors: %d %v", c, b)
	}
	if c, _ := e.wget(w, "/w/inventory/neighbors?id=workload/familiar-v3/Deployment/familiar-control"); c != 404 {
		t.Fatal("a hidden entity's neighbours:", c)
	}
	e.do(e.owner, req{"POST", "/api/assignments/inv-private/cancel", "{}", e.ownerHdr()})

	// Shareable work never reads it, whatever the policy says.
	w = e.inventoryWorker(t, "inv-share", "internal-shareable")
	if c, _ := e.wget(w, "/w/inventory"); c != 403 {
		t.Fatal("shareable read:", c)
	}
}

// The in-cluster collector (M2.2, owner 2026-12-13) sends collections as its
// own broker identity holding inventory.collect; any other broker is refused.
func TestInventoryFromCollectorBroker(t *testing.T) {
	e := newEnv(t)
	const collectorKey = "inventory-collector-key-0123456789"
	bs, err := NewBrokerSet([]Broker{
		{Name: "inventory-collector-v3", TokenSHA256: hashKey(collectorKey), Actions: []string{"inventory.collect"}},
		{Name: "model", TokenSHA256: hashKey(modelKey), Actions: []string{"model.invoke"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.Brokers = bs
	col := clusterLists("web")
	post := func(key string) (int, map[string]any) {
		return e.do(e.svc.BrokerHandler(), req{"POST", "/b/inventory", col, map[string]string{"Authorization": "Bearer " + key}})
	}
	if c, _ := post(modelKey); c != 403 {
		t.Fatal("a broker without inventory.collect:", c)
	}
	if c, _ := post("nope"); c != 401 {
		t.Fatal("unknown broker:", c)
	}
	c, b := post(collectorKey)
	if c != 201 || b["complete"] != true {
		t.Fatalf("collector: %d %v", c, b)
	}
	if !strings.Contains(e.auditW.String(), `"actor":"broker:inventory-collector-v3"`) {
		t.Fatal("collection not audited as the collector")
	}
}

// ADR-0024 §3: one entity's page has its relations both ways, each
// neighbour's kind and name, and what the owner endorsed about it.
func TestInventoryEntityPage(t *testing.T) {
	e := newEnv(t)
	if c, b := e.do(e.owner, req{"POST", "/api/inventory/collections", clusterLists("web"), e.ownerHdr()}); c != 201 {
		t.Fatalf("collection: %d %v", c, b)
	}
	c, b := e.do(e.owner, req{"GET", "/api/inventory/entity?id=" + url.QueryEscape("service/shop/web"), "", e.ownerHdr()})
	if c != 200 {
		t.Fatalf("entity: %d %v", c, b)
	}
	if b["entity"].(map[string]any)["name"] != "web" {
		t.Fatalf("entity: %v", b["entity"])
	}
	rels := b["relations"].([]any)
	names := b["names"].(map[string]any)
	var selects bool
	for _, r := range rels {
		x := r.(map[string]any)
		if x["rel"] == "selects" && x["to"] == "workload/shop/Deployment/web" {
			selects = true
		}
	}
	if !selects || names["workload/shop/Deployment/web"].(map[string]any)["kind"] != "workload" || names["namespace/shop"] == nil {
		t.Fatalf("relations %v names %v", rels, names)
	}
	if c, _ := e.do(e.owner, req{"GET", "/api/inventory/entity?id=service/shop/nope", "", e.ownerHdr()}); c != 404 {
		t.Fatalf("unknown entity: %d", c)
	}
}

// ADR-0024 §3: the overview has a node per namespace and an edge where a
// policy lets one reach another; a namespace's map has its own things in
// layers, and the peers outside it.
func TestSiteMapGraph(t *testing.T) {
	e := newEnv(t)
	m := map[string][]string{
		"namespaces": {`{"metadata":{"name":"shop"}}`, `{"metadata":{"name":"db"}}`}, "statefulsets": {`{"metadata":{"name":"pg","namespace":"db"},
		  "spec":{"replicas":2,"template":{"metadata":{"labels":{"app":"pg"}},"spec":{"containers":[{"name":"pg","image":"postgres:17","resources":{"requests":{"memory":"512Mi"}}}]}}}}`},
		"deployments": {`{"metadata":{"name":"web","namespace":"shop"},"spec":{"template":{"metadata":{"labels":{"app":"web"}},
		  "spec":{"containers":[{"name":"c","image":"img/web:1","resources":{"requests":{"memory":"1Gi"}}}]}}}}`},
		"daemonsets": {}, "cronjobs": {}, "ingresses": {}, "persistentvolumeclaims": {}, "storageclasses": {}, "pods": {}, "applications": {}, "networkpolicies": {},
		"services":              {`{"metadata":{"name":"web","namespace":"shop"},"spec":{"selector":{"app":"web"}}}`},
		"ciliumnetworkpolicies": {`{"metadata":{"name":"web-out","namespace":"shop"},"spec":{"endpointSelector":{"matchLabels":{"app":"web"}},"egress":[{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"db","app":"pg"}}],"toPorts":[{"ports":[{"port":"5432","protocol":"TCP"}]}]},{"toFQDNs":[{"matchName":"api.example"}]}]}}`},
	}
	if c, b := e.do(e.owner, req{"POST", "/api/inventory/collections", lists(m), e.ownerHdr()}); c != 201 || b["complete"] != true {
		t.Fatalf("collection: %d %v", c, b)
	}
	c, b := e.do(e.owner, req{"GET", "/api/inventory/graph", "", e.ownerHdr()})
	if c != 200 {
		t.Fatalf("overview: %d %v", c, b)
	}
	nodes := map[string]map[string]any{}
	for _, n := range b["nodes"].([]any) {
		nodes[n.(map[string]any)["id"].(string)] = n.(map[string]any)
	}
	if nodes["namespace/db"]["memory_mib"] != float64(1024) || nodes["namespace/shop"]["outside"] != float64(1) {
		t.Fatalf("nodes: %v", nodes)
	}
	es := b["edges"].([]any)
	if len(es) != 1 || es[0].(map[string]any)["from"] != "namespace/shop" || es[0].(map[string]any)["to"] != "namespace/db" ||
		es[0].(map[string]any)["ports"].([]any)[0] != "5432/TCP" {
		t.Fatalf("edges: %v", es)
	}
	c, b = e.do(e.owner, req{"GET", "/api/inventory/graph?namespace=shop", "", e.ownerHdr()})
	if c != 200 {
		t.Fatalf("namespace map: %d %v", c, b)
	}
	peers, layers := 0, map[string]float64{}
	for _, n := range b["nodes"].([]any) {
		x := n.(map[string]any)
		layers[x["id"].(string)] = x["layer"].(float64)
		if x["peer"] == true {
			peers++
		}
	}
	if layers["service/shop/web"] != 2 || layers["workload/shop/Deployment/web"] != 3 || layers["workload/db/StatefulSet/pg"] != 6 || peers != 2 {
		t.Fatalf("namespace map nodes: %v (peers %d)", layers, peers)
	}
	if c, _ := e.do(e.owner, req{"GET", "/api/inventory/graph?namespace=nope", "", e.ownerHdr()}); c != 404 {
		t.Fatalf("unknown namespace: %d", c)
	}
}
