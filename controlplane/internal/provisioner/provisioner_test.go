// SPDX-License-Identifier: Apache-2.0

package provisioner

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/api"
	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/identity"
	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
)

type fakeKube struct {
	mu      sync.Mutex
	secrets map[string]map[string]any
	pods    map[string]map[string]any
	extra   []PodRef // pods someone else made
	phase   map[string]string
	status  map[string]PodStatus
	logs    map[string]string
	failPod bool
	deleted []string
}

func (f *fakeKube) PodStatus(_ context.Context, n string) (PodStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.status[n]
	if !ok {
		return st, ErrNotFound
	}
	return st, nil
}

func (f *fakeKube) Logs(_ context.Context, pod, container string, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logs[pod+"/"+container], nil
}

func newFake() *fakeKube {
	return &fakeKube{secrets: map[string]map[string]any{}, pods: map[string]map[string]any{}, phase: map[string]string{},
		status: map[string]PodStatus{}, logs: map[string]string{}}
}

func name(o map[string]any) string { return o["metadata"].(map[string]any)["name"].(string) }

func (f *fakeKube) CreateSecret(_ context.Context, o map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secrets[name(o)] = o
	return nil
}
func (f *fakeKube) CreatePod(_ context.Context, o map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPod {
		return errors.New("admission webhook denied")
	}
	f.pods[name(o)] = o
	return nil
}
func (f *fakeKube) Delete(_ context.Context, kind, n string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, kind+"/"+n)
	m := f.pods
	if kind == "secrets" {
		m = f.secrets
	}
	if _, ok := m[n]; !ok {
		for i, p := range f.extra {
			if kind == "pods" && p.Name == n {
				f.extra = append(f.extra[:i], f.extra[i+1:]...)
				return nil
			}
		}
		return ErrNotFound
	}
	delete(m, n)
	return nil
}
func (f *fakeKube) ListPods(context.Context, string) ([]PodRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []PodRef
	for n, p := range f.pods {
		l := map[string]string{}
		for k, v := range p["metadata"].(map[string]any)["labels"].(map[string]string) {
			l[k] = v
		}
		out = append(out, PodRef{Name: n, Labels: l, Phase: f.phase[n]})
	}
	return append(out, f.extra...), nil
}

type env struct {
	p    *Provisioner
	kube *fakeKube
	ctl  *controller.Controller
	svc  *api.Service
	log  *bytes.Buffer
	clk  time.Time
}

const img = "ghcr.io/runlevel-six/familiar-worker@sha256:" + "aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11"

func tmpl() Template {
	return Template{Image: img, RuntimeClass: "kata", ServiceAccount: "familiar-worker", PriorityClass: "familiar-low",
		MemoryRequest: "512Mi", MemoryLimit: "512Mi", CPURequest: "100m",
		ControlURL: "http://familiar-control-worker.familiar-v3.svc:8082", ModelGateURL: "http://model-gate.familiar-v3.svc:8080",
		PolicyTemplate: "tmpl-reasoning", TokenTTL: 2 * time.Hour}
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctl, err := controller.Open(filepath.Join(t.TempDir(), "c.db"), controller.Config{MaxHeavyRunning: 5})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ctl.Close() })
	doc, _ := os.ReadFile("../policy/testdata/v3-policy.json")
	pe := policy.NewEngine(pred.New(), policy.FailClosed)
	if err := pe.Load(doc); err != nil {
		t.Fatal(err)
	}
	sig, _ := identity.NewSigner([]byte(strings.Repeat("k", 32)))
	e := &env{kube: newFake(), ctl: ctl, log: &bytes.Buffer{}, clk: time.Now()}
	ctl.Now = func() time.Time { return e.clk }
	e.svc = &api.Service{Ctl: ctl, Policy: pe, Tokens: sig, Audit: audit.New(e.log), Owner: "o", Origin: "https://x",
		CSRFKey: []byte(strings.Repeat("c", 32)), Now: func() time.Time { return e.clk }}
	n := 0
	e.p = &Provisioner{Svc: e.svc, Ctl: ctl, Kube: e.kube, T: tmpl(), Audit: e.svc.Audit,
		NewName: func() string { n++; return fmt.Sprintf("w-%06d", n) }}
	return e
}

