// SPDX-License-Identifier: Apache-2.0

//go:build live

package main

// Live read-only test against a real cluster through `kubectl proxy`:
//
//	kubectl proxy --port=18001 &
//	LIVE_KUBE_PROXY=http://127.0.0.1:18001 LIVE_NAMESPACE=<ns> LIVE_WORKLOAD=<name> \
//	  go test -tags live -run Live -v ./cmd/vuln-read/
//
// For priority_findings before the vuln-intel ConfigMap exists, save intel
// locally (DRY_RUN=1 INTEL_OUT=<file> vuln-intel) and add
// LIVE_INTEL_FILE=<file>, plus Prometheus through the same proxy:
// LIVE_PROM_URL=http://127.0.0.1:18001/api/v1/namespaces/monitoring/services/kps-prometheus:9090/proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/kube"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/prom"
	"github.com/runlevel-six/familiar/tools/internal/redact"
)

func TestLive(t *testing.T) {
	base := os.Getenv("LIVE_KUBE_PROXY")
	if base == "" {
		t.Skip("LIVE_KUBE_PROXY not set")
	}
	var g Getter = &kube.Client{BaseURL: base, HTTP: &http.Client{Timeout: 60 * time.Second}}
	if f := os.Getenv("LIVE_INTEL_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		g = intelFromFile{g, string(b)}
	}
	ix := newIndex(g, time.Now, time.Minute)
	ix.intelPath = "/live/intel"
	var q Querier
	if u := os.Getenv("LIVE_PROM_URL"); u != "" {
		q = prom.New(u)
	}
	h := newHandlers(ix, q, time.Now)
	s := &mcp.Server{Name: "vuln-read", Version: "live", Tools: h.tools(), Redact: redact.Options{IPs: true}}
	for _, c := range []struct{ tool, args string }{
		{"priority_findings", `{}`},
		{"vulnerability_summary", `{"limit":12}`},
		{"list_vulnerabilities", `{"namespace":"` + os.Getenv("LIVE_NAMESPACE") + `","limit":5}`},
		{"list_vulnerabilities", `{"namespace":"` + os.Getenv("LIVE_NAMESPACE") + `","workload":"` + os.Getenv("LIVE_WORKLOAD") + `","min_severity":"critical"}`},
		{"find_vulnerability", `{"id":"CVE-2026-109518"}`},
	} {
		start := time.Now()
		out, isErr := call(t, s, c.tool, c.args)
		b, _ := json.Marshal(out)
		if n := 60000; len(b) > n {
			b = append(b[:n], "…"...)
		}
		t.Logf("%s %s (%v, error=%v) -> %s", c.tool, c.args, time.Since(start).Round(time.Millisecond), isErr, b)
	}
}

type intelFromFile struct {
	Getter
	intel string
}

func (i intelFromFile) Get(ctx context.Context, path string, out any) error {
	if path == "/live/intel" {
		b, _ := json.Marshal(map[string]any{"data": map[string]string{"intel.json": i.intel}})
		return json.Unmarshal(b, out)
	}
	return i.Getter.Get(ctx, path, out)
}
