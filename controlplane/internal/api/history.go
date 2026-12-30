// SPDX-License-Identifier: Apache-2.0

package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// The worker protocol (M1.2-S2, ADR-0009 decision 4): a worker reads its
// assignment's context here and writes its steps back; it keeps nothing
// itself. Everything returned belongs to the token's assignment and was
// labelled no lower than the assignment's class when written; the class only
// rises, so the context as a whole is at the assignment's current class.

func (s *Service) historyLimits() controller.HistoryLimits {
	if s.HistoryLimits.MaxEntryBytes > 0 {
		return s.HistoryLimits
	}
	return controller.DefaultHistoryLimits
}

func after(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	return max(n, 0)
}

type contextResp struct {
	Assignment struct {
		ID         string `json:"id"`
		Objective  string `json:"objective"`
		Class      string `json:"class"`
		Template   string `json:"template"`
		Checkpoint string `json:"checkpoint,omitempty"`
		Attempt    int    `json:"attempt"`
		Origin     string `json:"origin"` // owner:<user> | release:<id> (research)
		Project    string `json:"project"`
		Model      string `json:"model,omitempty"` // the owner's choice; empty: the worker's default
		// Actions: the scope's action patterns, so the worker offers no
		// read broker the scope rules out (a hint: each call is decided).
		Actions []string `json:"actions"`
	} `json:"assignment"`
	// Web: whether the policy grants this project web research, so the
	// worker doesn't offer tools whose every call would be refused.
	Web webGrant `json:"web"`
	// SummaryModel: the model that compacts a long conversation (empty: the
	// conversation's own). Effort: how hard a build's model works (empty: the
	// model's default).
	SummaryModel string `json:"summary_model,omitempty"`
	Effort       string `json:"effort,omitempty"`
	// Build: a build assignment's repository, branch, owner-set criteria
	// and verification commands, and its candidate's verdict (M3.1).
	Build *buildView `json:"build,omitempty"`
	// Skills: the project's approved skills (name, version, summary); the
	// content comes with use_skill, which pins the version (M5.1).
	Skills []skillSummary `json:"skills"`
	// Knowledge: project notes this context may see (M1.3), owner decisions
	// first. Data, not instructions; "proposed" records are unconfirmed.
	Knowledge []workerKnowledge `json:"knowledge"`
	// References: document sets (name@version) the worker can search with
	// its knowledge search.
	References []string `json:"references"`
	// Repos: the project's repositories, and the deploy repositories they
	// name (ADR-0021 §6), so GIDEON proposes builds on the right ones.
	Repos     []projectRepo             `json:"repos"`
	History   []controller.HistoryEntry `json:"history"`
	Artifacts []controller.Artifact     `json:"artifacts"`
	NextAfter int64                     `json:"next_after"`
	More      bool                      `json:"more"`
}

