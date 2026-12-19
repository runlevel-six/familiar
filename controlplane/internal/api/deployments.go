// SPDX-License-Identifier: Apache-2.0

package api

// Controlled deployment effects (M4.3, ADR-0016). A verified PR on a
// repository with a deploy target becomes a deployment the owner approves
// by its exact fingerprint. The orchestrator then, each scheduler pass:
//
//	approved     re-checks preconditions (open at the approved head, base
//	             unmoved, app Synced and Healthy, not suspended) → merging
//	merging      merges at exactly the approved head and base → syncing
//	syncing      syncs the Argo app to exactly the merge commit → observing
//	observing    Synced at the merge commit and Healthy for the window →
//	             succeeded; degraded, failed or not converged in time →
//	             rolling_back
//	rolling_back Argo rollback to the previous revision; healthy again →
//	             rolled_back (the repo's deployments suspended, a revert
//	             build opened); otherwise failed and every deployment
//	             suspended
//
// Each step is idempotent or refused when its state moved, so a restart
// resumes safely: the merge refuses unless at the approved head and answers
// "already" when done; a sync to the same commit is harmless.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// PRState is a pull request as the forge reports it now.
type PRState struct {
	State       string `json:"state"`
	Merged      bool   `json:"merged"`
	Head        string `json:"head"`
	BaseHead    string `json:"base_head"`
	MergeCommit string `json:"merge_commit"`
}

// AppState is an Argo application as Argo reports it now.
type AppState struct {
	Sync     string `json:"sync"`
	Health   string `json:"health"`
	Revision string `json:"revision"` // deployed (Argo's newest history entry)
	Target   string `json:"target"`   // Argo's comparison target (the branch head)
	Phase    string `json:"operation_phase"`
	History  []struct {
		ID       int64  `json:"id"`
		Revision string `json:"revision"`
	} `json:"history"`
}

// ErrRefused: the broker refused because the world moved (409).
var ErrRefused = errors.New("refused: state moved")

// Deployer reaches the forge broker's merge and the deploy role.
type Deployer interface {
	PRStatus(ctx context.Context, upstream string, number int) (PRState, error)
	Merge(ctx context.Context, upstream string, number int, head, baseHead, message string) (mergeCommit string, err error)
	App(ctx context.Context, app string) (AppState, error)
	Sync(ctx context.Context, app, revision string) (AppState, error)
	Rollback(ctx context.Context, app string, historyID int64) (AppState, error)
}

// AppStatus reads a watched application through the deploy role's
// get-only /v3/app-status (ADR-0021 §7).
func (b *BrokerDeployer) AppStatus(ctx context.Context, app string) (AppState, error) {
	var out AppState
	return out, b.do(ctx, b.DeployBase+"/v3/app-status", map[string]any{"app": app}, &out)
}

// Tag creates a release tag through the deploy role's /v3/tag (ADR-0021 §5).
func (b *BrokerDeployer) Tag(ctx context.Context, upstream, tag, commit, message string) (bool, error) {
	var out struct {
		Created bool `json:"created"`
	}
	err := b.do(ctx, b.DeployBase+"/v3/tag", map[string]any{"upstream": upstream, "tag": tag, "commit": commit, "message": message}, &out)
	return out.Created, err
}

// BrokerDeployer calls the propose role (pr-status, merge) and the deploy
// role (app, sync, rollback) with the control plane's key.
type BrokerDeployer struct {
	ProposeBase, DeployBase string // …:8090 (no path)
	F                       *ForgeProposer
}

func (b *BrokerDeployer) do(ctx context.Context, url string, in, out any) error {
	raw := map[string]any{}
	code, err := b.F.call(ctx, url, in, &raw)
	if err != nil {
		return err
	}
	if code == http.StatusConflict {
		return fmt.Errorf("%w: %v", ErrRefused, raw["error"])
	}
	if code != http.StatusOK {
		return fmt.Errorf("broker: status %d: %v", code, raw["error"])
	}
	j, _ := json.Marshal(raw)
	return json.Unmarshal(j, out)
}

