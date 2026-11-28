// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/ingressauth"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/prom"
)

// Querier is the subset of prom.Client used here.
type Querier interface {
	Query(ctx context.Context, promql string) ([]prom.Sample, error)
}

// Exposure classes, most exposed first (design §6.1). Exposure is judged
// from live configuration only: the UniFi port forwards (through
// Prometheus), the LoadBalancer and NodePort Services they land on, and each
// Ingress route's auth annotations. Never from DNS: a client can send any
// host name to a forwarded port.
const (
	// A forward lands on the workload itself: a LoadBalancer or NodePort
	// Service selecting it, or its host-network port. Any login is the
	// app's own and unknown here.
	exInternetDirect = "internet_direct"
	// Routed by a forwarded ingress controller, with no auth annotation
	// and no source allowlist.
	exInternetNoLogin = "internet_no_login"
	// As above, but only Traefik middlewares are named: one may require a
	// login; the name doesn't say.
	exInternetUnknownAuth = "internet_unknown_auth"
	// As above, behind forward-auth (e.g. Authelia) or basic auth.
	exInternetLogin = "internet_login"
	// As above, but the route limits client addresses.
	exSourceLimited = "internet_source_limited"
	// No forward reaches it.
	exLANOnly = "lan_only"
)

var exRank = map[string]int{exInternetDirect: 5, exInternetNoLogin: 4, exInternetUnknownAuth: 3, exInternetLogin: 2, exSourceLimited: 1, exLANOnly: 0}

// openToInternet: reachable from the internet with no login known to be in
// the way.
func openToInternet(class string) bool {
	return class == exInternetDirect || class == exInternetNoLogin || class == exInternetUnknownAuth
}

const exposureCaveat = "Exposure is from the UniFi port forwards and the cluster's Services and Ingress auth annotations, as configured now. " +
	"A forward's source restriction (its firewall rule) isn't exported, so every enabled forward counts as open to the internet. " +
	"internet_direct means a forward lands on the workload itself; any login there is the app's own and unknown. " +
	"Whether the ingress controller enforces each annotation isn't checked."

type exposure struct {
	Class string   `json:"exposure"`
	Via   []string `json:"exposure_via"`
}

// add records one way the workload is reached; the most exposed class
// wins, and only the ways that reach that class or above lan_only are kept.
func (e *exposure) add(class, via string) {
	switch {
	case e.Class == "" || (e.Class == exLANOnly && class != exLANOnly):
		e.Class, e.Via = class, nil
	case class == exLANOnly:
		return
	case exRank[class] > exRank[e.Class]:
		e.Class = class
	}
	for _, v := range e.Via {
		if v == via {
			return
		}
	}
	if len(e.Via) < 6 {
		e.Via = append(e.Via, via)
	}
}

type svcList struct {
	Items []struct {
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec struct {
			Type     string            `json:"type"`
			Selector map[string]string `json:"selector"`
			Ports    []struct {
				NodePort int `json:"nodePort"`
			} `json:"ports"`
		} `json:"spec"`
		Status struct {
			LoadBalancer struct {
				Ingress []struct {
					IP string `json:"ip"`
				} `json:"ingress"`
			} `json:"loadBalancer"`
		} `json:"status"`
	} `json:"items"`
}

type ingBackend struct {
	Service struct {
		Name string `json:"name"`
	} `json:"service"`
}

