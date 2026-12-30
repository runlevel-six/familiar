// SPDX-License-Identifier: Apache-2.0

package provisioner

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/identity"
)

const builderImg = "ghcr.io/runlevel-six/familiar-builder-go@sha256:" + "bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22"

func (e *env) withBuilds(t *testing.T) {
	t.Helper()
	b := tmpl()
	b.Image, b.PolicyTemplate, b.MemoryRequest, b.MemoryLimit = builderImg, "tmpl-builder", "1536Mi", "1536Mi"
	b.ForgeURL, b.WorkspaceSize, b.GoProxy = "http://forge-push.familiar-v3-forge.svc:8090", "4Gi", "http://go-proxy.familiar-v3-forge.svc:8090"
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	e.p.Builder = &b
	v := VerifierTemplate{Image: builderImg, RuntimeClass: "kata", ServiceAccount: "familiar-worker", PriorityClass: "familiar-low",
		MemoryRequest: "1536Mi", MemoryLimit: "1536Mi", CPURequest: "500m", ForgeURL: b.ForgeURL, Deadline: 30 * time.Minute, WorkspaceSize: "4Gi", GoProxy: b.GoProxy}
	if err := v.Validate(); err != nil {
		t.Fatal(err)
	}
	e.p.Verifier = &v
}

func (e *env) submitBuild(t *testing.T, id string, verify ...string) {
	t.Helper()
	e.submitBuildClass(t, id, "public", verify...)
}

func (e *env) submitBuildClass(t *testing.T, id, class string, verify ...string) {
	t.Helper()
	if err := e.ctl.Submit(context.Background(), controller.Spec{ID: id, Origin: "owner:o", Project: "app-a", MaxAttempts: 3,
		Deadline: 24 * time.Hour, BudgetUSD: 1, ContextClass: class,
		Build: &controller.BuildSpec{Repo: "app-a", BaseBranch: "main", Criteria: "tests pass", Verify: verify}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ctl.Tick(context.Background(), func(string, bool) (bool, time.Duration, string) { return true, 0, "" }); err != nil {
		t.Fatal(err)
	}
}

func containers(pod map[string]any, key string) []map[string]any {
	c, _ := pod["spec"].(map[string]any)[key].([]map[string]any)
	return c
}

func envOf(c map[string]any) map[string]string {
	out := map[string]string{}
	for _, kv := range c["env"].([]map[string]string) {
		out[kv["name"]] = kv["value"]
	}
	return out
}

func TestBuildStartsFromBuilderTemplate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.submitBuild(t, "b-1", "go test ./...")
	// Without a builder template the start aborts (no reasoning pod for a build).
	if err := e.p.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.kube.pods) != 0 || !strings.Contains(e.log.String(), "no builder template configured") {
		t.Fatalf("pods %d\n%s", len(e.kube.pods), e.log.String())
	}
	// A missing template is a refusal, not a passing fault (ADR-0022 §3):
	// the owner's build waits for them, and their reply tries again.
	if a, _ := e.ctl.Get(ctx, "b-1"); a.State != "blocked" || !strings.HasPrefix(a.Reason, controller.FaultReason) {
		t.Fatalf("after the refusal: %s %q", a.State, a.Reason)
	}
	e.withBuilds(t)
	if _, err := e.ctl.OwnerMessage(ctx, "b-1", "jase", []byte(`{"text":"the builder is set up; try again"}`), controller.DefaultHistoryLimits); err != nil {
		t.Fatal(err)
	}
	e.clk = e.clk.Add(time.Hour)
	if _, err := e.ctl.Tick(ctx, func(string, bool) (bool, time.Duration, string) { return true, 0, "" }); err != nil {
		t.Fatal(err)
	}
	if err := e.p.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.kube.pods) != 1 {
		t.Fatalf("pods %d", len(e.kube.pods))
	}
	for _, pod := range e.kube.pods {
		c := containers(pod, "containers")[0]
		env := envOf(c)
		if pod["metadata"].(map[string]any)["labels"].(map[string]string)[LabelProfile] != "builder" {
			t.Fatal("builder pod without its profile label")
		}
		if c["image"] != builderImg || env["FAMILIAR_WORKER_PROFILE"] != "builder" || env["FAMILIAR_FORGE_URL"] == "" || env["GOFLAGS"] != "-mod=readonly" || env["GOPROXY"] != "http://go-proxy.familiar-v3-forge.svc:8090" {
			t.Fatalf("builder container %v", c)
		}
		// X-1, X-2: npm and pip only through the same proxy, npm without
		// install scripts, the Python venv first on PATH.
		for k, want := range map[string]string{
			"NPM_CONFIG_REGISTRY":       "http://go-proxy.familiar-v3-forge.svc:8090/npm/",
			"NPM_CONFIG_IGNORE_SCRIPTS": "true",
			"NPM_CONFIG_AUDIT":          "false",
			"PIP_INDEX_URL":             "http://go-proxy.familiar-v3-forge.svc:8090/pypi/simple/",
			"PIP_TRUSTED_HOST":          "go-proxy.familiar-v3-forge.svc",
		} {
			if env[k] != want {
				t.Errorf("%s = %q, want %q", k, env[k], want)
			}
		}
		if !strings.HasPrefix(env["PATH"], "/work/venv/bin:") || !strings.Contains(env["PATH"], ":/usr/local/node/bin:") || !strings.Contains(env["PATH"], ":/usr/local/go/bin:") {
			t.Errorf("PATH %q", env["PATH"])
		}
		data := e.kube.secrets[name(pod)+"-tokens"]["data"].(map[string]string)
		raw, _ := base64.StdEncoding.DecodeString(data["broker"])
		cl, err := e.svc.Tokens.Verify(string(raw), identity.AudBroker, e.clk)
		if err != nil || cl.Template != "tmpl-builder" {
			t.Fatalf("builder token %+v %v", cl, err)
		}
	}
}