func (b *BrokerDeployer) PRStatus(ctx context.Context, upstream string, number int) (PRState, error) {
	var out PRState
	err := b.do(ctx, b.ProposeBase+"/v3/pr-status", map[string]any{"upstream": upstream, "number": number}, &out)
	return out, err
}

func (b *BrokerDeployer) Merge(ctx context.Context, upstream string, number int, head, baseHead, message string) (string, error) {
	var out struct {
		MergeCommit string `json:"merge_commit"`
	}
	err := b.do(ctx, b.ProposeBase+"/v3/merge", map[string]any{"upstream": upstream, "number": number, "head": head, "base_head": baseHead, "message": message}, &out)
	return out.MergeCommit, err
}

func (b *BrokerDeployer) App(ctx context.Context, app string) (AppState, error) {
	var out AppState
	return out, b.do(ctx, b.DeployBase+"/v3/app", map[string]any{"app": app}, &out)
}

func (b *BrokerDeployer) Sync(ctx context.Context, app, revision string) (AppState, error) {
	var out AppState
	return out, b.do(ctx, b.DeployBase+"/v3/sync", map[string]any{"app": app, "revision": revision}, &out)
}

func (b *BrokerDeployer) Rollback(ctx context.Context, app string, id int64) (AppState, error) {
	var out AppState
	return out, b.do(ctx, b.DeployBase+"/v3/rollback", map[string]any{"app": app, "id": id}, &out)
}

const (
	syncConverge     = 10 * time.Minute // a sync must converge within this
	rollbackConverge = 10 * time.Minute
)

// proposeDeployment turns a verified PR on a deployable repository into a
// deployment waiting for the owner.
func (s *Service) proposeDeployment(ctx context.Context, a controller.Assignment, b controller.Build, repo policy.Repo, o Opened) {
	fail := func(why string) {
		s.Audit.Emit(audit.Event{Kind: "deploy.propose_failed", Actor: "control-plane", Assignment: a.ID, Reason: why})
	}
	if s.Deploy == nil {
		fail("no deployer configured")
		return
	}
	st, err := s.Deploy.PRStatus(ctx, repo.Upstream, o.Number)
	if err != nil {
		fail(err.Error())
		return
	}
	if st.Head != b.Candidate || st.State != "open" {
		fail("the PR is not open at the verified commit")
		return
	}
	observe := time.Duration(repo.ObserveMinutes) * time.Minute
	if observe == 0 {
		observe = 5 * time.Minute
	}
	dep := controller.Deployment{ID: "deploy-" + a.ID, Build: a.ID, Repo: repo.ID, Upstream: repo.Upstream,
		PRURL: o.URL, PRNumber: o.Number, BaseBranch: b.BaseBranch, BaseHead: st.BaseHead, Head: b.Candidate, App: repo.DeployApp,
		Diff: o.Diff, DiffInfo: o.infoJSON(), ObserveNS: int64(observe)}
	// A3 (M5.3): the owner's standing grant approves it, unless the repo is
	// suspended (a failure returns it to the owner).
	why, _ := s.Ctl.DeploymentsSuspended(ctx, repo.ID)
	var d controller.Deployment
	if repo.DeployAuthority == "A3" && why == "" {
		d, err = s.Ctl.ProposeDeploymentA3(ctx, dep, s.Policy.Version())
	} else {
		d, err = s.Ctl.ProposeDeployment(ctx, dep)
	}
	if err != nil {
		fail(err.Error())
		return
	}
	s.Audit.Emit(audit.Event{Kind: "deploy.proposed", Actor: "control-plane", Assignment: a.ID, Resource: "deployment:" + d.ID, Outcome: d.Fingerprint})
}

