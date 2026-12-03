// SPDX-License-Identifier: Apache-2.0

// vuln-intel fetches exploit intelligence for vuln-read (design §6.1): the
// CISA KEV catalog and the daily EPSS scores. It runs as a daily CronJob
// outside familiar, next to the scanner, and is the only part of the
// vulnerability path with internet egress. It keeps structured fields only
// (vulnintel), EPSS only for the IDs in the current VulnerabilityReports,
// and writes one ConfigMap with a JSON merge patch. It refuses to write
// when a feed looks truncated, so yesterday's data stays in place; a failed
// run exits non-zero and the CronJob's staleness alert catches it.
//
// It is not an MCP server and the agent never talks to it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/govuln"
	"github.com/runlevel-six/familiar/tools/internal/kube"
	"github.com/runlevel-six/familiar/tools/internal/vulnintel"
)

var version = "dev"

const (
	defaultKEV  = "https://www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json"
	defaultEPSS = "https://epss.empiricalsecurity.com/epss_scores-current.csv.gz"

	maxKEVBytes   = 32 << 20  // ~1.9 MB on 2026-11-28
	maxEPSSGz     = 64 << 20  // ~2.9 MB
	maxEPSSPlain  = 256 << 20 // ~12 MB
	reportsPath   = "/apis/aquasecurity.github.io/v1alpha1/vulnerabilityreports"
	reportsPerGet = 5 // one report can approach 1 MB
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("component", "vuln-intel", "version", version)
	if err := run(context.Background(), log); err != nil {
		log.Error("fatal", "err", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	k, err := kube.InCluster()
	// Local testing only. Never set in the manifests.
	if dev := os.Getenv("KUBE_DEV_PROXY_URL"); dev != "" {
		log.Warn("using KUBE_DEV_PROXY_URL instead of the in-cluster ServiceAccount; for local testing only", "url", dev)
		k, err = kube.DevProxy(dev)
	}
	if err != nil {
		return err
	}
	ns, name := os.Getenv("CONFIGMAP_NAMESPACE"), env("CONFIGMAP_NAME", "vuln-intel")
	dryRun := os.Getenv("DRY_RUN") == "1"
	if ns == "" && !dryRun {
		return errors.New("CONFIGMAP_NAMESPACE is not set")
	}

	ids, err := reportIDs(ctx, k)
	if err != nil {
		return fmt.Errorf("reading VulnerabilityReports: %w", err)
	}
	log.Info("CVE IDs in the reports", "count", len(ids))
	// And the CVE aliases of govulncheck's Go findings (govuln ConfigMap,
	// same namespace): the scanner doesn't see Go binaries, so without these
	// a called Go finding would never get an EPSS score. Missing or
	// unreadable is fine (govuln not deployed, or not run yet).
	if ns != "" {
		n := goIDs(ctx, k, ns, env("GOVULN_CONFIGMAP", "govuln"), ids)
		log.Info("CVE IDs from Go findings", "added", n)
	}

	hc := feedClient()
	kb, err := fetch(ctx, hc, env("KEV_URL", defaultKEV), maxKEVBytes)
	if err != nil {
		return err
	}
	kev, kevDropped, err := vulnintel.ParseKEV(kb)
	kb.Close()
	if err != nil {
		return err
	}
	eb, err := fetch(ctx, hc, env("EPSS_URL", defaultEPSS), maxEPSSGz)
	if err != nil {
		return err
	}
	epss, epssDropped, err := vulnintel.ParseEPSS(eb, ids, maxEPSSPlain)
	eb.Close()
	if err != nil {
		return err
	}
	in := vulnintel.Intel{FetchedAt: time.Now().UTC().Truncate(time.Second), KEV: kev, EPSS: epss}
	b, err := vulnintel.Marshal(in)
	if err != nil {
		return err
	}
	inKEV := 0
	for id := range ids {
		if _, ok := kev.Entries[id]; ok {
			inKEV++
		}
	}
	log.Info("intel ready", "kev_entries", len(kev.Entries), "kev_dropped", kevDropped, "kev_catalog", kev.CatalogVersion,
		"epss_rows", epss.Rows, "epss_dropped", epssDropped, "epss_kept", len(epss.Scores), "epss_date", epss.ScoreDate,
		"report_ids_in_kev", inKEV, "bytes", len(b))
	if dryRun {
		// Local testing: INTEL_OUT saves what would be written.
		if out := os.Getenv("INTEL_OUT"); out != "" {
			if err := os.WriteFile(out, b, 0o600); err != nil {
				return err
			}
		}
		log.Info("DRY_RUN=1: not writing the ConfigMap")
		return nil
	}
	if err := patchConfigMap(ctx, k, ns, name, b); err != nil {
		return fmt.Errorf("writing ConfigMap %s/%s: %w", ns, name, err)
	}
	log.Info("ConfigMap updated", "namespace", ns, "name", name)
	return nil
}

// reportIDs lists every CVE ID in the current reports. Only the IDs are
// decoded.
func reportIDs(ctx context.Context, k *kube.Client) (map[string]bool, error) {
	ids := map[string]bool{}
	cont := ""
	for {
		path := reportsPath + "?limit=" + strconv.Itoa(reportsPerGet)
		if cont != "" {
			path += "&continue=" + url.QueryEscape(cont)
		}
		var l struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []struct {
				Report struct {
					Vulnerabilities []struct {
						ID string `json:"vulnerabilityID"`
					} `json:"vulnerabilities"`
				} `json:"report"`
			} `json:"items"`
		}
		if err := k.Get(ctx, path, &l); err != nil {
			return nil, err
		}
		for _, r := range l.Items {
			for _, v := range r.Report.Vulnerabilities {
				if vulnintel.ValidCVE(v.ID) {
					ids[v.ID] = true
				}
			}
		}
		if cont = l.Metadata.Continue; cont == "" {
			return ids, nil
		}
	}
}

// goIDs adds the CVE aliases in the govuln ConfigMap to ids and returns how
// many were new.
func goIDs(ctx context.Context, k *kube.Client, ns, name string, ids map[string]bool) int {
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := k.Get(ctx, "/api/v1/namespaces/"+ns+"/configmaps/"+name, &cm); err != nil {
		return 0
	}
	var out govuln.Output
	if json.Unmarshal([]byte(cm.Data[govuln.ConfigMapKey]), &out) != nil {
		return 0
	}
	n := 0
	for _, ir := range out.Images {
		for _, b := range ir.Binaries {
			for _, f := range b.Findings {
				for _, a := range f.Aliases {
					if vulnintel.ValidCVE(a) && !ids[a] {
						ids[a] = true
						n++
					}
				}
			}
		}
	}
	return n
}

// feedClient follows redirects only on the same host (EPSS redirects
// "current" to a dated file beside it), so egress stays within the two
// allowlisted names even if a feed starts redirecting elsewhere.
func feedClient() *http.Client {
	return &http.Client{
		Timeout:   3 * time.Minute,
		Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" || req.URL.Host != via[0].URL.Host {
				return fmt.Errorf("refusing redirect to another host (%s)", req.URL.Host)
			}
			return nil
		},
	}
}