func (e *env) submit(t *testing.T, id string, light bool) {
	t.Helper()
	if err := e.ctl.Submit(context.Background(), controller.Spec{ID: id, Origin: "owner:o", Project: "app-a", MaxAttempts: 3,
		Deadline: 24 * time.Hour, BudgetUSD: 1, Light: light, ContextClass: "internal-private"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ctl.Tick(context.Background(), func(string, bool) (bool, time.Duration, string) { return true, 0, "" }); err != nil {
		t.Fatal(err)
	}
}

func TestStartsOnlyApprovedPods(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.submit(t, "heavy-1", false)
	e.submit(t, "light-1", true)
	if err := e.p.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.kube.pods) != 1 || len(e.kube.secrets) != 1 {
		t.Fatalf("pods %d secrets %d (light work gets no pod)", len(e.kube.pods), len(e.kube.secrets))
	}
	pod := e.kube.pods["w-000001"]
	spec := pod["spec"].(map[string]any)
	c := spec["containers"].([]map[string]any)[0]
	labels := pod["metadata"].(map[string]any)["labels"].(map[string]string)
	vols := spec["volumes"].([]map[string]any)
	if spec["runtimeClassName"] != "kata" || spec["automountServiceAccountToken"] != false || c["image"] != img ||
		labels[LabelAssignment] != "heavy-1" || labels[LabelEpoch] != "1" || labels[LabelRole] != "worker" ||
		vols[0]["secret"].(map[string]any)["secretName"] != "w-000001-tokens" || len(vols) != 2 {
		t.Fatalf("pod: %v", pod)
	}
	// The Secret holds exactly this execution's two tokens, each for its audience.
	data := e.kube.secrets["w-000001-tokens"]["data"].(map[string]string)
	if len(data) != 2 {
		t.Fatalf("secret keys %v", data)
	}
	for key, aud := range map[string]string{"worker": identity.AudControl, "broker": identity.AudBroker} {
		raw, _ := base64.StdEncoding.DecodeString(data[key])
		cl, err := e.svc.Tokens.Verify(string(raw), aud, e.clk)
		if err != nil || cl.Assignment != "heavy-1" || labels[LabelFence] != fmt.Sprint(cl.Fence) {
			t.Fatalf("%s token: %+v %v", key, cl, err)
		}
	}
	if a, _ := e.ctl.Get(ctx, "heavy-1"); a.State != "running" {
		t.Fatalf("state %s", a.State)
	}
	// A second pass starts nothing new.
	_ = e.p.Pass(ctx)
	if len(e.kube.pods) != 1 {
		t.Fatal("started twice")
	}
}

func TestPodCreationFailureAborts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.kube.failPod = true
	e.submit(t, "heavy-1", false)
	if err := e.p.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.kube.secrets) != 0 {
		t.Fatal("token secret left behind")
	}
	a, _ := e.ctl.Get(ctx, "heavy-1")
	if a.State != "queued" {
		t.Fatalf("state %s", a.State)
	}
	if !strings.Contains(e.log.String(), `"kind":"worker.start_failed"`) {
		t.Fatal("not audited")
	}
}

func TestReap(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.submit(t, "a1", false)
	e.submit(t, "a2", false)
	e.submit(t, "a3", false)
	_ = e.p.Pass(ctx)
	if len(e.kube.pods) != 3 {
		t.Fatalf("%d pods", len(e.kube.pods))
	}
	// Someone else's pods carrying worker labels: no fence, a forged fence of
	// a live execution but another assignment, an old epoch.
	live := e.kube.pods["w-000002"]["metadata"].(map[string]any)["labels"].(map[string]string)[LabelFence]
	e.kube.extra = []PodRef{
		{Name: "intruder-1", Labels: map[string]string{LabelRole: "worker"}},
		{Name: "intruder-2", Labels: map[string]string{LabelRole: "worker", LabelFence: live, LabelEpoch: "1", LabelAssignment: "a9"}},
		{Name: "intruder-3", Labels: map[string]string{LabelRole: "worker", LabelFence: live, LabelEpoch: "0", LabelAssignment: "a2"}},
	}
	// a1 cancelled; a3's pod exits while its execution is live.
	if _, err := e.ctl.Cancel(ctx, "a1", "owner"); err != nil {
		t.Fatal(err)
	}
	e.kube.phase["w-000003"] = "Failed"
	if err := e.p.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.kube.pods["w-000002"]; !ok || len(e.kube.pods) != 1 || len(e.kube.extra) != 0 {
		t.Fatalf("left: %v extra %v", e.kube.pods, e.kube.extra)
	}
	if _, ok := e.kube.secrets["w-000001-tokens"]; ok {
		t.Fatal("cancelled worker's secret left")
	}
	// Lease loss: no heartbeat for longer than the lease.
	e.clk = e.clk.Add(3 * time.Minute)
	_ = e.p.Reap(ctx)
	if len(e.kube.pods) != 0 || len(e.kube.secrets) != 0 {
		t.Fatalf("after lease loss: %v %v", e.kube.pods, e.kube.secrets)
	}
	if n := strings.Count(e.log.String(), `"kind":"worker.reaped"`); n != 6 {
		t.Fatalf("%d reap events", n)
	}
}

func TestKillAndTemplate(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.submit(t, "a1", false)
	_ = e.p.Pass(ctx)
	e.p.Kill(ctx, []string{"w-000001", "sandbox-from-elsewhere"})
	if len(e.kube.pods) != 0 || len(e.kube.secrets) != 0 {
		t.Fatal("kill left objects")
	}
	for _, d := range e.kube.deleted {
		if strings.Contains(d, "sandbox-from-elsewhere") {
			t.Fatal("deleted a non-worker name")
		}
	}
	bad := tmpl()
	bad.Image = "ghcr.io/runlevel-six/familiar-worker:latest"
	if bad.Validate() == nil {
		t.Fatal("tag-only image accepted")
	}
	bad = tmpl()
	bad.Mode = "debug-shell"
	if bad.Validate() == nil {
		t.Fatal("unknown worker mode accepted")
	}
	bad = tmpl()
	bad.TokenTTL = 24 * time.Hour
	if bad.Validate() == nil {
		t.Fatal("token TTL over 12h accepted")
	}
	if tmpl().Validate() != nil {
		t.Fatal("good template refused")
	}
}