type ingList struct {
	Items []struct {
		Metadata struct {
			Name        string             `json:"name"`
			Namespace   string             `json:"namespace"`
			Annotations ingressauth.Access `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			DefaultBackend *ingBackend `json:"defaultBackend"`
			Rules          []struct {
				HTTP struct {
					Paths []struct {
						Backend ingBackend `json:"backend"`
					} `json:"paths"`
				} `json:"http"`
			} `json:"rules"`
		} `json:"spec"`
		Status struct {
			LoadBalancer struct {
				Ingress []struct {
					IP string `json:"ip"`
				} `json:"ingress"`
			} `json:"loadBalancer"`
		} `json:"status"`
	} `json:"items"`
}

const (
	servicesPath  = "/api/v1/services"
	ingressesPath = "/apis/networking.k8s.io/v1/ingresses"
	// Enabled forwards, with the address they forward to. Addresses never
	// leave this process.
	forwardsQuery = `max by (fwd_ip, fwd_port) (unpoller_port_forward_enabled) == 1`
	nodesQuery    = `max by (internal_ip) (kube_node_info)`
)

// exposureIndex caches the computed exposure per namespace/workload.
type exposureIndex struct {
	g   Getter
	q   Querier
	now func() time.Time
	ttl time.Duration
	mu  sync.Mutex
	at  time.Time
	by  map[string]*exposure
}

func (x *exposureIndex) get(ctx context.Context, pods []podInfo) (map[string]*exposure, time.Time, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.by != nil && x.now().Sub(x.at) < x.ttl {
		return x.by, x.at, nil
	}
	if x.q == nil {
		return nil, time.Time{}, mcp.Errorf("exposure is unavailable: PROMETHEUS_URL is not configured")
	}
	fw, err := x.q.Query(ctx, forwardsQuery)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("exposure: port forwards from Prometheus: %w", err)
	}
	nodes, err := x.q.Query(ctx, nodesQuery)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("exposure: node addresses from Prometheus: %w", err)
	}
	var svcs svcList
	if err := x.g.Get(ctx, servicesPath, &svcs); err != nil {
		return nil, time.Time{}, fmt.Errorf("exposure: services: %w", err)
	}
	var ings ingList
	if err := x.g.Get(ctx, ingressesPath, &ings); err != nil {
		return nil, time.Time{}, fmt.Errorf("exposure: ingresses: %w", err)
	}
	x.by, x.at = computeExposure(fw, nodes, svcs, ings, pods), x.now()
	return x.by, x.at, nil
}

func selects(sel, labels map[string]string) bool {
	if len(sel) == 0 {
		return false
	}
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func computeExposure(fw, nodes []prom.Sample, svcs svcList, ings ingList, pods []podInfo) map[string]*exposure {
	by := map[string]*exposure{}
	mark := func(ns, workload, class, via string) {
		if hiddenNamespace(ns) {
			return
		}
		k := ns + "/" + workload
		if by[k] == nil {
			by[k] = &exposure{}
		}
		by[k].add(class, via)
	}
	// Every running workload starts LAN-only.
	for _, p := range pods {
		mark(p.Namespace, p.Workload, exLANOnly, "no port forward reaches it")
	}
	markSelected := func(ns string, sel map[string]string, class, via string) {
		for _, p := range pods {
			if p.Namespace == ns && selects(sel, p.Labels) {
				mark(p.Namespace, p.Workload, class, via)
			}
		}
	}

	nodeIP := map[string]bool{}
	for _, n := range nodes {
		if ip := n.Labels["internal_ip"]; ip != "" {
			nodeIP[ip] = true
		}
	}
	fwdIP := map[string][]int{} // forwarded address -> forwarded ports
	nodePorts := map[int]bool{} // ports forwarded to a node
	for _, f := range fw {
		ip := f.Labels["fwd_ip"]
		port, _ := strconv.Atoi(f.Labels["fwd_port"])
		if ip == "" {
			continue
		}
		fwdIP[ip] = append(fwdIP[ip], port)
		if nodeIP[ip] {
			nodePorts[port] = true
		}
	}
	portList := func(ps []int) string {
		sort.Ints(ps)
		s := ""
		for i, p := range ps {
			if i > 0 {
				s += ","
			}
			s += strconv.Itoa(p)
		}
		return s
	}

	// Addresses where an ingress controller is reachable from the internet:
	// a forwarded LoadBalancer Service's, or a forwarded node's.
	ctrl := map[string]string{} // address -> how it is forwarded
	for ip := range fwdIP {
		if nodeIP[ip] {
			ctrl[ip] = "port forward " + portList(fwdIP[ip]) + " to the node"
		}
	}
	for _, s := range svcs.Items {
		ns, name := s.Metadata.Namespace, clean(s.Metadata.Name, reToken, 63)
		if s.Spec.Type == "LoadBalancer" {
			for _, i := range s.Status.LoadBalancer.Ingress {
				if ports, ok := fwdIP[i.IP]; ok {
					via := "port forward " + portList(ports) + " to LoadBalancer Service " + ns + "/" + name
					ctrl[i.IP] = via
					markSelected(ns, s.Spec.Selector, exInternetDirect, via)
				}
			}
		}
		if s.Spec.Type == "LoadBalancer" || s.Spec.Type == "NodePort" {
			for _, p := range s.Spec.Ports {
				if p.NodePort != 0 && nodePorts[p.NodePort] {
					markSelected(ns, s.Spec.Selector, exInternetDirect, "port forward "+strconv.Itoa(p.NodePort)+" to NodePort of Service "+ns+"/"+name)
				}
			}
		}
	}
	for _, p := range pods {
		if !p.HostNetwork {
			continue
		}
		for _, port := range p.Ports {
			if nodePorts[port] {
				mark(p.Namespace, p.Workload, exInternetDirect, "port forward "+strconv.Itoa(port)+" to the node (host network)")
			}
		}
	}

	selectorOf := map[string]map[string]string{}
	for _, s := range svcs.Items {
		selectorOf[s.Metadata.Namespace+"/"+s.Metadata.Name] = s.Spec.Selector
	}
	for _, ing := range ings.Items {
		via := ""
		for _, i := range ing.Status.LoadBalancer.Ingress {
			if v, ok := ctrl[i.IP]; ok {
				via = v
				break
			}
		}
		if via == "" {
			continue // its controller isn't forwarded
		}
		a := ing.Metadata.Annotations
		class := exInternetNoLogin
		switch auth := a.Auth(); {
		case a.SourceAllowlist():
			class = exSourceLimited
		case auth == ingressauth.ForwardAuth || auth == ingressauth.Basic:
			class = exInternetLogin
		case auth == ingressauth.Unknown:
			class = exInternetUnknownAuth
		}
		ns := ing.Metadata.Namespace
		desc := "Ingress " + ns + "/" + clean(ing.Metadata.Name, reToken, 63) + " (auth " + a.Auth()
		if a.SourceAllowlist() {
			desc += ", source allowlist"
		}
		desc += ") via " + via
		var backends []string
		if ing.Spec.DefaultBackend != nil {
			backends = append(backends, ing.Spec.DefaultBackend.Service.Name)
		}
		for _, r := range ing.Spec.Rules {
			for _, p := range r.HTTP.Paths {
				backends = append(backends, p.Backend.Service.Name)
			}
		}
		for _, b := range backends {
			if b != "" {
				markSelected(ns, selectorOf[ns+"/"+b], class, desc)
			}
		}
	}
	return by
}
