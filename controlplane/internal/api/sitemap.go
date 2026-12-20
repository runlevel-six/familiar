package api

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/inventory"
)

// The site map (ADR-0024 §3). GET /api/inventory/graph is the overview: one
// node per namespace, edges where a network policy lets one reach another.
// With ?namespace= it is that namespace's map: its Argo CD application,
// ingresses, services, workloads, volume claims and storage, and the peers
// outside it. Built from the current inventory; images are left out (they
// are on each workload's page).

type mapNode struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	// Overview: what the namespace holds, and its Argo CD project.
	Workloads int    `json:"workloads,omitempty"`
	MemoryMiB int    `json:"memory_mib,omitempty"`
	Project   string `json:"project,omitempty"`
	Outside   int    `json:"outside,omitempty"` // outside names and entities it may reach
	// Namespace map: a column, left to right, and whether it is outside the namespace.
	Layer int  `json:"layer"`
	Peer  bool `json:"peer,omitempty"`
}

type mapEdge struct {
	From     string   `json:"from"`
	Rel      string   `json:"rel"`
	To       string   `json:"to"`
	Inferred bool     `json:"inferred,omitempty"`
	Count    int      `json:"count,omitempty"`
	Ports    []string `json:"ports,omitempty"`
}

// mib reads a memory quantity ("128Mi", "1Gi", "512M", bytes) as MiB.
func mib(q string) int {
	units := []struct {
		s string
		f float64
	}{{"Ki", 1.0 / 1024}, {"Mi", 1}, {"Gi", 1024}, {"Ti", 1024 * 1024}, {"k", 1000.0 / 1048576}, {"M", 1e6 / 1048576}, {"G", 1e9 / 1048576}}
	for _, u := range units {
		if n, ok := strings.CutSuffix(q, u.s); ok {
			f, err := strconv.ParseFloat(n, 64)
			if err != nil {
				return 0
			}
			return int(f * u.f)
		}
	}
	f, err := strconv.ParseFloat(q, 64)
	if err != nil {
		return 0
	}
	return int(f / 1048576)
}

// requestedMiB: a workload's memory requests times its replicas (at least one).
func requestedMiB(attrs map[string]any) int {
	reps := 1
	if r, ok := attrs["replicas"].(float64); ok && r > 0 {
		reps = int(r)
	}
	total := 0
	cs, _ := attrs["containers"].([]any)
	for _, c := range cs {
		cm, _ := c.(map[string]any)
		res, _ := cm["resources"].(map[string]any)
		req, _ := res["requests"].(map[string]any)
		if m, ok := req["memory"].(string); ok {
			total += mib(m)
		}
	}
	return total * reps
}

// nsOf: the namespace an entity id names ("workload/<ns>/…", "namespace/<ns>").
func nsOf(id string) string {
	p := strings.SplitN(id, "/", 3)
	switch {
	case len(p) < 2:
		return ""
	case p[0] == "namespace":
		return p[1]
	case p[0] == "workload" || p[0] == "service" || p[0] == "pvc" || p[0] == "ingress":
		return p[1]
	}
	return ""
}

var layerOf = map[string]int{"argoapp": 0, "repo": 0, "ingress": 1, "service": 2, "workload": 3, "pvc": 4, "storageclass": 5}

func (s *Service) siteMapRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/inventory/graph", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		ents, err := s.Ctl.Inventory(r.Context(), "", "", "", 5000)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		rels, err := s.Ctl.CurrentInventoryRelations(r.Context())
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		byID := map[string]controller.InventoryEntity{}
		for _, e := range ents {
			if !e.Stale {
				byID[e.ID] = e
			}
		}
		if ns := r.URL.Query().Get("namespace"); ns != "" {
			if _, ok := byID[inventory.NamespaceID(ns)]; !ok {
				fail(w, 404, "no such namespace in the inventory")
				return
			}
			writeJSON(w, 200, namespaceMap(ns, byID, rels))
			return
		}
		writeJSON(w, 200, overviewMap(byID, rels))
	}))
}

