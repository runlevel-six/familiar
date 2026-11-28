// SPDX-License-Identifier: Apache-2.0

//go:build live

package main

// Live read-only test against a real cluster through `kubectl proxy`:
//
//	kubectl proxy --port=18001 &
//	LIVE_KUBE_PROXY=http://127.0.0.1:18001 LIVE_NAMESPACE=<ns> LIVE_WORKLOAD=<name> \
//	  go test -tags live -run Live -v ./cmd/vuln-read/
//
// Intel is read from the vuln-intel ConfigMap in trivy-system; to use a
// local copy instead (DRY_RUN=1 INTEL_OUT=<file> vuln-intel), add
// LIVE_INTEL_FILE=<file>. To try a vuln-policy before applying it, add
// LIVE_POLICY_FILE=<policy.json>. For priority_findings, add Prometheus
// through the same proxy:
// LIVE_PROM_URL=http://127.0.0.1:18001/api/v1/namespaces/monitoring/services/kps-prometheus:9090/proxy
// LIVE_ONLY=priority_findings runs just that tool.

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
	ix := newIndex(g, time.Now, time.Minute)
	ix.intelPath = "/api/v1/namespaces/trivy-system/configmaps/vuln-intel"
	ix.policyPath = "/api/v1/namespaces/trivy-system/configmaps/vuln-policy"
	files := fromFile{Getter: g, files: map[string]string{}}
	if f := os.Getenv("LIVE_INTEL_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		files.files[ix.intelPath] = `{"data":{"intel.json":` + jsonString(b) + `}}`
	}
	if f := os.Getenv("LIVE_POLICY_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		files.files[ix.policyPath] = `{"data":{"policy.json":` + jsonString(b) + `}}`
	}
	ix.g = files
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
		if o := os.Getenv("LIVE_ONLY"); o != "" && o != c.tool {
			continue
		}
		start := time.Now()
		out, isErr := call(t, s, c.tool, c.args)
		b, _ := json.Marshal(out)
		if n := 60000; len(b) > n {
			b = append(b[:n], "…"...)
		}
		t.Logf("%s %s (%v, error=%v) -> %s", c.tool, c.args, time.Since(start).Round(time.Millisecond), isErr, b)
	}
}

type fromFile struct {
	Getter
	files map[string]string
}

func (f fromFile) Get(ctx context.Context, path string, out any) error {
	if body, ok := f.files[path]; ok {
		return json.Unmarshal([]byte(body), out)
	}
	return f.Getter.Get(ctx, path, out)
}

func jsonString(b []byte) string {
	j, _ := json.Marshal(string(b))
	return string(j)
}
