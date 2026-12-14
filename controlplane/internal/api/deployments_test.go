// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
)

const (
	depBase  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	depHead  = "dddddddddddddddddddddddddddddddddddddddd"
	depMerge = "cccccccccccccccccccccccccccccccccccccccc"
	depPrev  = "9999999999999999999999999999999999999999"
)

// fakeDeployer is the forge and Argo as one world the tests change.
type fakeDeployer struct {
	mu                       sync.Mutex
	prState, prHead, base    string
	merged                   bool
	appRev, appSync, health  string
	merges, syncs, rollbacks int
	healthAfterSync          string // the health the app reports once synced
}

func newFakeDeployer() *fakeDeployer {
	return &fakeDeployer{prState: "open", prHead: depHead, base: depBase, appRev: depPrev, appSync: "Synced", health: "Healthy", healthAfterSync: "Healthy"}
}

func (f *fakeDeployer) PRStatus(context.Context, string, int) (PRState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := PRState{State: f.prState, Merged: f.merged, Head: f.prHead, BaseHead: f.base}
	if f.merged {
		st.MergeCommit = depMerge
	}
	return st, nil
}

func (f *fakeDeployer) Merge(_ context.Context, _ string, _ int, head, baseHead, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.merged && head == f.prHead {
		return depMerge, nil
	}
	if head != f.prHead || baseHead != f.base || f.prState != "open" {
		return "", ErrRefused
	}
	f.merges++
	f.merged, f.prState, f.base = true, "closed", depMerge
	return depMerge, nil
}

func (f *fakeDeployer) app() AppState {
	a := AppState{Sync: f.appSync, Health: f.health, Revision: f.appRev}
	a.History = append(a.History, struct {
		ID       int64  `json:"id"`
		Revision string `json:"revision"`
	}{7, depPrev})
	return a
}

func (f *fakeDeployer) App(context.Context, string) (AppState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.app(), nil
}

func (f *fakeDeployer) Sync(_ context.Context, _, rev string) (AppState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs++
	f.appRev, f.health = rev, f.healthAfterSync
	return f.app(), nil
}

func (f *fakeDeployer) Rollback(_ context.Context, _ string, id int64) (AppState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rollbacks++
	if id == 7 {
		f.appRev, f.health = depPrev, "Healthy"
	}
	return f.app(), nil
}

func deployPolicy(t *testing.T, e *env) {
	t.Helper()
	raw, _ := os.ReadFile("../policy/testdata/v3-policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["repos"] = []map[string]any{{"id": "app-a", "project": "app-a", "upstream": "gitea:apps/app-a-deploy", "default_branch": "main",
		"context_class": "internal-private", "toolchain": "kustomize", "deploy_app": "canary", "observe_minutes": 5}}
	b, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(b); err != nil {
		t.Fatal(err)
	}
}

