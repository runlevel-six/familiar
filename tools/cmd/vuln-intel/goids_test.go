// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/runlevel-six/familiar/tools/internal/govuln"
	"github.com/runlevel-six/familiar/tools/internal/kube"
)

func TestGoIDs(t *testing.T) {
	out := govuln.Output{Images: []govuln.ImageResult{{Status: "ok", Binaries: []govuln.BinaryResult{{Path: "/a",
		Result: govuln.Result{Findings: []govuln.Finding{
			{ID: "GO-2026-1", Aliases: []string{"CVE-2026-97054", "GHSA-cp28-5662-543f"}},
			{ID: "GO-2026-2", Aliases: []string{"CVE-2026-0001", "not a cve"}},
		}}}}}}}
	b, _ := json.Marshal(out)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/trivy-system/configmaps/govuln" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{govuln.ConfigMapKey: string(b)}})
	}))
	defer srv.Close()
	k, _ := kube.DevProxy(srv.URL)
	ids := map[string]bool{"CVE-2026-0001": true}
	if n := goIDs(t.Context(), k, "trivy-system", "govuln", ids); n != 1 || !ids["CVE-2026-97054"] || len(ids) != 2 {
		t.Fatalf("n %d, ids %v", n, ids)
	}
	if n := goIDs(t.Context(), k, "trivy-system", "missing", ids); n != 0 {
		t.Fatal("missing ConfigMap added IDs")
	}
}
