// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/inventory"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// Inventory (M2.2). Until an in-cluster collector is approved (its read
// identity is an owner decision), the owner collects: list JSON read with
// the owner's own read-only credentials is posted here, and the control
// plane normalizes it, so only the projection is stored whoever collected.

const maxCollection = 48 << 20

var sourceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._:/-]{0,99}$`)

func (s *Service) ownerInventory(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/inventory/collections", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		s.collect(w, r, "owner:"+user)
	}))
	mux.HandleFunc("GET /api/inventory/collections", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		cols, err := s.Ctl.Collections(r.Context(), 20)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"collections": cols})
	}))
	mux.HandleFunc("GET /api/inventory", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		q := r.URL.Query()
		limit := 500
		if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n < 5000 {
			limit = n
		}
		es, err := s.Ctl.Inventory(r.Context(), q.Get("kind"), q.Get("namespace"), q.Get("q"), limit)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"entities": es})
	}))
	// One entity for its page (ADR-0024 §3): the entity, its relations both
	// ways with each neighbour's kind and name, and what the owner has
	// endorsed about it (its class, and its namespace's).
	mux.HandleFunc("GET /api/inventory/entity", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		id := r.URL.Query().Get("id")
		if id == "" || len(id) > 600 {
			fail(w, 400, "id required")
			return
		}
		es, err := s.Ctl.Inventory(r.Context(), "", "", id, 50)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		var ent *controller.InventoryEntity
		for i := range es {
			if es[i].ID == id {
				ent = &es[i]
			}
		}
		if ent == nil {
			fail(w, 404, "no such entity in the inventory")
			return
		}
		rs, err := s.Ctl.InventoryRelations(r.Context(), id)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		type side struct {
			Kind      string `json:"kind"`
			Name      string `json:"name"`
			Namespace string `json:"namespace,omitempty"`
		}
		names := map[string]side{}
		for _, x := range rs {
			for _, other := range []string{x.From, x.To} {
				if _, ok := names[other]; ok || other == id {
					continue
				}
				ns, _ := s.Ctl.Inventory(r.Context(), "", "", other, 5)
				for _, n := range ns {
					if n.ID == other {
						names[other] = side{n.Kind, n.Name, n.Namespace}
					}
				}
			}
		}
		subjects := []string{id}
		if ent.Namespace != "" {
			subjects = append(subjects, inventory.NamespaceID(ent.Namespace))
		}
		endorsed := []controller.Endorsement{}
		if all, err := s.Ctl.Endorsements(r.Context(), "accepted", 2000); err == nil {
			for _, e := range all {
				if slices.Contains(subjects, e.Subject) {
					endorsed = append(endorsed, e)
				}
			}
		}
		writeJSON(w, 200, map[string]any{"entity": ent, "relations": rs, "names": names, "endorsed": endorsed,
			"familiar": s.familiarOf(r, *ent, rs)})
	}))
	mux.HandleFunc("GET /api/inventory/relations", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		id := r.URL.Query().Get("id")
		if id == "" || len(id) > 600 {
			fail(w, 400, "id required")
			return
		}
		rs, err := s.Ctl.InventoryRelations(r.Context(), id)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"id": id, "relations": rs})
	}))
}

// ---------- worker reads (policy-gated) ----------

// hiddenID: entities in familiar's own namespaces aren't shown to workers
// (as v2's cluster-read hides them: the agent doesn't inspect its own
// guardrails). Images and storage classes have no namespace.
func hiddenID(id string) bool {
	kind, rest, _ := strings.Cut(id, "/")
	switch kind {
	case "namespace", "workload", "service", "pvc", "ingress", "argoapp":
		ns, _, _ := strings.Cut(rest, "/")
		return strings.HasPrefix(ns, "familiar-")
	}
	return false
}

// hiddenEvidence: evidence ("<kind>/<namespace>/<name>") read in one of
// familiar's namespaces.
func hiddenEvidence(ev string) bool {
	parts := strings.SplitN(ev, "/", 3)
	return len(parts) == 3 && strings.HasPrefix(parts[1], "familiar-")
}

// inventoryRead: may this execution read the inventory?
func (s *Service) inventoryRead(w http.ResponseWriter, r *http.Request, wc workerCtx) bool {
	return s.siteRead(w, r, wc, "inventory.read", "inventory:site", "the inventory")
}

// siteRead decides whether this execution may read internal-private site
// data (the inventory, resource history): a private (or higher) assignment,
// and the policy allows action on resource for it. A refusal is written
// here (false); every decision is audited.
func (s *Service) siteRead(w http.ResponseWriter, r *http.Request, wc workerCtx, action, resource, what string) bool {
	a, err := s.Ctl.Get(r.Context(), wc.claims.Assignment)
	if err != nil {
		fail(w, 500, "internal error")
		return false
	}
	actor := "execution:" + strconv.FormatInt(wc.claims.Fence, 10)
	if policy.ClassRank(a.ContextClass) < policy.ClassRank("internal-private") {
		s.Audit.Emit(audit.Event{Kind: "policy.decision", Actor: actor, Assignment: a.ID, Execution: wc.claims.Fence, Action: action,
			Resource: resource, Decision: string(policy.Deny), Reason: what + " is internal-private"})
		fail(w, 403, what+" is internal-private: only private work reads it")
		return false
	}
	req := &policy.Request{
		Principal:  policy.Principal{ExecutionID: strconv.FormatInt(wc.claims.Fence, 10), ProjectID: a.Project, Authenticated: true},
		Assignment: policy.Assignment{ID: a.ID, ResponsibilityID: a.Responsibility, Actions: a.Scope.Actions, Resources: a.Scope.Resources, Namespaces: a.Scope.Namespaces},
		TemplateID: wc.claims.Template, Action: action, Resource: map[string]any{"id": resource}, ContextClass: a.ContextClass,
	}
	if s.Environment != nil {
		req.Environment = s.Environment()
	}
	d := s.Policy.Evaluate(req)
	s.Audit.Emit(audit.Event{Kind: "policy.decision", Actor: actor, Assignment: a.ID, Execution: wc.claims.Fence, Action: action,
		Resource: resource, Decision: string(d.Outcome), PolicyVersion: d.PolicyVersion, Reason: d.Reason})
	if d.Outcome != policy.Allow {
		fail(w, 403, action+": "+string(d.Outcome)+": "+d.Reason)
		return false
	}
	return true
}

func (s *Service) workerInventoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /w/inventory", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		if !s.inventoryRead(w, r, wc) {
			return
		}
		q := r.URL.Query()
		es, err := s.Ctl.Inventory(r.Context(), q.Get("kind"), q.Get("namespace"), q.Get("q"), 400)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		out, more := es[:0], len(es) == 400
		for _, e := range es {
			if hiddenID(e.ID) {
				continue
			}
			if len(out) == 200 {
				more = true
				break
			}
			if hiddenEvidence(e.Evidence) {
				e.Evidence = "(familiar's own namespace)"
			}
			out = append(out, e)
		}
		writeJSON(w, 200, map[string]any{"entities": out, "truncated": more})
	}))
	mux.HandleFunc("GET /w/inventory/relations", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		if !s.inventoryRead(w, r, wc) {
			return
		}
		id := r.URL.Query().Get("id")
		if id == "" || len(id) > 600 || hiddenID(id) {
			fail(w, 404, "no such entity")
			return
		}
		rs, err := s.Ctl.InventoryRelations(r.Context(), id)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		out := rs[:0]
		for _, x := range rs {
			if !hiddenID(x.From) && !hiddenID(x.To) && !hiddenEvidence(x.Evidence) {
				out = append(out, x)
			}
		}
		writeJSON(w, 200, map[string]any{"id": id, "relations": out})
	}))
	// Everything within one or two relations of an entity (ADR-0024 §4), for
	// GIDEON to say what a change touches. Familiar's own namespaces stay
	// hidden, as in every worker read; at most 200 relations.
	mux.HandleFunc("GET /w/inventory/neighbors", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		if !s.inventoryRead(w, r, wc) {
			return
		}
		id := r.URL.Query().Get("id")
		if id == "" || len(id) > 600 || hiddenID(id) {
			fail(w, 404, "no such entity")
			return
		}
		depth := 1
		if r.URL.Query().Get("depth") == "2" {
			depth = 2
		}
		seen, frontier := map[string]int{id: 0}, []string{id}
		type hop struct {
			controller.InventoryRelation
			Depth int `json:"depth"`
		}
		var out []hop
		keys := map[string]bool{}
		for d := 1; d <= depth && len(out) < 200; d++ {
			var next []string
			for _, n := range frontier {
				rs, err := s.Ctl.InventoryRelations(r.Context(), n)
				if err != nil {
					fail(w, 500, "internal error")
					return
				}
				for _, x := range rs {
					if x.Stale || hiddenID(x.From) || hiddenID(x.To) || hiddenEvidence(x.Evidence) {
						continue
					}
					k := x.From + " " + x.Rel + " " + x.To
					if keys[k] || len(out) >= 200 {
						continue
					}
					keys[k] = true
					out = append(out, hop{x, d})
					for _, o := range []string{x.From, x.To} {
						if _, ok := seen[o]; !ok && !strings.HasPrefix(o, "namespace/") && !strings.HasPrefix(o, "image/") {
							seen[o] = d
							next = append(next, o) // a namespace or image fans out to everything: not walked through
						}
					}
				}
			}
			frontier = next
		}
		writeJSON(w, 200, map[string]any{"id": id, "depth": depth, "relations": out, "truncated": len(out) >= 200})
	}))
}

// ---------- endorsement (M2.3) ----------

type endorseReq struct {
	Subject   string `json:"subject"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	Rationale string `json:"rationale"`
}

func endorseFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, controller.ErrPolicy):
		fail(w, 400, err.Error())
	case errors.Is(err, controller.ErrNotFound):
		fail(w, 404, "no such endorsement")
	case errors.Is(err, controller.ErrConflict):
		fail(w, 422, err.Error()) // never 409 on the worker API: that means fenced
	default:
		fail(w, 500, "internal error")
	}
}

func (s *Service) ownerEndorsements(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/inventory/endorsements", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		es, err := s.Ctl.Endorsements(r.Context(), r.URL.Query().Get("status"), 500)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"endorsements": es})
	}))
	mux.HandleFunc("POST /api/inventory/endorsements", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in endorseReq
		if !decode(w, r, &in) {
			return
		}
		e, err := s.Ctl.OwnerEndorse(r.Context(), user, controller.EndorsementInput{Subject: in.Subject, Key: in.Key, Value: in.Value, Rationale: in.Rationale})
		if err != nil {
			endorseFail(w, err)
			return
		}
		s.Audit.Emit(audit.Event{Kind: "inventory.endorsed", Actor: "owner:" + user, Resource: e.Subject, Outcome: e.Key + "=" + e.Value})
		writeJSON(w, 201, e)
	}))
	mux.HandleFunc("GET /api/inventory/drift", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		d, err := s.Ctl.Drift(r.Context())
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, d)
	}))
	mux.HandleFunc("POST /api/inventory/endorsements/{id}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Accept *bool `json:"accept"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Accept == nil {
			fail(w, 400, "accept: true or false")
			return
		}
		e, err := s.Ctl.DecideEndorsement(r.Context(), r.PathValue("id"), user, *in.Accept)
		if err != nil {
			endorseFail(w, err)
			return
		}
		s.Audit.Emit(audit.Event{Kind: "inventory.endorsement_decided", Actor: "owner:" + user, Resource: e.Subject, Outcome: e.Key + "=" + e.Value + " " + e.Status})
		writeJSON(w, 200, e)
	}))
}

