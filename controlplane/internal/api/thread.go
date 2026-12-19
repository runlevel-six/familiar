// SPDX-License-Identifier: Apache-2.0

package api

// Threads (ADR-0021 §1, §4–§5): a conversation's builds and their stages,
// and the next steps GIDEON proposes there besides a new build.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
)

func newProposalID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "tp-" + strconv.FormatInt(time.Now().Unix()%1e6, 36) + hex.EncodeToString(b)
}

// workerThreadProposal: POST /w/thread-proposals. GIDEON proposes a next step
// in its conversation; the owner decides. Errors come back as data, as for
// build proposals.
func (s *Service) workerThreadProposal(w http.ResponseWriter, r *http.Request, wc workerCtx) {
	var in struct {
		Kind  string `json:"kind"`
		Build string `json:"build"`
		Title string `json:"title"`
		Body  string `json:"body"`
		Why   string `json:"why"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Build != "" && !idRe.MatchString(in.Build) {
		fail(w, 400, "invalid build id")
		return
	}
	id := newProposalID()
	err := s.Ctl.ProposeThreadStep(r.Context(), wc.claims.Fence, id, controller.ThreadProposal{Kind: in.Kind, Build: in.Build, Title: in.Title, Body: in.Body, Why: in.Why})
	switch {
	case errors.Is(err, controller.ErrPolicy), errors.Is(err, controller.ErrQuota):
		fail(w, 400, err.Error())
		return
	case errors.Is(err, controller.ErrFenced):
		fail(w, 409, "execution no longer live")
		return
	case err != nil:
		fail(w, 500, "internal error")
		return
	}
	s.Audit.Emit(audit.Event{Kind: "thread.proposed", Actor: "execution:" + strconv.FormatInt(wc.claims.Fence, 10), Assignment: wc.claims.Assignment,
		Resource: "thread-proposal:" + id, Outcome: in.Kind})
	writeJSON(w, 201, map[string]string{"id": id, "status": "pending: the owner decides"})
}

func (s *Service) threadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/thread-proposals", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		ps, err := s.Ctl.ThreadProposals(r.Context(), r.URL.Query().Get("status"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"proposals": ps})
	}))
	// decide: approve (a changes proposal: starts the follow-up build, with
	// the owner's edited text and spend limit), done (an owner action the
	// owner carried out), or reject.
	mux.HandleFunc("POST /api/thread-proposals/{id}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Decision  string  `json:"decision"`
			Body      string  `json:"body"`
			BudgetUSD float64 `json:"budget_usd"`
		}
		if !decode(w, r, &in) {
			return
		}
		p, err := s.Ctl.GetThreadProposal(r.Context(), r.PathValue("id"))
		if errors.Is(err, controller.ErrNotFound) {
			fail(w, 404, "no such proposal")
			return
		} else if err != nil {
			fail(w, 500, "internal error")
			return
		}
		if p.Status != "pending" {
			fail(w, 409, "already decided")
			return
		}
		status, result := "", ""
		switch {
		case in.Decision == "reject":
			status = "rejected"
		case in.Decision == "done" && p.Kind == "owner_action":
			status = "done"
		case in.Decision == "approve" && p.Kind == "changes":
			if in.Body == "" {
				in.Body = p.Body
			}
			if in.BudgetUSD == 0 {
				in.BudgetUSD = 3
			}
			result = "build-" + strconv.FormatInt(time.Now().UnixMilli(), 36)
			if code, msg := s.startChanges(r, user, p.Build, result, in.Body, in.BudgetUSD); code != 201 {
				fail(w, code, msg)
				return
			}
			status = "approved"
		case in.Decision == "approve" && p.Kind == "tag":
			b, err := s.Ctl.GetBuild(r.Context(), p.Build)
			repo, ok := s.Policy.Repo(b.Repo)
			if err != nil || !ok {
				fail(w, 400, "the build's repository is no longer in the policy")
				return
			}
			if s.Release == nil {
				fail(w, 501, "no release credential is configured (the deploy role's release App): create the tag yourself, then mark this done")
				return
			}
			if _, err := s.Release.Tag(r.Context(), repo.Upstream, p.Body, p.Commit, p.Body+"\n\nTagged by Familiar at the owner's approval (thread proposal "+p.ID+")."); err != nil {
				if strings.Contains(err.Error(), "404") {
					fail(w, 501, "no release credential is configured (the deploy role's release App): create the tag yourself, then mark this done")
					return
				}
				fail(w, 502, "creating the tag failed: "+err.Error())
				return
			}
			result, status = p.Body+"@"+p.Commit[:12], "approved"
		default:
			fail(w, 400, "decision: approve (changes, tag), done (owner action) or reject")
			return
		}
		if err := s.Ctl.DecideThreadProposal(r.Context(), p.ID, status, result, "owner:"+user, s.historyLimits()); errors.Is(err, controller.ErrConflict) {
			fail(w, 409, "already decided")
			return
		} else if err != nil {
			fail(w, 500, "internal error")
			return
		}
		if p.Kind == "tag" && status == "approved" {
			b, _ := s.Ctl.GetBuild(r.Context(), p.Build)
			if err := s.Ctl.StartReleaseWatch(r.Context(), p, b.Repo); err != nil {
				fail(w, 500, "internal error")
				return
			}
		}
		s.Audit.Emit(audit.Event{Kind: "thread.decided", Actor: "owner:" + user, Assignment: p.Conversation, Resource: "thread-proposal:" + p.ID,
			Outcome: status + map[bool]string{true: " " + result, false: ""}[result != ""]})
		writeJSON(w, 200, map[string]string{"status": status, "build": result})
	}))
	// Resume a failed conversation: it waits for the owner again (2026-12-18).
	mux.HandleFunc("POST /api/assignments/{id}/resume", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		id := r.PathValue("id")
		switch err := s.Ctl.ResumeConversation(r.Context(), id, "owner:"+user); {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such assignment")
			return
		case errors.Is(err, controller.ErrPolicy):
			fail(w, 400, err.Error())
			return
		case errors.Is(err, controller.ErrTransition), errors.Is(err, controller.ErrConflict):
			fail(w, 409, err.Error())
			return
		case err != nil:
			fail(w, 500, "internal error")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "assignment.resumed", Actor: "owner:" + user, Assignment: id})
		s.changed(id)
		writeJSON(w, 200, map[string]string{"state": "blocked"})
	}))
	// The owner has this conversation open now (ADR-0023 §2): the next
	// "since you were last here" starts from here, on every device.
	mux.HandleFunc("POST /api/assignments/{id}/seen", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		switch err := s.Ctl.MarkSeen(r.Context(), r.PathValue("id")); {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such assignment")
		case err != nil:
			fail(w, 500, "internal error")
		default:
			w.WriteHeader(204)
		}
	}))
	mux.HandleFunc("GET /api/assignments/{id}/thread", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		bs, err := s.Ctl.ThreadBuilds(r.Context(), r.PathValue("id"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"builds": bs})
	}))
}
