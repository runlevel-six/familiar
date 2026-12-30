// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/identity"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// Build assignments (M3.1, ADR-0014): the owner names a policy repository,
// a base branch, success criteria and the commands that verify them. The
// builder submits a candidate commit; a fresh verifier runs the owner's
// commands on it; a passing candidate becomes a pull request the owner
// merges (or not).

type buildReq struct {
	Repo       string   `json:"repo"`
	BaseBranch string   `json:"base_branch"`
	Criteria   string   `json:"criteria"`
	Verify     []string `json:"verify"`
	Runtime    string   `json:"runtime"` // '' or one of Service.BuildRuntimes (ADR-0014 §3)
	NoPR       bool     `json:"no_pr"`
	Effort     string   `json:"effort"` // '' (Service.BuildEffort) or one of Efforts, for this build's first try
}

// Efforts are the levels a model accepts, least first.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// ValidEffort: a level, or "" for the model's own default.
func ValidEffort(e string) bool { return e == "" || slices.Contains(Efforts, e) }

// buildEffort is how hard a build's next run works: its own level or the
// site's, and RetryEffort once the verifier has failed it (a cheap first try,
// and more thought only where that wasn't enough). "" is the model's default,
// for both.
func (s *Service) buildEffort(ctx context.Context, a controller.Assignment) (string, error) {
	e, err := s.Ctl.EffortOf(ctx, a.ID)
	if err != nil {
		return "", err
	}
	if e == "" {
		e = s.BuildEffort
	}
	if e != "" && a.Corrections > 0 && slices.Index(Efforts, s.RetryEffort) > slices.Index(Efforts, e) {
		e = s.RetryEffort
	}
	return e, nil
}

// BuilderActions are what a build needs by default: the model, and fetch
// and push through the forge broker (which allows pushes only to the
// build's own branch, each one decided here).
var BuilderActions = []string{"model.invoke", "forge.fetch", "forge.push"}

// buildSpec checks a create request's build against the owner's policy and
// fills defaults. It returns a message for the owner when it refuses.
func (s *Service) buildSpec(in *createReq) (*controller.BuildSpec, string) {
	b := in.Build
	repo, ok := s.Policy.Repo(b.Repo)
	switch {
	case !ok:
		return nil, "build: unknown repo (the owner's policy lists the repositories builds may use)"
	case repo.Project != in.Project:
		return nil, fmt.Sprintf("build: repo %s belongs to project %s", repo.ID, repo.Project)
	case in.ContextClass != repo.ContextClass:
		// A build carries its source's class: no more (private context in a
		// public repository's branch), no less.
		return nil, fmt.Sprintf("build: context_class must be the repo's (%s)", repo.ContextClass)
	case in.Light:
		return nil, "build: a build runs in a sandbox (not light)"
	}
	if b.Runtime != "" && !slices.Contains(s.BuildRuntimes, b.Runtime) {
		return nil, "build: runtime not enabled (only the builder's own, unless the control plane enables a comparison runtime)"
	}
	if !ValidEffort(b.Effort) {
		return nil, "build: effort is one of " + strings.Join(Efforts, ", ")
	}
	if b.BaseBranch == "" {
		b.BaseBranch = repo.DefaultBranch
	}
	if !policy.ValidBranch(b.BaseBranch) {
		return nil, "build: base_branch must be a plain branch name"
	}
	if len(in.Scope.Actions) == 0 {
		in.Scope.Actions = BuilderActions
	}
	if len(in.Scope.Resources) == 0 {
		in.Scope.Resources = []string{"model:*", "repo:" + repo.ID}
	}
	return &controller.BuildSpec{Repo: repo.ID, BaseBranch: b.BaseBranch, Criteria: b.Criteria, Verify: b.Verify, Runtime: b.Runtime, NoPR: b.NoPR, Effort: b.Effort}, ""
}

// buildView is what the owner and the worker see of a build.
type buildView struct {
	controller.Build
	Upstream     string `json:"upstream"`
	Toolchain    string `json:"toolchain"`
	Verification string `json:"verification"` // of the current candidate: "", passed or failed
	PRDiff       string `json:"pr_diff"`      // the opened pull request's diff (untrusted text)
	// PRDiffInfo: the whole diff's size and files, and whether PRDiff is
	// only its start.
	PRDiffInfo *controller.DiffInfo `json:"pr_diff_info,omitempty"`
	// The pull request as the watcher last saw it: checks, merged.
	controller.PRStatus
	// Review of the candidate (ADR-0027); nil: none ran.
	Review *controller.Review `json:"review,omitempty"`
}

