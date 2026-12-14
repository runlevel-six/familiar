// SPDX-License-Identifier: Apache-2.0

// vuln-read is a read-only MCP tool server over the Trivy Operator's
// VulnerabilityReports (design D27). It returns structured fields only:
// vulnerability IDs, severities, CVSS scores, packages and versions, with
// CISA KEV and EPSS from the vuln-intel ConfigMap and each workload's
// internet exposure (design §6.1). Advisory titles, descriptions and links
// are never returned (they are free text written by third parties:
// untrusted input, for the Phase 3 reader).
package main

import (
	"os"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/kube"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
	"github.com/runlevel-six/familiar/tools/internal/prom"
	"github.com/runlevel-six/familiar/tools/internal/redact"
	"github.com/runlevel-six/familiar/tools/internal/toolserver"
)

var version = "dev"

func main() {
	log := mcp.NewLogger()
	k, err := kube.InCluster()
	// Local testing only, as in cluster-read. Never set in the manifests.
	if dev := os.Getenv("KUBE_DEV_PROXY_URL"); dev != "" {
		log.Warn("using KUBE_DEV_PROXY_URL instead of the in-cluster ServiceAccount; for local testing only", "url", dev)
		k, err = kube.DevProxy(dev)
	}
	if err != nil {
		log.Error("fatal", "err", err.Error())
		os.Exit(1)
	}
	ix := newIndex(k, time.Now, 10*time.Minute)
	// The vuln-intel ConfigMap (design §6.1), written daily by a CronJob
	// outside familiar. Unset: no KEV or EPSS, and no priority_findings.
	if ns := os.Getenv("INTEL_NAMESPACE"); ns != "" {
		if !reNamespace.MatchString(ns) {
			log.Error("fatal", "err", "invalid INTEL_NAMESPACE")
			os.Exit(1)
		}
		ix.intelPath = "/api/v1/namespaces/" + ns + "/configmaps/" + mcp.Env("INTEL_CONFIGMAP", "vuln-intel")
		// The owner's accepted findings and app-login Ingresses, beside it
		// (policy.go). Missing is fine: nothing is accepted.
		ix.policyPath = "/api/v1/namespaces/" + ns + "/configmaps/" + mcp.Env("POLICY_CONFIGMAP", "vuln-policy")
		// The govuln CronJob's results (Go reachability), same namespace.
		ix.govulnPath = "/api/v1/namespaces/" + ns + "/configmaps/" + mcp.Env("GOVULN_CONFIGMAP", "govuln")
	}
	// The Phase 3 reader's records (design §8). Only this one ConfigMap is
	// read; the reader's prose digest is not readable by this server.
	if ns := os.Getenv("ADVISORIES_NAMESPACE"); ns != "" {
		if !reNamespace.MatchString(ns) {
			log.Error("fatal", "err", "invalid ADVISORIES_NAMESPACE")
			os.Exit(1)
		}
		ix.advisoriesPath = "/api/v1/namespaces/" + ns + "/configmaps/" + mcp.Env("ADVISORIES_CONFIGMAP", "reader-advisories")
	}
	var q Querier
	if u := os.Getenv("PROMETHEUS_URL"); u != "" {
		q = prom.New(u)
	}
	h := newHandlers(ix, q, time.Now)
	// V3_ONLY (M4.2): the same read tools for v3 workers, each call decided
	// by the v3 control plane; no MCP surface.
	if mcp.Env("V3_ONLY", "") == "true" {
		log.Error("fatal", "err", toolserver.Serve(log, "vuln-read", h.tools(), redact.Options{IPs: true}).Error())
		os.Exit(1)
	}
	s := &mcp.Server{
		Name: "vuln-read", Version: version, Log: log, RatePerMinute: 30,
		Instructions: "Known vulnerabilities in the images running in the cluster, from the Trivy Operator's scans, with CISA KEV and EPSS exploit intelligence and each workload's internet exposure. Start with priority_findings for what is exposed and exploitable, or vulnerability_summary for everything. Results are structured data (IDs, severities, versions, scores), never advisory text. advisories lists security advisories from feeds, as fixed fields, matched to running images.",
		Tools:        h.tools(),
		Redact:       redact.Options{IPs: true},
	}
	if err := mcp.Serve(s, mcp.Env("LISTEN", ":8080")); err != nil {
		log.Error("fatal", "err", err.Error())
		os.Exit(1)
	}
}
