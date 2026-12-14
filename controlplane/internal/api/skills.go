// SPDX-License-Identifier: Apache-2.0

package api

// The skill and runbook registry (M5.1, ADR-0017). GIDEON proposes
// versions; the owner approves an exact version (its digest) or revokes it;
// an assignment pins what it uses. Skills are data for the model, never
// authority: a pinned skill can only narrow what its assignment may do, and
// a revoked one can't start new effects.

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// skillCheck: the pinned skills an action must respect (revoked: no new
// effects; declared capabilities: the action must be among them).
func (s *Service) skillCheck(r *http.Request, assignment, action string) (deny string) {
	pins, err := s.Ctl.PinnedSkills(r.Context(), assignment)
	if err != nil {
		return "could not read the assignment's skills"
	}
	for _, p := range pins {
		if p.Status != "approved" {
			return fmt.Sprintf("skill %s v%d was revoked", p.Name, p.Version)
		}
		if len(p.Capabilities) > 0 && !policy.MatchAny(p.Capabilities, action) {
			return fmt.Sprintf("outside skill %s v%d's declared capabilities", p.Name, p.Version)
		}
	}
	return ""
}

func (s *Service) skillRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/skills", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		ss, err := s.Ctl.Skills(r.Context(), r.URL.Query().Get("status"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"skills": ss})
	}))
	mux.HandleFunc("POST /api/skills/{name}/{version}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Approve bool   `json:"approve"`
			Digest  string `json:"digest"`
		}
		if !decode(w, r, &in) {
			return
		}
		v, _ := strconv.Atoi(r.PathValue("version"))
		name := r.PathValue("name")
		if err := s.Ctl.DecideSkill(r.Context(), name, v, in.Approve, in.Digest, "owner:"+user); err != nil {
			fail(w, 409, err.Error())
			return
		}
		kind := "skill.rejected"
		if in.Approve {
			kind = "skill.approved"
		}
		s.Audit.Emit(audit.Event{Kind: kind, Actor: "owner:" + user, Resource: fmt.Sprintf("skill:%s@%d", name, v), Outcome: in.Digest})
		writeJSON(w, 200, map[string]bool{"approved": in.Approve})
	}))
	mux.HandleFunc("POST /api/skills/{name}/{version}/revoke", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		v, _ := strconv.Atoi(r.PathValue("version"))
		name := r.PathValue("name")
		if err := s.Ctl.RevokeSkill(r.Context(), name, v, "owner:"+user); err != nil {
			fail(w, 404, "not an approved version")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "skill.revoked", Actor: "owner:" + user, Resource: fmt.Sprintf("skill:%s@%d", name, v)})
		writeJSON(w, 200, map[string]string{"revoked": fmt.Sprintf("%s@%d", name, v)})
	}))
}

func (s *Service) workerSkillRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /w/skills", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in struct {
			Name         string   `json:"name"`
			Kind         string   `json:"kind"`
			Summary      string   `json:"summary"`
			Content      string   `json:"content"`
			Capabilities []string `json:"capabilities"`
			Tests        string   `json:"tests"`
		}
		if !decodeLimit(w, r, &in, 64<<10) {
			return
		}
		sk, err := s.Ctl.ProposeSkill(r.Context(), wc.claims.Fence, controller.Skill{Name: in.Name, Kind: in.Kind, Summary: in.Summary,
			Content: in.Content, Capabilities: in.Capabilities, Tests: in.Tests})
		switch {
		case errors.Is(err, controller.ErrPolicy), errors.Is(err, controller.ErrConflict):
			fail(w, 400, err.Error())
			return
		case err != nil:
			fail(w, 409, "execution no longer live")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "skill.proposed", Actor: fmt.Sprintf("execution:%d", wc.claims.Fence), Assignment: wc.claims.Assignment,
			Resource: fmt.Sprintf("skill:%s@%d", sk.Name, sk.Version), Outcome: sk.Digest})
		writeJSON(w, 201, map[string]any{"name": sk.Name, "version": sk.Version, "status": "proposed: the owner decides"})
	}))
	mux.HandleFunc("POST /w/skills/use", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in struct {
			Name string `json:"name"`
		}
		if !decode(w, r, &in) {
			return
		}
		sk, err := s.Ctl.UseSkill(r.Context(), wc.claims.Fence, in.Name)
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no approved skill by that name in this project")
			return
		case errors.Is(err, controller.ErrPolicy):
			fail(w, 409, err.Error())
			return
		case err != nil:
			fail(w, 409, "execution no longer live")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "skill.pinned", Actor: fmt.Sprintf("execution:%d", wc.claims.Fence), Assignment: wc.claims.Assignment,
			Resource: fmt.Sprintf("skill:%s@%d", sk.Name, sk.Version), Outcome: sk.Digest})
		writeJSON(w, 200, sk)
	}))
}