func (s *Service) buildView(r *http.Request, id string) (*buildView, error) {
	b, err := s.Ctl.GetBuild(r.Context(), id)
	if errors.Is(err, controller.ErrNotBuild) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v := &buildView{Build: b}
	if repo, ok := s.Policy.Repo(b.Repo); ok {
		v.Upstream, v.Toolchain = repo.Upstream, repo.Toolchain
	}
	if b.Candidate != "" {
		if v.Verification, err = s.Ctl.VerificationOf(r.Context(), id, controller.CandidateDigest(b.Candidate)); err != nil {
			return nil, err
		}
		if v.Review, err = s.Ctl.ReviewOf(r.Context(), id, b.Candidate); err != nil {
			return nil, err
		}
	}
	var info string
	if v.PRDiff, info, err = s.Ctl.BuildDiff(r.Context(), id); err != nil {
		return nil, err
	}
	if info != "" {
		d := controller.ParseDiffInfo(info)
		v.PRDiffInfo = &d
	}
	if b.PRURL != "" {
		if v.PRStatus, err = s.Ctl.PRStatusOf(r.Context(), id); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func (s *Service) buildRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/assignments/{id}/build", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		v, err := s.buildView(r, r.PathValue("id"))
		switch {
		case err != nil:
			fail(w, 500, "internal error")
		case v == nil:
			fail(w, 404, "not a build")
		default:
			writeJSON(w, 200, v)
		}
	}))
	mux.HandleFunc("POST /api/assignments/{id}/changes", s.owner(s.requestChanges))
	mux.HandleFunc("POST /api/assignments/{id}/retry", s.owner(s.retryBuild))
}

type changesReq struct {
	ID        string  `json:"id"`
	Changes   string  `json:"changes"`
	BudgetUSD float64 `json:"budget_usd"`
}

// MaxChanges bounds the owner's change request (it becomes part of the
// follow-up's objective, which is at most 8000 bytes).
const MaxChanges = 4000

// requestChanges starts a follow-up build that makes the owner's changes on
// a completed build's pull request (ADR-0014 amendment, 2026-12-17). It is
// a new build with the same repository, criteria, checks and model, run on
// the same branch; the repository's policy is checked again, as for any
// build.
func (s *Service) requestChanges(w http.ResponseWriter, r *http.Request, user string) {
	var in changesReq
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	if code, msg := s.startChanges(r, user, id, in.ID, in.Changes, in.BudgetUSD); code != 201 {
		fail(w, code, msg)
		return
	}
	b, _ := s.Ctl.GetBuild(r.Context(), in.ID)
	writeJSON(w, 201, map[string]string{"id": in.ID, "state": "queued", "branch": b.Branch})
}