func (s *Service) workerEndorsementRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /w/inventory/drift", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		if !s.inventoryRead(w, r, wc) {
			return
		}
		d, err := s.Ctl.Drift(r.Context())
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		keep := func(es []controller.Endorsement) []controller.Endorsement {
			out := []controller.Endorsement{}
			for _, e := range es {
				if !hiddenID(e.Subject) {
					out = append(out, e)
				}
			}
			return out
		}
		d.Missing, d.Stale = keep(d.Missing), keep(d.Stale)
		ns := []string{}
		for _, n := range d.Unclassified {
			if !hiddenID("namespace/" + n) {
				ns = append(ns, n)
			}
		}
		d.Unclassified = ns
		writeJSON(w, 200, d)
	}))
	// GIDEON proposes classifications from inventory evidence; the owner
	// decides. Under the same gate as reading the inventory.
	mux.HandleFunc("POST /w/inventory/endorsements", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in endorseReq
		if !decode(w, r, &in) {
			return
		}
		if !s.inventoryRead(w, r, wc) {
			return
		}
		if hiddenID(in.Subject) {
			fail(w, 404, "no such entity")
			return
		}
		e, err := s.Ctl.ProposeEndorsement(r.Context(), wc.claims.Fence, controller.EndorsementInput{Subject: in.Subject, Key: in.Key, Value: in.Value, Rationale: in.Rationale})
		if errors.Is(err, controller.ErrFenced) {
			fail(w, 409, "execution no longer live")
			return
		}
		if err != nil {
			endorseFail(w, err)
			return
		}
		s.Audit.Emit(audit.Event{Kind: "inventory.endorsement_proposed", Actor: "execution:" + strconv.FormatInt(wc.claims.Fence, 10),
			Assignment: e.Assignment, Resource: e.Subject, Outcome: e.Key + "=" + e.Value})
		writeJSON(w, 201, map[string]string{"id": e.ID, "status": e.Status})
	}))
}