// The verifier: a fresh pod whose fetch step alone holds a fetch-only token,
// whose verify step runs exactly the owner's commands; its exit code is the
// verdict, and a failure goes back to the builder.
func TestVerifierLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.withBuilds(t)
	e.submitBuild(t, "b-1", "go vet ./...", "go test -run 'Test X' ./...")
	if err := e.p.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var worker string
	for n := range e.kube.pods {
		worker = n
	}
	fence := int64(0)
	if a, _ := e.ctl.Get(ctx, "b-1"); a.State != string(controller.Running) {
		t.Fatalf("state %s", a.State)
	}
	pods, _ := e.kube.ListPods(ctx, Selector)
	_, _ = fmtSscan(pods[0].Labels[LabelFence], &fence)
	const commit = "0123456789abcdef0123456789abcdef01234567"
	if _, err := e.ctl.SubmitCandidate(ctx, fence, commit, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.p.VerifyPass(ctx); err != nil || len(e.kube.pods) != 1 {
		t.Fatalf("verifier while the builder runs: %v %d", err, len(e.kube.pods))
	}
	_ = e.ctl.Finish(ctx, fence, controller.Verifying, "worker: done")
	_ = e.p.Pass(ctx) // reaps the ended builder
	if _, ok := e.kube.pods[worker]; ok {
		t.Fatal("builder pod outlived its execution")
	}

	e.p.AdmitVerifier = func() (bool, string) { return false, "pressure" }
	if err := e.p.VerifyPass(ctx); err != nil || len(e.kube.pods) != 0 {
		t.Fatalf("verifier started without admission: %v %d", err, len(e.kube.pods))
	}
	e.p.AdmitVerifier = nil
	if err := e.p.VerifyPass(ctx); err != nil || len(e.kube.pods) != 1 {
		t.Fatalf("verifier: %v %d", err, len(e.kube.pods))
	}
	var vname string
	var pod map[string]any
	for n, p := range e.kube.pods {
		vname, pod = n, p
	}
	init, main := containers(pod, "initContainers"), containers(pod, "containers")
	if len(init) != 1 || len(main) != 1 {
		t.Fatalf("containers %v %v", init, main)
	}
	mounts := func(c map[string]any) string {
		var s []string
		for _, m := range c["volumeMounts"].([]map[string]any) {
			s = append(s, m["name"].(string))
		}
		return strings.Join(s, ",")
	}
	if mounts(init[0]) != "work,tmp,token" || mounts(main[0]) != "work,tmp" {
		t.Fatalf("token must be in the fetch step only: %s / %s", mounts(init[0]), mounts(main[0]))
	}
	fetch := init[0]["command"].([]string)[2]
	if !strings.Contains(fetch, "/v3/git/app-a/work.git' "+commit) || !strings.Contains(fetch, `test "$(git rev-parse HEAD)" = `+commit) {
		t.Fatalf("fetch script:\n%s", fetch)
	}
	script := main[0]["command"].([]string)[2]
	if !strings.Contains(script, `sh -c 'go test -run '\''Test X'\'' ./...'`) || strings.Index(script, "go vet") > strings.Index(script, "go test") {
		t.Fatalf("verify script:\n%s", script)
	}
	sec := e.kube.secrets[vname+"-tokens"]["data"].(map[string]string)
	raw, _ := base64.StdEncoding.DecodeString(sec["token"])
	cl, err := e.svc.Tokens.Verify(string(raw), identity.AudVerify, e.clk)
	if err != nil || cl.Template != commit || cl.Assignment != "b-1" || len(sec) != 1 {
		t.Fatalf("verifier token %+v %v", cl, err)
	}
	if spec := pod["spec"].(map[string]any); spec["automountServiceAccountToken"] != false || spec["runtimeClassName"] != "kata" {
		t.Fatalf("verifier pod spec %v", spec)
	}

	// Running: nothing happens. Then it fails: evidence for the builder.
	if err := e.p.VerifyPass(ctx); err != nil || len(e.kube.pods) != 1 {
		t.Fatalf("second pass: %v %d", err, len(e.kube.pods))
	}
	one := 1
	e.kube.phase[vname] = "Failed"
	e.kube.status[vname] = PodStatus{Phase: "Failed", InitExit: map[string]int{"fetch": 0}, Exit: map[string]*int{"verify": &one}}
	e.kube.logs[vname+"/verify"] = "== [2/2] go test\n--- FAIL: TestX\n== [2/2] failed\n"
	if err := e.p.VerifyPass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.kube.pods) != 0 || len(e.kube.secrets) != 0 {
		t.Fatalf("verifier not removed: %d pods %d secrets", len(e.kube.pods), len(e.kube.secrets))
	}
	if a, _ := e.ctl.Get(ctx, "b-1"); a.State != string(controller.Queued) {
		t.Fatalf("after failure: %s", a.State)
	}
	h, _ := e.ctl.History(ctx, "b-1", 0, 10)
	if len(h) != 1 || !strings.Contains(string(h[0].Content), "FAIL: TestX") {
		t.Fatalf("evidence %v", h)
	}
	if !strings.Contains(e.log.String(), `"kind":"build.verified"`) {
		t.Fatal("verdict not audited")
	}
}