// retryBuild starts a new build for a failed or cancelled one: the same
// objective, project, class, spending limit, model and build spec, read here
// from the old build (the owner sends only the new id). It starts from the
// base branch, and stays in the old build's thread (ADR-0021).
func (s *Service) retryBuild(w http.ResponseWriter, r *http.Request, user string) {
	var in struct {
		ID string `json:"id"`
		// Resume: continue on the old build's branch, from the work it saved,
		// instead of starting over from the base.
		Resume bool `json:"resume"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !idRe.MatchString(in.ID) {
		fail(w, 400, "id: lowercase letters, digits and dashes, 3-63 characters")
		return
	}
	ctx := r.Context()
	id := r.PathValue("id")
	a, err := s.Ctl.Get(ctx, id)
	if errors.Is(err, controller.ErrNotFound) {
		fail(w, 404, "no such assignment")
		return
	} else if err != nil {
		fail(w, 500, "internal error")
		return
	}
	b, err := s.Ctl.GetBuild(ctx, id)
	if errors.Is(err, controller.ErrNotBuild) {
		fail(w, 404, "not a build")
		return
	} else if err != nil {
		fail(w, 500, "internal error")
		return
	}
	cr := createReq{ID: in.ID, Project: a.Project, ContextClass: a.ContextClass, Objective: a.Objective, DeadlineHours: 6,
		BudgetUSD: a.BudgetUSD, Model: a.Model, MaxAttempts: 3,
		Build: &buildReq{Repo: b.Repo, BaseBranch: b.BaseBranch, Criteria: b.Criteria, Verify: b.Verify, Runtime: b.Runtime, NoPR: b.NoPR}}
	if !s.modelOK(cr.Model) {
		fail(w, 400, "the build's model is no longer offered")
		return
	}
	spec, msg := s.buildSpec(&cr)
	if spec == nil {
		fail(w, 400, msg)
		return
	}
	err = s.Ctl.RetryBuild(ctx, id, controller.Spec{ID: cr.ID, Origin: "owner:" + user, Objective: cr.Objective, Project: cr.Project,
		ContextClass: cr.ContextClass, Scope: controller.Scope{Actions: cr.Scope.Actions, Resources: cr.Scope.Resources, Namespaces: cr.Scope.Namespaces},
		MaxAttempts: cr.MaxAttempts, Deadline: time.Duration(cr.DeadlineHours * float64(time.Hour)), BudgetUSD: cr.BudgetUSD, Model: cr.Model, Build: spec}, in.Resume)
	switch {
	case errors.Is(err, controller.ErrNotFound):
		fail(w, 404, "no such assignment")
		return
	case errors.Is(err, controller.ErrTransition), errors.Is(err, controller.ErrBusy), errors.Is(err, controller.ErrConflict):
		fail(w, 409, err.Error())
		return
	case errors.Is(err, controller.ErrPolicy):
		fail(w, 400, err.Error())
		return
	case err != nil:
		fail(w, 500, "internal error")
		return
	}
	s.Audit.Emit(audit.Event{Kind: "build.retried", Actor: "owner:" + user, Assignment: in.ID, Resource: "build:" + id,
		PolicyVersion: s.Policy.Version()})
	writeJSON(w, 201, map[string]string{"id": in.ID, "state": "queued"})
}

// startChanges starts a follow-up build for the owner's requested changes on
// a completed build's pull request (the "Ask for changes" button, and an
// approved changes proposal: ADR-0021 §4). It returns 201 or an HTTP status
// and message.
func (s *Service) startChanges(r *http.Request, user, id, newID, changes string, budget float64) (int, string) {
	changes = strings.TrimSpace(changes)
	switch {
	case !idRe.MatchString(newID):
		return 400, "id: lowercase letters, digits and dashes, 3-63 characters"
	case changes == "" || len(changes) > MaxChanges:
		return 400, fmt.Sprintf("changes: 1-%d bytes", MaxChanges)
	case budget <= 0 || budget > maxBudgetUSD:
		return 400, "budget_usd must be in (0, 100]"
	}
	ctx := r.Context()
	a, err := s.Ctl.Get(ctx, id)
	if errors.Is(err, controller.ErrNotFound) {
		return 404, "no such assignment"
	} else if err != nil {
		return 500, "internal error"
	}
	b, err := s.Ctl.GetBuild(ctx, id)
	if errors.Is(err, controller.ErrNotBuild) {
		return 404, "not a build"
	} else if err != nil {
		return 500, "internal error"
	}
	original := a.Objective
	if i := strings.Index(original, changesMarker); i >= 0 {
		original = original[i+len(changesMarker):] // a follow-up of a follow-up: the first objective
	}
	objective := "Changes requested by the owner on the pull request " + b.PRURL + " (build " + id + "), " +
		"on its branch " + b.Branch + ":\n" + changes + "\n\nKeep the rest of the change as it is; it was verified." + changesMarker
	if room := 8000 - len(objective); len(original) > room {
		original = strings.ToValidUTF8(original[:max(room, 0)], "")
	}
	objective += original
	cr := createReq{ID: newID, Project: a.Project, ContextClass: a.ContextClass, Objective: objective, DeadlineHours: 6,
		BudgetUSD: budget, Model: a.Model, MaxAttempts: 3,
		Build: &buildReq{Repo: b.Repo, BaseBranch: b.BaseBranch, Criteria: b.Criteria, Verify: b.Verify, Runtime: b.Runtime}}
	if !s.modelOK(cr.Model) {
		return 400, "the build's model is no longer offered"
	}
	spec, msg := s.buildSpec(&cr)
	if spec == nil {
		return 400, msg
	}
	if hit, err := s.Ctl.ContainsPrivateText(ctx, changes); err != nil {
		return 500, "internal error"
	} else if hit && (cr.ContextClass == "public" || cr.ContextClass == "internal-shareable") {
		s.Audit.Emit(audit.Event{Kind: "release.bypass_refused", Actor: "owner", Reason: "text copied from a private context"})
		return 400, "this text comes from a private conversation; release it from there (the brief is shown and bound to its exact text)"
	}
	err = s.Ctl.RequestChanges(ctx, id, controller.Spec{ID: cr.ID, Origin: "owner:" + user, Objective: cr.Objective, Project: cr.Project,
		ContextClass: cr.ContextClass, Scope: controller.Scope{Actions: cr.Scope.Actions, Resources: cr.Scope.Resources, Namespaces: cr.Scope.Namespaces},
		MaxAttempts: cr.MaxAttempts, Deadline: time.Duration(cr.DeadlineHours * float64(time.Hour)), BudgetUSD: cr.BudgetUSD, Model: cr.Model, Build: spec})
	switch {
	case errors.Is(err, controller.ErrTransition), errors.Is(err, controller.ErrBusy), errors.Is(err, controller.ErrConflict):
		return 409, err.Error()
	case errors.Is(err, controller.ErrPolicy):
		return 400, err.Error()
	case err != nil:
		return 500, "internal error"
	}
	s.Audit.Emit(audit.Event{Kind: "build.changes_requested", Actor: "owner:" + user, Assignment: newID, Resource: "build:" + id,
		PolicyVersion: s.Policy.Version()})
	return 201, ""
}

// changesMarker separates a follow-up's request from the first build's
// objective, which follows it.
const changesMarker = "\n\nThe original objective:\n"

func (s *Service) workerBuildRoutes(mux *http.ServeMux) {
	// The builder offers a commit it pushed to its branch. The verifier
	// fetches exactly that commit; if the builder lied, verification fails.
	mux.HandleFunc("POST /w/candidate", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in struct {
			Commit string             `json:"commit"`
			Review *controller.Review `json:"review"`
		}
		if !decodeLimit(w, r, &in, 256<<10) {
			return
		}
		id, err := s.Ctl.SubmitCandidate(r.Context(), wc.claims.Fence, strings.ToLower(in.Commit), in.Review)
		switch {
		case errors.Is(err, controller.ErrPolicy):
			fail(w, 400, err.Error())
			return
		case errors.Is(err, controller.ErrNotBuild):
			fail(w, 409, "not a build assignment")
			return
		case err != nil:
			fail(w, 409, "execution no longer live")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "build.candidate", Actor: fmt.Sprintf("execution:%d", wc.claims.Fence), Assignment: id, Resource: "git:" + in.Commit})
		s.changed(id)
		writeJSON(w, 200, map[string]string{"candidate": in.Commit, "next": "finish with done: a fresh verifier runs the owner's commands on this commit"})
	}))
}

// bindingResp tells the forge broker what one credential may do: which
// repository, which branch it may push (none for a verifier), and which
// commit a verifier may fetch.
type bindingResp struct {
	Assignment string `json:"assignment"`
	Repo       string `json:"repo"`
	Upstream   string `json:"upstream"`
	BaseBranch string `json:"base_branch"`
	PushBranch string `json:"push_branch,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Execution  int64  `json:"execution,omitempty"`
	Private    bool   `json:"private,omitempty"` // a private GitHub repository (X-3)
}

// buildBinding (POST /b/build) resolves a builder's broker token or a
// verifier's token for a broker holding forge.* . Pushes are still decided
// one by one (forge.push through /b/decide); this only says where.
func (s *Service) buildBinding(w http.ResponseWriter, r *http.Request) {
	br := s.brokerAuth(w, r)
	if br == nil {
		return
	}
	actor := "broker:" + br.Name
	if !policy.MatchAny(br.Actions, "forge.fetch") {
		s.refuse(audit.Event{Kind: "broker.refused", Actor: actor, Action: "forge.fetch", Reason: "action outside broker's domain"})
		fail(w, http.StatusForbidden, "action outside this broker's domain")
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &in) {
		return
	}
	deny := func(reason string) {
		s.Audit.Emit(audit.Event{Kind: "build.binding_refused", Actor: actor, Reason: reason})
		fail(w, http.StatusForbidden, reason)
	}
	now := s.now()
	var out bindingResp
	var assignment string
	if c, err := s.Tokens.Verify(in.Token, identity.AudBroker, now); err == nil {
		live, err := s.Ctl.Live(r.Context(), c.Fence)
		if err != nil || live != c.Assignment || !s.currentEpoch(r, c) {
			deny("execution not live")
			return
		}
		assignment, out.Execution = c.Assignment, c.Fence
	} else if c, err := s.Tokens.Verify(in.Token, identity.AudVerify, now); err == nil {
		if !s.currentEpoch(r, c) {
			deny("verifier token from another epoch")
			return
		}
		assignment, out.Commit = c.Assignment, c.Template
	} else {
		deny("invalid token")
		return
	}
	b, err := s.Ctl.GetBuild(r.Context(), assignment)
	if errors.Is(err, controller.ErrNotBuild) {
		deny("not a build assignment")
		return
	}
	if err != nil {
		fail(w, 500, "internal error")
		return
	}
	if out.Commit != "" {
		// A verifier fetches only the candidate it was started for, and only
		// while that candidate is still waiting for its verdict.
		a, err := s.Ctl.Get(r.Context(), assignment)
		if err != nil || a.State != string(controller.Verifying) || b.Candidate != out.Commit {
			deny("candidate no longer under verification")
			return
		}
	} else {
		out.PushBranch = b.Branch
	}
	repo, ok := s.Policy.Repo(b.Repo)
	if !ok {
		deny("repo no longer in the owner's policy")
		return
	}
	out.Assignment, out.Repo, out.Upstream, out.BaseBranch, out.Private = assignment, repo.ID, repo.Upstream, b.BaseBranch, repo.Private
	writeJSON(w, 200, out)
}

// VerifyToken mints a verifier's fetch-only credential for a build's
// candidate (the provisioner puts it in the verifier pod's fetch step only).
func (s *Service) VerifyToken(ctx context.Context, b controller.Build, project string, ttl time.Duration) (string, error) {
	epoch, err := s.Ctl.Epoch(ctx)
	if err != nil {
		return "", err
	}
	return s.Tokens.Sign(identity.Claims{Assignment: b.Assignment, Project: project, Template: b.Candidate, Audience: identity.AudVerify,
		Expires: s.now().Add(ttl).Unix(), Epoch: epoch}, s.now())
}

// Proposer opens a pull request for a verified candidate.
type Proposer interface {
	Propose(ctx context.Context, p Proposal) (Opened, error)
}

// Opened is what a forge says about a pull request it opened: where it is,
// its number, and (Gitea) the exact diff, for a deployment's approval.
type Opened struct {
	URL    string `json:"url"`
	Number int    `json:"number"`
	Diff   string `json:"diff"`
	// DiffInfo describes the whole diff when Diff is only its start
	// (red-team F-1); absent from older brokers.
	DiffInfo *controller.DiffInfo `json:"diff_info,omitempty"`
}

// infoJSON is the broker's description of a diff as stored ("" if none).
func (o Opened) infoJSON() string {
	if o.DiffInfo == nil {
		return ""
	}
	b, _ := json.Marshal(o.DiffInfo)
	return string(b)
}

type Proposal struct {
	Assignment string `json:"assignment"`
	Upstream   string `json:"upstream"`
	Branch     string `json:"branch"`
	BaseBranch string `json:"base_branch"`
	Commit     string `json:"commit"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	// Private: the broker opens it, from a branch in the repository itself,
	// only if GitHub says the repository is private (X-3); omitted for every
	// other repository.
	Private bool `json:"private,omitempty"`
}

// ErrHeadMoved: the branch is not the verified commit.
var ErrHeadMoved = errors.New("branch is not at the verified commit")

// ForgeProposer calls the forge broker's propose role with the control
// plane's key.
type ForgeProposer struct {
	URL  string // …/v3/pull
	Key  string
	HTTP *http.Client
}

func (f *ForgeProposer) Propose(ctx context.Context, p Proposal) (Opened, error) {
	var out struct {
		Opened
		Error string `json:"error"`
	}
	code, err := f.call(ctx, f.URL, p, &out)
	switch {
	case err != nil:
		return Opened{}, err
	case code == http.StatusConflict:
		return Opened{}, fmt.Errorf("%w: %s", ErrHeadMoved, out.Error)
	case code != http.StatusOK || !strings.HasPrefix(out.URL, "https://"):
		return Opened{}, fmt.Errorf("propose: status %d: %s", code, out.Error)
	}
	return out.Opened, nil
}

// call posts to one of the forge broker's control-plane endpoints.
func (f *ForgeProposer) call(ctx context.Context, url string, in, out any) (int, error) {
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+f.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	// Red-team F-2: an answer the control plane cannot read is an error,
	// not an empty success (a 64 KiB diff of '<' is ~384 KiB as JSON).
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out); err != nil && resp.StatusCode == http.StatusOK {
		return resp.StatusCode, fmt.Errorf("unreadable answer from the forge broker: %w", err)
	}
	return resp.StatusCode, nil
}

// proposal is what the pull request says: the owner's objective and
// criteria, and what verified it. Everything in it is the owner's text or
// the control plane's, and the build's class is its repository's.
func (s *Service) proposal(a controller.Assignment, b controller.Build, repo policy.Repo, review *controller.Review) Proposal {
	upstream := repo.Upstream
	title := prTitle(a.Objective)
	if title == "" {
		title = "Familiar build " + a.ID
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s\n\n### Success criteria\n\n%s\n\n### Verified\n\n", strings.TrimSpace(a.Objective), strings.TrimSpace(b.Criteria))
	fmt.Fprintf(&sb, "In a fresh environment, on exactly %s, these commands passed:\n\n", b.Candidate)
	for _, v := range b.Verify {
		fmt.Fprintf(&sb, "- `%s`\n", strings.ReplaceAll(v, "`", "'"))
	}
	// Counts only: a finding's text was written in the sandbox, and a hole it
	// describes isn't for a public page before it is fixed.
	fmt.Fprintf(&sb, "\n### Reviewed\n\n%s\n", reviewLine(review))
	fmt.Fprintf(&sb, "\n---\nWritten by Familiar (build assignment `%s`). Review before merging: Familiar never merges.\n", a.ID)
	if repo.SignOff != "" {
		// The DCO (ADR-0014 amendment, 2026-12-17): Familiar's commits carry
		// Assisted-by, never a sign-off. Squash-merging, with this description
		// as the message, is the maintainer's: the trailer must be the last
		// paragraph.
		fmt.Fprintf(&sb, "Its commits carry no sign-off of their own: squash-merging this pull request is the maintainer's DCO sign-off.\n\nSigned-off-by: %s\n", repo.SignOff)
	}
	return Proposal{Assignment: a.ID, Upstream: upstream, Branch: b.Branch, BaseBranch: b.BaseBranch, Commit: b.Candidate, Title: title, Body: sb.String(),
		Private: repo.Private}
}