// collect applies one collection ({source, lists}) from the owner or the
// in-cluster collector (M2.2): the control plane keeps only its projection
// of whatever arrives.
func (s *Service) collect(w http.ResponseWriter, r *http.Request, actor string) {
	var in struct {
		Source string                     `json:"source"` // e.g. kubectl@<context>
		Lists  map[string]json.RawMessage `json:"lists"`
	}
	if !decodeLimit(w, r, &in, maxCollection) {
		return
	}
	if !sourceRe.MatchString(in.Source) {
		fail(w, 400, "source: 1-100 characters, letters, digits and @._:/-")
		return
	}
	var kinds []string
	for k := range in.Lists {
		if !slices.Contains(inventory.Kinds, k) {
			fail(w, 400, "unknown kind "+strconv.Quote(k)+"; kinds: namespaces, deployments, statefulsets, daemonsets, cronjobs, services, ingresses, persistentvolumeclaims, storageclasses, pods, applications")
			return
		}
		kinds = append(kinds, k)
	}
	if len(kinds) == 0 {
		fail(w, 400, "no lists")
		return
	}
	res, err := inventory.Normalize(in.Lists)
	if err != nil {
		fail(w, 400, "lists: "+err.Error())
		return
	}
	col, err := s.Ctl.ApplyInventory(r.Context(), actor+" via "+in.Source, kinds, res, s.now())
	if err != nil {
		fail(w, 500, "internal error")
		return
	}
	s.Audit.Emit(audit.Event{Kind: "inventory.collected", Actor: actor, Resource: col.ID,
		Outcome: fmt.Sprintf("complete=%t entities=%d relations=%d unknown=%d", col.Complete, col.Entities, col.Relations, len(col.Unknown))})
	writeJSON(w, 201, col)
}

// collectFromBroker: the in-cluster collector's collections (M2.2, owner
// 2026-12-13), from a broker identity holding inventory.collect only.
func (s *Service) collectFromBroker(w http.ResponseWriter, r *http.Request) {
	br := s.brokerAuth(w, r)
	if br == nil {
		return
	}
	if !slices.Contains(br.Actions, "inventory.collect") {
		s.refuse(audit.Event{Kind: "inventory.refused", Actor: "broker:" + br.Name, Reason: "this broker may not send collections"})
		fail(w, http.StatusForbidden, "this broker may not send collections")
		return
	}
	s.collect(w, r, "broker:"+br.Name)
}
