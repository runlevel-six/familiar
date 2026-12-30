// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/identity"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// Broker is one credential-holding broker allowed to ask for decisions. It
// may ask only about its own actions: a broker for forge actions can't
// obtain (or probe) decisions for model or cluster actions. A decision
// authorizes nothing by itself; the broker still enforces its own
// credential scope (design §7.1: brokers enforce independently).
type Broker struct {
	Name        string   `json:"name"`
	TokenSHA256 string   `json:"token_sha256"` // hex SHA-256 of the broker's bearer key
	Actions     []string `json:"actions"`      // policy patterns
}

// BrokerSet is safe for concurrent use; Replace swaps the whole set (the
// brokers file re-read when it changes, so a new broker needs no restart).
type BrokerSet struct {
	mu      sync.RWMutex
	brokers []Broker
}

// Replace takes other's brokers (a set loaded from the changed file).
func (s *BrokerSet) Replace(other *BrokerSet) {
	other.mu.RLock()
	bs := other.brokers
	other.mu.RUnlock()
	s.mu.Lock()
	s.brokers = bs
	s.mu.Unlock()
}

// Names lists the brokers (for the reload audit).
func (s *BrokerSet) Names() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.brokers))
	for _, b := range s.brokers {
		out = append(out, b.Name)
	}
	return out
}

var brokerNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// LoadBrokers reads {"brokers":[...]} with hashed keys only.
func LoadBrokers(path string) (*BrokerSet, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f struct {
		Brokers []Broker `json:"brokers"`
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("brokers file: %w", err)
	}
	return NewBrokerSet(f.Brokers)
}

func NewBrokerSet(bs []Broker) (*BrokerSet, error) {
	seen := map[string]bool{}
	for _, b := range bs {
		h, err := hex.DecodeString(b.TokenSHA256)
		switch {
		case !brokerNameRe.MatchString(b.Name):
			return nil, fmt.Errorf("broker name %q invalid", b.Name)
		case seen[b.Name] || seen["h:"+b.TokenSHA256]:
			return nil, fmt.Errorf("broker %q: duplicate name or key", b.Name)
		case err != nil || len(h) != sha256.Size:
			return nil, fmt.Errorf("broker %q: token_sha256 must be 64 hex characters", b.Name)
		case len(b.Actions) == 0 || slicesContains(b.Actions, "*"):
			return nil, fmt.Errorf("broker %q: needs a bounded action list", b.Name)
		}
		seen[b.Name], seen["h:"+b.TokenSHA256] = true, true
	}
	return &BrokerSet{brokers: bs}, nil
}

func slicesContains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// identify compares the presented key's hash with every broker's, in
// constant time, without stopping early.
func (s *BrokerSet) identify(key string) *Broker {
	if s == nil || key == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(key))
	got := hex.EncodeToString(sum[:])
	s.mu.RLock()
	defer s.mu.RUnlock()
	var found *Broker
	for i := range s.brokers {
		if subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(s.brokers[i].TokenSHA256))) == 1 {
			b := s.brokers[i] // a copy: a later Replace can't change it under the caller
			found = &b
		}
	}
	return found
}

type decideReq struct {
	ExecutionToken string         `json:"execution_token"` // the worker's, as presented to the broker
	OperationID    string         `json:"operation_id"`    // the logical operation (stable across attempts)
	Action         string         `json:"action"`
	Resource       map[string]any `json:"resource"`
	ArtifactDigest string         `json:"artifact_digest,omitempty"`
	DestinationID  string         `json:"destination_id,omitempty"`
	ContextClass   string         `json:"context_class,omitempty"`
	// ResultClass: the class of what this call will return into the
	// worker's context (a repository read: its class; public research:
	// public). On allow the assignment rises to it before the broker
	// delivers anything (M1.2 A4). Unknown counts as restricted.
	ResultClass string `json:"result_class,omitempty"`
	// ReserveUSD: what this call may cost at most (model-gate's
	// reservation). On allow it is reserved against the assignment's budget
	// in the same step; if the budget can't cover it the call is denied.
	ReserveUSD float64 `json:"reserve_usd,omitempty"`
	Skill      *struct {
		ID     string `json:"id"`
		Digest string `json:"digest"`
	} `json:"skill,omitempty"`
}

