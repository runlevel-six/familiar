// SPDX-License-Identifier: Apache-2.0

// Package api serves the control plane's two listeners, which never share a
// handler (design §7.1: owner endpoints and worker endpoints have distinct
// permissions):
//
//   - Owner API: reached only through the ingress with Authelia two-factor,
//     which sets Remote-User; requests must carry the configured owner,
//     state-changing requests also the site's Origin and a CSRF token.
//   - Worker API: a bearer execution token (identity.Signer) whose fence is
//     still live; the worker's assignment and project come from the token,
//     never from the request.
package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/identity"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/push"
)

type Service struct {
	Ctl     *controller.Controller
	Policy  *policy.Engine
	Tokens  *identity.Signer
	Audit   *audit.Emitter
	Owner   string // the one owner identity Authelia asserts
	Origin  string // e.g. https://familiar.example.org
	CSRFKey []byte
	// MonthlyUSD is the owner's budget for a month of model calls, shown on
	// Home (0: only what was spent); it starts on day MonthDay (ADR-0003).
	MonthlyUSD float64
	MonthDay   int
	// BuildEffort and RetryEffort: how hard a build's model works at first,
	// and after a failed verification ("": the model's default). SummaryModel
	// compacts long conversations ("": the conversation's own).
	BuildEffort, RetryEffort, SummaryModel string
	Now                                    func() time.Time
	Brokers                                *BrokerSet
	// Environment reports admission state for decisions (S5); nil means
	// unknown, under which heavy actions are deferred.
	Environment func() policy.Environment
	// ArtifactLimits bound artifact storage; zero means DefaultArtifactLimits.
	ArtifactLimits controller.ArtifactLimits
	// HistoryLimits bound history; zero means controller.DefaultHistoryLimits.
	HistoryLimits controller.HistoryLimits

	// Push sends phone notices (ADR-0023 §6); nil when no push key is set up.
	Push *push.Sender
	// Terminate stops the named workers at once (the provisioner); nil when
	// no workers run here. Revocation never depends on it: tokens die with
	// the fence.
	Terminate func(holders []string)

	// Models the owner may choose per assignment (M1.3) when the policy lists
	// no model classes (ADR-0026); empty: only the worker's default. The gateway and policy still decide every call.
	Models []string

	// Propose opens a verified build's pull request (the forge broker's
	// propose role, M3); nil: verified builds wait.
	Propose Proposer
	// Watcher looks at the pull requests Familiar opened and reads failed
	// checks' logs (ADR-0021 §2–§3); nil: nothing is watched.
	Watcher Watcher
	// Release creates release tags the owner approved (ADR-0021 §5, the
	// deploy role's optional release App); nil: tag approvals fail.
	Release Releaser
	// AppWatch reads watched applications' health (ADR-0021 §7, the Watch
	// tier); nil: merged deploys aren't followed.
	AppWatch AppWatcher
	// Deploy merges and syncs approved deployments (M4.3); nil: none run.
	Deploy Deployer
	// BuildRuntimes: coding runtimes a build may name besides the builder's
	// own (ADR-0014 §3: "goose" during the comparison); empty: none.
	BuildRuntimes []string

	refusals refusals
	// proposeBackoff spaces out failed pull-request openings (red-team F-2).
	proposeBackoff backoff
	events         hub
	sched          schedule
}

