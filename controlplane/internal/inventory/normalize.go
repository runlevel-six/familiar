// SPDX-License-Identifier: Apache-2.0

// Package inventory turns what trusted collectors read from the cluster into
// entities and relations with evidence (design §9.2, M2.2, T-13). It is
// deterministic code, not a model: the same lists give the same inventory.
//
// Field projection: names, references, labels the platform uses for
// ownership, images, resources and storage. Never environment values,
// Secret or ConfigMap contents, annotations or command lines: whatever a
// collector reads, only the projection leaves this package.
//
// Status: "observed" is read straight from an object's fields; "inferred" is
// derived (a Service's selector matching a workload's pod labels). Nothing
// here is "confirmed": that is the owner's endorsement (M2.3), stored
// apart, never overwritten by a collection.
package inventory

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Kinds a snapshot may hold, as list JSON (kubectl get -o json, or the API).
const (
	KindNamespace    = "namespaces"
	KindDeployment   = "deployments"
	KindStatefulSet  = "statefulsets"
	KindDaemonSet    = "daemonsets"
	KindCronJob      = "cronjobs"
	KindService      = "services"
	KindIngress      = "ingresses"
	KindPVC          = "persistentvolumeclaims"
	KindStorageClass = "storageclasses"
	KindPod          = "pods"
	KindArgoApp      = "applications"
)

// Kinds lists every kind a complete collection reads.
var Kinds = []string{KindNamespace, KindDeployment, KindStatefulSet, KindDaemonSet, KindCronJob, KindService, KindIngress,
	KindPVC, KindStorageClass, KindPod, KindArgoApp, KindNetworkPolicy, KindCiliumNetworkPolicy}

const (
	Observed = "observed"
	Inferred = "inferred"
)

// Entity is one thing in the inventory. ID is stable across collections.
type Entity struct {
	ID        string         `json:"id"`
	Kind      string         `json:"kind"` // namespace, workload, image, service, ingress, pvc, storageclass, argoapp, repo, external
	Namespace string         `json:"namespace,omitempty"`
	Name      string         `json:"name"`
	Attrs     map[string]any `json:"attrs,omitempty"`
	Status    string         `json:"status"`
	Evidence  string         `json:"evidence"` // where it was read: "<kind>/<namespace>/<name>"
	// Lists: the kinds whose reading produces it. A later collection that
	// read all of them without seeing it makes it stale.
	Lists []string `json:"lists"`
}

// Relation links two entities. Rel: in, runs, selects, routes, mounts, uses,
// deploys, source, reaches (what a network policy allows; ADR-0024).
type Relation struct {
	From     string   `json:"from"`
	Rel      string   `json:"rel"`
	To       string   `json:"to"`
	Status   string   `json:"status"`
	Evidence string   `json:"evidence"`
	Lists    []string `json:"lists"`
}

// Result is a normalized snapshot.
type Result struct {
	Entities  []Entity   `json:"entities"`
	Relations []Relation `json:"relations"`
	// Unknown lists what couldn't be attributed (a pod no workload owns, a
	// Service that selects nothing): inventory candidates, never managed.
	Unknown []string `json:"unknown,omitempty"`
}