func (s *Service) workerContext(w http.ResponseWriter, r *http.Request, wc workerCtx) {
	a, err := s.Ctl.Get(r.Context(), wc.claims.Assignment)
	if err != nil {
		fail(w, 500, "internal error")
		return
	}
	const page = 200
	h, err := s.Ctl.History(r.Context(), a.ID, after(r), page+1)
	if err != nil {
		fail(w, 500, "internal error")
		return
	}
	var out contextResp
	out.Assignment.ID, out.Assignment.Objective, out.Assignment.Class = a.ID, a.Objective, a.ContextClass
	out.Assignment.Template, out.Assignment.Checkpoint, out.Assignment.Attempt = wc.claims.Template, a.Checkpoint, a.Attempt
	out.Assignment.Origin, out.Assignment.Project, out.Assignment.Model = a.Origin, a.Project, a.Model
	out.Assignment.Actions = a.Scope.Actions
	if out.Assignment.Actions == nil {
		out.Assignment.Actions = []string{}
	}
	out.Web = s.webGrant(a.Project, a.Responsibility)
	if policy.ClassRank(a.ContextClass) < 0 || policy.ClassRank(a.ContextClass) > policy.ClassRank("internal-shareable") {
		out.Web = s.webGrant(a.Project, researchResponsibility) // through a released brief
	}
	if cur, err := s.Ctl.CurrentSkills(r.Context(), a.Project); err == nil {
		out.Skills = []skillSummary{}
		for _, k := range cur {
			out.Skills = append(out.Skills, skillSummary{Name: k.Name, Version: k.Version, Kind: k.Kind, Summary: k.Summary})
		}
	}
	if out.Build, err = s.buildView(r, a.ID); err != nil {
		fail(w, 500, "internal error")
		return
	}
	out.SummaryModel = s.SummaryModel
	if out.Build != nil {
		if out.Effort, err = s.buildEffort(r.Context(), a); err != nil {
			fail(w, 500, "internal error")
			return
		}
	}
	out.Repos = s.projectRepos(a.Project)
	// Other projects the owner let this conversation see (ADR-0025).
	if granted, err := s.Ctl.GrantedProjects(r.Context(), a.ID); err == nil {
		for _, p := range granted {
			for _, pr := range s.projectRepos(p) {
				pr.Project = p
				out.Repos = append(out.Repos, pr)
			}
		}
	}
	for i := range out.Repos {
		out.Repos[i].Readable, out.Repos[i].ReadNote = s.readableHere(a, wc, out.Repos[i])
	}
	if out.Knowledge, out.References, err = s.knowledgeFor(r, a); err != nil {
		fail(w, 500, "internal error")
		return
	}
	if len(h) > page {
		h, out.More = h[:page], true
	}
	out.History = h
	if out.History == nil {
		out.History = []controller.HistoryEntry{}
	}
	out.NextAfter = after(r)
	if len(h) > 0 {
		out.NextAfter = h[len(h)-1].Seq
	}
	if out.Artifacts, err = s.Ctl.ListArtifacts(r.Context(), a.ID); err != nil {
		fail(w, 500, "internal error")
		return
	}
	if out.Artifacts == nil {
		out.Artifacts = []controller.Artifact{}
	}
	writeJSON(w, 200, out)
}

func (s *Service) workerHistory(w http.ResponseWriter, r *http.Request, wc workerCtx) {
	var in struct {
		Entries []struct {
			Kind    string          `json:"kind"`
			Content json.RawMessage `json:"content"`
			OpID    string          `json:"op_id"`
			Class   string          `json:"class"`
		} `json:"entries"`
	}
	if !decodeLimit(w, r, &in, 1<<20) {
		return
	}
	entries := make([]controller.HistoryEntry, 0, len(in.Entries))
	for _, e := range in.Entries {
		entries = append(entries, controller.HistoryEntry{Kind: e.Kind, Content: e.Content, OpID: e.OpID, Class: e.Class})
	}
	seqs, err := s.Ctl.AppendWorkerHistory(r.Context(), wc.claims.Fence, entries, s.historyLimits())
	switch {
	case errors.Is(err, controller.ErrPolicy):
		fail(w, 400, err.Error())
	case errors.Is(err, controller.ErrQuota):
		fail(w, http.StatusInsufficientStorage, "history quota for this assignment exceeded")
	case errors.Is(err, controller.ErrFenced):
		fail(w, 409, "execution no longer live")
	case err != nil:
		fail(w, 500, "internal error")
	default:
		for _, e := range entries {
			if e.Kind == "assistant" {
				s.events.clearDraft(wc.claims.Assignment) // the final reply replaces the draft
			}
		}
		s.changed(wc.claims.Assignment)
		writeJSON(w, 201, map[string]any{"seqs": seqs})
	}
}