const maxBody = 64 << 10

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,62}$`)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// decode reads a bounded JSON body with no unknown fields and nothing after it.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeLimit(w, r, v, maxBody)
}

func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	var buf bytes.Buffer
	_, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, limit))
	b := buf.Bytes()
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "body too large")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		fail(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	var buf bytes.Buffer
	_, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, maxBody))
	return buf.Bytes(), err
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// ---------- owner API ----------

func (s *Service) csrf(user string) string {
	m := hmac.New(sha256.New, s.CSRFKey)
	m.Write([]byte("familiar-csrf-v1\x00" + user))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// owner authenticates the owner and protects state-changing requests.
func (s *Service) owner(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Header.Get("Remote-User")
		switch {
		case user == "":
			fail(w, http.StatusUnauthorized, "not authenticated")
			return
		case s.Owner == "" || user != s.Owner:
			fail(w, http.StatusForbidden, "not the owner")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get("Origin") != s.Origin || s.Origin == "" {
				fail(w, http.StatusForbidden, "cross-origin request refused")
				return
			}
			if !hmac.Equal([]byte(r.Header.Get("X-CSRF-Token")), []byte(s.csrf(user))) {
				fail(w, http.StatusForbidden, "missing or invalid CSRF token")
				return
			}
			if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				fail(w, http.StatusUnsupportedMediaType, "JSON only")
				return
			}
		}
		next(w, r, user)
	}
}

func (s *Service) OwnerHandler() http.Handler {
	mux := http.NewServeMux()
	// Liveness for the site's status board (Scryglass): answered before the
	// owner check, says nothing. The ingress routes only /api/, so it is
	// reachable in-cluster only, and network policy admits only the board.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /api/csrf", s.owner(func(w http.ResponseWriter, _ *http.Request, user string) {
		writeJSON(w, 200, map[string]string{"token": s.csrf(user)})
	}))
	mux.HandleFunc("POST /api/assignments", s.owner(s.createAssignment))
	s.buildRoutes(mux)
	s.threadRoutes(mux)
	s.pushRoutes(mux)
	s.spendRoutes(mux)
	s.accessOwnerRoutes(mux)
	s.siteMapRoutes(mux)
	s.impactRoutes(mux)
	s.buildOwnerRoutes(mux)
	s.deploymentRoutes(mux)
	s.skillRoutes(mux)
	mux.HandleFunc("GET /api/assignments", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		l, err := s.Ctl.List(r.Context(), r.URL.Query().Get("state"), 100)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"assignments": l})
	}))
	mux.HandleFunc("GET /api/assignments/{id}", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		a, err := s.Ctl.Get(r.Context(), r.PathValue("id"))
		if errors.Is(err, controller.ErrNotFound) {
			fail(w, 404, "no such assignment")
			return
		} else if err != nil {
			fail(w, 500, "internal error")
			return
		}
		ev, _ := s.Ctl.Events(r.Context(), a.ID)
		writeJSON(w, 200, map[string]any{"assignment": a, "events": ev})
	}))
	mux.HandleFunc("POST /api/assignments/{id}/cancel", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct{}
		if !decode(w, r, &in) {
			return
		}
		id := r.PathValue("id")
		// Ending a conversation isn't abandoning work (owner, 2026-12-19): it
		// reads as ended; stopping a build or other work is a cancel.
		why := "cancelled by owner"
		if a, err := s.Ctl.Get(r.Context(), id); err == nil && a.Responsibility == ConversationResponsibility && !a.Build {
			why = "ended by the owner"
		}
		kill, err := s.Ctl.Cancel(r.Context(), id, why)
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such assignment")
		case errors.Is(err, controller.ErrTransition):
			fail(w, 409, "assignment already finished")
		case err != nil:
			fail(w, 500, "internal error")
		default:
			s.Audit.Emit(audit.Event{Kind: "assignment.cancelled", Actor: "owner:" + user, Assignment: id, Outcome: fmt.Sprintf("%d executions fenced", len(kill))})
			s.events.clearDraft(id)
			s.changed(id)
			if s.Terminate != nil {
				s.Terminate(kill)
			}
			writeJSON(w, 200, map[string]any{"cancelled": id, "terminate": kill})
		}
	}))
	mux.HandleFunc("POST /api/assignments/{id}/budget", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			BudgetUSD float64 `json:"budget_usd"`
		}
		if !decode(w, r, &in) {
			return
		}
		id := r.PathValue("id")
		resumed, err := s.Ctl.RaiseBudget(r.Context(), id, in.BudgetUSD, maxBudgetUSD)
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such assignment")
		case errors.Is(err, controller.ErrTransition), errors.Is(err, controller.ErrConflict), errors.Is(err, controller.ErrPolicy):
			fail(w, 409, err.Error())
		case err != nil:
			fail(w, 500, "internal error")
		default:
			s.Audit.Emit(audit.Event{Kind: "assignment.budget_raised", Actor: "owner:" + user, Assignment: id,
				Outcome: fmt.Sprintf("$%.2f, resumed=%t", in.BudgetUSD, resumed)})
			s.changed(id)
			writeJSON(w, 200, map[string]any{"budget_usd": in.BudgetUSD, "resumed": resumed})
		}
	}))
	// Give it more time (ADR-0022 §2): raise a build's work time; one
	// suspended at its work time resumes.
	mux.HandleFunc("POST /api/assignments/{id}/worktime", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Hours float64 `json:"hours"`
		}
		if !decode(w, r, &in) {
			return
		}
		if math.IsNaN(in.Hours) || in.Hours <= 0 || in.Hours > maxWorkTime.Hours() {
			fail(w, 400, fmt.Sprintf("hours must be in (0, %g]", maxWorkTime.Hours()))
			return
		}
		id := r.PathValue("id")
		d := time.Duration(in.Hours * float64(time.Hour))
		resumed, err := s.Ctl.RaiseWorkTime(r.Context(), id, d, maxWorkTime)
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such assignment")
		case errors.Is(err, controller.ErrTransition), errors.Is(err, controller.ErrConflict), errors.Is(err, controller.ErrPolicy):
			fail(w, 409, err.Error())
		case err != nil:
			fail(w, 500, "internal error")
		default:
			s.Audit.Emit(audit.Event{Kind: "assignment.work_time_raised", Actor: "owner:" + user, Assignment: id,
				Outcome: fmt.Sprintf("%gh, resumed=%t", in.Hours, resumed)})
			s.changed(id)
			writeJSON(w, 200, map[string]any{"hours": in.Hours, "resumed": resumed})
		}
	}))
	mux.HandleFunc("GET /api/assignments/{id}/events", s.owner(s.ownerEvents))
	s.ownerKnowledge(mux)
	s.ownerArtifacts(mux)
	s.ownerHistory(mux)
	s.ownerReleases(mux)
	s.ownerResponsibilities(mux)
	s.ownerAlerts(mux)
	s.ownerInventory(mux)
	s.ownerEndorsements(mux)
	s.ownerResources(mux)
	s.ownerUI(mux)
	mux.HandleFunc("GET /api/approvals", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		l, err := s.Ctl.Approvals(r.Context(), r.URL.Query().Get("status"))
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"approvals": l})
	}))
	mux.HandleFunc("POST /api/approvals/{id}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Approve     *bool  `json:"approve"`
			Fingerprint string `json:"fingerprint"`
		}
		if !decode(w, r, &in) || in.Approve == nil || in.Fingerprint == "" {
			if in.Approve == nil || in.Fingerprint == "" {
				fail(w, 400, "approve and fingerprint are required")
			}
			return
		}
		id := r.PathValue("id")
		err := s.Ctl.DecideExact(r.Context(), id, in.Fingerprint, *in.Approve, user)
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such approval")
		case errors.Is(err, controller.ErrConflict):
			fail(w, 409, "approval no longer pending, expired, or for a different effect")
		case err != nil:
			fail(w, 500, "internal error")
		default:
			s.Audit.Emit(audit.Event{Kind: "approval.decided", Actor: "owner:" + user, Approval: id, Outcome: map[bool]string{true: "approved", false: "rejected"}[*in.Approve]})
			writeJSON(w, 200, map[string]any{"approval": id, "approved": *in.Approve})
		}
	}))
	return mux
}

// ConversationResponsibility marks an owner's conversation.
const ConversationResponsibility = "conversation"

// ConversationScope is what a conversation of a class may attempt: public
// research when its context may leave the site, the site's own reads when
// it may not, and its project's repositories either way (ADR-0020). It only
// narrows: each call still needs the policy's grant.
func ConversationScope(class string) (actions, resources []string) {
	if policy.ClassRank(class) >= 0 && policy.ClassRank(class) <= policy.ClassRank("internal-shareable") {
		return []string{"model.invoke", "research.search", "research.fetch", RepoReadAction, CIReadAction},
			[]string{"model:*", "search:*", "web:*", "repo:*"}
	}
	return []string{"model.invoke", "inventory.read", "history.read", "ops.read", RepoReadAction, CIReadAction},
		[]string{"model:*", "inventory:*", "history:*", "tool:*", "repo:*"}
}

type createReq struct {
	ID             string  `json:"id"`
	Project        string  `json:"project"`
	Responsibility string  `json:"responsibility"`
	ContextClass   string  `json:"context_class"`
	Objective      string  `json:"objective"`
	DeadlineHours  float64 `json:"deadline_hours"`
	BudgetUSD      float64 `json:"budget_usd"`
	Model          string  `json:"model"`
	MaxAttempts    int     `json:"max_attempts"`
	Light          bool    `json:"light"`
	Scope          struct {
		Actions    []string `json:"actions"`
		Resources  []string `json:"resources"`
		Namespaces []string `json:"namespaces"`
	} `json:"scope"`
	// Build makes it a build assignment (M3.1).
	Build *buildReq `json:"build,omitempty"`
}

var respRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func validPatterns(ps []string) bool {
	if len(ps) > 64 {
		return false
	}
	for _, p := range ps {
		if p == "" || len(p) > 200 || strings.ContainsAny(p, "\x00\n\r") {
			return false
		}
	}
	return true
}

func (s *Service) createAssignment(w http.ResponseWriter, r *http.Request, user string) {
	var in createReq
	if !decode(w, r, &in) {
		return
	}
	switch {
	case !idRe.MatchString(in.ID):
		fail(w, 400, "id: lowercase letters, digits and dashes, 3-63 characters")
		return
	case !slices.Contains(s.Policy.Projects(), in.Project):
		// Only projects the owner's policy knows; unknown projects get no
		// implicit authority (S-20).
		fail(w, 400, "unknown project")
		return
	case policy.ClassRank(in.ContextClass) < 0:
		fail(w, 400, "context_class must be one of "+strings.Join(policy.Classes, ", "))
		return
	case in.Responsibility != "" && !respRe.MatchString(in.Responsibility):
		fail(w, 400, "invalid responsibility")
		return
	case !validPatterns(in.Scope.Actions) || !validPatterns(in.Scope.Resources) || !validPatterns(in.Scope.Namespaces):
		fail(w, 400, "invalid scope")
		return
	case in.DeadlineHours <= 0 || in.DeadlineHours > 24*30, in.BudgetUSD <= 0 || in.BudgetUSD > maxBudgetUSD:
		fail(w, 400, "deadline_hours must be in (0, 720] and budget_usd in (0, 100]")
		return
	case !s.modelOK(in.Model):
		fail(w, 400, "model must be one of "+strings.Join(s.models(), ", "))
		return
	}
	if in.MaxAttempts == 0 {
		in.MaxAttempts = 3
	}
	if in.Responsibility == ConversationResponsibility && in.Build == nil {
		// A conversation's scope follows its class, decided here, not by
		// the page that starts it: an open tab from before a deploy would
		// otherwise start conversations with an old scope, silently
		// (found 2026-12-15). The policy's grants still decide each call.
		in.Scope.Actions, in.Scope.Resources = ConversationScope(in.ContextClass)
		in.Scope.Namespaces = nil
	}
	var build *controller.BuildSpec
	if in.Build != nil {
		var msg string
		if build, msg = s.buildSpec(&in); build == nil {
			fail(w, 400, msg)
			return
		}
	}
	// Everything a build's pull request shows: the objective, the success
	// criteria and the check commands (T-16; acceptance 2026-12-20).
	published := in.Objective
	if in.Build != nil {
		published += "\n\n" + in.Build.Criteria + "\n\n" + strings.Join(in.Build.Verify, "\n")
	}
	if s.privateCopy(w, r, in.ContextClass, published) {
		return
	}
	err := s.Ctl.Submit(r.Context(), controller.Spec{ID: in.ID, Origin: "owner:" + user, Objective: in.Objective, Project: in.Project,
		Responsibility: in.Responsibility, ContextClass: in.ContextClass, Scope: controller.Scope{Actions: in.Scope.Actions, Resources: in.Scope.Resources, Namespaces: in.Scope.Namespaces}, MaxAttempts: in.MaxAttempts,
		Deadline: time.Duration(in.DeadlineHours * float64(time.Hour)), BudgetUSD: in.BudgetUSD, Light: in.Light, Model: in.Model, Build: build})
	switch {
	case errors.Is(err, controller.ErrConflict):
		fail(w, 409, "an assignment with that id exists")
		return
	case errors.Is(err, controller.ErrPolicy):
		fail(w, 400, err.Error())
		return
	case err != nil:
		fail(w, 500, "internal error")
		return
	}
	s.Audit.Emit(audit.Event{Kind: "assignment.created", Actor: "owner:" + user, Assignment: in.ID, Resource: "project:" + in.Project,
		PolicyVersion: s.Policy.Version()})
	writeJSON(w, 201, map[string]string{"id": in.ID, "state": "queued"})
}

// ---------- worker API ----------

type workerCtx struct {
	claims identity.Claims
}

// worker authenticates an execution token and requires its fence to be live.
func (s *Service) worker(next func(http.ResponseWriter, *http.Request, workerCtx)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			fail(w, http.StatusUnauthorized, "execution token required")
			return
		}
		c, err := s.Tokens.Verify(tok, identity.AudControl, s.now())
		if err != nil {
			s.refuse(audit.Event{Kind: "worker.refused", Reason: "token: " + err.Error()})
			fail(w, http.StatusUnauthorized, "invalid execution token")
			return
		}
		live, err := s.Ctl.Live(r.Context(), c.Fence)
		if err == nil && !s.currentEpoch(r, c) {
			err = controller.ErrFenced
		}
		if err != nil || live != c.Assignment {
			// Cancelled, suspended, finished or lease lost: the token is dead.
			s.refuse(audit.Event{Kind: "worker.refused", Execution: c.Fence, Assignment: c.Assignment, Reason: "execution not live"})
			fail(w, http.StatusUnauthorized, "execution no longer live")
			return
		}
		next(w, r, workerCtx{claims: c})
	}
}

var finishCodes = map[string]controller.State{
	"done":            controller.Verifying, // independent verification next
	"needs_owner":     controller.Blocked,
	"cannot_complete": controller.Failed,
}

func (s *Service) WorkerHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /w/heartbeat", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in struct{}
		if !decode(w, r, &in) {
			return
		}
		if err := s.Ctl.Heartbeat(r.Context(), wc.claims.Fence); err != nil {
			fail(w, 409, "execution no longer live")
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST /w/checkpoint", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in struct {
			Artifact string `json:"artifact"`
		}
		if !decode(w, r, &in) {
			return
		}
		switch err := s.Ctl.Checkpoint(r.Context(), wc.claims.Fence, in.Artifact); {
		case errors.Is(err, controller.ErrPolicy):
			fail(w, 400, "checkpoint must name a stored artifact of this assignment")
		case err != nil:
			fail(w, 409, "execution no longer live")
		default:
			writeJSON(w, 200, map[string]bool{"ok": true})
		}
	}))
	mux.HandleFunc("GET /w/context", s.worker(s.workerContext))
	mux.HandleFunc("POST /w/history", s.worker(s.workerHistory))
	mux.HandleFunc("POST /w/releases", s.worker(s.workerRelease))
	mux.HandleFunc("POST /w/artifacts", s.worker(s.putArtifact))
	s.workerKnowledgeRoutes(mux)
	s.workerInventoryRoutes(mux)
	s.workerEndorsementRoutes(mux)
	s.workerResourceRoutes(mux)
	mux.HandleFunc("POST /w/draft", s.worker(s.workerDraft))
	s.workerBuildRoutes(mux)
	mux.HandleFunc("POST /w/ci-log", s.worker(s.workerCILog))
	mux.HandleFunc("POST /w/thread-proposals", s.worker(s.workerThreadProposal))
	s.workerBuildProposalRoutes(mux)
	s.accessWorkerRoutes(mux)
	s.workerSkillRoutes(mux)
	mux.HandleFunc("GET /w/artifacts/{digest}", s.worker(s.getArtifactWorker))
	mux.HandleFunc("POST /w/finish", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		var in struct {
			Code  string `json:"code"`
			Error string `json:"error"` // an exception's type name, never its text
		}
		if !decode(w, r, &in) {
			return
		}
		to, ok := finishCodes[in.Code]
		if !ok {
			fail(w, 400, "code must be done, needs_owner or cannot_complete")
			return
		}
		reason := "worker: " + in.Code
		if to == controller.Verifying {
			// A build is done only with a candidate for the verifier.
			if b, err := s.Ctl.GetBuild(r.Context(), wc.claims.Assignment); err == nil && b.Candidate == "" {
				to, reason = controller.Blocked, "builder finished without submitting a candidate"
			}
		}
		if in.Error != "" {
			if !errorTypeRe.MatchString(in.Error) {
				fail(w, 400, "error: an exception type name")
				return
			}
			reason += " (" + in.Error + ")"
		}
		if err := s.Ctl.Finish(r.Context(), wc.claims.Fence, to, reason); err != nil {
			fail(w, 409, "execution no longer live")
			return
		}
		// Released research (ADR-0010): its result goes back to the
		// conversation as evidence; it had no effects to verify.
		if in.Code == "done" {
			if a, err := s.Ctl.Get(r.Context(), wc.claims.Assignment); err == nil && strings.HasPrefix(a.Origin, "release:") {
				if err := s.Ctl.DeliverResearch(r.Context(), a.ID, s.historyLimits()); err != nil {
					fail(w, 500, "internal error")
					return
				}
				s.Audit.Emit(audit.Event{Kind: "release.delivered", Actor: fmt.Sprintf("execution:%d", wc.claims.Fence), Assignment: a.ID, Resource: a.Parent})
				to = controller.Completed
			} else if err == nil && readOnlyScope(a.Scope.Actions) {
				// Nothing it could do needs verifying: complete, or a
				// responsibility's next run would wait on this one forever.
				if err := s.Ctl.Verified(r.Context(), a.ID, true, "no effects to verify (read-only scope)"); err != nil {
					fail(w, 500, "internal error")
					return
				}
				s.Audit.Emit(audit.Event{Kind: "assignment.completed", Actor: "control-plane", Assignment: a.ID, Reason: "no effects to verify (read-only scope)"})
				to = controller.Completed
			}
		}
		s.Audit.Emit(audit.Event{Kind: "worker.finished", Actor: fmt.Sprintf("execution:%d", wc.claims.Fence), Assignment: wc.claims.Assignment, Outcome: in.Code, Reason: in.Error})
		s.events.clearDraft(wc.claims.Assignment)
		s.changed(wc.claims.Assignment)
		writeJSON(w, 200, map[string]string{"state": string(to)})
	}))
	return mux
}

// readOnlyActions can't change anything outside Familiar's own records
// (documents and knowledge proposals need no grant and change nothing on the
// site).
var readOnlyActions = map[string]bool{"model.invoke": true, "research.search": true, "research.fetch": true,
	"inventory.read": true, "history.read": true, "ops.read": true, RepoReadAction: true, CIReadAction: true}

// SweepReadOnlyVerifying completes verifying assignments with nothing to
// verify (read-only scope, not a build): finished before their scope's
// actions were all known to be read-only, they would otherwise wait forever
// (found 2026-12-13: ops.read was missing from the list). The scheduler
// loop calls it.
func (s *Service) SweepReadOnlyVerifying(ctx context.Context) {
	as, err := s.Ctl.List(ctx, string(controller.Verifying), 100)
	if err != nil {
		return
	}
	for _, a := range as {
		if !readOnlyScope(a.Scope.Actions) {
			continue
		}
		if _, err := s.Ctl.GetBuild(ctx, a.ID); !errors.Is(err, controller.ErrNotBuild) {
			continue
		}
		if err := s.Ctl.Verified(ctx, a.ID, true, "no effects to verify (read-only scope)"); err == nil {
			s.Audit.Emit(audit.Event{Kind: "assignment.completed", Actor: "control-plane", Assignment: a.ID, Reason: "no effects to verify (read-only scope)"})
			s.changed(a.ID)
		}
	}
}

// readOnlyScope: every action named exactly and read-only (a pattern could
// grow to cover an effect; an empty scope says nothing).
func readOnlyScope(actions []string) bool {
	if len(actions) == 0 {
		return false
	}
	for _, a := range actions {
		if !readOnlyActions[a] {
			return false
		}
	}
	return true
}

// errorTypeRe: what a worker may say about a failure (a Python exception's
// type name): no spaces, so no free text reaches the owner's view.
var errorTypeRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]{0,79}$`)