// DeployPass drives approved deployments one step each (the scheduler loop
// calls it).
func (s *Service) DeployPass(ctx context.Context) {
	_ = s.Ctl.ExpireDeployments(ctx)
	if s.Deploy == nil {
		return
	}
	ds, err := s.Ctl.ActiveDeployments(ctx)
	if err != nil {
		return
	}
	for _, d := range ds {
		s.deployStep(ctx, d)
	}
}

func ptr[T any](v T) *T { return &v }

func (s *Service) deployStep(ctx context.Context, d controller.Deployment) {
	now := s.now()
	step := func(to, detail string, st controller.DeploymentStep) {
		st.From, st.To, st.Detail = d.Status, to, detail
		if err := s.Ctl.StepDeployment(ctx, d.ID, st); err == nil {
			s.Audit.Emit(audit.Event{Kind: "deploy." + to, Actor: "control-plane", Assignment: d.Build, Resource: "deployment:" + d.ID, Reason: detail})
		}
	}
	switch d.Status {
	case "approved":
		if why, err := s.Ctl.DeploymentsSuspended(ctx, d.Repo); err != nil || why != "" {
			return // waits; the owner sees the suspension
		}
		pr, err := s.Deploy.PRStatus(ctx, d.Upstream, d.PRNumber)
		if err != nil {
			return // can't tell: next pass
		}
		app, err := s.Deploy.App(ctx, d.App)
		if err != nil {
			return
		}
		switch {
		case pr.State != "open" || pr.Head != d.Head:
			step("failed", "precondition: the PR is no longer open at the approved commit (approval void)", controller.DeploymentStep{})
			return
		case pr.BaseHead != d.BaseHead:
			step("failed", "precondition: "+d.BaseBranch+" moved since approval (approval void)", controller.DeploymentStep{})
			return
		case app.Health != "Healthy" || (app.Sync != "Synced" && !s.rolledBackFrom(ctx, d, app)):
			step("failed", fmt.Sprintf("precondition: %s is %s/%s before the change", d.App, app.Sync, app.Health), controller.DeploymentStep{})
			return
		}
		var hist int64
		if n := len(app.History); n > 0 {
			hist = app.History[n-1].ID
		}
		step("merging", "", controller.DeploymentStep{PrevRev: ptr(app.Revision), PrevHistory: ptr(hist)})
	case "merging":
		mc, err := s.Deploy.Merge(ctx, d.Upstream, d.PRNumber, d.Head, d.BaseHead, "Deploy "+d.Head[:12]+" (Familiar, approved by "+d.DecidedBy+")")
		switch {
		case errors.Is(err, ErrRefused):
			step("failed", "merge refused: "+err.Error(), controller.DeploymentStep{})
		case err != nil:
			// Indeterminate: the merge is safe to try again (it refuses
			// unless at the approved head, and reports an earlier success).
		default:
			step("syncing", "", controller.DeploymentStep{MergeCommit: ptr(mc), StepDeadline: ptr(now.Add(syncConverge).UnixNano())})
		}
	case "syncing":
		if _, err := s.Deploy.Sync(ctx, d.App, d.MergeCommit); err != nil {
			if now.UnixNano() > d.StepDL {
				step("rolling_back", "sync failed: "+err.Error(), controller.DeploymentStep{StepDeadline: ptr(now.Add(rollbackConverge).UnixNano())})
			}
			return
		}
		step("observing", "", controller.DeploymentStep{})
	case "observing":
		app, err := s.Deploy.App(ctx, d.App)
		if err != nil {
			return
		}
		converged := app.Revision == d.MergeCommit && app.Sync == "Synced"
		bad := app.Health == "Degraded" || app.Health == "Missing" || app.Phase == "Failed" || app.Phase == "Error"
		switch {
		case bad || (!converged && now.UnixNano() > d.StepDL) || (d.HealthySince > 0 && app.Health != "Healthy"):
			step("rolling_back", fmt.Sprintf("health check failed: %s is %s/%s at %s", d.App, app.Sync, app.Health, short(app.Revision)),
				controller.DeploymentStep{StepDeadline: ptr(now.Add(rollbackConverge).UnixNano())})
		case converged && app.Health == "Healthy" && d.HealthySince == 0:
			_ = s.Ctl.StepDeployment(ctx, d.ID, controller.DeploymentStep{From: "observing", To: "observing", HealthySince: ptr(now.UnixNano())})
		case converged && app.Health == "Healthy" && now.UnixNano()-d.HealthySince >= d.ObserveNS:
			step("succeeded", fmt.Sprintf("%s Synced at %s and Healthy for %s", d.App, short(d.MergeCommit), time.Duration(d.ObserveNS)), controller.DeploymentStep{})
		}
	case "rolling_back":
		app, err := s.Deploy.App(ctx, d.App)
		if err == nil && app.Revision == d.PrevRev && app.Health == "Healthy" {
			reason := "the deployment of " + short(d.MergeCommit) + " failed and was rolled back: " + d.Detail
			_ = s.Ctl.SuspendDeployments(ctx, d.Repo, reason, d.ID)
			revert := s.openRevert(ctx, d)
			step("rolled_back", d.Detail+"; rolled back to "+short(d.PrevRev)+"; "+d.Repo+" deployments suspended", controller.DeploymentStep{RevertBuild: ptr(revert)})
			return
		}
		if now.UnixNano() > d.StepDL {
			_ = s.Ctl.SuspendDeployments(ctx, "*", "a rollback did not recover "+d.App+": every deployment is suspended until the owner resumes", d.ID)
			step("failed", d.Detail+"; rollback did not recover "+d.App+": all deployments suspended", controller.DeploymentStep{})
			return
		}
		// One rollback at a time, to the newest history entry that deployed the
		// previous revision, looked up afresh (Argo keeps a bounded history, so
		// an id remembered from before the merge can age out).
		if err == nil && app.Revision != d.PrevRev && app.Phase != "Running" {
			if id := rollbackID(app, d.PrevRev, d.PrevHistory); id > 0 {
				_, _ = s.Deploy.Rollback(ctx, d.App, id)
			}
		}
	}
}

