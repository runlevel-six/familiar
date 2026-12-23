// SPDX-License-Identifier: Apache-2.0

// Package provisioner runs admitted heavy assignments as worker pods (M1.2-S1).
//
// Starting: the controller opens an execution (a fence) and the API mints its
// two tokens; a Secret holding only those tokens and a pod built from the one
// approved template are created in the worker namespace. If the pod can't be
// created, the Secret is deleted and the start aborted (the fence ends, so
// the tokens are dead before anything could use them).
//
// Reaping: every pass, any worker-labelled pod whose fence is not live in the
// current epoch is deleted with its Secret: cancel, park, finish, lease loss,
// restore, a crash between steps, or a pod nobody should have made.
// Credentials never depend on this: tokens die with the fence (A5); deletion
// stops the process and frees the memory.
package provisioner

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/api"
	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
)

// Template is the one approved worker pod shape; deploy/base's admission
// policy pins the same shape in the cluster.
type Template struct {
	Image          string // pinned by digest
	RuntimeClass   string // kata
	ServiceAccount string // without a token
	PriorityClass  string
	MemoryRequest  string // e.g. 512Mi (OD-10)
	MemoryLimit    string
	CPURequest     string
	ControlURL     string // the control plane's worker API
	ModelGateURL   string // the v3 model gateway
	PolicyTemplate string // execution template id in the owner's policy
	TokenTTL       time.Duration
	// Mode is the worker's FAMILIAR_WORKER_MODE: normal, or a test mode
	// (synthetic, synthetic-measure) with a stand-in model.
	Mode string
	// SearchURL and FetchURL are the research brokers' v3 endpoints (the
	// worker offers search/fetch only in shareable conversations, and each
	// call is decided by the control plane).
	SearchURL, FetchURL string
	// OpsURLs are read brokers' v3 endpoints (M2.2, comma-separated): the
	// worker lists their tools; the control plane decides every call.
	OpsURLs string
	// Builder profile (M3, ADR-0014): a workspace volume and the forge
	// broker. Set only on the builder template.
	ForgeURL      string // the forge broker's push role (git over /v3/git/)
	WorkspaceSize string // the /work emptyDir's size limit, e.g. 4Gi
	GoProxy       string // the in-cluster module proxy (GOPROXY): its strict listener
	// GoProxyOpen is the proxy's open listener, which lets the module mirror
	// fetch a module from its origin: only a build of public data gets it
	// (by URL here and LabelModuleFetch for the network policy). "": every
	// build uses the strict one.
	GoProxyOpen string
}

// moduleFetch: the module proxy URL for a build of this class, and whether it
// is the open listener. Only exactly "public" opens it: a module path a build
// chooses reaches the host it names when the mirror fetches it.
func moduleFetch(strict, open, class string) (string, bool) {
	if class == "public" && open != "" {
		return open, true
	}
	return strict, false
}

// Builder reports whether this is the builder profile.
func (t Template) Builder() bool { return t.ForgeURL != "" }

var digestImage = regexp.MustCompile(`^[a-z0-9.\-/:]+@sha256:[0-9a-f]{64}$`)

func (t Template) mode() string {
	if t.Mode == "" {
		return "normal"
	}
	return t.Mode
}

func (t Template) Validate() error {
	switch t.mode() {
	case "normal", "synthetic", "synthetic-measure":
	default:
		return errors.New("worker mode must be normal, synthetic or synthetic-measure")
	}
	switch {
	case !digestImage.MatchString(t.Image):
		return errors.New("worker image must be pinned by digest")
	case t.RuntimeClass == "" || t.ServiceAccount == "" || t.MemoryRequest == "" || t.MemoryLimit == "":
		return errors.New("worker template incomplete")
	case t.ControlURL == "" || t.PolicyTemplate == "":
		return errors.New("worker template needs the control URL and policy template")
	case t.TokenTTL <= 0 || t.TokenTTL > 12*time.Hour:
		return errors.New("token TTL must be in (0, 12h]")
	case t.Builder() && (t.WorkspaceSize == "" || t.GoProxy == ""):
		return errors.New("builder template needs a workspace size and the module proxy")
	}
	return nil
}

const (
	LabelRole       = "familiar/v3-role"
	LabelFence      = "familiar/fence"
	LabelEpoch      = "familiar/epoch"
	LabelAssignment = "familiar/assignment"
	LabelProfile    = "familiar/profile"
	// LabelModuleFetch "open": a build of public data, which the network
	// policy lets reach the module proxy's open listener.
	LabelModuleFetch = "familiar/module-fetch"
	Selector         = LabelRole + "=worker"
	TokensDir        = "/run/familiar"
)

type Provisioner struct {
	Svc   *api.Service
	Ctl   *controller.Controller
	Kube  Kube
	T     Template
	Audit *audit.Emitter
	// Builder is the template build assignments start from (M3); nil: a
	// build can't start (its start aborts, and it backs off).
	Builder *Template
	// Verifier runs the owner's commands on a build's candidate (M3); nil:
	// candidates wait.
	Verifier *VerifierTemplate
	// AdmitVerifier: whether a verifier may start now (the same resource
	// admission as heavy work). nil admits.
	AdmitVerifier func() (bool, string)
	// NewName returns a fresh pod name (tests make it predictable).
	NewName func() string
}