type limitedBody struct {
	io.Reader
	io.Closer
}

func fetch(ctx context.Context, hc *http.Client, u string, max int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "familiar-vuln-intel/"+version)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", req.URL.Host, resp.Status)
	}
	if resp.ContentLength > max {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %d bytes, over the %d limit", req.URL.Host, resp.ContentLength, max)
	}
	return limitedBody{io.LimitReader(resp.Body, max), resp.Body}, nil
}

// patchConfigMap sets the one data key with a JSON merge patch, so the
// Role needs only patch on that ConfigMap name (create can't be limited by
// name; the ConfigMap is created by the manifests). The kube package is
// GET-only on purpose; this is the only write in the tools module.
func patchConfigMap(ctx context.Context, k *kube.Client, ns, name string, data []byte) error {
	body, err := json.Marshal(map[string]any{"data": map[string]string{vulnintel.ConfigMapKey: string(data)}})
	if err != nil {
		return err
	}
	path := "/api/v1/namespaces/" + url.PathEscape(ns) + "/configmaps/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, k.BaseURL+path, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/merge-patch+json")
	req.Header.Set("Accept", "application/json")
	if k.TokenFile != "" {
		tok, err := os.ReadFile(k.TokenFile)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	resp, err := k.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("PATCH: %s", resp.Status)
	}
	return nil
}
