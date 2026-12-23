// SPDX-License-Identifier: Apache-2.0

package api

// Project knowledge (M1.3, design §8): workers propose and search; the owner
// reviews, decides, writes and imports the site profile. See
// controller/knowledge.go for the rules.

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// workerKnowledge is what a worker sees of a record.
type workerKnowledge struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Rationale  string `json:"rationale,omitempty"`
	Status     string `json:"status"`
	By         string `json:"by"` // owner | gideon | site-profile
	Site       bool   `json:"site,omitempty"` // a site-wide note (every project sees it)
	Supersedes string `json:"supersedes,omitempty"`
	Observed   string `json:"observed,omitempty"`
	Updated    string `json:"updated"`
	// Project: another project's confirmed note, which the owner let this
	// conversation see (ADR-0025).
	Project string `json:"project,omitempty"`
}

func toWorker(ks []controller.Knowledge) []workerKnowledge {
	out := make([]workerKnowledge, 0, len(ks))
	for _, k := range ks {
		by := "gideon"
		switch {
		case strings.HasPrefix(k.Source, "owner:"):
			by = "owner"
		case strings.HasPrefix(k.Source, "import:"):
			by = "site-profile"
		}
		w := workerKnowledge{ID: k.ID, Kind: k.Kind, Title: k.Title, Body: k.Body, Rationale: k.Rationale, Status: k.Status, By: by,
			Site: k.Project == controller.SiteProject, Supersedes: k.Supersedes, Updated: k.Updated.Format(time.DateOnly)}
		if !k.Observed.IsZero() {
			w.Observed = k.Observed.Format(time.DateOnly)
		}
		out = append(out, w)
	}
	return out
}

type knowledgeIn struct {
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Rationale  string `json:"rationale"`
	Supersedes string `json:"supersedes"`
	Observed   string `json:"observed"` // YYYY-MM-DD, for dated facts
}

func (in knowledgeIn) input() (controller.KnowledgeInput, error) {
	k := controller.KnowledgeInput{Kind: in.Kind, Title: in.Title, Body: in.Body, Rationale: in.Rationale, Supersedes: in.Supersedes}
	if in.Observed != "" {
		t, err := time.Parse(time.DateOnly, in.Observed)
		if err != nil {
			return k, fmt.Errorf("observed: YYYY-MM-DD")
		}
		k.Observed = t
	}
	return k, nil
}

// workerKnowledgeFail: 409 means "this execution is no longer live" to a
// worker (it stops at once), so other conflicts are 422 here.
func workerKnowledgeFail(w http.ResponseWriter, err error) {
	if errors.Is(err, controller.ErrConflict) || errors.Is(err, controller.ErrQuota) {
		fail(w, 422, err.Error())
		return
	}
	knowledgeFail(w, err)
}

func knowledgeFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, controller.ErrPolicy):
		fail(w, 400, err.Error())
	case errors.Is(err, controller.ErrNotFound):
		fail(w, 404, err.Error())
	case errors.Is(err, controller.ErrConflict), errors.Is(err, controller.ErrQuota):
		fail(w, 409, err.Error())
	case errors.Is(err, controller.ErrFenced):
		fail(w, 409, "execution no longer live")
	default:
		fail(w, 500, "internal error")
	}
}

// ---------- worker ----------

func (s *Service) workerKnowledgeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /w/knowledge", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in knowledgeIn
		if !decodeLimit(w, r, &in, 64<<10) {
			return
		}
		ki, err := in.input()
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		k, err := s.Ctl.ProposeKnowledge(r.Context(), wc.claims.Fence, ki)
		if err != nil {
			workerKnowledgeFail(w, err)
			return
		}
		s.Audit.Emit(audit.Event{Kind: "knowledge.proposed", Actor: fmt.Sprintf("execution:%d", wc.claims.Fence), Assignment: k.Assignment,
			Resource: "knowledge:" + k.ID, Outcome: k.Kind + " (" + k.Class + ")"})
		writeJSON(w, 201, map[string]string{"id": k.ID, "status": k.Status})
	}))
	mux.HandleFunc("GET /w/knowledge", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		a, err := s.Ctl.Get(r.Context(), wc.claims.Assignment)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		ks, err := s.Ctl.SearchKnowledge(r.Context(), a.Project, a.ContextClass, r.URL.Query().Get("q"), 20)
		if err != nil {
			workerKnowledgeFail(w, err)
			return
		}
		out := toWorker(ks)
		out = append(out, s.grantedNotes(r, a, func(p string) ([]controller.Knowledge, error) {
			return s.Ctl.SearchKnowledge(r.Context(), p, a.ContextClass, r.URL.Query().Get("q"), 10)
		})...)
		writeJSON(w, 200, map[string]any{"records": out})
	}))
}

// knowledgeFor is the context's knowledge for an assignment, and the
// reference document sets it may search.
func (s *Service) knowledgeFor(r *http.Request, a controller.Assignment) ([]workerKnowledge, []string, error) {
	ks, err := s.Ctl.KnowledgeContext(r.Context(), a.Project, a.ContextClass)
	if err != nil {
		return nil, nil, err
	}
	refs, err := s.Ctl.ReferenceIndex(r.Context(), a.Project, a.ContextClass)
	if refs == nil {
		refs = []string{}
	}
	out := append(toWorker(ks), s.grantedNotes(r, a, func(p string) ([]controller.Knowledge, error) {
		return s.Ctl.KnowledgeContext(r.Context(), p, a.ContextClass)
	})...)
	return out, refs, err
}

