// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// ADR-0028: a build tries at its own or the site's effort, and harder only
// after a failed verification; with nothing set, the model's default stands.
func TestBuildEffort(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	h := e.ownerHdr()
	if c, _ := e.do(e.owner, req{"POST", "/api/assignments", strings.Replace(createBuild, `"repo":"app-a"`, `"repo":"app-a","effort":"huge"`, 1), h}); c != 400 {
		t.Fatalf("an unknown level: %d", c)
	}
	for id, eff := range map[string]string{"b-1": "", "b-low": `,"effort":"low"`, "b-max": `,"effort":"max"`} {
		body := strings.Replace(strings.Replace(createBuild, `"id":"b-1"`, `"id":"`+id+`"`, 1), `"repo":"app-a"`, `"repo":"app-a"`+eff, 1)
		if c, b := e.do(e.owner, req{"POST", "/api/assignments", body, h}); c != 201 {
			t.Fatalf("%s: %d %v", id, c, b)
		}
	}
	for _, c := range []struct {
		id, site    string
		corrections int
		want        string
	}{{"b-1", "", 0, ""}, {"b-1", "", 1, ""}, {"b-1", "low", 0, "low"}, {"b-1", "low", 1, "high"}, {"b-low", "medium", 0, "low"}, {"b-low", "", 2, "high"}, {"b-max", "low", 1, "max"}} {
		e.svc.BuildEffort, e.svc.RetryEffort = c.site, "high"
		if got, err := e.svc.buildEffort(context.Background(), controller.Assignment{ID: c.id, Corrections: c.corrections}); err != nil || got != c.want {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
	e.svc.BuildEffort, e.svc.SummaryModel = "low", "claude-small"
	toks := e.startBoth(t, "b-1", "tmpl-reasoning")
	c, b := e.do(e.worker, req{"GET", "/w/context?after=0", "", map[string]string{"Authorization": "Bearer " + toks.Worker}})
	if c != 200 || b["effort"] != "low" || b["summary_model"] != "claude-small" {
		t.Fatalf("context: %d %v %v", c, b["effort"], b["summary_model"])
	}
}

// Only work that is public through and through may leave the US.
func TestPublicWork(t *testing.T) {
	e := brokerEnv(t)
	buildPolicy(t, e)
	if c, b := e.do(e.owner, req{"POST", "/api/assignments", createBuild, e.ownerHdr()}); c != 201 {
		t.Fatalf("create: %d %v", c, b)
	}
	ctx := context.Background()
	for name, c := range map[string]struct {
		id, class, now string
		want           bool
	}{
		"a public build":                           {"b-1", "public", "public", true},
		"a public conversation":                    {"talk", "public", "public", true},
		"a shareable conversation":                 {"talk", "internal-shareable", "internal-shareable", false},
		"a private one":                            {"talk", "internal-private", "internal-private", false},
		"public work a broker saw private data in": {"talk", "public", "internal-private", false},
		"an unknown class":                         {"talk", "", "", false},
	} {
		if got := e.svc.publicWork(ctx, controller.Assignment{ID: c.id, ContextClass: c.class}, c.now); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	// A repository that is private stays home even if it is labelled public,
	// and so does one the policy no longer lists.
	repo, _ := e.svc.Policy.Repo("app-a")
	if repo.Private || repo.ContextClass != "public" {
		t.Fatalf("test policy: %+v", repo)
	}
	if publicRepo(policy.Repo{ContextClass: "public", Private: true}) || publicRepo(policy.Repo{ContextClass: "internal-private"}) || !publicRepo(repo) {
		t.Fatal("publicRepo")
	}
}