func newName() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "w-" + hex.EncodeToString(b)
}

func secretName(pod string) string { return pod + "-tokens" }

// Pass reaps dead workers, then starts admitted heavy assignments.
func (p *Provisioner) Pass(ctx context.Context) error {
	if err := p.Reap(ctx); err != nil {
		return err
	}
	as, err := p.Ctl.List(ctx, string(controller.Admitted), 100)
	if err != nil {
		return err
	}
	for _, a := range as {
		if !a.Heavy {
			continue
		}
		if err := p.start(ctx, a.ID); err != nil && !errors.Is(err, controller.ErrTransition) {
			return err
		}
	}
	return nil
}

func (p *Provisioner) start(ctx context.Context, id string) error {
	name := newName()
	if p.NewName != nil {
		name = p.NewName()
	}
	t, isBuild := p.T, false
	if _, err := p.Ctl.GetBuild(ctx, id); err == nil {
		isBuild = true
		if p.Builder != nil {
			t = *p.Builder
		}
	} else if !errors.Is(err, controller.ErrNotBuild) {
		return err
	}
	toks, fence, err := p.Svc.StartExecution(ctx, id, name, t.PolicyTemplate, t.TokenTTL)
	if err != nil {
		return err
	}
	epoch, err := p.Ctl.Epoch(ctx)
	if err != nil {
		return err
	}
	labels := map[string]string{
		"app.kubernetes.io/name": "familiar-worker", "app.kubernetes.io/part-of": "familiar",
		LabelRole: "worker", LabelFence: strconv.FormatInt(fence, 10), LabelEpoch: strconv.FormatInt(epoch, 10), LabelAssignment: id,
	}
	if t.Builder() {
		// Network and admission policies tell builders apart by this label.
		labels[LabelProfile] = "builder"
		a, err := p.Ctl.Get(ctx, id)
		if err != nil {
			return err
		}
		var open bool
		if t.GoProxy, open = moduleFetch(t.GoProxy, t.GoProxyOpen, a.ContextClass); open {
			labels[LabelModuleFetch] = "open"
		}
	}
	abort := func(reason string, cause error) error {
		_ = p.Kube.Delete(ctx, "secrets", secretName(name))
		if err := p.Ctl.StartAborted(ctx, fence, reason); err != nil && !errors.Is(err, controller.ErrFenced) {
			return err
		}
		p.Audit.Emit(audit.Event{Kind: "worker.start_failed", Actor: "control-plane", Assignment: id, Execution: fence, Reason: reason})
		return nil
	}
	sec := map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{"name": secretName(name), "labels": labels},
		"data": map[string]string{
			"worker": base64.StdEncoding.EncodeToString([]byte(toks.Worker)),
			"broker": base64.StdEncoding.EncodeToString([]byte(toks.Broker)),
		},
	}
	if isBuild && p.Builder == nil {
		return abort("no builder template configured", nil)
	}
	if err := p.Kube.CreateSecret(ctx, sec); err != nil {
		return abort("token secret: "+err.Error(), err)
	}
	if err := p.Kube.CreatePod(ctx, t.Pod(name, labels)); err != nil {
		return abort("pod: "+err.Error(), err)
	}
	p.Audit.Emit(audit.Event{Kind: "worker.started", Actor: "control-plane", Assignment: id, Execution: fence, Resource: "pod:" + name})
	return nil
}

// buildTmpSize bounds /tmp in builds and their verifiers. TMPDIR points at
// the workspace, but a command can name /tmp itself: a build that compiled a
// binary there passed 64Mi and its pod was evicted (2026-12-23). On disk.
const buildTmpSize = "1Gi"