// reviewLine says in one line how the review of a candidate went.
func reviewLine(r *controller.Review) string {
	switch {
	case r == nil:
		return "No automatic review ran on this change."
	case r.Status == "skipped" && (r.Reason == "only documentation changed" || r.Reason == "only version numbers changed"):
		return "No automatic review: " + r.Reason + "."
	case r.Status == "skipped":
		return "No automatic review was needed."
	case r.Status != "done":
		return "The automatic review of this change didn't finish."
	case len(r.Findings) == 0:
		return "An automatic review for bugs and security problems found nothing to report."
	}
	return "An automatic review for bugs and security problems reported " + plural(len(r.Findings), "finding", "findings") + ", shown to the maintainer in Familiar."
}

// ProposeBuilds opens pull requests for verified candidates (the scheduler
// loop calls it). A branch that moved after verification goes to the owner.
func (s *Service) ProposeBuilds(ctx context.Context) {
	bs, err := s.Ctl.BuildsToPropose(ctx)
	if err != nil {
		return
	}
	for _, b := range bs {
		a, err := s.Ctl.Get(ctx, b.Assignment)
		if err != nil {
			continue
		}
		if b.NoPR {
			if err := s.Ctl.BuildVerifiedNoPR(ctx, a.ID, b.Candidate); err == nil {
				s.Audit.Emit(audit.Event{Kind: "build.verified_no_pr", Actor: "control-plane", Assignment: a.ID, Outcome: "git:" + b.Candidate})
				s.changed(a.ID)
			}
			continue
		}
		repo, ok := s.Policy.Repo(b.Repo)
		if !ok || s.Propose == nil {
			continue
		}
		if !s.proposeBackoff.ready(a.ID, s.now()) {
			continue
		}
		review, err := s.Ctl.ReviewOf(ctx, a.ID, b.Candidate)
		if err != nil {
			continue
		}
		opened, err := s.Propose.Propose(ctx, s.proposal(a, b, repo, review))
		url := opened.URL
		switch {
		case errors.Is(err, ErrHeadMoved):
			_ = s.Ctl.BlockVerifying(ctx, a.ID, "the branch moved after verification: no pull request opened")
			s.Audit.Emit(audit.Event{Kind: "build.propose_refused", Actor: "control-plane", Assignment: a.ID, Reason: err.Error()})
		case err != nil:
			// Red-team F-2: retry with a growing pause, not every tick.
			wait := s.proposeBackoff.failed(a.ID, s.now())
			s.Audit.Emit(audit.Event{Kind: "build.propose_failed", Actor: "control-plane", Assignment: a.ID,
				Reason: err.Error() + " (next try in " + wait.String() + ")"})
		default:
			s.proposeBackoff.clear(a.ID)
			if err := s.Ctl.BuildPROpened(ctx, a.ID, b.Candidate, url); err == nil {
				_ = s.Ctl.SetBuildDiff(ctx, a.ID, opened.Diff, opened.infoJSON())
				s.Audit.Emit(audit.Event{Kind: "build.proposed", Actor: "control-plane", Assignment: a.ID, Resource: url, Outcome: "git:" + b.Candidate})
				s.changed(a.ID)
				if repo.DeployApp != "" {
					s.proposeDeployment(ctx, a, b, repo, opened)
				}
			}
		}
	}
}