// rolledBackFrom: the app is out of sync only because Familiar rolled back
// a deployment of this repo whose merge is this change's base, and what runs
// is that deployment's previous revision. A revert (or any fix) on top of the
// rolled-back merge must be able to deploy; anything else out of sync is
// still refused (M4.5, 2026-12-14: the recovery demo found this).
func (s *Service) rolledBackFrom(ctx context.Context, d controller.Deployment, app AppState) bool {
	ds, err := s.Ctl.Deployments(ctx, "", 200)
	if err != nil {
		return false
	}
	for _, x := range ds {
		if x.ID != d.ID && x.Repo == d.Repo && x.App == d.App && (x.Status == "rolled_back" || x.Status == "failed") &&
			x.MergeCommit != "" && x.MergeCommit == d.BaseHead && x.PrevRev != "" && x.PrevRev == app.Revision {
			return true
		}
	}
	return false
}

// rollbackID is the newest history entry that deployed rev, else the id
// remembered before the merge (0: none).
func rollbackID(app AppState, rev string, remembered int64) int64 {
	for i := len(app.History) - 1; i >= 0; i-- {
		if app.History[i].Revision == rev {
			return app.History[i].ID
		}
	}
	return remembered
}

func short(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}

// openRevert starts a build reverting the merge, so main matches what runs
// again; the owner reviews and merges its PR (never a force-push).
func (s *Service) openRevert(ctx context.Context, d controller.Deployment) string {
	repo, ok := s.Policy.Repo(d.Repo)
	if !ok {
		return ""
	}
	id := "revert-" + d.ID
	if len(id) > 63 {
		id = id[:63]
	}
	err := s.Ctl.Submit(ctx, controller.Spec{ID: id, Origin: "owner:" + strings.TrimPrefix(d.DecidedBy, "owner:"), Project: repo.Project,
		ContextClass: repo.ContextClass, Objective: fmt.Sprintf("Revert the merge %s on %s: its deployment failed its health check and %s was rolled back to %s. Revert exactly that merge (git revert -m 1 %s) so %s matches what runs again; change nothing else.",
			d.MergeCommit, d.BaseBranch, d.App, short(d.PrevRev), d.MergeCommit, d.BaseBranch),
		Scope:       controller.Scope{Actions: BuilderActions, Resources: []string{"model:*", "repo:" + repo.ID}},
		MaxAttempts: 2, Deadline: 6 * time.Hour, BudgetUSD: 1,
		Build: &controller.BuildSpec{Repo: repo.ID, BaseBranch: d.BaseBranch, Criteria: "1. The branch is " + d.BaseBranch + " plus one commit reverting " + d.MergeCommit + ".\n2. Nothing else changes.",
			Verify: defaultVerify(repo)}})
	if err != nil {
		s.Audit.Emit(audit.Event{Kind: "deploy.revert_failed", Actor: "control-plane", Resource: "deployment:" + d.ID, Reason: err.Error()})
		return ""
	}
	return id
}