// Pod is the approved worker pod: nothing in it comes from the assignment
// except labels the control plane computed.
func (t Template) Pod(name string, labels map[string]string) map[string]any {
	env := []map[string]string{
		{"name": "FAMILIAR_CONTROL_URL", "value": t.ControlURL},
		{"name": "FAMILIAR_MODEL_GATE_URL", "value": t.ModelGateURL},
		{"name": "FAMILIAR_TOKENS_DIR", "value": TokensDir},
		{"name": "FAMILIAR_WORKER_MODE", "value": t.mode()},
		{"name": "FAMILIAR_SEARCH_URL", "value": t.SearchURL},
		{"name": "FAMILIAR_FETCH_URL", "value": t.FetchURL},
		{"name": "FAMILIAR_OPS_URLS", "value": t.OpsURLs},
	}
	mounts := []map[string]any{
		{"name": "tokens", "mountPath": TokensDir, "readOnly": true},
		{"name": "tmp", "mountPath": "/tmp"},
	}
	tmpSize := "64Mi"
	if t.Builder() {
		tmpSize = buildTmpSize
	}
	volumes := []map[string]any{
		{"name": "tokens", "secret": map[string]any{"secretName": secretName(name), "defaultMode": 0o440}},
		{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": tmpSize}},
	}
	if t.Builder() {
		// The repository workspace and the toolchain's caches: writable,
		// bounded, gone with the pod (checkpoints go to the control plane).
		env = append(env, toolchainEnv(t.GoProxy)...)
		env = append(env, map[string]string{"name": "FAMILIAR_WORKER_PROFILE", "value": "builder"},
			map[string]string{"name": "FAMILIAR_FORGE_URL", "value": t.ForgeURL})
		mounts = append(mounts, map[string]any{"name": "work", "mountPath": WorkDir})
		volumes = append(volumes, map[string]any{"name": "work", "emptyDir": map[string]any{"sizeLimit": t.WorkspaceSize}})
	}
	return map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": name, "labels": labels},
		"spec": map[string]any{
			"runtimeClassName":              t.RuntimeClass,
			"serviceAccountName":            t.ServiceAccount,
			"automountServiceAccountToken":  false,
			"enableServiceLinks":            false,
			"restartPolicy":                 "Never",
			"priorityClassName":             t.PriorityClass,
			"activeDeadlineSeconds":         int64(t.TokenTTL / time.Second),
			"terminationGracePeriodSeconds": 10,
			"dnsConfig":                     map[string]any{"options": []map[string]string{{"name": "ndots", "value": "1"}}},
			"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
				"seccompProfile": map[string]string{"type": "RuntimeDefault"}},
			"containers": []map[string]any{{
				"name": "worker", "image": t.Image, "env": env,
				"securityContext": map[string]any{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
					"capabilities": map[string]any{"drop": []string{"ALL"}}},
				"resources": map[string]any{
					"requests": map[string]string{"memory": t.MemoryRequest, "cpu": t.CPURequest},
					"limits":   map[string]string{"memory": t.MemoryLimit},
				},
				"volumeMounts": mounts,
			}},
			"volumes": volumes,
		},
	}
}

// Reap deletes every worker pod (and its Secret) whose fence is not live in
// the current epoch for the assignment its labels name.
func (p *Provisioner) Reap(ctx context.Context) error {
	pods, err := p.Kube.ListPods(ctx, Selector)
	if err != nil {
		return err
	}
	epoch, err := p.Ctl.Epoch(ctx)
	if err != nil {
		return err
	}
	for _, pod := range pods {
		if pod.Labels[LabelRole] != "worker" { // the selector says so too; verifiers have their own pass
			continue
		}
		why := p.deadReason(ctx, pod, epoch)
		if why == "" {
			continue
		}
		p.kill(ctx, pod.Name)
		p.Audit.Emit(audit.Event{Kind: "worker.reaped", Actor: "control-plane", Assignment: pod.Labels[LabelAssignment], Resource: "pod:" + pod.Name, Reason: why})
	}
	return nil
}

func (p *Provisioner) deadReason(ctx context.Context, pod PodRef, epoch int64) string {
	fence, err := strconv.ParseInt(pod.Labels[LabelFence], 10, 64)
	if err != nil {
		return "no fence label"
	}
	if pod.Labels[LabelEpoch] != strconv.FormatInt(epoch, 10) {
		return "earlier epoch"
	}
	id, err := p.Ctl.Live(ctx, fence)
	switch {
	case errors.Is(err, controller.ErrFenced):
		return "execution not live"
	case err != nil:
		return "" // can't tell: try again next pass
	case id != pod.Labels[LabelAssignment]:
		return "labels name another assignment"
	case pod.Phase == "Succeeded" || pod.Phase == "Failed":
		return "pod ended while its execution was live" // the lease expires; Tick retries or fails it
	}
	return ""
}

// Kill deletes the named workers now (holders from cancel, suspend, Tick's
// lease expiry, restore recovery). Unknown names are ignored.
func (p *Provisioner) Kill(ctx context.Context, holders []string) {
	for _, h := range holders {
		if strings.HasPrefix(h, "w-") {
			p.kill(ctx, h)
		}
	}
}

func (p *Provisioner) kill(ctx context.Context, name string) {
	if err := p.Kube.Delete(ctx, "pods", name); err != nil && !errors.Is(err, ErrNotFound) {
		p.Audit.Emit(audit.Event{Kind: "worker.delete_failed", Actor: "control-plane", Resource: "pod:" + name, Reason: err.Error()})
	}
	if err := p.Kube.Delete(ctx, "secrets", secretName(name)); err != nil && !errors.Is(err, ErrNotFound) {
		p.Audit.Emit(audit.Event{Kind: "worker.delete_failed", Actor: "control-plane", Resource: "secret:" + secretName(name), Reason: err.Error()})
	}
}

// Describe is for logs.
func (t Template) Describe() string {
	return fmt.Sprintf("image=%s runtime=%s memory=%s/%s mode=%s policy=%s builder=%v", t.Image, t.RuntimeClass, t.MemoryRequest, t.MemoryLimit, t.mode(), t.PolicyTemplate, t.Builder())
}