// A verifier whose fetch fails (the builder named a commit it never pushed)
// fails the candidate.
func TestVerifierFetchFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.withBuilds(t)
	e.submitBuild(t, "b-1", "go test ./...")
	_ = e.p.Pass(ctx)
	pods, _ := e.kube.ListPods(ctx, Selector)
	var fence int64
	_, _ = fmtSscan(pods[0].Labels[LabelFence], &fence)
	_, _ = e.ctl.SubmitCandidate(ctx, fence, strings.Repeat("c", 40), nil)
	_ = e.ctl.Finish(ctx, fence, controller.Verifying, "worker: done")
	_ = e.p.Pass(ctx)
	_ = e.p.VerifyPass(ctx)
	for n := range e.kube.pods {
		e.kube.phase[n] = "Failed"
		e.kube.status[n] = PodStatus{Phase: "Failed", InitExit: map[string]int{"fetch": 128}, Exit: map[string]*int{}}
	}
	_ = e.p.VerifyPass(ctx)
	b, _ := e.ctl.GetBuild(ctx, "b-1")
	if st, _ := e.ctl.VerificationOf(ctx, "b-1", controller.CandidateDigest(b.Candidate)); st != "failed" || !strings.Contains(b.VerifyDetail, "could not fetch") {
		t.Fatalf("verification %q detail %q", st, b.VerifyDetail)
	}
}

func fmtSscan(s string, v *int64) (int, error) {
	var n int64
	for _, c := range s {
		n = n*10 + int64(c-'0')
	}
	*v = n
	return 1, nil
}