func (s *Service) deploymentRoutes(mux *http.ServeMux) {
	// Rollouts the owner deploys by merging, which Familiar watches (ADR-0021
	// §7), for the Deployments page beside the deploys Familiar carries out.
	mux.HandleFunc("GET /api/watched-rollouts", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		ws, err := s.Ctl.WatchedRollouts(r.Context(), 50)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"rollouts": ws})
	}))
	mux.HandleFunc("GET /api/deployments", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		ds, err := s.Ctl.Deployments(r.Context(), r.URL.Query().Get("status"), 50)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		sus, _ := s.Ctl.Suspensions(r.Context())
		writeJSON(w, 200, map[string]any{"deployments": ds, "suspensions": sus})
	}))
	mux.HandleFunc("POST /api/deployments/{id}/decide", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		var in struct {
			Approve     bool   `json:"approve"`
			Fingerprint string `json:"fingerprint"`
		}
		if !decode(w, r, &in) {
			return
		}
		id := r.PathValue("id")
		err := s.Ctl.DecideDeployment(r.Context(), id, in.Approve, in.Fingerprint, "owner:"+user)
		switch {
		case errors.Is(err, controller.ErrNotFound):
			fail(w, 404, "no such deployment")
		case errors.Is(err, controller.ErrConflict):
			fail(w, 409, err.Error())
		case err != nil:
			fail(w, 500, "internal error")
		default:
			kind := "deploy.rejected"
			if in.Approve {
				kind = "deploy.approved"
			}
			s.Audit.Emit(audit.Event{Kind: kind, Actor: "owner:" + user, Resource: "deployment:" + id, Outcome: in.Fingerprint})
			writeJSON(w, 200, map[string]bool{"approved": in.Approve})
		}
	}))
	mux.HandleFunc("GET /api/promotion-evidence", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		out := []controller.PromotionEvidence{}
		for _, rp := range s.Policy.Repos() {
			if rp.DeployApp == "" {
				continue
			}
			ev, err := s.Ctl.PromotionEvidence(r.Context(), rp.ID)
			if err != nil {
				fail(w, 500, "internal error")
				return
			}
			out = append(out, ev)
		}
		writeJSON(w, 200, map[string]any{"evidence": out})
	}))
	mux.HandleFunc("POST /api/deploy-suspensions/{scope}/resume", s.owner(func(w http.ResponseWriter, r *http.Request, user string) {
		scope := r.PathValue("scope")
		if err := s.Ctl.ResumeDeployments(r.Context(), scope); err != nil {
			fail(w, 404, "not suspended")
			return
		}
		s.Audit.Emit(audit.Event{Kind: "deploy.resumed", Actor: "owner:" + user, Resource: "scope:" + scope})
		writeJSON(w, 200, map[string]string{"resumed": scope})
	}))
}