func overviewMap(byID map[string]controller.InventoryEntity, rels []controller.InventoryRelation) map[string]any {
	nodes := map[string]*mapNode{}
	for id, e := range byID {
		if e.Kind == "namespace" {
			nodes[id] = &mapNode{ID: id, Kind: "namespace", Name: e.Name}
		}
	}
	for _, e := range byID {
		if e.Kind == "workload" {
			if n := nodes[inventory.NamespaceID(e.Namespace)]; n != nil {
				n.Workloads++
				n.MemoryMiB += requestedMiB(e.Attrs)
			}
		}
	}
	type key struct{ from, to string }
	edges := map[key]*mapEdge{}
	outside := map[string]map[string]bool{}
	for _, x := range rels {
		switch x.Rel {
		case "deploys":
			// An Argo CD application's project groups its namespaces.
			if n := nodes[x.To]; n != nil && strings.HasPrefix(x.To, "namespace/") {
				if a, ok := byID[x.From]; ok {
					if p, _ := a.Attrs["project"].(string); p != "" {
						n.Project = p
					}
				}
			}
		case "reaches":
			from, to := nsOf(x.From), nsOf(x.To)
			if from == "" {
				continue
			}
			if strings.HasPrefix(x.To, "external/") {
				if outside[from] == nil {
					outside[from] = map[string]bool{}
				}
				outside[from][x.To] = true
				continue
			}
			if to == "" || to == from {
				continue
			}
			k := key{inventory.NamespaceID(from), inventory.NamespaceID(to)}
			if nodes[k.from] == nil || nodes[k.to] == nil {
				continue
			}
			ed := edges[k]
			if ed == nil {
				ed = &mapEdge{From: k.from, Rel: "reaches", To: k.to}
				edges[k] = ed
			}
			ed.Count++
			if i := strings.Index(x.Evidence, " port "); i >= 0 {
				for _, p := range strings.Split(x.Evidence[i+6:], ", ") {
					if !contains(ed.Ports, p) {
						ed.Ports = append(ed.Ports, p)
					}
				}
			}
		}
	}
	for ns, set := range outside {
		if n := nodes[inventory.NamespaceID(ns)]; n != nil {
			n.Outside = len(set)
		}
	}
	out := map[string]any{"nodes": sortedNodes(nodes), "edges": sortedEdges(edges)}
	return out
}