type meta struct {
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace"`
	Labels          map[string]string `json:"labels"`
	OwnerReferences []struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"ownerReferences"`
}

type container struct {
	Name      string `json:"name"`
	Image     string `json:"image"`
	Resources struct {
		Requests map[string]string `json:"requests"`
		Limits   map[string]string `json:"limits"`
	} `json:"resources"`
}

type podSpec struct {
	Containers     []container `json:"containers"`
	InitContainers []container `json:"initContainers"`
	Volumes        []struct {
		Name                  string `json:"name"`
		PersistentVolumeClaim *struct {
			ClaimName string `json:"claimName"`
		} `json:"persistentVolumeClaim"`
	} `json:"volumes"`
	RuntimeClassName string `json:"runtimeClassName"`
	NodeName         string `json:"nodeName"`
}

type template struct {
	Metadata meta    `json:"metadata"`
	Spec     podSpec `json:"spec"`
}

type workloadObj struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Replicas             *int                                       `json:"replicas"`
		Schedule             string                                     `json:"schedule"`
		Suspend              *bool                                      `json:"suspend"`
		Template             template                                   `json:"template"`
		JobTemplate          struct{ Spec struct{ Template template } } `json:"jobTemplate"`
		VolumeClaimTemplates []struct {
			Metadata meta `json:"metadata"`
		} `json:"volumeClaimTemplates"`
	} `json:"spec"`
}

type list[T any] struct {
	Items []T `json:"items"`
}

func decode[T any](raw json.RawMessage, kind string) ([]T, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var l list[T]
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, fmt.Errorf("%s: %w", kind, err)
	}
	return l.Items, nil
}

// WorkloadLists produce images: an image is gone only when no workload list shows it.
var WorkloadLists = []string{KindDeployment, KindStatefulSet, KindDaemonSet, KindCronJob}

type builder struct {
	cur     []string // the lists the current section reads
	ents    map[string]*Entity
	rels    map[string]Relation
	unknown []string
}

func (b *builder) ent(e Entity) { // every entity is read, not inferred
	if e.Lists == nil {
		e.Lists = b.cur
	}
	if old, ok := b.ents[e.ID]; ok { // seen again (an image two workloads run): keep what was learnt
		for k, v := range old.Attrs {
			if _, set := e.Attrs[k]; !set {
				if e.Attrs == nil {
					e.Attrs = map[string]any{}
				}
				e.Attrs[k] = v
			}
		}
	}
	b.ents[e.ID] = &e
}

// rel keeps what was read over what was inferred for the same link.

func (b *builder) rel(r Relation) {
	r.Lists = b.cur
	k := r.From + " " + r.Rel + " " + r.To
	if old, ok := b.rels[k]; ok && old.Status == Observed {
		return
	}
	b.rels[k] = r
}

// ID helpers: stable, readable, unique per kind.
func NamespaceID(ns string) string            { return "namespace/" + ns }
func WorkloadID(ns, kind, name string) string { return "workload/" + ns + "/" + kind + "/" + name }
func ServiceID(ns, name string) string        { return "service/" + ns + "/" + name }
func PVCID(ns, name string) string            { return "pvc/" + ns + "/" + name }
func ImageID(ref string) string               { return "image/" + ref }
func StorageClassID(name string) string       { return "storageclass/" + name }
func ArgoAppID(ns, name string) string        { return "argoapp/" + ns + "/" + name }
func RepoID(url string) string                { return "repo/" + url }
func evidence(kind, ns, name string) string {
	if ns == "" {
		return kind + "/" + name // cluster-scoped
	}
	return kind + "/" + ns + "/" + name
}
func ingressID(ns, name string) string { return "ingress/" + ns + "/" + name }
func resources(c container) map[string]any {
	return map[string]any{"requests": c.Resources.Requests, "limits": c.Resources.Limits}
}
func labelsMatch(sel, labels map[string]string) bool {
	if len(sel) == 0 {
		return false // an empty selector selects nothing here (headless/external)
	}
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// Normalize builds the inventory from list JSON per kind. A kind left out
// isn't read: its entities aren't claimed absent (staleness is judged per
// collected kind by the store).
func Normalize(lists map[string]json.RawMessage) (Result, error) {
	b := &builder{ents: map[string]*Entity{}, rels: map[string]Relation{}}

	nss, err := decode[struct{ Metadata meta }](lists[KindNamespace], KindNamespace)
	if err != nil {
		return Result{}, err
	}
	b.cur = []string{KindNamespace}
	for _, n := range nss {
		b.ent(Entity{ID: NamespaceID(n.Metadata.Name), Kind: "namespace", Name: n.Metadata.Name, Status: Observed,
			Evidence: evidence("namespace", "", n.Metadata.Name)})
	}

	type wl struct {
		id     string
		ns     string
		labels map[string]string
	}
	var workloads []wl
	byName := map[string]string{} // "<ns>/<Kind>/<name>" -> workload id, for owner references
	for _, k := range []struct{ list, kind string }{
		{KindDeployment, "Deployment"}, {KindStatefulSet, "StatefulSet"}, {KindDaemonSet, "DaemonSet"}, {KindCronJob, "CronJob"},
	} {
		b.cur = []string{k.list}
		items, err := decode[workloadObj](lists[k.list], k.list)
		if err != nil {
			return Result{}, err
		}
		for _, w := range items {
			m := w.Metadata
			tmpl := w.Spec.Template
			if k.kind == "CronJob" {
				tmpl = w.Spec.JobTemplate.Spec.Template
			}
			id := WorkloadID(m.Namespace, k.kind, m.Name)
			ev := evidence(strings.ToLower(k.kind), m.Namespace, m.Name)
			var cs []map[string]any
			for _, c := range tmpl.Spec.Containers {
				cs = append(cs, map[string]any{"name": c.Name, "image": c.Image, "resources": resources(c)})
				b.ent(Entity{ID: ImageID(c.Image), Kind: "image", Name: c.Image, Status: Observed, Evidence: ev, Lists: WorkloadLists})
				b.rel(Relation{From: id, Rel: "runs", To: ImageID(c.Image), Status: Observed, Evidence: ev})
			}
			attrs := map[string]any{"workload_kind": k.kind, "containers": cs}
			if w.Spec.Replicas != nil {
				attrs["replicas"] = *w.Spec.Replicas
			}
			if w.Spec.Schedule != "" {
				attrs["schedule"] = w.Spec.Schedule
			}
			if w.Spec.Suspend != nil && *w.Spec.Suspend {
				attrs["suspended"] = true
			}
			if tmpl.Spec.RuntimeClassName != "" {
				attrs["runtime_class"] = tmpl.Spec.RuntimeClassName
			}
			for _, key := range []string{"app.kubernetes.io/part-of", "app.kubernetes.io/instance", "argocd.argoproj.io/instance"} {
				if v := m.Labels[key]; v != "" {
					attrs["label:"+key] = v
				}
			}
			b.ent(Entity{ID: id, Kind: "workload", Namespace: m.Namespace, Name: m.Name, Attrs: attrs, Status: Observed, Evidence: ev})
			b.rel(Relation{From: id, Rel: "in", To: NamespaceID(m.Namespace), Status: Observed, Evidence: ev})
			for _, v := range tmpl.Spec.Volumes {
				if v.PersistentVolumeClaim != nil {
					b.rel(Relation{From: id, Rel: "mounts", To: PVCID(m.Namespace, v.PersistentVolumeClaim.ClaimName), Status: Observed, Evidence: ev})
				}
			}
			if k.kind == "StatefulSet" {
				// Claims a StatefulSet makes are named <template>-<set>-<ordinal>.
				n := 1
				if w.Spec.Replicas != nil {
					n = *w.Spec.Replicas
				}
				for _, vct := range w.Spec.VolumeClaimTemplates {
					for i := range n {
						b.rel(Relation{From: id, Rel: "mounts", To: PVCID(m.Namespace, fmt.Sprintf("%s-%s-%d", vct.Metadata.Name, m.Name, i)), Status: Inferred, Evidence: ev})
					}
				}
			}
			workloads = append(workloads, wl{id, m.Namespace, tmpl.Metadata.Labels})
			byName[m.Namespace+"/"+k.kind+"/"+m.Name] = id
		}
	}

	// Pods: the images actually running (digests), attributed to workloads
	// through owner references (ReplicaSet "<deployment>-<hash>", Job
	// "<cronjob>-<n>"). Pods themselves are too short-lived to be entities.
	pods, err := decode[struct {
		Metadata meta
		Spec     podSpec
		Status   struct {
			ContainerStatuses []struct {
				Name    string `json:"name"`
				ImageID string `json:"imageID"`
			} `json:"containerStatuses"`
		}
	}](lists[KindPod], KindPod)
	if err != nil {
		return Result{}, err
	}
	for _, p := range pods {
		m := p.Metadata
		owner, job := "", ""
		for _, o := range m.OwnerReferences {
			if o.Kind == "Node" {
				// A static pod (the node's own control plane): a workload
				// in its own right, read from the pod.
				id, ev := WorkloadID(m.Namespace, "StaticPod", m.Name), evidence("pod", m.Namespace, m.Name)
				b.cur = []string{KindPod}
				var cs []map[string]any
				for _, c := range p.Spec.Containers {
					cs = append(cs, map[string]any{"name": c.Name, "image": c.Image, "resources": resources(c)})
					b.ent(Entity{ID: ImageID(c.Image), Kind: "image", Name: c.Image, Status: Observed, Evidence: ev, Lists: append(slices.Clone(WorkloadLists), KindPod)})
					b.rel(Relation{From: id, Rel: "runs", To: ImageID(c.Image), Status: Observed, Evidence: ev})
				}
				b.ent(Entity{ID: id, Kind: "workload", Namespace: m.Namespace, Name: m.Name, Attrs: map[string]any{"workload_kind": "StaticPod", "containers": cs},
					Status: Observed, Evidence: ev})
				b.rel(Relation{From: id, Rel: "in", To: NamespaceID(m.Namespace), Status: Observed, Evidence: ev})
				owner = id
			}
			if o.Kind == "Job" {
				job = o.Name
			}
			switch o.Kind {
			case "ReplicaSet":
				if i := strings.LastIndexByte(o.Name, '-'); i > 0 {
					owner = byName[m.Namespace+"/Deployment/"+o.Name[:i]]
				}
			case "Job":
				if i := strings.LastIndexByte(o.Name, '-'); i > 0 {
					owner = byName[m.Namespace+"/CronJob/"+o.Name[:i]]
				}
			case "StatefulSet", "DaemonSet":
				owner = byName[m.Namespace+"/"+o.Kind+"/"+o.Name]
			}
		}
		if owner == "" {
			why := "no known workload owns it"
			if job != "" {
				why = "a one-off Job (" + job + "), no CronJob"
			}
			b.unknown = append(b.unknown, "pod "+m.Namespace+"/"+m.Name+": "+why)
			continue
		}
		ev := evidence("pod", m.Namespace, m.Name)
		for _, cs := range p.Status.ContainerStatuses {
			digest := cs.ImageID
			if i := strings.Index(digest, "sha256:"); i >= 0 {
				digest = digest[i:]
			} else {
				continue
			}
			for _, c := range p.Spec.Containers {
				if c.Name == cs.Name {
					if e := b.ents[ImageID(c.Image)]; e != nil {
						if e.Attrs == nil {
							e.Attrs = map[string]any{}
						}
						e.Attrs["running_digest"] = digest
					}
				}
			}
		}
		_ = ev
	}

	svcs, err := decode[struct {
		Metadata meta
		Spec     struct {
			Selector map[string]string `json:"selector"`
			Type     string            `json:"type"`
			Ports    []struct {
				Port int `json:"port"`
			} `json:"ports"`
		}
	}](lists[KindService], KindService)
	if err != nil {
		return Result{}, err
	}
	b.cur = []string{KindService}
	for _, s := range svcs {
		m := s.Metadata
		id, ev := ServiceID(m.Namespace, m.Name), evidence("service", m.Namespace, m.Name)
		var ports []int
		for _, p := range s.Spec.Ports {
			ports = append(ports, p.Port)
		}
		b.ent(Entity{ID: id, Kind: "service", Namespace: m.Namespace, Name: m.Name, Attrs: map[string]any{"type": s.Spec.Type, "ports": ports},
			Status: Observed, Evidence: ev})
		b.rel(Relation{From: id, Rel: "in", To: NamespaceID(m.Namespace), Status: Observed, Evidence: ev})
		matched := false
		for _, w := range workloads {
			if w.ns == m.Namespace && labelsMatch(s.Spec.Selector, w.labels) {
				b.rel(Relation{From: id, Rel: "selects", To: w.id, Status: Inferred, Evidence: ev})
				matched = true
			}
		}
		if !matched && len(s.Spec.Selector) > 0 {
			b.unknown = append(b.unknown, "service "+m.Namespace+"/"+m.Name+": selects no known workload")
		}
	}

	ings, err := decode[struct {
		Metadata meta
		Spec     struct {
			IngressClassName string `json:"ingressClassName"`
			Rules            []struct {
				Host string `json:"host"`
				HTTP *struct {
					Paths []struct {
						Path    string `json:"path"`
						Backend struct {
							Service *struct {
								Name string `json:"name"`
							} `json:"service"`
						} `json:"backend"`
					} `json:"paths"`
				} `json:"http"`
			} `json:"rules"`
		}
	}](lists[KindIngress], KindIngress)
	if err != nil {
		return Result{}, err
	}
	b.cur = []string{KindIngress}
	for _, in := range ings {
		m := in.Metadata
		id, ev := ingressID(m.Namespace, m.Name), evidence("ingress", m.Namespace, m.Name)
		var hosts []string
		for _, r := range in.Spec.Rules {
			if r.Host != "" {
				hosts = append(hosts, r.Host)
			}
			if r.HTTP == nil {
				continue
			}
			for _, p := range r.HTTP.Paths {
				if p.Backend.Service != nil {
					b.rel(Relation{From: id, Rel: "routes", To: ServiceID(m.Namespace, p.Backend.Service.Name), Status: Observed, Evidence: ev})
				}
			}
		}
		b.ent(Entity{ID: id, Kind: "ingress", Namespace: m.Namespace, Name: m.Name, Attrs: map[string]any{"class": in.Spec.IngressClassName, "hosts": hosts},
			Status: Observed, Evidence: ev})
		b.rel(Relation{From: id, Rel: "in", To: NamespaceID(m.Namespace), Status: Observed, Evidence: ev})
	}

	pvcs, err := decode[struct {
		Metadata meta
		Spec     struct {
			StorageClassName *string  `json:"storageClassName"`
			AccessModes      []string `json:"accessModes"`
			Resources        struct {
				Requests map[string]string `json:"requests"`
			} `json:"resources"`
		}
		Status struct {
			Phase string `json:"phase"`
		}
	}](lists[KindPVC], KindPVC)
	if err != nil {
		return Result{}, err
	}
	b.cur = []string{KindPVC}
	for _, p := range pvcs {
		m := p.Metadata
		id, ev := PVCID(m.Namespace, m.Name), evidence("pvc", m.Namespace, m.Name)
		attrs := map[string]any{"size": p.Spec.Resources.Requests["storage"], "access_modes": p.Spec.AccessModes, "phase": p.Status.Phase}
		b.ent(Entity{ID: id, Kind: "pvc", Namespace: m.Namespace, Name: m.Name, Attrs: attrs, Status: Observed, Evidence: ev})
		b.rel(Relation{From: id, Rel: "in", To: NamespaceID(m.Namespace), Status: Observed, Evidence: ev})
		if p.Spec.StorageClassName != nil && *p.Spec.StorageClassName != "" {
			b.rel(Relation{From: id, Rel: "uses", To: StorageClassID(*p.Spec.StorageClassName), Status: Observed, Evidence: ev})
		}
	}

	scs, err := decode[struct {
		Metadata      meta
		Provisioner   string `json:"provisioner"`
		ReclaimPolicy string `json:"reclaimPolicy"`
	}](lists[KindStorageClass], KindStorageClass)
	if err != nil {
		return Result{}, err
	}
	b.cur = []string{KindStorageClass}
	for _, s := range scs {
		b.ent(Entity{ID: StorageClassID(s.Metadata.Name), Kind: "storageclass", Name: s.Metadata.Name,
			Attrs: map[string]any{"provisioner": s.Provisioner, "reclaim_policy": s.ReclaimPolicy}, Status: Observed,
			Evidence: evidence("storageclass", "", s.Metadata.Name)})
	}

	apps, err := decode[struct {
		Metadata meta
		Spec     struct {
			Source *struct {
				RepoURL        string `json:"repoURL"`
				Path           string `json:"path"`
				TargetRevision string `json:"targetRevision"`
			} `json:"source"`
			Destination struct {
				Namespace string `json:"namespace"`
			} `json:"destination"`
			Project string `json:"project"`
		}
		Status struct {
			Sync struct {
				Status string `json:"status"`
			} `json:"sync"`
			Health struct {
				Status string `json:"status"`
			} `json:"health"`
			Resources []struct {
				Kind      string `json:"kind"`
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
			} `json:"resources"`
		}
	}](lists[KindArgoApp], KindArgoApp)
	if err != nil {
		return Result{}, err
	}
	b.cur = []string{KindArgoApp}
	for _, a := range apps {
		m := a.Metadata
		id, ev := ArgoAppID(m.Namespace, m.Name), evidence("application", m.Namespace, m.Name)
		attrs := map[string]any{"project": a.Spec.Project, "sync": a.Status.Sync.Status, "health": a.Status.Health.Status}
		if s := a.Spec.Source; s != nil {
			attrs["path"], attrs["revision"] = s.Path, s.TargetRevision
			if s.RepoURL != "" {
				b.ent(Entity{ID: RepoID(s.RepoURL), Kind: "repo", Name: s.RepoURL, Status: Observed, Evidence: ev})
				b.rel(Relation{From: id, Rel: "source", To: RepoID(s.RepoURL), Status: Observed, Evidence: ev})
			}
		}
		b.ent(Entity{ID: id, Kind: "argoapp", Namespace: m.Namespace, Name: m.Name, Attrs: attrs, Status: Observed, Evidence: ev})
		if d := a.Spec.Destination.Namespace; d != "" {
			b.rel(Relation{From: id, Rel: "deploys", To: NamespaceID(d), Status: Observed, Evidence: ev})
		}
		// Argo's tracking label names the application that owns a workload.
		for _, w := range workloads {
			if e := b.ents[w.id]; e != nil && e.Attrs["label:argocd.argoproj.io/instance"] == m.Name {
				b.rel(Relation{From: id, Rel: "deploys", To: w.id, Status: Observed, Evidence: evidence("workload-label", w.ns, w.id)})
			}
		}
		// With annotation tracking (no label), the app's own resource list
		// names its workloads; only ones the cluster lists are linked.
		for _, res := range a.Status.Resources {
			if wid, ok := byName[res.Namespace+"/"+res.Kind+"/"+res.Name]; ok {
				b.rel(Relation{From: id, Rel: "deploys", To: wid, Status: Observed, Evidence: ev})
			}
		}
	}

	// Who may reach whom (ADR-0024 §2), from the network policies.
	nsLabels := map[string]map[string]string{}
	for _, n := range nss {
		l := map[string]string{"kubernetes.io/metadata.name": n.Metadata.Name}
		for k, v := range n.Metadata.Labels {
			l[k] = v
		}
		nsLabels[n.Metadata.Name] = l
	}
	pw := make([]polWL, len(workloads))
	for i, w := range workloads {
		pw[i] = polWL{w.id, w.ns, w.labels}
	}
	if err := b.policies(lists, nsLabels, pw); err != nil {
		return Result{}, err
	}

	var r Result
	for _, e := range b.ents {
		r.Entities = append(r.Entities, *e)
	}
	for _, x := range b.rels {
		r.Relations = append(r.Relations, x)
	}
	sort.Slice(r.Entities, func(i, j int) bool { return r.Entities[i].ID < r.Entities[j].ID })
	sort.Slice(r.Relations, func(i, j int) bool {
		a, c := r.Relations[i], r.Relations[j]
		return a.From+" "+a.Rel+" "+a.To < c.From+" "+c.Rel+" "+c.To
	})
	sort.Strings(b.unknown)
	r.Unknown = b.unknown
	return r, nil
}
