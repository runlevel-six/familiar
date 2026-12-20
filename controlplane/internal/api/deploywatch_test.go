// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"os"
	"strings"
	"testing"
	"time"
)

type anyWatcher struct{ pr PRWatch }

func (f *anyWatcher) Watch(context.Context, string, int, bool) (PRWatch, error) { return f.pr, nil }
func (f *anyWatcher) CILog(context.Context, string, int64, bool) (string, bool, error) {
	return "", false, nil
}
func (f *anyWatcher) ReleaseStatus(context.Context, string, string, bool) ([]CheckRun, error) {
	return nil, nil
}

type fakeAppWatch struct{ st AppState }

func (f *fakeAppWatch) AppStatus(_ context.Context, app string) (AppState, error) {
	if app != "app-a" {
		return AppState{}, os.ErrNotExist
	}
	return f.st, nil
}

// The Watch tier (ADR-0021 §7): when the owner merges a deploy build's pull
// request on a deploy repository with a watched application, Familiar
// follows the application, reading only. Healthy at the merge commit for the
// observation window: reported. Unhealthy: reported, and the conversation is
// woken.
func TestDeployWatch(t *testing.T) {
	e := brokerEnv(t)
	raw, _ := os.ReadFile("../policy/testdata/policy.json")
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	doc["repos"] = []map[string]any{
		{"id": "app-a", "project": "app-a", "upstream": "github:example/app-a", "default_branch": "main", "context_class": "public",
			"toolchain": "go", "deploy_repo": "app-a-deploy"},
		{"id": "app-a-deploy", "project": "app-a", "upstream": "gitea:apps/app-a-deploy", "default_branch": "main",
			"context_class": "internal-private", "toolchain": "kustomize", "watch_app": "app-a", "observe_minutes": 1}}
	pb, _ := json.Marshal(doc)
	if err := e.svc.Policy.Load(pb); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	build, wh := threadedBuildOn(t, e, "app-a-deploy")
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"needs_owner"}`, wh})
	merge := strings.Repeat("9", 40)
	fw := &anyWatcher{pr: PRWatch{State: "closed", Merged: true, Head: strings.Repeat("d", 40), MergeCommit: merge}}
	app := &fakeAppWatch{st: AppState{Sync: "OutOfSync", Health: "Healthy", Revision: strings.Repeat("1", 40)}}
	e.svc.Watcher, e.svc.AppWatch = fw, app
	clock := e.svc.Ctl.Now()
	e.svc.Ctl.Now = func() time.Time { return clock }
	look := func(d time.Duration) { clock = clock.Add(d); e.svc.WatchPass(ctx) }
	events := func() []string {
		var out []string
		for _, h := range entriesOf(t, e, "deps-1") {
			var c map[string]any
			if h.Kind == "evidence" && json.Unmarshal(h.Content, &c) == nil && c["forge"] != nil && c["forge"] != "pr_opened" { // the watcher's own events
				out = append(out, c["forge"].(string))
			}
		}
		return out
	}
	state := func() string { a, _ := e.svc.Ctl.Get(ctx, "deps-1"); return a.State }

	look(3 * time.Minute) // merged: the deploy watch starts
	look(3 * time.Minute) // the app still runs the old revision
	if strings.Join(events(), ",") != "merged" {
		t.Fatalf("before the rollout: %v", events())
	}
	app.st = AppState{Sync: "Synced", Health: "Healthy", Revision: merge}
	look(3 * time.Minute) // healthy at the merge commit: the window starts
	if strings.Join(events(), ",") != "merged" {
		t.Fatalf("reported before the window: %v", events())
	}
	look(3 * time.Minute) // a minute and more later: deployed
	if f := events(); f[len(f)-1] != "deployed" || state() != "blocked" {
		t.Fatalf("deployed: %v, conversation %s", f, state())
	}
	n := len(events())
	look(3 * time.Minute)
	if len(events()) != n {
		t.Fatal("a finished deploy watch reported again")
	}
	// The Deployments page lists it, with how it ended.
	if c, out := e.do(e.owner, req{"GET", "/api/watched-rollouts", "", e.ownerHdr()}); c != 200 {
		t.Fatalf("watched rollouts: %d", c)
	} else if rs, _ := out["rollouts"].([]any); len(rs) != 1 || rs[0].(map[string]any)["outcome"] != "deployed" || rs[0].(map[string]any)["build"] != build {
		t.Fatalf("watched rollouts: %v", out)
	}

	// Another deploy that goes unhealthy wakes the conversation.
	_, _ = e.svc.Ctl.DB().ExecContext(ctx, `UPDATE deploy_watch SET done=0, healthy_since_ns=0 WHERE build=?`, build)
	app.st = AppState{Sync: "Synced", Health: "Degraded", Revision: merge}
	look(3 * time.Minute)
	if f := events(); f[len(f)-1] != "deploy_unhealthy" || state() != "queued" {
		t.Fatalf("unhealthy: %v, conversation %s", f, state())
	}

	// ADR-0024: the namespace the app deploys links to its Familiar project,
	// that project's repositories, and Familiar's work on them.
	inv := map[string][]string{
		"namespaces": {`{"metadata":{"name":"app-a"}}`}, "deployments": {}, "statefulsets": {}, "daemonsets": {}, "cronjobs": {}, "services": {},
		"ingresses": {}, "persistentvolumeclaims": {}, "storageclasses": {}, "pods": {}, "networkpolicies": {}, "ciliumnetworkpolicies": {},
		"applications": {`{"metadata":{"name":"app-a","namespace":"argocd"},"spec":{"project":"default","source":{"repoURL":"https://git.example/apps/app-a-deploy"},
		  "destination":{"namespace":"app-a"}},"status":{"sync":{"status":"Synced"},"health":{"status":"Healthy"}}}`},
	}
	if c, b := e.do(e.owner, req{"POST", "/api/inventory/collections", lists(inv), e.ownerHdr()}); c != 201 {
		t.Fatalf("collection: %d %v", c, b)
	}
	c, b := e.do(e.owner, req{"GET", "/api/inventory/entity?id=namespace/app-a", "", e.ownerHdr()})
	fam, _ := b["familiar"].(map[string]any)
	if c != 200 || fam == nil || fam["project"] != "app-a" || fam["app"] != "app-a" || len(fam["repos"].([]any)) != 2 ||
		len(fam["rollouts"].([]any)) != 1 || len(fam["builds"].([]any)) != 1 {
		t.Fatalf("familiar link: %d %v", c, b["familiar"])
	}
	// What deploying it touches, for the cards: by the deploy repository or
	// the app's own repository; a repository with no app has none.
	for _, repo := range []string{"app-a-deploy", "app-a"} {
		c, b = e.do(e.owner, req{"GET", "/api/inventory/impact?repo=" + repo, "", e.ownerHdr()})
		im, _ := b["impact"].(map[string]any)
		if c != 200 || im == nil || im["app"] != "app-a" || len(im["namespaces"].([]any)) != 1 || im["namespaces"].([]any)[0] != "app-a" {
			t.Fatalf("impact %s: %d %v", repo, c, b)
		}
	}
	if c, b = e.do(e.owner, req{"GET", "/api/inventory/impact?repo=nope", "", e.ownerHdr()}); c != 200 || b["impact"] != nil {
		t.Fatalf("impact of an unknown repo: %d %v", c, b)
	}
	// A deploy repository's builds always check that every container using
	// the app's image runs one version (2026-12-20).
	if chk := e.svc.oneAppVersionCheck(mustRepo(t, e, "app-a-deploy")); !strings.Contains(chk, `ghcr\.io/example/app-a[:@]`) {
		t.Fatalf("check: %q", chk)
	}
	if chk := e.svc.oneAppVersionCheck(mustRepo(t, e, "app-a")); chk != "" {
		t.Fatalf("an app repository got the deploy check: %q", chk)
	}
}

func mustRepo(t *testing.T, e *env, id string) policy.Repo {
	t.Helper()
	r, ok := e.svc.Policy.Repo(id)
	if !ok {
		t.Fatalf("no repo %s", id)
	}
	return r
}
