// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

type fakeReleaser struct{ tags []string }

func (f *fakeReleaser) Tag(_ context.Context, upstream, tag, commit, _ string) (bool, error) {
	f.tags = append(f.tags, upstream+" "+tag+" "+commit)
	return true, nil
}

// Releasing (ADR-0021 §5–§6): GIDEON proposes a release tag on a merged
// build; the tag goes on the merge commit the watcher saw, fixed when
// proposed. Approval creates it (only with a release credential), and the
// watcher follows the tag's release runs; a finished release wakes the
// conversation for the next step (the deploy build).
func TestReleaseTagFlow(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	ctx := context.Background()
	build, wh := threadedBuild(t, e)
	fw := &fakeWatcher{release: map[string][]CheckRun{}}
	e.svc.Watcher = fw
	// Short looks: the conversation's execution stays live (its lease would
	// lapse over the minutes WatchEvery normally waits).
	every := WatchEvery
	WatchEvery = time.Millisecond
	t.Cleanup(func() { WatchEvery = every })
	clock := e.svc.Ctl.Now()
	e.svc.Ctl.Now = func() time.Time { return clock }
	look := func(pr PRWatch) {
		fw.pr = pr
		clock = clock.Add(10 * time.Millisecond)
		e.svc.WatchPass(ctx)
	}
	propose := func(body string) (int, map[string]any) {
		return e.do(e.worker, req{"POST", "/w/thread-proposals", body, wh})
	}
	tag := `{"kind":"tag","build":"` + build + `","title":"Release v1.2.0","body":"v1.2.0","why":"the release PR merged and master is green"}`
	if c, b := propose(tag); c != 400 || !strings.Contains(b["error"].(string), "isn't merged") {
		t.Fatalf("a tag before the merge: %d %v", c, b)
	}
	head, merge := strings.Repeat("d", 40), strings.Repeat("f", 40)
	look(PRWatch{State: "closed", Merged: true, Head: head, MergeCommit: merge, BaseChecks: []CheckRun{{ID: 1, Name: "CI", Status: "completed", Conclusion: "success"}}})
	if c, _ := propose(strings.Replace(tag, `"body":"v1.2.0"`, `"body":"latest"`, 1)); c != 400 {
		t.Fatal("a tag that isn't vX.Y.Z was accepted:", c)
	}
	c, b := propose(tag)
	if c != 201 {
		t.Fatalf("tag: %d %v", c, b)
	}
	id := b["id"].(string)
	p, _ := e.svc.Ctl.GetThreadProposal(ctx, id)
	if p.Commit != merge || p.Body != "v1.2.0" {
		t.Fatalf("tag proposal %+v", p)
	}
	_, _ = e.do(e.worker, req{"POST", "/w/finish", `{"code":"needs_owner"}`, wh})

	decide := func() (int, map[string]any) {
		return e.do(e.owner, req{"POST", "/api/thread-proposals/" + id + "/decide", `{"decision":"approve"}`, e.ownerHdr()})
	}
	if c, b := decide(); c != 501 || !strings.Contains(b["error"].(string), "no release credential") {
		t.Fatalf("no releaser: %d %v", c, b)
	}
	if p, _ := e.svc.Ctl.GetThreadProposal(ctx, id); p.Status != "pending" {
		t.Fatal("a failed tag settled the proposal:", p.Status)
	}
	rel := &fakeReleaser{}
	e.svc.Release = rel
	if c, b := decide(); c != 200 || b["build"] != "v1.2.0@"+merge[:12] {
		t.Fatalf("approve: %d %v", c, b)
	}
	if len(rel.tags) != 1 || rel.tags[0] != "github:example/app-a v1.2.0 "+merge {
		t.Fatalf("tags created %v", rel.tags)
	}

	forge := func() []string {
		var out []string
		for _, h := range entriesOf(t, e, "deps-1") {
			var c map[string]any
			if h.Kind == "evidence" && json.Unmarshal(h.Content, &c) == nil && c["forge"] != nil {
				out = append(out, c["forge"].(string))
			}
		}
		return out
	}
	fw.release["v1.2.0"] = []CheckRun{{Name: "CI", Status: "in_progress"}}
	look(fw.pr)
	if f := forge(); f[len(f)-1] == "released" {
		t.Fatal("released while the run was in progress")
	}
	fw.release["v1.2.0"] = []CheckRun{{Name: "CI", Status: "completed", Conclusion: "success"}}
	look(fw.pr)
	if f := forge(); f[len(f)-1] != "released" {
		t.Fatalf("events %v", f)
	}
	if a, _ := e.svc.Ctl.Get(ctx, "deps-1"); a.State != "queued" {
		t.Fatalf("a finished release didn't wake the conversation: %s", a.State)
	}
	n := len(forge())
	look(fw.pr)
	if len(forge()) != n {
		t.Fatal("a finished release watch reported again")
	}
}

// The policy links an app to its deploy repository (ADR-0021 §6), and the
// worker's context lists both.
func TestDeployRepoLink(t *testing.T) {
	e := brokerEnv(t)
	raw, _ := os.ReadFile("../policy/testdata/policy.json")
	load := func(app map[string]any) error {
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		doc["repos"] = []map[string]any{app, {"id": "app-a-deploy", "project": "app-a", "upstream": "gitea:apps/app-a-deploy",
			"default_branch": "main", "context_class": "internal-private", "toolchain": "kustomize"}}
		b, _ := json.Marshal(doc)
		return e.svc.Policy.Load(b)
	}
	app := func(deploy string) map[string]any {
		return map[string]any{"id": "app-a", "project": "app-a", "upstream": "github:example/app-a", "default_branch": "main",
			"context_class": "public", "toolchain": "go", "deploy_repo": deploy}
	}
	if err := load(app("nope")); err == nil {
		t.Fatal("a deploy_repo naming no repository was accepted")
	}
	if err := load(app("app-a")); err == nil {
		t.Fatal("an app deploying itself was accepted")
	}
	if err := load(app("app-a-deploy")); err != nil {
		t.Fatal(err)
	}
	rs := e.svc.projectRepos("app-a")
	if len(rs) != 2 || rs[0].DeployRepo != "app-a-deploy" || rs[1].ID != "app-a-deploy" {
		t.Fatalf("repos %+v", rs)
	}
}