// backoff spaces out retries per key: 30 s after the first failure,
// doubling to 15 min. In memory: a restart retries at once.
type backoff struct {
	mu   sync.Mutex
	next map[string]time.Time
	wait map[string]time.Duration
}

func (b *backoff) ready(key string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !now.Before(b.next[key])
}

func (b *backoff) failed(key string, now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.next == nil {
		b.next, b.wait = map[string]time.Time{}, map[string]time.Duration{}
	}
	w := b.wait[key] * 2
	if w == 0 {
		w = 30 * time.Second
	}
	if w > 15*time.Minute {
		w = 15 * time.Minute
	}
	b.wait[key], b.next[key] = w, now.Add(w)
	return w
}

func (b *backoff) clear(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.next, key)
	delete(b.wait, key)
}

// prTitle: the objective's first sentence (or line), cut at a word within
// 72 characters, without a closing period.
func prTitle(objective string) string {
	t, _, _ := strings.Cut(strings.TrimSpace(objective), "\n")
	for i := 0; i < len(t)-1; i++ {
		if (t[i] == '.' || t[i] == '?' || t[i] == '!') && t[i+1] == ' ' {
			t = t[:i+1]
			break
		}
	}
	t = strings.TrimSpace(t)
	if len(t) > 72 {
		cut := strings.LastIndex(t[:70], " ")
		if cut < 20 {
			cut = 70
		}
		t = strings.TrimRight(t[:cut], " ,;:") + "…"
	}
	return strings.TrimSuffix(t, ".")
}