func namespaceMap(ns string, byID map[string]controller.InventoryEntity, rels []controller.InventoryRelation) map[string]any {
	nodes := map[string]*mapNode{}
	add := func(id string, peer bool) {
		if _, ok := nodes[id]; ok {
			return
		}
		e, ok := byID[id]
		kind, name, enamespace := "", id, ""
		if ok {
			kind, name, enamespace = e.Kind, e.Name, e.Namespace
		} else if p := strings.SplitN(id, "/", 2); len(p) == 2 {
			kind, name = p[0], p[1]
		}
		layer, known := layerOf[kind]
		if peer || !known {
			layer, peer = 6, true
		}
		nodes[id] = &mapNode{ID: id, Kind: kind, Name: name, Namespace: enamespace, Layer: layer, Peer: peer}
	}
	inNS := func(id string) bool { return nsOf(id) == ns && !strings.HasPrefix(id, "namespace/") }
	for id := range byID {
		if inNS(id) {
			add(id, false)
		}
	}
	type key struct{ from, rel, to string }
	edges := map[key]*mapEdge{}
	for _, x := range rels {
		if x.Rel == "in" || x.Rel == "runs" {
			continue // the namespace is the map; images are on each workload's page
		}
		fromIn, toIn := inNS(x.From), inNS(x.To)
		// Argo CD deploying this namespace (or its workloads), the storage
		// its claims use, and who may reach whom across the boundary.
		switch {
		case fromIn && toIn:
		case x.Rel == "deploys" && (toIn || x.To == inventory.NamespaceID(ns)):
			add(x.From, false)
			if x.To == inventory.NamespaceID(ns) {
				continue // the app's node stands for it
			}
		case x.Rel == "uses" && fromIn:
			add(x.To, false)
		case x.Rel == "reaches" && (fromIn || toIn || x.From == inventory.NamespaceID(ns) || x.To == inventory.NamespaceID(ns)):
			for _, id := range []string{x.From, x.To} {
				if !inNS(id) {
					if id == inventory.NamespaceID(ns) {
						continue
					}
					add(id, true)
				}
			}
			if x.From == inventory.NamespaceID(ns) || x.To == inventory.NamespaceID(ns) {
				continue // namespace-wide rules: shown as the namespace's own, below
			}
		case x.Rel == "source" && nodes[x.From] != nil:
			add(x.To, false)
		default:
			continue
		}
		if nodes[x.From] == nil || nodes[x.To] == nil {
			continue
		}
		k := key{x.From, x.Rel, x.To}
		if edges[k] == nil {
			edges[k] = &mapEdge{From: x.From, Rel: x.Rel, To: x.To, Inferred: x.Status == "inferred"}
		}
	}
	// Rules for the whole namespace (a policy with an empty selector): kept
	// as edges from or to a node standing for the namespace itself.
	nsID := inventory.NamespaceID(ns)
	for _, x := range rels {
		if x.Rel != "reaches" || (x.From != nsID && x.To != nsID) {
			continue
		}
		if nodes[nsID] == nil {
			nodes[nsID] = &mapNode{ID: nsID, Kind: "namespace", Name: ns + " (all of it)", Layer: 3}
		}
		other := x.To
		if x.To == nsID {
			other = x.From
		}
		if other == nsID {
			continue
		}
		if !inNS(other) {
			add(other, true)
		}
		k := key{x.From, "reaches", x.To}
		if edges[k] == nil {
			edges[k] = &mapEdge{From: x.From, Rel: "reaches", To: x.To}
		}
	}
	return map[string]any{"namespace": ns, "nodes": sortedNodes(nodes), "edges": sortedEdges(edges)}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func sortedNodes(m map[string]*mapNode) []mapNode {
	out := make([]mapNode, 0, len(m))
	for _, n := range m {
		out = append(out, *n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func sortedEdges[K comparable](m map[K]*mapEdge) []mapEdge {
	out := make([]mapEdge, 0, len(m))
	for _, e := range m {
		sort.Strings(e.Ports)
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.From+" "+a.Rel+" "+a.To < b.From+" "+b.Rel+" "+b.To
	})
	return out
}

// familiarLink: Familiar's own side of an inventory entity (ADR-0024 §2–§3):
// the project whose policy entry names the Argo CD application that deploys
// it, that project's repositories, and Familiar's recent work on them.
type familiarLink struct {
	App      string                      `json:"app"`
	Project  string                      `json:"project"`
	Repos    []familiarRepo              `json:"repos"`
	Builds   []controller.BuildSummary   `json:"builds"`
	Rollouts []controller.WatchedRollout `json:"rollouts"`
}

type familiarRepo struct {
	ID       string `json:"id"`
	Upstream string `json:"upstream"`
	Role     string `json:"role"` // app, deploy
}

// appOf: the Argo CD application behind an entity: itself, the one that
// deploys it, or the one that deploys its namespace.
func (s *Service) appOf(r *http.Request, e controller.InventoryEntity, rels []controller.InventoryRelation) string {
	if e.Kind == "argoapp" {
		return e.Name
	}
	find := func(rs []controller.InventoryRelation, to string) string {
		for _, x := range rs {
			if x.Rel == "deploys" && x.To == to && strings.HasPrefix(x.From, "argoapp/") && !x.Stale {
				if p := strings.SplitN(x.From, "/", 3); len(p) == 3 {
					return p[2]
				}
			}
		}
		return ""
	}
	if a := find(rels, e.ID); a != "" {
		return a
	}
	if e.Namespace != "" {
		nsID := inventory.NamespaceID(e.Namespace)
		if nr, err := s.Ctl.InventoryRelations(r.Context(), nsID); err == nil {
			return find(nr, nsID)
		}
	}
	return ""
}

func (s *Service) familiarOf(r *http.Request, e controller.InventoryEntity, rels []controller.InventoryRelation) *familiarLink {
	app := s.appOf(r, e, rels)
	if app == "" || s.Policy == nil {
		return nil
	}
	var deploy *familiarRepo
	link := &familiarLink{App: app, Builds: []controller.BuildSummary{}, Rollouts: []controller.WatchedRollout{}}
	repos := s.Policy.Repos()
	for _, rp := range repos {
		if rp.WatchApp == app {
			deploy = &familiarRepo{ID: rp.ID, Upstream: rp.Upstream, Role: "deploy"}
			link.Project = rp.Project
		}
	}
	if deploy == nil {
		return nil
	}
	for _, rp := range repos {
		if rp.DeployRepo == deploy.ID {
			link.Repos = append(link.Repos, familiarRepo{ID: rp.ID, Upstream: rp.Upstream, Role: "app"})
			link.Project = rp.Project // the app's own project, not the deploy repo's
		}
	}
	link.Repos = append(link.Repos, *deploy)
	ids := map[string]bool{}
	for _, x := range link.Repos {
		ids[x.ID] = true
	}
	if bs, err := s.Ctl.ListBuilds(r.Context(), 300); err == nil {
		for _, b := range bs {
			if ids[b.Repo] && len(link.Builds) < 8 {
				link.Builds = append(link.Builds, b)
			}
		}
	}
	if ws, err := s.Ctl.WatchedRollouts(r.Context(), 50); err == nil {
		for _, w := range ws {
			if w.App == app && len(link.Rollouts) < 5 {
				link.Rollouts = append(link.Rollouts, w)
			}
		}
	}
	return link
}

// impact: what deploying an Argo CD application touches (ADR-0024 §4,
// owner: on the cards from the start), from the inventory: the namespaces it
// deploys and what runs there, who outside may reach in (what depends on
// it), and what it may reach outside. Computed from records, never from the
// model's description.
type impact struct {
	App        string         `json:"app"`
	Namespaces []string       `json:"namespaces"`
	Counts     map[string]int `json:"counts"`
	Workloads  []string       `json:"workloads"`
	Volumes    []string       `json:"volumes"`
	Dependents []string       `json:"dependents"` // outside the app's namespaces, may reach in
	Reaches    []string       `json:"reaches"`    // what it may reach outside its namespaces
	Collected  string         `json:"collected"`
}

// appForRepo: the Argo CD application a repository's deploy affects: its own
// watch_app (a deploy repository), or its deploy repository's.
func (s *Service) appForRepo(id string) string {
	r, ok := s.Policy.Repo(id)
	if !ok {
		return ""
	}
	if r.WatchApp != "" {
		return r.WatchApp
	}
	if d, ok := s.Policy.Repo(r.DeployRepo); ok {
		return d.WatchApp
	}
	return ""
}

func (s *Service) impactOf(r *http.Request, app string) (*impact, error) {
	ents, err := s.Ctl.Inventory(r.Context(), "argoapp", "", "", 500)
	if err != nil {
		return nil, err
	}
	appID := ""
	for _, e := range ents {
		if e.Name == app && !e.Stale {
			appID = e.ID
		}
	}
	if appID == "" {
		return nil, nil
	}
	rels, err := s.Ctl.CurrentInventoryRelations(r.Context())
	if err != nil {
		return nil, err
	}
	nss := map[string]bool{}
	for _, x := range rels {
		if x.From == appID && x.Rel == "deploys" {
			if ns := nsOf(x.To); ns != "" {
				nss[ns] = true
			}
		}
	}
	im := &impact{App: app, Counts: map[string]int{}, Workloads: []string{}, Volumes: []string{}, Dependents: []string{}, Reaches: []string{}}
	for ns := range nss {
		im.Namespaces = append(im.Namespaces, ns)
		inNS, err := s.Ctl.Inventory(r.Context(), "", ns, "", 2000)
		if err != nil {
			return nil, err
		}
		for _, e := range inNS {
			if e.Stale || e.Kind == "namespace" {
				continue
			}
			im.Counts[e.Kind]++
			switch e.Kind {
			case "workload":
				im.Workloads = append(im.Workloads, ns+"/"+e.Name)
			case "pvc":
				im.Volumes = append(im.Volumes, ns+"/"+e.Name)
			}
		}
	}
	dep, out := map[string]bool{}, map[string]bool{}
	for _, x := range rels {
		if x.Rel != "reaches" {
			continue
		}
		from, to := nsOf(x.From), nsOf(x.To)
		switch {
		case nss[to] && !nss[from]:
			dep[strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(x.From, "workload/"), "namespace/"), "external/")] = true
		case nss[from] && !nss[to]:
			out[strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(x.To, "workload/"), "namespace/"), "external/")] = true
		}
	}
	for k := range dep {
		im.Dependents = append(im.Dependents, k)
	}
	for k := range out {
		im.Reaches = append(im.Reaches, k)
	}
	for _, xs := range [][]string{im.Namespaces, im.Workloads, im.Volumes, im.Dependents, im.Reaches} {
		sort.Strings(xs)
	}
	if cs, err := s.Ctl.Collections(r.Context(), 1); err == nil && len(cs) > 0 {
		im.Collected = cs[0].Started
	}
	return im, nil
}

func (s *Service) impactRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/inventory/impact", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		app := r.URL.Query().Get("app")
		if repo := r.URL.Query().Get("repo"); repo != "" {
			app = s.appForRepo(repo)
		}
		if app == "" {
			writeJSON(w, 200, map[string]any{"impact": nil, "why": "no Argo CD application is linked to it in the policy"})
			return
		}
		im, err := s.impactOf(r, app)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		if im == nil {
			writeJSON(w, 200, map[string]any{"impact": nil, "why": "the inventory has no Argo CD application " + app})
			return
		}
		writeJSON(w, 200, map[string]any{"impact": im})
	}))
}
