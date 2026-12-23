// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
)

// Releases (ADR-0010): workers propose, the owner releases.

func (s *Service) workerRelease(w http.ResponseWriter, r *http.Request, wc workerCtx) {
	var in struct {
		Brief        string   `json:"brief"`
		Destinations []string `json:"destinations"`
	}
	if !decodeLimit(w, r, &in, 16<<10) {
		return
	}
	if a, err := s.Ctl.Get(r.Context(), wc.claims.Assignment); err != nil {
		fail(w, 500, "internal error")
		return
	} else if !s.webGrant(a.Project, researchResponsibility).Search {
		// The research would run under this project and be refused at every
		// search: say so before the owner is asked to release anything.
		fail(w, 400, "the owner's policy doesn't grant this project web research, so a released brief couldn't search")
		return
	}
	rel, err := s.Ctl.RequestRelease(r.Context(), wc.claims.Fence, in.Brief, in.Destinations, s.Policy.Version())
	switch {
	case errors.Is(err, controller.ErrPolicy), errors.Is(err, controller.ErrQuota):
		fail(w, 400, err.Error())
	case errors.Is(err, controller.ErrFenced):
		fail(w, 409, "execution no longer live")
	case err != nil:
		fail(w, 500, "internal error")
	default:
		s.Audit.Emit(audit.Event{Kind: "release.requested", Actor: rel.RequestedBy, Assignment: rel.Origin, Resource: rel.ID,
			Outcome: "sha256=" + rel.BriefSHA256})
		writeJSON(w, 201, map[string]string{"release": rel.ID, "status": "pending",
			"note": "The owner sees this brief verbatim and decides; nothing is searched until then."})
	}
}

// researchResponsibility is what a released brief's research runs as.
const researchResponsibility = "research"

// webGrant says which web research a project's policy grants (a hint for
// what to offer; each call is still decided).
type webGrant struct {
	Search bool `json:"search"`
	Fetch  bool `json:"fetch"`
}

func (s *Service) webGrant(project, responsibility string) webGrant {
	return webGrant{Search: s.Policy.Grants(project, responsibility, "research.search", "search"),
		Fetch: s.Policy.Grants(project, responsibility, "research.fetch", "web")}
}

// researchSpec is what an approved release starts: research only, from the
// brief, under the conversation's project.
func researchSpec(child string, rel controller.Release, project string) controller.Spec {
	{
		var resources []string
		for _, d := range rel.Destinations {
			switch d {
			case "public-search":
				resources = append(resources, "search:*")
			case "public-web":
				resources = append(resources, "web:*")
			}
		}
		return controller.Spec{Project: project, Responsibility: researchResponsibility, MaxAttempts: 3,
			Scope: controller.Scope{Actions: []string{"research.search", "research.fetch", "model.invoke"},
				Resources: append(resources, "model:*")}}
	}
}

func (s *Service) ownerReleases(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/releases", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		l, err := s.Ctl.Releases(r.Context(), r.URL.Query().Get("status"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		if l == nil {
			l = []controller.Release{}
		}
		writeJSON(w, 200, map[string]any{"releases": l})
	}))
	mux.HandleFunc("POST /api/releases/{id}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Approve       *bool   `json:"approve"`
			BriefSHA256   string  `json:"brief_sha256"`
			BudgetUSD     float64 `json:"budget_usd"`
			DeadlineHours float64 `json:"deadline_hours"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Approve == nil || in.BriefSHA256 == "" {
			fail(w, 400, "approve and brief_sha256 are required")
			return
		}
		if *in.Approve && (in.BudgetUSD <= 0 || in.BudgetUSD > 20 || in.DeadlineHours <= 0 || in.DeadlineHours > 24) {
			fail(w, 400, "approving needs budget_usd in (0, 20] and deadline_hours in (0, 24]")
			return
		}
		id := r.PathValue("id")
		child, err := s.Ctl.DecideRelease(r.Context(), id, controller.ReleaseDecision{Approve: *in.Approve, BriefSHA256: in.BriefSHA256,
			Owner: user, BudgetUSD: in.BudgetUSD, Deadline: time.Duration(in.DeadlineHours * float64(time.Hour)), ResearchSpec: researchSpec, ActivePolicy: s.Policy.Version()})
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such release")
		case errors.Is(err, controller.ErrConflict), errors.Is(err, controller.ErrBudget):
			fail(w, 409, err.Error())
		case err != nil:
			fail(w, 500, "internal error")
		default:
			out := map[bool]string{true: "released", false: "rejected"}[*in.Approve]
			s.Audit.Emit(audit.Event{Kind: "release.decided", Actor: "owner:" + user, Resource: id, Assignment: child, Outcome: out})
			writeJSON(w, 200, map[string]string{"release": id, "outcome": out, "research_assignment": child})
		}
	}))
	mux.HandleFunc("POST /api/releases/{id}/revoke", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct{}
		if !decode(w, r, &in) {
			return
		}
		id := r.PathValue("id")
		kill, err := s.Ctl.RevokeRelease(r.Context(), id, user)
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such release")
		case errors.Is(err, controller.ErrConflict):
			fail(w, 409, err.Error())
		case err != nil:
			fail(w, 500, "internal error")
		default:
			if s.Terminate != nil {
				s.Terminate(kill)
			}
			s.Audit.Emit(audit.Event{Kind: "release.revoked", Actor: "owner:" + user, Resource: id})
			writeJSON(w, 200, map[string]string{"release": id, "status": "revoked"})
		}
	}))
}

// privateCopy refuses owner input to a shareable assignment that copies a
// private worker's text (ADR-0010 R4).
func (s *Service) privateCopy(w http.ResponseWriter, r *http.Request, class, text string) bool {
	if class != "public" && class != "internal-shareable" {
		return false
	}
	hit, err := s.Ctl.ContainsPrivateText(r.Context(), text)
	if err != nil {
		fail(w, 500, "internal error")
		return true
	}
	if hit {
		s.Audit.Emit(audit.Event{Kind: "release.bypass_refused", Actor: "owner", Reason: "text copied from a private context"})
		fail(w, 400, "this text comes from a private conversation; release it from there (the brief is shown and bound to its exact text)")
		return true
	}
	return false
}
