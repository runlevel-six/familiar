package inventory

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ADR-0024 §2: who may reach whom, from the network policies (NetworkPolicy
// and CiliumNetworkPolicy). A `reaches` relation is what a policy allows, not
// traffic seen: from the workloads a policy applies to (or their namespace)
// to a peer's workloads (or its namespace), or to an outside name or entity.
// Ingress rules give edges from the peer to the policy's workloads. DNS to
// kube-dns is left out: every policy has it, and it says nothing about the
// site. A peer the selectors can't place (match expressions, labels on
// namespaces the inventory doesn't have) is noted as unknown.

const (
	KindNetworkPolicy       = "networkpolicies"
	KindCiliumNetworkPolicy = "ciliumnetworkpolicies"
)

// ExternalID names something outside the cluster's workloads: a DNS name a
// policy allows, a Cilium entity (world, kube-apiserver, host) or a CIDR.
func ExternalID(name string) string { return "external/" + name }

type polWL struct {
	id, ns string
	labels map[string]string
}

type selector struct {
	MatchLabels      map[string]string `json:"matchLabels"`
	MatchExpressions []json.RawMessage `json:"matchExpressions"`
}

type portList []struct {
	Ports []struct {
		Port     string `json:"port"`
		Protocol string `json:"protocol"`
	} `json:"ports"`
}

type cnpRule struct {
	ToEndpoints   []selector `json:"toEndpoints"`
	FromEndpoints []selector `json:"fromEndpoints"`
	ToEntities    []string   `json:"toEntities"`
	FromEntities  []string   `json:"fromEntities"`
	ToFQDNs       []struct {
		MatchName    string `json:"matchName"`
		MatchPattern string `json:"matchPattern"`
	} `json:"toFQDNs"`
	ToCIDR      []string  `json:"toCIDR"`
	FromCIDR    []string  `json:"fromCIDR"`
	ToCIDRSet   []cidrSet `json:"toCIDRSet"`
	FromCIDRSet []cidrSet `json:"fromCIDRSet"`
	// Not read into relations; noted as unknown so nothing is understated
	// (red-team 2026-12-20).
	ToServices json.RawMessage `json:"toServices"`
	ToGroups   json.RawMessage `json:"toGroups"`
	ToPorts    portList        `json:"toPorts"`
}

type cidrSet struct {
	CIDR string `json:"cidr"`
}

// Anywhere and AnyNamespace name peers a policy allows without limit: a rule
// with no peers, or a namespace selector that selects every namespace. They
// are relations like any other, so a deploy card never reads an allow-all
// policy as "nothing reaches in" (red-team 2026-12-20).
const (
	Anywhere     = "anywhere"
	AnyNamespace = "any namespace"
)

type npPeer struct {
	PodSelector       *selector `json:"podSelector"`
	NamespaceSelector *selector `json:"namespaceSelector"`
	IPBlock           *struct {
		CIDR string `json:"cidr"`
	} `json:"ipBlock"`
}

type npRule struct {
	To    []npPeer `json:"to"`
	From  []npPeer `json:"from"`
	Ports []struct {
		Port     any    `json:"port"`
		Protocol string `json:"protocol"`
	} `json:"ports"`
}

// place is where a selector points: workloads, else their namespace.
type place struct {
	ids     []string
	unknown string
}

func (b *builder) policies(lists map[string]json.RawMessage, nsLabels map[string]map[string]string, wls []polWL) error {
	// workloadsIn: the workloads of namespace ns whose labels hold sel; none
	// (or no labels asked) means the namespace itself.
	workloadsIn := func(ns string, labels map[string]string) []string {
		if len(labels) == 0 {
			return []string{NamespaceID(ns)}
		}
		var out []string
		for _, w := range wls {
			if w.ns == ns && labelsMatch(labels, w.labels) {
				out = append(out, w.id)
			}
		}
		if len(out) == 0 {
			return []string{NamespaceID(ns)}
		}
		return out
	}
	// ciliumPlace resolves a Cilium endpoint selector seen from namespace ns.
	ciliumPlace := func(ns string, s selector) place {
		if len(s.MatchExpressions) > 0 && len(s.MatchLabels) == 0 {
			return place{unknown: "match expressions"}
		}
		target, labels := ns, map[string]string{}
		for k, v := range s.MatchLabels {
			k = strings.TrimPrefix(strings.TrimPrefix(k, "k8s:"), "any:")
			if k == "io.kubernetes.pod.namespace" {
				target = v
				continue
			}
			if strings.HasPrefix(k, "io.cilium.k8s.namespace.labels.") {
				return place{unknown: "a selector on namespace labels"}
			}
			labels[k] = v
		}
		if target == "kube-system" && labels["k8s-app"] == "kube-dns" {
			return place{} // DNS: left out
		}
		if _, ok := nsLabels[target]; !ok {
			return place{unknown: "namespace " + target + " isn't in the inventory"}
		}
		return place{ids: workloadsIn(target, labels)}
	}
	// npPlace resolves a NetworkPolicy peer seen from namespace ns.
	npPlace := func(ns string, p npPeer) place {
		if p.IPBlock != nil {
			return place{ids: []string{ExternalID(p.IPBlock.CIDR)}}
		}
		var pods map[string]string
		if p.PodSelector != nil {
			if len(p.PodSelector.MatchExpressions) > 0 {
				return place{unknown: "match expressions"}
			}
			pods = p.PodSelector.MatchLabels
		}
		if p.NamespaceSelector == nil {
			return place{ids: workloadsIn(ns, pods)}
		}
		if len(p.NamespaceSelector.MatchExpressions) > 0 {
			return place{unknown: "match expressions"}
		}
		if len(p.NamespaceSelector.MatchLabels) == 0 {
			return place{ids: []string{ExternalID(AnyNamespace)}} // {}: every namespace, one node
		}
		var out []string
		for n, l := range nsLabels {
			if labelsMatch(p.NamespaceSelector.MatchLabels, l) {
				if n == "kube-system" && pods["k8s-app"] == "kube-dns" {
					continue
				}
				out = append(out, workloadsIn(n, pods)...)
			}
		}
		if len(out) == 0 {
			return place{unknown: "no namespace has the labels it selects"}
		}
		sort.Strings(out)
		return place{ids: out}
	}
	edge := func(from, to []string, ev string) {
		for _, f := range from {
			for _, t := range to {
				if f != t {
					b.rel(Relation{From: f, Rel: "reaches", To: t, Status: Observed, Evidence: ev})
				}
			}
		}
	}
	external := func(name, kind string) string {
		id := ExternalID(name)
		b.ent(Entity{ID: id, Kind: "external", Name: name, Attrs: map[string]any{"type": kind}, Status: Observed, Evidence: "network policy"})
		return id
	}

	cnps, err := decode[struct {
		Metadata meta
		Spec     *struct {
			EndpointSelector selector  `json:"endpointSelector"`
			Egress           []cnpRule `json:"egress"`
			Ingress          []cnpRule `json:"ingress"`
		} `json:"spec"`
	}](lists[KindCiliumNetworkPolicy], KindCiliumNetworkPolicy)
	if err != nil {
		return err
	}
	b.cur = []string{KindCiliumNetworkPolicy}
	for _, p := range cnps {
		m := p.Metadata
		if p.Spec == nil {
			b.unknown = append(b.unknown, fmt.Sprintf("ciliumnetworkpolicy %s/%s: several specs, not read", m.Namespace, m.Name))
			continue
		}
		ev := evidence("ciliumnetworkpolicy", m.Namespace, m.Name)
		subj := ciliumPlace(m.Namespace, p.Spec.EndpointSelector)
		if subj.unknown != "" {
			b.unknown = append(b.unknown, fmt.Sprintf("ciliumnetworkpolicy %s/%s: its own endpoints: %s", m.Namespace, m.Name, subj.unknown))
			continue
		}
		for _, r := range p.Spec.Egress {
			ev := ev + ports(r.ToPorts)
			for _, s := range r.ToEndpoints {
				to := ciliumPlace(m.Namespace, s)
				if to.unknown != "" {
					b.unknown = append(b.unknown, fmt.Sprintf("ciliumnetworkpolicy %s/%s: a peer: %s", m.Namespace, m.Name, to.unknown))
				}
				edge(subj.ids, to.ids, ev)
			}
			for _, e := range r.ToEntities {
				edge(subj.ids, []string{external(e, "entity")}, ev)
			}
			for _, f := range r.ToFQDNs {
				name := f.MatchName
				if name == "" {
					name = f.MatchPattern
				}
				if name != "" {
					edge(subj.ids, []string{external(name, "dns")}, ev)
				}
			}
			for _, c := range r.ToCIDR {
				edge(subj.ids, []string{external(c, "cidr")}, ev)
			}
			for _, c := range r.ToCIDRSet {
				edge(subj.ids, []string{external(c.CIDR, "cidr")}, ev)
			}
			if len(r.ToServices) > 0 || len(r.ToGroups) > 0 {
				b.unknown = append(b.unknown, fmt.Sprintf("ciliumnetworkpolicy %s/%s: services or groups it may reach, not read", m.Namespace, m.Name))
			}
		}
		for _, r := range p.Spec.Ingress {
			ev := ev + ports(r.ToPorts)
			for _, s := range r.FromEndpoints {
				from := ciliumPlace(m.Namespace, s)
				if from.unknown != "" {
					b.unknown = append(b.unknown, fmt.Sprintf("ciliumnetworkpolicy %s/%s: a peer: %s", m.Namespace, m.Name, from.unknown))
				}
				edge(from.ids, subj.ids, ev)
			}
			for _, e := range r.FromEntities {
				edge([]string{external(e, "entity")}, subj.ids, ev)
			}
			for _, c := range r.FromCIDR {
				edge([]string{external(c, "cidr")}, subj.ids, ev)
			}
			for _, c := range r.FromCIDRSet {
				edge([]string{external(c.CIDR, "cidr")}, subj.ids, ev)
			}
		}
	}

	nps, err := decode[struct {
		Metadata meta
		Spec     struct {
			PodSelector selector `json:"podSelector"`
			Egress      []npRule `json:"egress"`
			Ingress     []npRule `json:"ingress"`
		} `json:"spec"`
	}](lists[KindNetworkPolicy], KindNetworkPolicy)
	if err != nil {
		return err
	}
	b.cur = []string{KindNetworkPolicy}
	for _, p := range nps {
		m := p.Metadata
		ev := evidence("networkpolicy", m.Namespace, m.Name)
		if len(p.Spec.PodSelector.MatchExpressions) > 0 {
			b.unknown = append(b.unknown, fmt.Sprintf("networkpolicy %s/%s: its own pods: match expressions", m.Namespace, m.Name))
			continue
		}
		subj := workloadsIn(m.Namespace, p.Spec.PodSelector.MatchLabels)
		kindOf := func(id string) string {
			if n := strings.TrimPrefix(id, "external/"); n == AnyNamespace || n == Anywhere {
				return "any"
			}
			return "cidr"
		}
		for _, r := range p.Spec.Egress {
			if len(r.To) == 0 { // no peers: anywhere
				edge(subj, []string{external(Anywhere, "any")}, ev+npPorts(r))
			}
			for _, peer := range r.To {
				to := npPlace(m.Namespace, peer)
				if to.unknown != "" {
					b.unknown = append(b.unknown, fmt.Sprintf("networkpolicy %s/%s: a peer: %s", m.Namespace, m.Name, to.unknown))
				}
				for _, id := range to.ids {
					if strings.HasPrefix(id, "external/") {
						external(strings.TrimPrefix(id, "external/"), kindOf(id))
					}
				}
				edge(subj, to.ids, ev+npPorts(r))
			}
		}
		for _, r := range p.Spec.Ingress {
			if len(r.From) == 0 { // no peers: from anywhere
				edge([]string{external(Anywhere, "any")}, subj, ev+npPorts(r))
			}
			for _, peer := range r.From {
				from := npPlace(m.Namespace, peer)
				if from.unknown != "" {
					b.unknown = append(b.unknown, fmt.Sprintf("networkpolicy %s/%s: a peer: %s", m.Namespace, m.Name, from.unknown))
				}
				for _, id := range from.ids {
					if strings.HasPrefix(id, "external/") {
						external(strings.TrimPrefix(id, "external/"), kindOf(id))
					}
				}
				edge(from.ids, subj, ev+npPorts(r))
			}
		}
	}
	return nil
}

// ports: " port 5432/TCP, 9090/TCP" for a relation's evidence.
func ports(pl portList) string {
	var ps []string
	for _, p := range pl {
		for _, x := range p.Ports {
			ps = append(ps, x.Port+"/"+x.Protocol)
		}
	}
	if len(ps) == 0 {
		return ""
	}
	return " port " + strings.Join(ps, ", ")
}

func npPorts(r npRule) string {
	var ps []string
	for _, p := range r.Ports {
		ps = append(ps, fmt.Sprint(p.Port)+"/"+p.Protocol)
	}
	if len(ps) == 0 {
		return ""
	}
	return " port " + strings.Join(ps, ", ")
}
