// SPDX-License-Identifier: Apache-2.0

package provisioner

// Verification (M3, ADR-0014 B12): a build's candidate commit is checked
// in a fresh pod the builder never touched, by the owner's commands.
//
//   - A fetch step (init container) holds the pod's only credential, a
//     verifier token good for fetching that one candidate; it checks out the
//     exact commit. The token is mounted into that step alone.
//   - The verify step runs the owner's commands, one after another, with no
//     credential at all. The candidate's code (its tests, its build scripts)
//     runs here and is assumed hostile: it can make its own commands pass or
//     fail, which is why the commands, the criteria, and the reading of the
//     result are the owner's and the control plane's, never the builder's.
//   - The verdict is the step's exit code as Kubernetes reports it; the
//     output's tail goes back to the builder as untrusted evidence.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/api"
	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
)

const (
	WorkDir          = "/work"
	VerifierSelector = LabelRole + "=verifier"
	verifyTokenDir   = "/run/familiar-verify"
	// maxDetail bounds the output tail kept as evidence.
	maxDetail = 8 << 10
)

// toolchainEnv keeps the Go toolchain inside the workspace: caches on the
// emptyDir, no toolchain downloads, modules only as go.sum pins them, and
// only through the in-cluster module proxy (go-proxy; owner, 2026-12-13),
// with every module still checked against the checksum database.
//
// npm and pip (X-1, X-2; ADR-0019) use the same proxy, which serves them
// only when its ECOSYSTEMS enable them. npm runs no install scripts unless
// a command asks for them, and never audits or calls home; npm checks each
// tarball against the lockfile, pip each file against the index's hash.
func toolchainEnv(goProxy string) []map[string]string {
	base := strings.TrimRight(goProxy, "/")
	host := base
	if u, err := url.Parse(base); err == nil {
		host = u.Hostname()
	}
	return []map[string]string{
		{"name": "HOME", "value": WorkDir + "/home"},
		// The Python toolchain's venv first: once made, its python and pip
		// are the ones commands find.
		{"name": "PATH", "value": api.PythonVenv + "/bin:/usr/local/go/bin:/usr/local/node/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
		{"name": "NPM_CONFIG_REGISTRY", "value": base + "/npm/"},
		{"name": "NPM_CONFIG_CACHE", "value": WorkDir + "/cache/npm"},
		{"name": "NPM_CONFIG_IGNORE_SCRIPTS", "value": "true"},
		{"name": "NPM_CONFIG_AUDIT", "value": "false"},
		{"name": "NPM_CONFIG_FUND", "value": "false"},
		{"name": "NPM_CONFIG_UPDATE_NOTIFIER", "value": "false"},
		{"name": "PIP_INDEX_URL", "value": base + "/pypi/simple/"},
		{"name": "PIP_TRUSTED_HOST", "value": host},
		{"name": "PIP_CACHE_DIR", "value": WorkDir + "/cache/pip"},
		{"name": "PIP_DISABLE_PIP_VERSION_CHECK", "value": "1"},
		{"name": "GOPATH", "value": WorkDir + "/go"},
		{"name": "GOCACHE", "value": WorkDir + "/cache/go-build"},
		{"name": "GOMODCACHE", "value": WorkDir + "/go/pkg/mod"},
		// Temporary files (go test's binaries among them) on the workspace
		// volume: /tmp is a small emptyDir, and filling it gets the pod evicted.
		{"name": "TMPDIR", "value": WorkDir + "/tmp"},
		{"name": "GOTMPDIR", "value": WorkDir + "/tmp"},
		{"name": "GOTOOLCHAIN", "value": "local"},
		{"name": "GOFLAGS", "value": "-mod=readonly"},
		{"name": "GOPROXY", "value": goProxy},
		{"name": "GOSUMDB", "value": "sum.golang.org"},
		{"name": "GIT_TERMINAL_PROMPT", "value": "0"},
	}
}

// VerifierTemplate is the one approved verifier pod shape.
type VerifierTemplate struct {
	Image          string // the builder image (toolchain and git), by digest
	RuntimeClass   string
	ServiceAccount string
	PriorityClass  string
	MemoryRequest  string
	MemoryLimit    string
	CPURequest     string
	ForgeURL       string        // the forge broker's push role (fetch only, for a verifier)
	Deadline       time.Duration // the whole pod; also the verifier token's life
	WorkspaceSize  string
	GoProxy        string // the in-cluster module proxy: its strict listener
	GoProxyOpen    string // its open listener, for builds of public data only (Template.GoProxyOpen)
}

func (v VerifierTemplate) Validate() error {
	switch {
	case !digestImage.MatchString(v.Image):
		return errors.New("verifier image must be pinned by digest")
	case v.RuntimeClass == "" || v.ServiceAccount == "" || v.MemoryRequest == "" || v.MemoryLimit == "" || v.WorkspaceSize == "":
		return errors.New("verifier template incomplete")
	case !strings.HasPrefix(v.ForgeURL, "http://") && !strings.HasPrefix(v.ForgeURL, "https://"):
		return errors.New("verifier needs the forge broker URL")
	case !strings.HasPrefix(v.GoProxy, "http://") && !strings.HasPrefix(v.GoProxy, "https://"):
		return errors.New("verifier needs the module proxy URL")
	case v.Deadline < time.Minute || v.Deadline > 2*time.Hour:
		return errors.New("verifier deadline must be in [1m, 2h]")
	}
	return nil
}

var (
	repoIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)
	commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func verifierName(b controller.Build) string {
	// Unique per candidate; the assignment id is in the labels.
	return "v-" + b.Candidate[:12] + "-" + newName()[2:8]
}

// fetchScript checks out exactly the candidate. Every value in it was
// validated by the control plane (repo id, commit) or is configuration.
func fetchScript(forgeURL string, b controller.Build) (string, error) {
	if !repoIDRe.MatchString(b.Repo) || !commitRe.MatchString(b.Candidate) {
		return "", errors.New("build: invalid repo or candidate")
	}
	remote := strings.TrimRight(forgeURL, "/") + "/v3/git/" + b.Repo + "/work.git"
	return `set -eu
tok=$(cat ` + verifyTokenDir + `/token)
auth=$(printf 'verifier:%s' "$tok" | base64 | tr -d '\n')
mkdir -p ` + WorkDir + `/src ` + WorkDir + `/home ` + WorkDir + `/tmp
cd ` + WorkDir + `/src
git init -q
git -c http.extraHeader="Authorization: Basic $auth" fetch -q --depth=1 '` + remote + `' ` + b.Candidate + `
git checkout -q --detach FETCH_HEAD
test "$(git rev-parse HEAD)" = ` + b.Candidate + `
`, nil
}

// verifyScript runs the owner's commands in order; the first failure ends
// it with that command's status. Each command is quoted as one argument to
// sh -c, so it is exactly the owner's text.
func verifyScript(cmds []string) string {
	var sb strings.Builder
	sb.WriteString("set -u\ncd " + WorkDir + "/src\n")
	for i, c := range cmds {
		q := "'" + strings.ReplaceAll(c, "'", `'\''`) + "'"
		fmt.Fprintf(&sb, "echo %s\nsh -c %s || { s=$?; echo %s; exit $s; }\n",
			shellQuote(fmt.Sprintf("== [%d/%d] %s", i+1, len(cmds), c)), q,
			shellQuote(fmt.Sprintf("== [%d/%d] failed", i+1, len(cmds))))
	}
	sb.WriteString("echo '== all verification commands passed'\n")
	return sb.String()
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (v VerifierTemplate) pod(name string, b controller.Build, labels map[string]string) (map[string]any, error) {
	fetch, err := fetchScript(v.ForgeURL, b)
	if err != nil {
		return nil, err
	}
	sc := map[string]any{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "capabilities": map[string]any{"drop": []string{"ALL"}}}
	res := map[string]any{
		"requests": map[string]string{"memory": v.MemoryRequest, "cpu": v.CPURequest},
		"limits":   map[string]string{"memory": v.MemoryLimit},
	}
	work := map[string]any{"name": "work", "mountPath": WorkDir}
	tmp := map[string]any{"name": "tmp", "mountPath": "/tmp"}
	return map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": name, "labels": labels},
		"spec": map[string]any{
			"runtimeClassName":              v.RuntimeClass,
			"serviceAccountName":            v.ServiceAccount,
			"automountServiceAccountToken":  false,
			"enableServiceLinks":            false,
			"restartPolicy":                 "Never",
			"priorityClassName":             v.PriorityClass,
			"activeDeadlineSeconds":         int64(v.Deadline / time.Second),
			"terminationGracePeriodSeconds": 5,
			"dnsConfig":                     map[string]any{"options": []map[string]string{{"name": "ndots", "value": "1"}}},
			"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
				"seccompProfile": map[string]string{"type": "RuntimeDefault"}},
			"initContainers": []map[string]any{{
				"name": "fetch", "image": v.Image, "command": []string{"sh", "-c", fetch}, "env": toolchainEnv(v.GoProxy),
				"securityContext": sc, "resources": res,
				"volumeMounts": []map[string]any{work, tmp, {"name": "token", "mountPath": verifyTokenDir, "readOnly": true}},
			}},
			"containers": []map[string]any{{
				"name": "verify", "image": v.Image, "command": []string{"sh", "-c", verifyScript(b.Verify)}, "env": toolchainEnv(v.GoProxy),
				"securityContext": sc, "resources": res,
				"volumeMounts": []map[string]any{work, tmp},
			}},
			"volumes": []map[string]any{
				{"name": "token", "secret": map[string]any{"secretName": secretName(name), "defaultMode": 0o440}},
				{"name": "work", "emptyDir": map[string]any{"sizeLimit": v.WorkspaceSize}},
				{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": buildTmpSize}},
			},
		},
	}, nil
}

// VerifyPass starts verifiers for candidates waiting for one, records the
// verdicts of finished ones, removes verifiers whose candidate is no longer
// under verification, and opens pull requests for passed candidates.
func (p *Provisioner) VerifyPass(ctx context.Context) error {
	if p.Verifier == nil {
		return nil
	}
	builds, err := p.Ctl.BuildsToVerify(ctx)
	if err != nil {
		return err
	}
	pods, err := p.Kube.ListPods(ctx, VerifierSelector)
	if err != nil {
		return err
	}
	byName := map[string]PodRef{}
	for _, pod := range pods {
		if pod.Labels[LabelRole] == "verifier" { // never touch anything else
			byName[pod.Name] = pod
		}
	}
	wanted := map[string]bool{}
	for _, b := range builds {
		if b.VerifyPod == "" {
			if err := p.startVerifier(ctx, b); err != nil {
				return err
			}
			continue
		}
		wanted[b.VerifyPod] = true
		pod, ok := byName[b.VerifyPod]
		if !ok {
			// Gone (evicted, deleted): start again.
			p.Audit.Emit(audit.Event{Kind: "verifier.lost", Actor: "control-plane", Assignment: b.Assignment, Resource: "pod:" + b.VerifyPod})
			if err := p.Ctl.SetVerifyPod(ctx, b.Assignment, b.Candidate, ""); err != nil {
				return err
			}
			continue
		}
		if pod.Phase != "Succeeded" && pod.Phase != "Failed" {
			continue
		}
		if err := p.verdict(ctx, b, pod); err != nil {
			return err
		}
		delete(wanted, b.VerifyPod)
	}
	for name := range byName {
		if !wanted[name] {
			p.kill(ctx, name)
		}
	}
	return nil
}

func (p *Provisioner) startVerifier(ctx context.Context, b controller.Build) error {
	if p.AdmitVerifier != nil {
		if ok, _ := p.AdmitVerifier(); !ok {
			return nil // next pass
		}
	}
	a, err := p.Ctl.Get(ctx, b.Assignment)
	if err != nil {
		return err
	}
	name := verifierName(b)
	tok, err := p.Svc.VerifyToken(ctx, b, a.Project, p.Verifier.Deadline+5*time.Minute)
	if err != nil {
		return err
	}
	labels := map[string]string{
		"app.kubernetes.io/name": "familiar-verifier", "app.kubernetes.io/part-of": "familiar",
		LabelRole: "verifier", LabelAssignment: b.Assignment, "familiar/candidate": b.Candidate,
	}
	// The candidate's tests run here: the same module rule as its builder.
	v := *p.Verifier
	var open bool
	if v.GoProxy, open = moduleFetch(v.GoProxy, v.GoProxyOpen, a.ContextClass); open {
		labels[LabelModuleFetch] = "open"
	}
	pod, err := v.pod(name, b, labels)
	if err != nil {
		return p.Ctl.VerifyDone(ctx, b.Assignment, b.Candidate, false, "the candidate could not be verified: "+err.Error(), "control-plane")
	}
	sec := map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{"name": secretName(name), "labels": labels},
		"data":     map[string]string{"token": base64.StdEncoding.EncodeToString([]byte(tok))},
	}
	if err := p.Kube.CreateSecret(ctx, sec); err != nil {
		p.Audit.Emit(audit.Event{Kind: "verifier.start_failed", Actor: "control-plane", Assignment: b.Assignment, Reason: "secret: " + err.Error()})
		return nil
	}
	if err := p.Kube.CreatePod(ctx, pod); err != nil {
		_ = p.Kube.Delete(ctx, "secrets", secretName(name))
		p.Audit.Emit(audit.Event{Kind: "verifier.start_failed", Actor: "control-plane", Assignment: b.Assignment, Reason: "pod: " + err.Error()})
		return nil
	}
	if err := p.Ctl.SetVerifyPod(ctx, b.Assignment, b.Candidate, name); err != nil {
		return err
	}
	p.Audit.Emit(audit.Event{Kind: "verifier.started", Actor: "control-plane", Assignment: b.Assignment, Resource: "pod:" + name, Outcome: "git:" + b.Candidate})
	return nil
}