// An evicted verifier is started again; the candidate isn't failed.
func TestVerifierEvictedRestarts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.withBuilds(t)
	e.submitBuild(t, "b-1", "go test ./...")
	_ = e.p.Pass(ctx)
	pods, _ := e.kube.ListPods(ctx, Selector)
	var fence int64
	_, _ = fmtSscan(pods[0].Labels[LabelFence], &fence)
	_, _ = e.ctl.SubmitCandidate(ctx, fence, strings.Repeat("c", 40), nil)
	_ = e.ctl.Finish(ctx, fence, controller.Verifying, "worker: done")
	_ = e.p.Pass(ctx)
	_ = e.p.VerifyPass(ctx)
	var first string
	for n := range e.kube.pods {
		first = n
		env := envOf(containers(e.kube.pods[n], "containers")[0])
		if env["TMPDIR"] != "/work/tmp" || env["GOTMPDIR"] != "/work/tmp" {
			t.Fatalf("temp dir not on the workspace: %v", env)
		}
		if got := tmpLimit(t, e.kube.pods[n]); got != "1Gi" {
			t.Fatal("a verifier's /tmp:", got)
		}
		killed := 137
		e.kube.phase[n] = "Failed"
		e.kube.status[n] = PodStatus{Phase: "Failed", Reason: "Evicted", InitExit: map[string]int{"fetch": 0}, Exit: map[string]*int{"verify": &killed}}
	}
	_ = e.p.VerifyPass(ctx) // records the eviction, clears the pod
	_ = e.p.VerifyPass(ctx) // starts a new verifier
	b, _ := e.ctl.GetBuild(ctx, "b-1")
	if st, _ := e.ctl.VerificationOf(ctx, "b-1", controller.CandidateDigest(b.Candidate)); st != "" {
		t.Fatalf("an eviction recorded a verdict: %q", st)
	}
	if a, _ := e.ctl.Get(ctx, "b-1"); a.State != string(controller.Verifying) {
		t.Fatalf("state %s", a.State)
	}
	if b.VerifyPod == "" || b.VerifyPod == first {
		t.Fatalf("verifier not restarted: %q (first %q)", b.VerifyPod, first)
	}
}

// Only a build of public data, and its verifier, may let the module mirror
// fetch from an origin (the proxy's open listener, reached by the label).
// Any other class gets the strict listener: a module path a build chooses
// would otherwise reach the host it names, carrying private code out.
func TestModuleFetchFollowsTheClass(t *testing.T) {
	const strict, open = "http://go-proxy.familiar-v3-forge.svc:8090", "http://go-proxy.familiar-v3-forge.svc:8091"
	for _, tc := range []struct {
		class string
		want  string
	}{{"public", open}, {"internal-shareable", strict}, {"internal-private", strict}, {"restricted", strict}} {
		t.Run(tc.class, func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			e.withBuilds(t)
			e.p.Builder.GoProxyOpen, e.p.Verifier.GoProxyOpen = open, open
			e.submitBuildClass(t, "b-1", tc.class, "go test ./...")
			if err := e.p.Pass(ctx); err != nil || len(e.kube.pods) != 1 {
				t.Fatalf("builder: %v %d", err, len(e.kube.pods))
			}
			check := func(what string, pod map[string]any, cs []map[string]any) {
				t.Helper()
				label, has := pod["metadata"].(map[string]any)["labels"].(map[string]string)[LabelModuleFetch]
				if (tc.want == open) != (has && label == "open") {
					t.Errorf("%s: module-fetch label %q (present %v)", what, label, has)
				}
				for _, c := range cs {
					if env := envOf(c); env["GOPROXY"] != tc.want || env["NPM_CONFIG_REGISTRY"] != tc.want+"/npm/" {
						t.Errorf("%s %s: GOPROXY %q, npm %q", what, c["name"], env["GOPROXY"], env["NPM_CONFIG_REGISTRY"])
					}
				}
			}
			var worker string
			for n, pod := range e.kube.pods {
				worker = n
				check("builder", pod, containers(pod, "containers"))
			}
			pods, _ := e.kube.ListPods(ctx, Selector)
			var fence int64
			_, _ = fmtSscan(pods[0].Labels[LabelFence], &fence)
			if _, err := e.ctl.SubmitCandidate(ctx, fence, "0123456789abcdef0123456789abcdef01234567", nil); err != nil {
				t.Fatal(err)
			}
			_ = e.ctl.Finish(ctx, fence, controller.Verifying, "worker: done")
			_ = e.p.Pass(ctx)
			if err := e.p.VerifyPass(ctx); err != nil || len(e.kube.pods) != 1 {
				t.Fatalf("verifier: %v %d", err, len(e.kube.pods))
			}
			for n, pod := range e.kube.pods {
				if n == worker {
					t.Fatal("builder still running")
				}
				check("verifier", pod, append(containers(pod, "initContainers"), containers(pod, "containers")...))
			}
		})
	}
}