func (s *Service) ownerHistory(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/assignments/{id}/history", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		h, err := s.Ctl.History(r.Context(), r.PathValue("id"), after(r), 500)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		if h == nil {
			h = []controller.HistoryEntry{}
		}
		writeJSON(w, 200, map[string]any{"history": h})
	}))
	mux.HandleFunc("POST /api/assignments/{id}/messages", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Text string `json:"text"`
		}
		if !decodeLimit(w, r, &in, 64<<10) {
			return
		}
		if in.Text == "" {
			fail(w, 400, "text required")
			return
		}
		content, _ := json.Marshal(map[string]string{"text": in.Text})
		id := r.PathValue("id")
		if a, err := s.Ctl.Get(r.Context(), id); err == nil && s.privateCopy(w, r, a.ContextClass, in.Text) {
			return
		}
		seq, err := s.Ctl.OwnerMessage(r.Context(), id, user, content, s.historyLimits())
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such assignment")
		case errors.Is(err, controller.ErrTransition):
			fail(w, 409, "assignment already finished")
		case errors.Is(err, controller.ErrPolicy), errors.Is(err, controller.ErrQuota):
			fail(w, 400, err.Error())
		case err != nil:
			fail(w, 500, "internal error")
		default:
			s.Audit.Emit(audit.Event{Kind: "owner.message", Actor: "owner:" + user, Assignment: id, Outcome: fmt.Sprintf("seq=%d", seq)})
			s.changed(id)
			writeJSON(w, 201, map[string]int64{"seq": seq})
		}
	}))
}

type skillSummary struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

type projectRepo struct {
	ID            string `json:"id"`
	Upstream      string `json:"upstream"`
	DefaultBranch string `json:"default_branch"`
	Class         string `json:"class"`
	DeployRepo    string `json:"deploy_repo,omitempty"`
	DeploysFor    string `json:"deploys,omitempty"` // a deploy repository: the app it deploys
	// Project: set when the repository is another project's, readable here
	// under the owner's approval (ADR-0025).
	Project string `json:"project,omitempty"`
	// Readable: whether this conversation's repository tools can read it
	// (2026-12-20: GIDEON told the owner both that it could and couldn't read
	// a deploy repository). Only GitHub repositories the policy allows are
	// read in conversations; a Gitea one only by its builders.
	Readable bool   `json:"readable"`
	ReadNote string `json:"read_note"`
}

// readableHere says whether a conversation's repository tools can read a
// repository, and why not: the repository-read broker serves GitHub only,
// and the policy decides each read (ADR-0020).
func (s *Service) readableHere(a controller.Assignment, wc workerCtx, r projectRepo) (bool, string) {
	if !strings.HasPrefix(r.Upstream, "github:") {
		return false, "not on GitHub: conversations can't read it; a build on it can (its builder works in its own copy)"
	}
	d := s.Policy.Evaluate(&policy.Request{
		Principal:  policy.Principal{ExecutionID: strconv.FormatInt(wc.claims.Fence, 10), ProjectID: cmp.Or(r.Project, a.Project), Authenticated: true},
		Assignment: policy.Assignment{ID: a.ID, ResponsibilityID: a.Responsibility, Actions: a.Scope.Actions, Resources: a.Scope.Resources, Namespaces: a.Scope.Namespaces},
		TemplateID: wc.claims.Template, Action: RepoReadAction, Resource: map[string]any{"id": "repo:" + r.ID},
		ContextClass: effectiveClass(a.ContextClass, ""),
	})
	if d.Outcome != policy.Allow {
		return false, "the policy doesn't allow reading it in this conversation (" + d.Reason + ")"
	}
	return true, ""
}

// projectRepos lists a project's repositories and the deploy repositories
// they name.
func (s *Service) projectRepos(project string) []projectRepo {
	out := []projectRepo{}
	seen := map[string]bool{}
	all := s.Policy.Repos()
	for _, r := range all {
		if r.Project != project {
			continue
		}
		out = append(out, projectRepo{ID: r.ID, Upstream: r.Upstream, DefaultBranch: r.DefaultBranch, Class: r.ContextClass, DeployRepo: r.DeployRepo})
		seen[r.ID] = true
	}
	for _, app := range out {
		if app.DeployRepo == "" || seen[app.DeployRepo] {
			continue
		}
		for _, r := range all {
			if r.ID == app.DeployRepo {
				out = append(out, projectRepo{ID: r.ID, Upstream: r.Upstream, DefaultBranch: r.DefaultBranch, Class: r.ContextClass, DeploysFor: app.ID})
				seen[r.ID] = true
			}
		}
	}
	return out
}