// DefaultVerify are the verification commands a new build starts with, per
// toolchain, unless the repository's policy entry names its own (the owner
// edits them per build).
var DefaultVerify = map[string][]string{
	"go": {`test -z "$(gofmt -l $(git ls-files '*.go'))"`, "go vet ./...", "go test ./..."},
	// A deploy repository renders: the verifier has no cluster access.
	"kustomize": {"kustomize build . > /dev/null"},
	// X-1 (ADR-0019): installs exactly the lockfile (install scripts off by
	// default), then the repository's own scripts where it has them.
	"node": {"npm ci", "npm run --if-present typecheck", "npm run --if-present lint", "npm run --if-present build", "npm run --if-present test"},
	// X-2 (ADR-0019): a virtual environment on the workspace (first on PATH),
	// the repository's requirements, then its tests.
	"python": {"python -m venv " + PythonVenv,
		"if [ -f requirements.txt ]; then pip install -r requirements.txt; fi",
		"if [ -f pyproject.toml ]; then pip install .; fi",
		"python -m pytest"},
}

// PythonVenv is the Python toolchain's virtual environment: on the
// workspace volume, and first on PATH in builder and verifier pods.
const PythonVenv = "/work/venv"

// defaultVerify: the repository's own commands, else its toolchain's.
var placeholderRe = []*regexp.Regexp{
	regexp.MustCompile(`<[A-Za-z][\w .-]*\s[\w .-]*>`), // <traefik namespace>
	regexp.MustCompile(`(?i)\b(TBD|REPLACE[_ ]ME|CHANGE[_ ]ME|FILL[_ ]ME[_ ]IN)\b`),
	regexp.MustCompile(`(?i)\b(still|replace|fill in|until)\b[^.\n]{0,40}\bplaceholders?\b|\bplaceholders?\b[^.\n]{0,40}\b(replace|fill in|until)\b`),
}