// proposed builds a deployment as ProposeBuilds would after a verified PR.
func proposed(t *testing.T, e *env, fd *fakeDeployer) controller.Deployment {
	t.Helper()
	ctx := context.Background()
	body := strings.Replace(strings.Replace(createBuild, `"context_class":"public"`, `"context_class":"internal-private"`, 1), `"verify":["go test ./..."]`, `"verify":["kustomize build ."]`, 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	toks := e.startBoth(t, "b-1", "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	_, _ = e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + depHead + `"}`, wh})
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh})
	_ = e.svc.Ctl.VerifyDone(ctx, "b-1", depHead, true, "ok", "v")
	e.svc.Propose = &fakeProposer{}
	e.svc.Deploy = fd
	e.svc.ProposeBuilds(ctx)
	d, err := e.svc.Ctl.GetDeployment(ctx, "deploy-b-1")
	if err != nil || d.Status != "proposed" || d.Head != depHead || d.BaseHead != depBase || d.App != "canary" {
		t.Fatalf("proposal: %+v %v", d, err)
	}
	return d
}

func (e *env) passes(n int, every time.Duration) {
	for i := 0; i < n; i++ {
		e.svc.DeployPass(context.Background())
		e.clk = e.clk.Add(every)
	}
}

func depState(t *testing.T, e *env) controller.Deployment {
	d, err := e.svc.Ctl.GetDeployment(context.Background(), "deploy-b-1")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// A supervised update: approve the exact fingerprint, then merge, sync,
// observe for the window, succeed.
func TestDeploymentSucceeds(t *testing.T) {
	e := brokerEnv(t)
	deployPolicy(t, e)
	fd := newFakeDeployer()
	d := proposed(t, e, fd)
	e.passes(3, time.Minute)
	if fd.merges != 0 || depState(t, e).Status != "proposed" {
		t.Fatal("acted before approval")
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/deployments/" + d.ID + "/decide", `{"approve":true,"fingerprint":"sha256:wrong"}`, e.ownerHdr()}); c != 409 {
		t.Fatal("approved another fingerprint:", c)
	}
	if c, b := e.do(e.owner, req{"POST", "/api/deployments/" + d.ID + "/decide", `{"approve":true,"fingerprint":"` + d.Fingerprint + `"}`, e.ownerHdr()}); c != 200 {
		t.Fatalf("approve: %d %v", c, b)
	}
	e.passes(4, time.Second) // approved → merging → syncing → observing → healthy since
	got := depState(t, e)
	if got.Status != "observing" || fd.merges != 1 || fd.syncs != 1 || got.MergeCommit != depMerge || got.PrevRev != depPrev {
		t.Fatalf("after merge and sync: %+v merges=%d syncs=%d", got, fd.merges, fd.syncs)
	}
	e.passes(1, 3*time.Minute)
	if depState(t, e).Status != "observing" {
		t.Fatal("succeeded before the observation window")
	}
	e.passes(3, 2*time.Minute)
	if got := depState(t, e); got.Status != "succeeded" {
		t.Fatalf("after the window: %+v", got)
	}
}

// A changed artifact: the head moves after approval; nothing merges.
func TestDeploymentRefusesMovedHead(t *testing.T) {
	e := brokerEnv(t)
	deployPolicy(t, e)
	fd := newFakeDeployer()
	d := proposed(t, e, fd)
	_, _ = e.do(e.owner, req{"POST", "/api/deployments/" + d.ID + "/decide", `{"approve":true,"fingerprint":"` + d.Fingerprint + `"}`, e.ownerHdr()})
	fd.mu.Lock()
	fd.prHead = strings.Repeat("e", 40)
	fd.mu.Unlock()
	e.passes(3, time.Second)
	if got := depState(t, e); got.Status != "failed" || fd.merges != 0 || !strings.Contains(got.Detail, "approval void") {
		t.Fatalf("moved head: %+v merges=%d", got, fd.merges)
	}
}

// A health failure: rollback through Argo, the repo suspended, a revert
// build opened; a later deployment waits until the owner resumes.
func TestDeploymentRollsBackAndSuspends(t *testing.T) {
	e := brokerEnv(t)
	deployPolicy(t, e)
	fd := newFakeDeployer()
	fd.healthAfterSync = "Degraded"
	d := proposed(t, e, fd)
	_, _ = e.do(e.owner, req{"POST", "/api/deployments/" + d.ID + "/decide", `{"approve":true,"fingerprint":"` + d.Fingerprint + `"}`, e.ownerHdr()})
	e.passes(8, 30*time.Second)
	got := depState(t, e)
	if got.Status != "rolled_back" || fd.rollbacks == 0 || fd.appRev != depPrev {
		t.Fatalf("health failure: %+v rollbacks=%d rev=%s", got, fd.rollbacks, fd.appRev)
	}
	if why, _ := e.svc.Ctl.DeploymentsSuspended(context.Background(), "app-a"); why == "" {
		t.Fatal("repo not suspended")
	}
	if got.RevertBuild == "" {
		t.Fatal("no revert build")
	}
	if b, err := e.svc.Ctl.GetBuild(context.Background(), got.RevertBuild); err != nil || !strings.Contains(b.Criteria, depMerge) {
		t.Fatalf("revert build %+v %v", b, err)
	}
	if c, _ := e.do(e.owner, req{"POST", "/api/deploy-suspensions/app-a/resume", "{}", e.ownerHdr()}); c != 200 {
		t.Fatal("resume:", c)
	}
	if why, _ := e.svc.Ctl.DeploymentsSuspended(context.Background(), "app-a"); why != "" {
		t.Fatal("still suspended after resume")
	}
}

// A rollback that doesn't recover suspends every deployment.
func TestDeploymentFailedRollbackSuspendsAll(t *testing.T) {
	e := brokerEnv(t)
	deployPolicy(t, e)
	fd := newFakeDeployer()
	fd.healthAfterSync = "Degraded"
	d := proposed(t, e, fd)
	_, _ = e.do(e.owner, req{"POST", "/api/deployments/" + d.ID + "/decide", `{"approve":true,"fingerprint":"` + d.Fingerprint + `"}`, e.ownerHdr()})
	e.passes(4, time.Second) // to rolling_back
	fd.mu.Lock()
	fd.health = "Degraded"
	fd.mu.Unlock()
	// Rollback calls succeed but the app never recovers.
	orig := fd.healthAfterSync
	_ = orig
	for i := 0; i < 30; i++ {
		fd.mu.Lock()
		fd.health = "Degraded"
		fd.appRev = depMerge
		fd.mu.Unlock()
		e.passes(1, time.Minute)
	}
	if got := depState(t, e); got.Status != "failed" {
		t.Fatalf("unrecovered rollback: %+v", got)
	}
	if why, _ := e.svc.Ctl.DeploymentsSuspended(context.Background(), "any-other"); why == "" {
		t.Fatal("not suspended everywhere")
	}
}

// Suspended: an approved deployment waits and does nothing.
func TestDeploymentWaitsWhileSuspended(t *testing.T) {
	e := brokerEnv(t)
	deployPolicy(t, e)
	fd := newFakeDeployer()
	d := proposed(t, e, fd)
	_ = e.svc.Ctl.SuspendDeployments(context.Background(), "app-a", "test", "")
	_, _ = e.do(e.owner, req{"POST", "/api/deployments/" + d.ID + "/decide", `{"approve":true,"fingerprint":"` + d.Fingerprint + `"}`, e.ownerHdr()})
	e.passes(3, time.Minute)
	if got := depState(t, e); got.Status != "approved" || fd.merges != 0 {
		t.Fatalf("acted while suspended: %+v", got)
	}
}

func deployPolicyA3(t *testing.T, e *env) {
	t.Helper()
	raw, _ := os.ReadFile("../policy/testdata/v3-policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["repos"] = []map[string]any{{"id": "app-a", "project": "app-a", "upstream": "gitea:apps/app-a-deploy", "default_branch": "main",
		"context_class": "internal-private", "toolchain": "kustomize", "deploy_app": "canary", "observe_minutes": 5, "deploy_authority": "A3"}}
	b, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(b); err != nil {
		t.Fatal(err)
	}
}

// A3 (M5.3): the owner's standing grant approves the deployment, every other
// safeguard still applies; after a failure the repo is suspended and a new
// deployment waits for the owner again. Evidence counts it all.
func TestDeploymentA3AndEvidence(t *testing.T) {
	e := brokerEnv(t)
	deployPolicyA3(t, e)
	fd := newFakeDeployer()
	fd.healthAfterSync = "Degraded"
	ctx := context.Background()
	body := strings.Replace(strings.Replace(createBuild, `"context_class":"public"`, `"context_class":"internal-private"`, 1), `"verify":["go test ./..."]`, `"verify":["kustomize build ."]`, 1)
	_, _ = e.do(e.owner, req{"POST", "/api/assignments", body, e.ownerHdr()})
	toks := e.startBoth(t, "b-1", "tmpl-reasoning")
	wh := map[string]string{"Authorization": "Bearer " + toks.Worker, "Content-Type": "application/json"}
	_, _ = e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + depHead + `"}`, wh})
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh})
	_ = e.svc.Ctl.VerifyDone(ctx, "b-1", depHead, true, "ok", "v")
	e.svc.Propose, e.svc.Deploy = &fakeProposer{}, fd
	e.svc.ProposeBuilds(ctx)
	d := depState(t, e)
	if d.Status != "approved" || !strings.HasPrefix(d.DecidedBy, "policy:") {
		t.Fatalf("A3 deployment not approved by the policy: %+v", d)
	}
	e.passes(8, 30*time.Second)
	if got := depState(t, e); got.Status != "rolled_back" {
		t.Fatalf("A3 failure: %+v", got)
	}
	// The repo is suspended: the next verified build's deployment needs the
	// owner (through the real proposal path).
	fd.mu.Lock()
	fd.prState, fd.merged, fd.base = "open", false, depBase
	fd.mu.Unlock()
	body2 := strings.Replace(body, `"id":"b-1"`, `"id":"b-2"`, 1)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", body2, e.ownerHdr()}); c != 201 {
		t.Fatalf("b-2: %d %v", c, b)
	}
	toks2 := e.startBoth(t, "b-2", "tmpl-reasoning")
	wh2 := map[string]string{"Authorization": "Bearer " + toks2.Worker, "Content-Type": "application/json"}
	_, _ = e.do(e.worker, req{"POST", "/w/candidate", `{"commit":"` + depHead + `"}`, wh2})
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"done"}`, wh2})
	_ = e.svc.Ctl.VerifyDone(ctx, "b-2", depHead, true, "ok", "v")
	e.svc.ProposeBuilds(ctx)
	if d2, err := e.svc.Ctl.GetDeployment(ctx, "deploy-b-2"); err != nil || d2.Status != "proposed" {
		t.Fatalf("after suspension, A3 still approved by policy: %+v %v", d2, err)
	}
	c, ev := e.do(e.owner, req{"GET", "/api/promotion-evidence", "", e.ownerHdr()})
	list := ev["evidence"].([]any)
	if c != 200 || len(list) != 1 {
		t.Fatalf("evidence: %d %v", c, ev)
	}
	x := list[0].(map[string]any)
	if x["deployments"].(map[string]any)["rolled_back"] != float64(1) || x["suspensions_now"] != float64(1) || x["last_failure_ns"].(float64) == 0 {
		t.Fatalf("evidence %v", x)
	}
}
