// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// Model classes (ADR-0026): the policy lists each class's exact versions,
// the owner chooses which one new work uses, and work keeps the version it
// started with.

type modelVersion struct {
	ID    string `json:"id"`
	Label string `json:"label"` // "Opus 5.6"
	About string `json:"about,omitempty"`
}

type modelClass struct {
	Class    string         `json:"class"`
	Name     string         `json:"name"`
	Active   string         `json:"active"` // what new work uses
	Offer    string         `json:"offer"`  // a newer version the owner hasn't decided on, or ""
	Versions []modelVersion `json:"versions"`
}

// modelLabel turns "claude-opus-5-6" into "Opus 5.6"; an id that doesn't
// name its class is shown as it is.
func modelLabel(class, id string) string {
	_, v, ok := strings.Cut(id, class+"-")
	if !ok || v == "" {
		return id
	}
	return className(class) + " " + strings.ReplaceAll(v, "-", ".")
}

func className(class string) string { return strings.ToUpper(class[:1]) + class[1:] }

func (s *Service) modelClasses(ctx context.Context) ([]modelClass, error) {
	defs := s.Policy.Models()
	if len(defs) == 0 {
		return []modelClass{}, nil
	}
	chosen, err := s.Ctl.ModelChoices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]modelClass, 0, len(defs))
	for _, d := range defs {
		at := func(id string) int {
			return slices.IndexFunc(d.Versions, func(v policy.ModelVersion) bool { return v.ID == id })
		}
		c, newest := chosen[d.Class], len(d.Versions)-1
		m := modelClass{Class: d.Class, Name: className(d.Class), Active: d.Versions[0].ID}
		if at(c.Version) >= 0 { // else never chosen, or no longer offered
			m.Active = c.Version
		}
		if at(m.Active) < newest && c.Considered != d.Versions[newest].ID {
			m.Offer = d.Versions[newest].ID
		}
		for _, v := range d.Versions {
			m.Versions = append(m.Versions, modelVersion{ID: v.ID, Label: modelLabel(d.Class, v.ID), About: v.About})
		}
		out = append(out, m)
	}
	return out, nil
}

// pinModel gives an assignment with no model of its own the version new work
// uses, so all of it runs on one version whatever the owner chooses later.
func (s *Service) pinModel(ctx context.Context, a controller.Assignment) error {
	if a.Model != "" || controller.State(a.State).Terminal() {
		return nil
	}
	cs, err := s.modelClasses(ctx)
	if err != nil || len(cs) == 0 {
		return err // no classes: the worker's default
	}
	return s.Ctl.SetModel(ctx, a.ID, cs[0].Active)
}

func (s *Service) ownerModels(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/models", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		cs, err := s.modelClasses(r.Context())
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"models": s.models(), "classes": cs})
	}))
	mux.HandleFunc("POST /api/models/{class}", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Version string `json:"version"`
			Newest  string `json:"newest"` // the newest version the page showed
		}
		if !decode(w, r, &in) {
			return
		}
		class := r.PathValue("class")
		cs, err := s.modelClasses(r.Context())
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		i := slices.IndexFunc(cs, func(c modelClass) bool { return c.Class == class })
		if i < 0 {
			fail(w, 404, "no such model class")
			return
		}
		vs := cs[i].Versions
		switch {
		case !slices.ContainsFunc(vs, func(v modelVersion) bool { return v.ID == in.Version }):
			fail(w, 400, "that version isn't offered here")
			return
		case vs[len(vs)-1].ID != in.Newest:
			fail(w, 409, "the versions offered have changed since this page loaded: reload it")
			return
		}
		if err := s.Ctl.ChooseModel(r.Context(), controller.ModelChoice{Class: class, Version: in.Version, Considered: in.Newest, DecidedBy: "owner:" + user}); err != nil {
			fail(w, 500, "internal error")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "model.chosen", Actor: "owner:" + user, Resource: "model-class:" + class, PolicyVersion: s.Policy.Version(),
			Outcome: cs[i].Active + " -> " + in.Version})
		writeJSON(w, 200, map[string]string{"class": class, "active": in.Version})
	}))
}