// placeholderIn returns the first placeholder in a build's text, if any.
func placeholderIn(s string) string {
	for _, re := range placeholderRe {
		if m := re.FindString(s); m != "" {
			return m
		}
	}
	return ""
}

// oneAppVersionCheck: for a deploy repository, a check that every container
// using the app's image runs the same version (2026-12-20: a deploy moved
// the app container to v0.10.0 and left its backup sidecar, the same binary,
// on v0.9.2 against a migrated database). Its image is ghcr.io/<owner>/<name>
// of the app's GitHub repository; "" when there is none.
func (s *Service) oneAppVersionCheck(deploy policy.Repo) string {
	if deploy.WatchApp == "" {
		return ""
	}
	for _, r := range s.Policy.Repos() {
		if r.DeployRepo != deploy.ID || !strings.HasPrefix(r.Upstream, "github:") {
			continue
		}
		img := regexp.QuoteMeta("ghcr.io/" + strings.ToLower(strings.TrimPrefix(r.Upstream, "github:")))
		return `v=$(kustomize build . | grep -oE "` + img + `[:@][^[:space:]\"']+" | sort -u); [ "$(printf '%s\n' "$v" | grep -c .)" -le 1 ] || { echo "the app's image is pinned to more than one version: every container using it should move together:"; echo "$v"; exit 1; }`
	}
	return ""
}

func defaultVerify(r policy.Repo) []string {
	if len(r.Verify) > 0 {
		return r.Verify
	}
	return DefaultVerify[r.Toolchain]
}

type repoView struct {
	policy.Repo
	DefaultVerify []string `json:"default_verify"`
}