// StartExecution admits nothing by itself: it starts an attempt of an
// already admitted assignment (the provisioner calls it when the sandbox is
// up) and returns the worker's token, bound to the new fence.
// ExecTokens are an execution's two credentials: Worker for the worker API,
// Broker for brokers. Each is refused where the other belongs.
type ExecTokens struct{ Worker, Broker string }

func (s *Service) StartExecution(ctx context.Context, assignmentID, holder, template string, ttl time.Duration) (ExecTokens, int64, error) {
	var out ExecTokens
	a, err := s.Ctl.Get(ctx, assignmentID)
	if err != nil {
		return out, 0, err
	}
	if err := s.pinModel(ctx, a); err != nil {
		return out, 0, err
	}
	fence, _, err := s.Ctl.Start(ctx, assignmentID, holder)
	if err != nil {
		return out, 0, err
	}
	epoch, err := s.Ctl.Epoch(ctx)
	if err != nil {
		return out, 0, err
	}
	for aud, dst := range map[string]*string{identity.AudControl: &out.Worker, identity.AudBroker: &out.Broker} {
		tok, err := s.Tokens.Sign(identity.Claims{Fence: fence, Assignment: assignmentID, Project: a.Project, Template: template,
			Audience: aud, Expires: s.now().Add(ttl).Unix(), Epoch: epoch}, s.now())
		if err != nil {
			return out, 0, err
		}
		*dst = tok
	}
	s.Audit.Emit(audit.Event{Kind: "execution.started", Actor: "control-plane", Assignment: assignmentID, Execution: fence, Resource: "template:" + template})
	return out, fence, nil
}

// currentEpoch: a token issued before a restore (an older epoch) names a
// fence number the restored database may reuse; refuse it.
func (s *Service) currentEpoch(r *http.Request, c identity.Claims) bool {
	e, err := s.Ctl.Epoch(r.Context())
	return err == nil && c.Epoch == e
}

// maxBudgetUSD caps one assignment's budget, at creation and when raised.
const maxBudgetUSD = 100

// maxWorkTime bounds a build's work time the owner may give it at once
// (ADR-0022 §2); its spend limit still bounds what it costs.
const maxWorkTime = 72 * time.Hour
