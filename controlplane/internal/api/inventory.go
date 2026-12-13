// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/inventory"
)

// Inventory (M2.2). Until an in-cluster collector is approved (its read
// identity is an owner decision), the owner collects: list JSON read with
// the owner's own read-only credentials is posted here, and the control
// plane normalizes it, so only the projection is stored whoever collected.

const maxCollection = 48 << 20

var sourceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._:/-]{0,99}$`)

func (s *Service) ownerInventory(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/inventory/collections", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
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
		col, err := s.Ctl.ApplyInventory(r.Context(), "owner:"+user+" via "+in.Source, kinds, res, s.now())
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "inventory.collected", Actor: "owner:" + user, Resource: col.ID,
			Outcome: fmt.Sprintf("complete=%t entities=%d relations=%d unknown=%d", col.Complete, col.Entities, col.Relations, len(col.Unknown))})
		writeJSON(w, 201, col)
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
