package inventory

import (
	"slices"
	"strings"
	"testing"
)

// ADR-0024 §2: `reaches` from the network policies, shaped like the site's
// own (a Cilium egress policy to another namespace's workload, DNS, an
// outside name and the API server; a NetworkPolicy letting a namespace in).
func TestReachesFromPolicies(t *testing.T) {
	l := fixture()
	l[KindNamespace] = items(`{"metadata":{"name":"shop"}}`, `{"metadata":{"name":"db"}}`,
		`{"metadata":{"name":"monitoring","labels":{"team":"ops"}}}`, `{"metadata":{"name":"kube-system"}}`)
	l[KindCiliumNetworkPolicy] = items(`{"metadata":{"name":"web-egress","namespace":"shop"},"spec":{
	  "endpointSelector":{"matchLabels":{"app":"web"}},
	  "egress":[
	    {"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"db","app":"pg"}}],"toPorts":[{"ports":[{"port":"5432","protocol":"TCP"}]}]},
	    {"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s-app":"kube-dns"}}],"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}]}]},
	    {"toFQDNs":[{"matchName":"api.stripe.example"},{"matchPattern":"*.cdn.example"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},
	    {"toEntities":["kube-apiserver"]},
	    {"toEndpoints":[{"matchExpressions":[{"key":"app","operator":"Exists"}]}]}]}}`,
		`{"metadata":{"name":"multi","namespace":"shop"},"specs":[{"endpointSelector":{}}]}`)
	l[KindNetworkPolicy] = items(`{"metadata":{"name":"pg-in","namespace":"db"},"spec":{
	  "podSelector":{"matchLabels":{"app":"pg"}},
	  "ingress":[{"from":[{"namespaceSelector":{"matchLabels":{"team":"ops"}}}],"ports":[{"port":9187,"protocol":"TCP"}]}]}}`)
	r, err := Normalize(l)
	if err != nil {
		t.Fatal(err)
	}
	web, pg := WorkloadID("shop", "Deployment", "web"), WorkloadID("db", "StatefulSet", "pg")
	for _, c := range []struct{ from, to string }{
		{web, pg}, // across namespaces, to the workload the labels pick
		{web, ExternalID("api.stripe.example")}, {web, ExternalID("*.cdn.example")},
		{web, ExternalID("kube-apiserver")},
		{NamespaceID("monitoring"), pg}, // ingress: from a namespace chosen by its labels
	} {
		if !hasRel(r, c.from, "reaches", c.to, Observed) {
			t.Errorf("missing %s reaches %s", c.from, c.to)
		}
	}
	for _, x := range r.Relations {
		if x.Rel == "reaches" && strings.Contains(x.To, "kube-system") {
			t.Errorf("DNS kept: %+v", x)
		}
		if x.From == web && x.To == pg && !strings.Contains(x.Evidence, "5432/TCP") {
			t.Errorf("ports not in the evidence: %q", x.Evidence)
		}
	}
	ext := slices.IndexFunc(r.Entities, func(e Entity) bool { return e.ID == ExternalID("api.stripe.example") })
	if ext < 0 || r.Entities[ext].Kind != "external" || r.Entities[ext].Attrs["type"] != "dns" {
		t.Fatalf("outside name: %+v", r.Entities)
	}
	if !slices.ContainsFunc(r.Unknown, func(u string) bool { return strings.Contains(u, "web-egress: a peer: match expressions") }) {
		t.Errorf("an unplaceable peer wasn't noted: %v", r.Unknown)
	}
}