func (s *Service) buildOwnerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/repos", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		out := []repoView{}
		for _, rp := range s.Policy.Repos() {
			out = append(out, repoView{Repo: rp, DefaultVerify: defaultVerify(rp)})
		}
		writeJSON(w, 200, map[string]any{"repos": out})
	}))
	mux.HandleFunc("GET /api/builds", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		bs, err := s.Ctl.ListBuilds(r.Context(), 100)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"builds": bs})
	}))
	mux.HandleFunc("GET /api/build-proposals", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		ps, err := s.Ctl.BuildProposals(r.Context(), r.URL.Query().Get("status"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"proposals": ps})
	}))
	// The owner decides a proposal. Approving creates the build, with the
	// owner's (possibly edited) objective, criteria and commands; for a
	// public repository the owner is also releasing that text.
	mux.HandleFunc("POST /api/build-proposals/{id}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Approve       bool     `json:"approve"`
			Objective     string   `json:"objective"`
			Criteria      string   `json:"criteria"`
			Verify        []string `json:"verify"`
			BudgetUSD     float64  `json:"budget_usd"`
			DeadlineHours float64  `json:"deadline_hours"`
		}
		if !decode(w, r, &in) {
			return
		}
		id := r.PathValue("id")
		if !in.Approve {
			if err := s.Ctl.DecideBuildProposal(r.Context(), id, false, "", "owner:"+user); err != nil {
				fail(w, 409, "already decided")
				return
			}
			s.Audit.Emit(audit.Event{Kind: "build.proposal_rejected", Actor: "owner:" + user, Resource: "build-proposal:" + id})
			writeJSON(w, 200, map[string]string{"status": "rejected"})
			return
		}
		ps, err := s.Ctl.BuildProposals(r.Context(), "pending")
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		var p *controller.BuildProposal
		for i := range ps {
			if ps[i].ID == id {
				p = &ps[i]
			}
		}
		if p == nil {
			fail(w, 409, "no such pending proposal")
			return
		}
		repo, ok := s.Policy.Repo(p.Repo)
		if !ok {
			fail(w, 400, "the repository is no longer in the policy")
			return
		}
		if in.Objective == "" {
			in.Objective = p.Objective
		}
		if in.Criteria == "" {
			in.Criteria = p.Criteria
		}
		if len(in.Verify) == 0 {
			in.Verify = p.Verify
		}
		if in.BudgetUSD == 0 {
			in.BudgetUSD = 3
		}
		if in.DeadlineHours == 0 {
			in.DeadlineHours = 6
		}
		req := createReq{ID: "build-" + id, Project: repo.Project, ContextClass: repo.ContextClass, Objective: in.Objective,
			DeadlineHours: in.DeadlineHours, BudgetUSD: in.BudgetUSD, MaxAttempts: 3,
			Build: &buildReq{Repo: repo.ID, Criteria: in.Criteria, Verify: in.Verify}}
		spec, msg := s.buildSpec(&req)
		if spec == nil {
			fail(w, 400, msg)
			return
		}
		if in.BudgetUSD < 0 || in.BudgetUSD > maxBudgetUSD || in.DeadlineHours < 0 || in.DeadlineHours > 24*30 {
			fail(w, 400, "budget_usd in (0, 100], deadline_hours in (0, 720]")
			return
		}
		// The build runs on its conversation's model, so trying a version in
		// one conversation tries it on the builds it proposes too (ADR-0026).
		if conv, err := s.Ctl.Get(r.Context(), p.Conversation); err == nil && s.modelOK(conv.Model) {
			req.Model = conv.Model
		}
		err = s.Ctl.Submit(r.Context(), controller.Spec{ID: req.ID, Origin: "owner:" + user, Model: req.Model, Objective: req.Objective, Project: req.Project,
			ContextClass: req.ContextClass, Scope: controller.Scope{Actions: req.Scope.Actions, Resources: req.Scope.Resources},
			MaxAttempts: 3, Deadline: time.Duration(req.DeadlineHours * float64(time.Hour)), BudgetUSD: req.BudgetUSD, Build: spec})
		switch {
		case errors.Is(err, controller.ErrPolicy):
			fail(w, 400, err.Error())
			return
		case err != nil:
			fail(w, 409, "could not create the build (already approved?)")
			return
		}
		if err := s.Ctl.DecideBuildProposal(r.Context(), id, true, req.ID, "owner:"+user); err != nil {
			fail(w, 409, "already decided")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "build.proposal_approved", Actor: "owner:" + user, Resource: "build-proposal:" + id, Assignment: req.ID})
		if policy.ClassRank(p.ConversationClass) > policy.ClassRank(repo.ContextClass) {
			// The owner's approval releases the text it shows into the build's
			// lower class (the card says so); recorded as a release.
			s.Audit.Emit(audit.Event{Kind: "release.decided", Actor: "owner:" + user, Resource: "build-proposal:" + id, Assignment: req.ID,
				Outcome: "released from " + p.ConversationClass + " to " + repo.ContextClass})
		}
		s.changed(req.ID)
		writeJSON(w, 201, map[string]string{"status": "approved", "build": req.ID})
	}))
}

var proposalSeq = func() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Service) workerBuildProposalRoutes(mux *http.ServeMux) {
	// GIDEON proposes a build from a conversation; the owner decides.
	mux.HandleFunc("POST /w/build-proposals", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in struct {
			Repo      string   `json:"repo"`
			Objective string   `json:"objective"`
			Criteria  string   `json:"criteria"`
			Verify    []string `json:"verify"`
		}
		if !decodeLimit(w, r, &in, 32<<10) {
			return
		}
		repo, ok := s.Policy.Repo(in.Repo)
		if !ok {
			names := []string{}
			for _, rp := range s.Policy.Repos() {
				names = append(names, rp.ID)
			}
			fail(w, 400, "unknown repo; the owner's policy lists: "+strings.Join(names, ", "))
			return
		}
		// No placeholders (2026-12-20: a deploy build carried AUTHELIA_ISSUER_URL
		// and its builder had to stop and ask): GIDEON asks the owner first.
		if m := placeholderIn(in.Objective + "\n" + in.Criteria); m != "" {
			fail(w, 400, "this build carries a placeholder ("+m+"). A build must not: ask the owner for the value first, then propose the build with it")
			return
		}
		if len(in.Verify) == 0 {
			in.Verify = defaultVerify(repo)
		}
		if c := s.oneAppVersionCheck(repo); c != "" && !slices.Contains(in.Verify, c) {
			in.Verify = append(in.Verify, c)
		}
		id := proposalSeq()
		err := s.Ctl.ProposeBuild(r.Context(), wc.claims.Fence, id, repo.ID, in.Objective, controller.BuildSpec{Criteria: in.Criteria, Verify: in.Verify})
		switch {
		case errors.Is(err, controller.ErrPolicy), errors.Is(err, controller.ErrQuota):
			fail(w, 400, err.Error())
			return
		case err != nil:
			fail(w, 409, "execution no longer live")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "build.proposed_by_worker", Actor: fmt.Sprintf("execution:%d", wc.claims.Fence), Assignment: wc.claims.Assignment, Resource: "build-proposal:" + id})
		s.changed(wc.claims.Assignment)
		writeJSON(w, 201, map[string]string{"id": id, "status": "pending: the owner decides whether it runs"})
	}))
}
