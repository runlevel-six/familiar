// SPDX-License-Identifier: Apache-2.0

package policy_test

import (
	"os"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
)

// The starter policy a new site copies (deploy/examples/policy.json, the
// deployment guide's step 4) loads, and decides as its how-to says: grants
// scope each project, destinations cap each class, and the default is deny.
func TestStarterPolicy(t *testing.T) {
	// The control image's build runs the tests from controlplane/ alone, with
	// no deploy/ beside it. In the repository a missing file still fails.
	if _, err := os.Stat("../../../deploy"); os.IsNotExist(err) {
		t.Skip("no deploy/ here (an image build)")
	}
	src, err := os.ReadFile("../../../deploy/examples/policy.json")
	if err != nil {
		t.Fatal(err)
	}
	e := policy.NewEngine(pred.New(), policy.FailClosed)
	if err := e.Load(src); err != nil {
		t.Fatalf("the starter policy doesn't load: %v", err)
	}
	f := func(v float64) *float64 { return &v }
	req := func(project, tmpl, action, resource, class, dest string) *policy.Request {
		return &policy.Request{
			Principal:  policy.Principal{ExecutionID: "e-1", ProjectID: project, Authenticated: true},
			Assignment: policy.Assignment{ID: "a-1", ResponsibilityID: "conversation", Actions: []string{"*"}, Resources: []string{"*"}},
			TemplateID: tmpl, Action: action, Resource: map[string]any{"id": resource},
			ContextClass: class, DestinationID: dest,
			Environment: policy.Environment{Admission: "normal", MemoryRequestedFrac: f(0.5), MemoryUsedFrac: f(0.5), MetricsAgeSeconds: f(10)},
		}
	}
	for _, tc := range []struct {
		name string
		r    *policy.Request
		want policy.Outcome
		why  string // in the decision's reason: each refusal for its own cause
	}{
		{"a private conversation uses the model", req("home", "tmpl-reasoning", "model.invoke", "model:claude-opus-5-5", "internal-private", "frontier-api"), policy.Allow, "allowed"},
		{"confidential context never reaches the model", req("home", "tmpl-reasoning", "model.invoke", "model:claude-opus-5-5", "confidential", "frontier-api"), policy.Deny, "ceiling"},
		{"the newer version of a class is granted too", req("home", "tmpl-reasoning", "model.invoke", "model:claude-opus-5-6", "internal-private", "frontier-api"), policy.Allow, "allowed"},
		{"a version the class doesn't list isn't", req("home", "tmpl-reasoning", "model.invoke", "model:claude-opus-5-7", "internal-private", "frontier-api"), policy.Deny, "no grant"},
		{"a model call names a model destination", req("home", "tmpl-reasoning", "model.invoke", "model:claude-opus-5-5", "public", "public-web"), policy.Deny, "denied by rule"},
		{"a shareable conversation searches", req("home", "tmpl-reasoning", "research.search", "search:web", "internal-shareable", "public-search"), policy.Allow, "allowed"},
		{"a private conversation can't search", req("home", "tmpl-reasoning", "research.search", "search:web", "internal-private", "public-search"), policy.Deny, "ceiling"},
		{"an app's shareable conversation searches too", req("example-app", "tmpl-reasoning", "research.search", "search:web", "internal-shareable", "public-search"), policy.Allow, "allowed"},
		{"an app's private conversation can't", req("example-app", "tmpl-reasoning", "research.search", "search:web", "internal-private", "public-search"), policy.Deny, "ceiling"},
		{"a builder can't search", req("example-app", "tmpl-builder", "research.search", "search:web", "public", "public-search"), policy.Deny, "execution template"},
		{"the site is read in its project", req("home", "tmpl-reasoning", "ops.read", "tool:cluster-read/list", "internal-private", ""), policy.Allow, "allowed"},
		{"a build pushes its public repository", req("example-app", "tmpl-builder", "forge.push", "repo:example-app", "public", "forge:github"), policy.Allow, "allowed"},
		{"a build can't push another repository", req("example-app", "tmpl-builder", "forge.push", "repo:other", "public", "forge:github"), policy.Deny, "no grant"},
		{"a private context can't push to a public forge", req("example-app", "tmpl-builder", "forge.push", "repo:example-app", "internal-private", "forge:github"), policy.Deny, "ceiling"},
		{"a builder can't read the site", req("example-app", "tmpl-builder", "ops.read", "tool:cluster-read/list", "public", ""), policy.Deny, "execution template"},
		{"another project has no grant", req("elsewhere", "tmpl-reasoning", "model.invoke", "model:claude-opus-5-5", "internal-private", "frontier-api"), policy.Deny, "no grant"},
	} {
		if d := e.Evaluate(tc.r); d.Outcome != tc.want || !strings.Contains(d.Reason, tc.why) {
			t.Errorf("%s: %s (%s), want %s", tc.name, d.Outcome, d.Reason, tc.want)
		}
	}
}
