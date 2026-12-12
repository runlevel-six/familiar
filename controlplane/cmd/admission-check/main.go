// SPDX-License-Identifier: Apache-2.0

// admission-check compares the control plane's metrics-based node memory
// accounting (kube-state-metrics, what admission uses) with the scheduler's
// rule computed from the Kubernetes API, for one node. Run it against the
// site through `kubectl proxy` with a read-only kubeconfig:
//
//	kubectl proxy --port 8001 &
//	admission-check -api http://127.0.0.1:8001 \
//	  -prom http://127.0.0.1:8001/api/v1/namespaces/monitoring/services/kps-prometheus:9090/proxy -node <node>
//
// Exit 1 if the metrics figure is below the scheduler's (admission would
// under-count) or more than -tolerance above it.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/admission"
)

func main() {
	api := flag.String("api", "http://127.0.0.1:8001", "Kubernetes API (through kubectl proxy)")
	prom := flag.String("prom", "", "Prometheus base URL")
	node := flag.String("node", "", "node name")
	tol := flag.Int64("tolerance-mib", 256, "accepted over-count (sidecar ordering), MiB")
	flag.Parse()
	c := &http.Client{Timeout: 20 * time.Second}
	ctx := context.Background()
	ksm := &admission.KSMSource{PromURL: *prom, Node: *node, Client: c,
		UsedQuery: "1 - sum(node_memory_MemAvailable_bytes) / sum(node_memory_MemTotal_bytes)",
		AgeQuery:  "time() - max(timestamp(node_memory_MemAvailable_bytes))"}
	kube := &admission.KubeProm{APIServer: *api, Node: *node, PromURL: *prom, Client: c, PromClient: c,
		UsedQuery: ksm.UsedQuery, AgeQuery: ksm.AgeQuery}
	m, err := ksm.Read(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "metrics:", err)
		os.Exit(2)
	}
	a, err := kube.Read(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "api:", err)
		os.Exit(2)
	}
	mib := func(b int64) float64 { return float64(b) / (1 << 20) }
	fmt.Printf("allocatable  metrics %.0f MiB  api %.0f MiB\n", mib(m.AllocatableBytes), mib(a.AllocatableBytes))
	fmt.Printf("requested    metrics %.0f MiB (%.2f%%)  scheduler rule %.0f MiB (%.2f%%)\n",
		mib(m.RequestedBytes), 100*m.RequestedFrac(), mib(a.RequestedBytes), 100*a.RequestedFrac())
	fmt.Printf("healthy      metrics %v  api %v; sample age %s\n", m.NodeHealthy, a.NodeHealthy, m.SampleAge.Round(time.Second))
	d := m.RequestedBytes - a.RequestedBytes
	switch {
	case m.AllocatableBytes != a.AllocatableBytes:
		fmt.Println("FAIL: allocatable differs")
		os.Exit(1)
	case d < 0:
		fmt.Printf("FAIL: metrics under-count by %.0f MiB\n", mib(-d))
		os.Exit(1)
	case d > *tol<<20:
		fmt.Printf("FAIL: metrics over-count by %.0f MiB (> %d)\n", mib(d), *tol)
		os.Exit(1)
	}
	fmt.Printf("ok: metrics over-count %.0f MiB (conservative)\n", mib(d))
}