// grantedNotes: the confirmed notes of other projects the owner let this
// conversation see (ADR-0025), labelled with their project. Only accepted
// project notes: proposed ones stay with their project, and site-wide ones
// are already in every context. The class rules hold: get reads at the
// conversation's class.
func (s *Service) grantedNotes(r *http.Request, a controller.Assignment, get func(project string) ([]controller.Knowledge, error)) []workerKnowledge {
	out := []workerKnowledge{}
	granted, err := s.Ctl.GrantedProjects(r.Context(), a.ID)
	if err != nil {
		return out
	}
	for _, p := range granted {
		ks, err := get(p)
		if err != nil {
			continue
		}
		for _, k := range toWorker(ks) {
			if k.Status == "accepted" && !k.Site {
				k.Project = p
				out = append(out, k)
			}
		}
	}
	return out
}

// ---------- owner ----------

func (s *Service) ownerKnowledge(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/knowledge", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		q := r.URL.Query()
		ks, err := s.Ctl.ListKnowledge(r.Context(), q.Get("project"), q.Get("status"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		if ks == nil {
			ks = []controller.Knowledge{}
		}
		writeJSON(w, 200, map[string]any{"knowledge": ks})
	}))
	mux.HandleFunc("POST /api/knowledge", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			knowledgeIn
			Project string `json:"project"`
			Class   string `json:"class"`
		}
		if !decodeLimit(w, r, &in, 64<<10) {
			return
		}
		// The site scope needs no grant: a note grants nothing (S-14).
		if in.Project != controller.SiteProject && !slices.Contains(s.Policy.Projects(), in.Project) {
			fail(w, 400, "unknown project")
			return
		}
		if policy.ClassRank(in.Class) < 0 {
			fail(w, 400, "class must be one of "+strings.Join(policy.Classes, ", "))
			return
		}
		ki, err := in.input()
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		// R4: shareable knowledge must not carry a private worker's text.
		if s.privateCopy(w, r, in.Class, in.Title+"\n\n"+in.Body+"\n\n"+in.Rationale) {
			return
		}
		k, err := s.Ctl.OwnerKnowledge(r.Context(), user, in.Project, in.Class, ki)
		if err != nil {
			knowledgeFail(w, err)
			return
		}
		s.Audit.Emit(audit.Event{Kind: "knowledge.recorded", Actor: "owner:" + user, Resource: "knowledge:" + k.ID, Outcome: k.Kind + " (" + k.Class + ")"})
		writeJSON(w, 201, k)
	}))
	mux.HandleFunc("POST /api/knowledge/{id}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Action string `json:"action"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Action != "accept" && in.Action != "reject" && in.Action != "retract" {
			fail(w, 400, "action: accept, reject or retract")
			return
		}
		k, err := s.Ctl.DecideKnowledge(r.Context(), r.PathValue("id"), user, in.Action)
		if err != nil {
			knowledgeFail(w, err)
			return
		}
		s.Audit.Emit(audit.Event{Kind: "knowledge.decided", Actor: "owner:" + user, Resource: "knowledge:" + k.ID, Outcome: in.Action})
		writeJSON(w, 200, k)
	}))
	mux.HandleFunc("POST /api/knowledge/import", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Name     string `json:"name"`
			Version  string `json:"version"`
			Class    string `json:"class"`
			Project  string `json:"project"` // set: a project's reference documents; empty: the site profile
			Sections []struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			} `json:"sections"`
		}
		if !decodeLimit(w, r, &in, 4<<20) {
			return
		}
		secs := make([]controller.ProfileSection, 0, len(in.Sections))
		for _, x := range in.Sections {
			secs = append(secs, controller.ProfileSection{Title: x.Title, Body: x.Body})
		}
		var n int
		var err error
		if in.Project != "" {
			if !slices.Contains(s.Policy.Projects(), in.Project) {
				fail(w, 400, "unknown project")
				return
			}
			n, err = s.Ctl.ImportReference(r.Context(), user, in.Project, in.Name, in.Version, in.Class, secs)
		} else {
			n, err = s.Ctl.ImportProfile(r.Context(), user, in.Name, in.Version, in.Class, secs)
		}
		if err != nil {
			knowledgeFail(w, err)
			return
		}
		s.Audit.Emit(audit.Event{Kind: "knowledge.imported", Actor: "owner:" + user, Resource: "profile:" + in.Name + "@" + in.Version,
			Outcome: fmt.Sprintf("%d sections (%s)", n, in.Class)})
		writeJSON(w, 200, map[string]any{"imported": n})
	}))
	s.ownerModels(mux)
	mux.HandleFunc("POST /api/assignments/{id}/model", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Model string `json:"model"`
		}
		if !decode(w, r, &in) {
			return
		}
		if !s.modelOK(in.Model) {
			fail(w, 400, "model must be one of "+strings.Join(s.models(), ", "))
			return
		}
		id := r.PathValue("id")
		switch err := s.Ctl.SetModel(r.Context(), id, in.Model); {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such assignment")
		case errors.Is(err, controller.ErrTransition):
			fail(w, 409, "assignment already finished")
		case err != nil:
			knowledgeFail(w, err)
		default:
			s.Audit.Emit(audit.Event{Kind: "assignment.model_set", Actor: "owner:" + user, Assignment: id, Outcome: in.Model})
			writeJSON(w, 200, map[string]string{"model": in.Model})
		}
	}))
}

// models the owner may choose from (the gateway's role offers them; policy
// still decides each call). The first is the default.
func (s *Service) models() []string {
	if cs := s.Policy.Models(); len(cs) > 0 {
		var out []string
		for _, c := range cs {
			for _, v := range c.Versions {
				out = append(out, v.ID)
			}
		}
		return out
	}
	if len(s.Models) == 0 {
		return []string{}
	}
	return s.Models
}

func (s *Service) modelOK(m string) bool {
	return m == "" || slices.Contains(s.models(), m)
}
