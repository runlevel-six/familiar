// SPDX-License-Identifier: Apache-2.0

package history

import (
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/rightsize"
)

func prop(workload, container string, a rightsize.Action, proposed float64) Proposal {
	return Proposal{Workload: workload, Container: container,
		Recommendation: rightsize.Recommendation{Action: a, ProposedBytes: proposed}}
}

func TestRenderPatchDeployment(t *testing.T) {
	p, err := RenderPatch(prop("workload/shop/Deployment/web", "web", rightsize.Decrease, 300.2*(1<<20)),
		Live{Found: true, Request: "512Mi", Limit: "1Gi", App: "shop", Repo: "https://git.example.org/shop-deploy", Path: "."})
	if err != nil {
		t.Fatal(err)
	}
	if p.Request != "301Mi" { // rounded up: never below the evidence
		t.Fatalf("request %q", p.Request)
	}
	want := `# deployment shop/web container web: memory request 512Mi -> 301Mi
# source: https://git.example.org/shop-deploy path . (Argo CD application shop)
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
spec:
  template:
    spec:
      containers:
        - name: web
          resources:
            requests:
              memory: 301Mi
`
	if p.YAML != want { // no limits: the limit is never changed
		t.Fatalf("patch:\n%s", p.YAML)
	}
	if len(p.Notes) != 0 {
		t.Fatalf("notes: %q", p.Notes)
	}
}

func TestRenderPatchCronJobAndFlags(t *testing.T) {
	pr := prop("workload/jobs/CronJob/nightly", "run", rightsize.Increase, 2<<30)
	pr.OwnerReview, pr.QoSChange = true, true
	p, err := RenderPatch(pr, Live{Found: true, Limit: "1Gi"})
	if err != nil {
		t.Fatal(err)
	}
	want := `# cronjob jobs/nightly container run: memory request (unset) -> 2048Mi
apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly
  namespace: jobs
spec:
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: run
              resources:
                requests:
                  memory: 2048Mi
`
	if p.YAML != want {
		t.Fatalf("cronjob patch:\n%s", p.YAML)
	}
	notes := strings.Join(p.Notes, "|")
	for _, want := range []string{"proposal-only", "Burstable", "limit 1Gi is below", "no Argo CD application"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q: %q", want, p.Notes)
		}
	}
}

func TestRenderPatchRefuses(t *testing.T) {
	for _, pr := range []Proposal{
		prop("workload/shop/Deployment/web", "web", rightsize.Keep, 1<<20),
		prop("workload/shop/Deployment/web", "web", rightsize.Exclude, 1<<20),
		prop("workload/shop/Deployment/web", "web", rightsize.Increase, 0),
		prop("workload/kube-system/StaticPod/etcd-node1", "etcd", rightsize.Increase, 1<<30),
		prop("workload/shop/Deployment/web", "web\n  evil: x", rightsize.Increase, 1<<30), // never injected into the YAML
		prop("workload/shop/Deployment", "web", rightsize.Increase, 1<<30),
	} {
		if p, err := RenderPatch(pr, Live{Found: true}); err == nil {
			t.Errorf("%s/%q %s rendered: %s", pr.Workload, pr.Container, pr.Action, p.YAML)
		}
	}
}

// A container the pod template's containers don't list (an init container,
// a native sidecar, or no inventory yet) is never patched: strategic merge
// would add it as a new, imageless container.
func TestRenderPatchNeedsKnownContainer(t *testing.T) {
	if p, err := RenderPatch(prop("workload/vpn/Deployment/web", "wireguard", rightsize.Decrease, 32<<20), Live{}); err == nil {
		t.Fatalf("rendered for an unknown container: %s", p.YAML)
	}
}

// The history window ends at midnight: a request changed since then makes
// "current" stale. A patch whose direction the live request contradicts is
// refused; one that merely differs is flagged.
func TestRenderPatchChecksLiveRequest(t *testing.T) {
	dec := prop("workload/rook-ceph/Deployment/rook-ceph-mon-a", "log-collector", rightsize.Decrease, 80<<20)
	dec.CurrentBytes = 100 << 20
	if p, err := RenderPatch(dec, Live{Found: true, Request: "48Mi"}); err == nil {
		t.Fatalf("a decrease that would raise the live request rendered: %s", p.YAML)
	}
	inc := prop("workload/shop/Deployment/web", "web", rightsize.Increase, 512<<20)
	inc.CurrentBytes = 256 << 20
	if p, err := RenderPatch(inc, Live{Found: true, Request: "1Gi"}); err == nil {
		t.Fatalf("an increase that would lower the live request rendered: %s", p.YAML)
	}
	dec2 := prop("workload/rook-ceph/Deployment/rook-ceph-mon-a", "mon", rightsize.Decrease, 720<<20)
	dec2.CurrentBytes = 1024 << 20
	p, err := RenderPatch(dec2, Live{Found: true, Request: "768Mi"})
	if err != nil || !strings.Contains(strings.Join(p.Notes, "|"), "differs from the history's 1024Mi") {
		t.Fatalf("a changed live request must be flagged: %v %q", err, p.Notes)
	}
}

func TestParseMemory(t *testing.T) {
	for q, want := range map[string]float64{"512Mi": 512 << 20, "1Gi": 1 << 30, "1G": 1e9, "100M": 1e8, "134217728": 134217728, "1.5Gi": 1.5 * (1 << 30)} {
		if v, ok := ParseMemory(q); !ok || v != want {
			t.Errorf("%s: %v %v", q, v, ok)
		}
	}
	for _, q := range []string{"", "lots", "-1Mi", "NaN"} {
		if _, ok := ParseMemory(q); ok {
			t.Errorf("%q parsed", q)
		}
	}
}
