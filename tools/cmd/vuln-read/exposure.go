// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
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
			Ports    []svcPort         `json:"ports"`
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

type svcPort struct {
	Name     string `json:"name"`
	Port     int    `json:"port"`
	NodePort int    `json:"nodePort"`
	// A number or a port name; absent means the same as port.
	TargetPort json.RawMessage `json:"targetPort"`
}

type ingBackend struct {
	Service struct {
		Name string `json:"name"`
		Port struct {
			Name   string `json:"name"`
			Number int    `json:"number"`
		} `json:"port"`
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

// exposureIndex caches the computed exposure per
// namespace/workload/container.
type exposureIndex struct {
	g   Getter
	q   Querier
	now func() time.Time
	ttl time.Duration
	mu  sync.Mutex
	at  time.Time
	by  map[string]*exposure
}

func (x *exposureIndex) get(ctx context.Context, pods []podInfo, appLogin map[string]string) (map[string]*exposure, time.Time, error) {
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
	x.by, x.at = computeExposure(fw, nodes, svcs, ings, pods, appLogin), x.now()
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

// reached returns the containers of a pod that serve the given Service
// ports: each port's targetPort (a number, a port name, or absent for the
// same as port) matched against the ports the containers declare. A
// Service with no ports, or a port no container declares, reaches every
// container: undeclared ports are legal, so not knowing must never make a
// container look less exposed than it is.
func reached(p podInfo, ports []svcPort) []string {
	all := func() []string {
		out := make([]string, 0, len(p.Containers))
		for _, c := range p.Containers {
			out = append(out, c.Name)
		}
		return out
	}
	if len(ports) == 0 {
		return all()
	}
	set := map[string]bool{}
	for _, sp := range ports {
		num, name := sp.Port, ""
		if len(sp.TargetPort) > 0 {
			var n int
			if err := json.Unmarshal(sp.TargetPort, &n); err == nil {
				num = n
			} else if err := json.Unmarshal(sp.TargetPort, &name); err != nil || name == "" {
				return all()
			}
		}
		found := false
		for _, c := range p.Containers {
			for _, cp := range c.Ports {
				if (name != "" && cp.Name == name) || (name == "" && cp.Port == num) {
					set[c.Name], found = true, true
				}
			}
		}
		if !found {
			return all()
		}
	}
	out := make([]string, 0, len(set))
	for c := range set {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// computeExposure returns the exposure of every running container, keyed
// namespace/workload/container. appLogin names the Ingresses (namespace/name)
// whose app requires its own sign-in, from the vuln-policy ConfigMap.
func computeExposure(fw, nodes []prom.Sample, svcs svcList, ings ingList, pods []podInfo, appLogin map[string]string) map[string]*exposure {
	by := map[string]*exposure{}
	mark := func(ns, workload, container, class, via string) {
		if hiddenNamespace(ns) {
			return
		}
		k := ns + "/" + workload + "/" + container
		if by[k] == nil {
			by[k] = &exposure{}
		}
		by[k].add(class, via)
	}
	// Every running container starts LAN-only.
	for _, p := range pods {
		for _, c := range p.Containers {
			mark(p.Namespace, p.Workload, c.Name, exLANOnly, "no port forward reaches it")
		}
	}
	markSelected := func(ns string, sel map[string]string, ports []svcPort, class, via string) {
		for _, p := range pods {
			if p.Namespace == ns && selects(sel, p.Labels) {
				for _, c := range reached(p, ports) {
					mark(p.Namespace, p.Workload, c, class, via)
				}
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
				fwd, ok := fwdIP[i.IP]
				if !ok {
					continue
				}
				via := "port forward " + portList(fwd) + " to LoadBalancer Service " + ns + "/" + name
				ctrl[i.IP] = via
				// The Service ports the forward lands on; if none match
				// (the forward's port isn't one the Service lists), all.
				var hit []svcPort
				for _, sp := range s.Spec.Ports {
					for _, f := range fwd {
						if sp.Port == f {
							hit = append(hit, sp)
						}
					}
				}
				if len(hit) == 0 {
					hit = s.Spec.Ports
				}
				markSelected(ns, s.Spec.Selector, hit, exInternetDirect, via)
			}
		}
		if s.Spec.Type == "LoadBalancer" || s.Spec.Type == "NodePort" {
			for _, p := range s.Spec.Ports {
				if p.NodePort != 0 && nodePorts[p.NodePort] {
					markSelected(ns, s.Spec.Selector, []svcPort{p}, exInternetDirect, "port forward "+strconv.Itoa(p.NodePort)+" to NodePort of Service "+ns+"/"+name)
				}
			}
		}
	}
	for _, p := range pods {
		if !p.HostNetwork {
			continue
		}
		for _, c := range p.Containers {
			for _, port := range c.Ports {
				if nodePorts[port.Port] {
					mark(p.Namespace, p.Workload, c.Name, exInternetDirect, "port forward "+strconv.Itoa(port.Port)+" to the node (host network)")
				}
			}
		}
	}

	svcOf := map[string]*struct {
		sel   map[string]string
		ports []svcPort
	}{}
	for _, s := range svcs.Items {
		svcOf[s.Metadata.Namespace+"/"+s.Metadata.Name] = &struct {
			sel   map[string]string
			ports []svcPort
		}{s.Spec.Selector, s.Spec.Ports}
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
		ns, ingName := ing.Metadata.Namespace, ing.Metadata.Name
		auth := a.Auth()
		class := exInternetNoLogin
		switch {
		case a.SourceAllowlist():
			class = exSourceLimited
		case auth == ingressauth.ForwardAuth || auth == ingressauth.Basic:
			class = exInternetLogin
		case appLogin[ns+"/"+ingName] != "":
			// The app's own sign-in, as recorded in vuln-policy by a person.
			class, auth = exInternetLogin, "app (vuln-policy)"
		case auth == ingressauth.Unknown:
			class = exInternetUnknownAuth
		}
		desc := "Ingress " + ns + "/" + clean(ingName, reToken, 63) + " (auth " + auth
		if a.SourceAllowlist() {
			desc += ", source allowlist"
		}
		desc += ") via " + via
		var backends []ingBackend
		if ing.Spec.DefaultBackend != nil {
			backends = append(backends, *ing.Spec.DefaultBackend)
		}
		for _, r := range ing.Spec.Rules {
			for _, p := range r.HTTP.Paths {
				backends = append(backends, p.Backend)
			}
		}
		for _, b := range backends {
			svc := svcOf[ns+"/"+b.Service.Name]
			if b.Service.Name == "" || svc == nil {
				continue
			}
			var ports []svcPort
			for _, sp := range svc.ports {
				if (b.Service.Port.Number != 0 && sp.Port == b.Service.Port.Number) || (b.Service.Port.Name != "" && sp.Name == b.Service.Port.Name) {
					ports = append(ports, sp)
				}
			}
			if len(ports) == 0 {
				ports = svc.ports
			}
			markSelected(ns, svc.sel, ports, class, desc)
		}
	}
	return by
}