// verdict reads the verify step's exit code and output, records them, and
// removes the pod.
func (p *Provisioner) verdict(ctx context.Context, b controller.Build, pod PodRef) error {
	st, err := p.Kube.PodStatus(ctx, pod.Name)
	if err != nil {
		return err
	}
	if st.Reason == "Evicted" {
		// The node took the pod back (resources): that says nothing about
		// the candidate. Start the verifier again.
		p.Audit.Emit(audit.Event{Kind: "verifier.evicted", Actor: "control-plane", Assignment: b.Assignment, Resource: "pod:" + pod.Name})
		p.kill(ctx, pod.Name)
		return p.Ctl.SetVerifyPod(ctx, b.Assignment, b.Candidate, "")
	}
	passed := false
	var detail string
	switch {
	case st.InitExit["fetch"] != 0:
		detail = "the verifier could not fetch the candidate commit (was it pushed to the build's branch?)"
	case st.Exit["verify"] == nil:
		detail = "the verifier ended before finishing (" + st.Reason + ")"
	default:
		passed = *st.Exit["verify"] == 0
		logs, err := p.Kube.Logs(ctx, pod.Name, "verify", maxDetail)
		if err != nil {
			logs = "(output unavailable: " + err.Error() + ")"
		}
		detail = tail(logs, maxDetail)
	}
	if err := p.Ctl.VerifyDone(ctx, b.Assignment, b.Candidate, passed, detail, "verifier:"+pod.Name); err != nil {
		return err
	}
	outcome := "failed"
	if passed {
		outcome = "passed"
	}
	p.Audit.Emit(audit.Event{Kind: "build.verified", Actor: "verifier:" + pod.Name, Assignment: b.Assignment, Resource: "git:" + b.Candidate, Outcome: outcome})
	p.kill(ctx, pod.Name)
	return nil
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}