type decideResp struct {
	Outcome       policy.Outcome `json:"outcome"`
	Reason        string         `json:"reason"`
	Rule          string         `json:"rule,omitempty"`
	Grant         string         `json:"grant,omitempty"`
	PolicyVersion string         `json:"policy_version"`
	Fingerprint   string         `json:"fingerprint,omitempty"`
	Approval      string         `json:"approval,omitempty"`
	Assignment    string         `json:"assignment"`
	Project       string         `json:"project"`
	Execution     int64          `json:"execution"`
	// Public: everything in this work's context is public, so a broker may
	// send it anywhere the policy allows. Only ever set when that is certain.
	Public bool `json:"public,omitempty"`
}

var (
	opIDRe   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	actionRe = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*){0,4}$`)
	// An artifact digest, or a build's candidate commit (M3).
	digestRe = regexp.MustCompile(`^(sha256:[0-9a-f]{64}|git:[0-9a-f]{40})$`)
)

// ApprovalTTL bounds how long a pending approval waits for the owner.
const ApprovalTTL = 72 * time.Hour

func (s *Service) BrokerHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /b/decide", s.decide)
	mux.HandleFunc("POST /b/settle", s.settle)
	mux.HandleFunc("POST /b/live", s.live)
	mux.HandleFunc("POST /b/alerts", s.ingestAlerts)
	mux.HandleFunc("POST /b/inventory", s.collectFromBroker)
	mux.HandleFunc("POST /b/build", s.buildBinding)
	mux.HandleFunc("POST /b/repos", s.brokerRepos)
	return mux
}

func (s *Service) decide(w http.ResponseWriter, r *http.Request) {
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	br := s.Brokers.identify(key)
	if br == nil {
		s.refuse(audit.Event{Kind: "broker.refused", Reason: "unknown broker key"})
		fail(w, http.StatusUnauthorized, "unknown broker")
		return
	}
	actor := "broker:" + br.Name
	var in decideReq
	if !decode(w, r, &in) {
		return
	}
	switch {
	case !actionRe.MatchString(in.Action):
		fail(w, 400, "invalid action")
		return
	case !opIDRe.MatchString(in.OperationID):
		fail(w, 400, "operation_id required: 1-128 of [A-Za-z0-9._:-]")
		return
	case in.ArtifactDigest != "" && !digestRe.MatchString(in.ArtifactDigest):
		fail(w, 400, "artifact_digest must be sha256:<64 hex> or git:<40 hex>")
		return
	case !policy.MatchAny(br.Actions, in.Action):
		s.Audit.Emit(audit.Event{Kind: "broker.refused", Actor: actor, Action: in.Action, Reason: "action outside broker's domain"})
		fail(w, http.StatusForbidden, "action outside this broker's domain")
		return
	}

	// The principal comes from the execution token and the controller's
	// records, never from the broker's or the worker's request.
	c, err := s.Tokens.Verify(in.ExecutionToken, identity.AudBroker, s.now())
	if err != nil {
		s.Audit.Emit(audit.Event{Kind: "policy.decision", Actor: actor, Action: in.Action, Decision: string(policy.Deny), Reason: "execution token: " + err.Error()})
		writeJSON(w, 200, decideResp{Outcome: policy.Deny, Reason: "invalid execution token", PolicyVersion: s.Policy.Version()})
		return
	}
	live, err := s.Ctl.Live(r.Context(), c.Fence)
	if err == nil && !s.currentEpoch(r, c) {
		err = controller.ErrFenced
	}
	if err != nil || live != c.Assignment {
		s.Audit.Emit(audit.Event{Kind: "policy.decision", Actor: actor, Execution: c.Fence, Assignment: c.Assignment, Action: in.Action,
			Decision: string(policy.Deny), Reason: "execution not live"})
		writeJSON(w, 200, decideResp{Outcome: policy.Deny, Reason: "execution not live", PolicyVersion: s.Policy.Version(), Execution: c.Fence})
		return
	}
	a, err := s.Ctl.Get(r.Context(), c.Assignment)
	if err != nil {
		fail(w, 500, "internal error")
		return
	}
	// A released research assignment acts only while its release stands
	// (review IR-01: an independent check, beside the cancel that revocation does).
	if ok, err := s.Ctl.ReleaseInForce(r.Context(), a.Origin); err != nil || !ok {
		s.Audit.Emit(audit.Event{Kind: "policy.decision", Actor: actor, Assignment: a.ID, Execution: c.Fence, Action: in.Action,
			Decision: string(policy.Deny), Reason: "release no longer in force"})
		writeJSON(w, 200, decideResp{Outcome: policy.Deny, Reason: "release no longer in force", PolicyVersion: s.Policy.Version(), Assignment: a.ID, Execution: c.Fence})
		return
	}
	if a.Project != c.Project {
		// Should be impossible (both written by the control plane); refuse.
		fail(w, 500, "internal error")
		return
	}
	// Pinned skills (M5.1): a revoked one starts nothing new; declared
	// capabilities narrow what the assignment may do.
	if why := s.skillCheck(r, a.ID, in.Action); why != "" {
		s.Audit.Emit(audit.Event{Kind: "policy.decision", Actor: actor, Assignment: a.ID, Execution: c.Fence, Action: in.Action,
			Decision: string(policy.Deny), Reason: why})
		writeJSON(w, 200, decideResp{Outcome: policy.Deny, Reason: why, PolicyVersion: s.Policy.Version(), Assignment: a.ID, Execution: c.Fence})
		return
	}
	if in.ContextClass != "" {
		// The broker saw data of this class in the context: the assignment's
		// label rises and stays risen (S-07).
		before := a.ContextClass
		if a.ContextClass, err = s.Ctl.RaiseClass(r.Context(), a.ID, in.ContextClass); err != nil {
			fail(w, 500, "internal error")
			return
		}
		if a.ContextClass != before {
			s.Audit.Emit(audit.Event{Kind: "assignment.class_raised", Actor: actor, Assignment: a.ID, Execution: c.Fence, Outcome: before + "->" + a.ContextClass})
		}
	}
	// A read of another project's repository, which the owner let this
	// conversation see (ADR-0025), is decided as that project's: its grants,
	// and the same class rules.
	project := a.Project
	if p := s.grantedRepoProject(r, a, in.Action, in.Resource); p != "" {
		project = p
		s.Audit.Emit(audit.Event{Kind: "access.used", Actor: actor, Assignment: a.ID, Execution: c.Fence, Action: in.Action,
			Resource: fmt.Sprint(in.Resource["id"]), Reason: "the owner let this conversation see project " + p})
	}
	req := &policy.Request{
		Principal:  policy.Principal{ExecutionID: strconv.FormatInt(c.Fence, 10), ProjectID: project, Authenticated: true},
		Assignment: policy.Assignment{ID: a.ID, ResponsibilityID: a.Responsibility, Actions: a.Scope.Actions, Resources: a.Scope.Resources, Namespaces: a.Scope.Namespaces},
		TemplateID: c.Template, Action: in.Action, Resource: in.Resource,
		DestinationID: in.DestinationID, ContextClass: effectiveClass(a.ContextClass, in.ContextClass),
	}
	if in.ArtifactDigest != "" {
		req.Artifact = &policy.Artifact{Digest: in.ArtifactDigest}
		st, err := s.Ctl.VerificationOf(r.Context(), a.ID, in.ArtifactDigest)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		if st != "" {
			req.Verification = &policy.Verification{Status: st, ArtifactDigest: in.ArtifactDigest}
		}
	}
	if in.Skill != nil {
		req.Skill = &policy.SkillRef{ID: in.Skill.ID, Digest: in.Skill.Digest}
	}
	if s.Environment != nil {
		req.Environment = s.Environment()
	}

	d := s.Policy.Evaluate(req)
	resp := decideResp{Assignment: a.ID, Project: a.Project, Execution: c.Fence, Public: s.publicWork(r.Context(), a, req.ContextClass)}
	if d.Outcome == policy.RequireApproval {
		d, resp.Approval = s.resolveApproval(r, req, d, a.ID, c.Fence, in.OperationID)
	}
	resp.Outcome, resp.Reason, resp.Rule, resp.Grant, resp.PolicyVersion, resp.Fingerprint =
		d.Outcome, d.Reason, d.Rule, d.Grant, d.PolicyVersion, d.Fingerprint
	if d.Outcome == policy.Allow && in.ReserveUSD > 0 {
		switch err := s.Ctl.ReserveOp(r.Context(), c.Fence, in.OperationID, br.Name, in.ReserveUSD); {
		case err == nil:
		case errors.Is(err, controller.ErrBudget):
			d = policy.Decision{Outcome: policy.Deny, Reason: "assignment budget exhausted", PolicyVersion: d.PolicyVersion}
			// Don't fail the work: park it for the owner, who can raise the
			// budget (POST /api/assignments/{id}/budget) to resume it.
			s.suspendForBudget(r, a, actor, c.Fence, in.ReserveUSD)
		case errors.Is(err, controller.ErrConflict):
			d = policy.Decision{Outcome: policy.Deny, Reason: "operation already reserved", PolicyVersion: d.PolicyVersion}
		case errors.Is(err, controller.ErrPolicy):
			d = policy.Decision{Outcome: policy.Deny, Reason: "invalid reservation", PolicyVersion: d.PolicyVersion}
		default:
			d = policy.Decision{Outcome: policy.Deny, Reason: "could not reserve spend", PolicyVersion: d.PolicyVersion}
		}
		resp.Outcome, resp.Reason = d.Outcome, d.Reason
	}
	if d.Outcome == policy.Allow && in.ResultClass != "" {
		before := a.ContextClass
		after, err := s.Ctl.RaiseClass(r.Context(), a.ID, in.ResultClass)
		if err != nil {
			// The result can't be labelled: don't let it in.
			d = policy.Decision{Outcome: policy.Deny, Reason: "could not label the result", PolicyVersion: d.PolicyVersion}
		} else if after != before {
			s.Audit.Emit(audit.Event{Kind: "assignment.class_raised", Actor: actor, Assignment: a.ID, Execution: c.Fence, Outcome: before + "->" + after, Reason: "result of " + in.Action})
		}
		resp.Outcome, resp.Reason = d.Outcome, d.Reason
	}
	resID, _ := in.Resource["id"].(string)
	s.Audit.Emit(audit.Event{Kind: "policy.decision", Actor: actor, Assignment: a.ID, Execution: c.Fence, Action: in.Action,
		Resource: resID, Decision: string(d.Outcome), PolicyVersion: d.PolicyVersion, Approval: resp.Approval,
		Reason: d.Reason, Correlation: in.OperationID})
	writeJSON(w, 200, resp)
}

// publicWork: the work's context is public (the class it runs under now, which
// only rises), and a build's repository isn't a private one whatever its class.
func (s *Service) publicWork(ctx context.Context, a controller.Assignment, class string) bool {
	if class != "public" || a.ContextClass != "public" {
		return false
	}
	b, err := s.Ctl.GetBuild(ctx, a.ID)
	if errors.Is(err, controller.ErrNotBuild) {
		return true
	} else if err != nil {
		return false
	}
	repo, ok := s.Policy.Repo(b.Repo)
	return ok && publicRepo(repo)
}

func publicRepo(r policy.Repo) bool { return !r.Private && r.ContextClass == "public" }

// resolveApproval handles require_approval: an approved (or, for the same
// operation, already consumed) approval of this exact effect under this
// policy version turns it into allow and is consumed atomically; otherwise
// the execution parks and a pending approval is created for the owner.
func (s *Service) resolveApproval(r *http.Request, req *policy.Request, d policy.Decision, assignment string, fence int64, opID string) (policy.Decision, string) {
	ctx := r.Context()
	rec, ok, err := s.Ctl.ApprovalFor(ctx, assignment, d.Fingerprint, opID, fence)
	if err != nil {
		return policy.Decision{Outcome: policy.Deny, Reason: "approval lookup failed", PolicyVersion: d.PolicyVersion}, ""
	}
	if ok {
		req.Approval = &policy.Approval{ID: rec.ID, Fingerprint: rec.Fingerprint, PolicyVersion: rec.PolicyVersion, Approver: rec.DecidedBy, ExpiresAt: rec.Expires}
		d2 := s.Policy.Evaluate(req)
		req.Approval = nil
		switch d2.Outcome {
		case policy.Allow:
			if err := s.Ctl.ConsumeApproval(ctx, rec.ID, rec.Fingerprint, opID, fence); err != nil {
				if !errors.Is(err, controller.ErrConflict) {
					return policy.Decision{Outcome: policy.Deny, Reason: "approval consumption failed", PolicyVersion: d.PolicyVersion}, rec.ID
				}
				return policy.Decision{Outcome: policy.Deny, Reason: "approval already used by another operation", PolicyVersion: d.PolicyVersion, Fingerprint: d.Fingerprint}, rec.ID
			}
			s.Audit.Emit(audit.Event{Kind: "approval.consumed", Assignment: assignment, Execution: fence, Approval: rec.ID, Correlation: opID})
			return d2, rec.ID
		case policy.RequireApproval:
			// The record no longer applies (approver, expiry or version):
			// ask the owner again below rather than answering
			// require_approval without parking.
		default:
			return d2, rec.ID
		}
	}
	id := newID("apr")
	summary, _ := json.Marshal(map[string]any{"action": req.Action, "resource": req.Resource, "artifact": req.Artifact,
		"destination": req.DestinationID, "context_class": req.ContextClass, "template": req.TemplateID, "skill": req.Skill,
		"rule": d.Rule, "grant": d.Grant, "operation": opID})
	if err := s.Ctl.ParkForApproval(ctx, fence, id, d.Fingerprint, d.PolicyVersion, string(summary), ApprovalTTL); err != nil {
		return policy.Decision{Outcome: policy.Deny, Reason: "could not park for approval", PolicyVersion: d.PolicyVersion}, ""
	}
	s.Audit.Emit(audit.Event{Kind: "approval.requested", Assignment: assignment, Execution: fence, Approval: id, Action: req.Action, PolicyVersion: d.PolicyVersion})
	d.Reason = "approval requested; execution parked"
	return d, id
}

// effectiveClass is the higher of the assignment's owner-set class and the
// class a broker reports for this context: a broker can raise it (it saw
// more sensitive data) but never lower it. Unknown classes count as
// restricted (S-20).
func effectiveClass(assignment, reported string) string {
	norm := func(c string) string {
		if policy.ClassRank(c) < 0 {
			return "restricted"
		}
		return c
	}
	a := norm(assignment)
	if reported == "" {
		return a
	}
	if r := norm(reported); policy.ClassRank(r) > policy.ClassRank(a) {
		return r
	}
	return a
}

func newID(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func (s *Service) brokerAuth(w http.ResponseWriter, r *http.Request) *Broker {
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	br := s.Brokers.identify(key)
	if br == nil {
		s.refuse(audit.Event{Kind: "broker.refused", Reason: "unknown broker key"})
		fail(w, http.StatusUnauthorized, "unknown broker")
	}
	return br
}

// settle reports what an operation reserved at decide time actually cost.
func (s *Service) settle(w http.ResponseWriter, r *http.Request) {
	br := s.brokerAuth(w, r)
	if br == nil {
		return
	}
	var in struct {
		OperationID string  `json:"operation_id"`
		ChargedUSD  float64 `json:"charged_usd"`
		Detail      string  `json:"detail,omitempty"`
	}
	if !decode(w, r, &in) {
		return
	}
	a, err := s.Ctl.SettleOp(r.Context(), in.OperationID, br.Name, in.ChargedUSD)
	switch {
	case errors.Is(err, controller.ErrNotFound):
		fail(w, 404, "no such reservation")
	case errors.Is(err, controller.ErrConflict):
		fail(w, 409, err.Error())
	case errors.Is(err, controller.ErrPolicy):
		fail(w, 400, err.Error())
	case err != nil:
		fail(w, 500, "internal error")
	default:
		s.Audit.Emit(audit.Event{Kind: "spend.settled", Actor: "broker:" + br.Name, Assignment: a, Correlation: in.OperationID,
			Outcome: fmt.Sprintf("usd=%.6f", in.ChargedUSD), Reason: in.Detail})
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

// live tells a broker whether an execution may still use what it was given
// (model-gate cuts a stream whose execution has ended).
func (s *Service) live(w http.ResponseWriter, r *http.Request) {
	if s.brokerAuth(w, r) == nil {
		return
	}
	var in struct {
		ExecutionToken string `json:"execution_token"`
	}
	if !decode(w, r, &in) {
		return
	}
	c, err := s.Tokens.Verify(in.ExecutionToken, identity.AudBroker, s.now())
	live := err == nil
	if live {
		id, err := s.Ctl.Live(r.Context(), c.Fence)
		live = err == nil && id == c.Assignment && s.currentEpoch(r, c)
	}
	writeJSON(w, 200, map[string]bool{"live": live})
}

// suspendForBudget parks an assignment whose next call doesn't fit its budget.
func (s *Service) suspendForBudget(r *http.Request, a controller.Assignment, actor string, fence int64, need float64) {
	cur, err := s.Ctl.Get(r.Context(), a.ID)
	if err != nil {
		return
	}
	left := max(cur.BudgetUSD-cur.SpentUSD-cur.ChildrenUSD, 0)
	reason := fmt.Sprintf("%sthe next call needs up to $%.2f; $%.2f of $%.2f left", controller.BudgetSuspension, need, left, cur.BudgetUSD)
	kill, err := s.Ctl.Suspend(r.Context(), a.ID, reason)
	if err != nil {
		return // already elsewhere (finished, cancelled): nothing to park
	}
	s.Audit.Emit(audit.Event{Kind: "assignment.suspended", Actor: actor, Assignment: a.ID, Execution: fence, Reason: reason})
	s.events.clearDraft(a.ID)
	s.changed(a.ID)
	if s.Terminate != nil {
		s.Terminate(kill)
	}
}

// grantedRepoProject: for a repository read of another project's repository
// that the owner let this conversation see (ADR-0025), that project; else "".
func (s *Service) grantedRepoProject(r *http.Request, a controller.Assignment, action string, resource map[string]any) string {
	if action != RepoReadAction {
		return ""
	}
	id, _ := resource["id"].(string)
	repo, ok := s.Policy.Repo(strings.TrimPrefix(id, "repo:"))
	if !ok || !strings.HasPrefix(id, "repo:") || repo.Project == a.Project {
		return ""
	}
	if ok, err := s.Ctl.Granted(r.Context(), a.ID, repo.Project); err != nil || !ok {
		return ""
	}
	return repo.Project
}
