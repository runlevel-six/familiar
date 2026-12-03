// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/mcp"
)

// highEPSS is the EPSS probability at or above which a finding counts as
// likely to be exploited (design §6.1). On 2026-11-28, 13 of ~1,400 CVEs in
// the running images met it.
const highEPSS = 0.1

// Priority tiers (design §6.1). Only findings that are known-exploited
// (KEV) or likely to be (EPSS >= highEPSS) qualify for any tier.
const (
	// Open to the internet (direct, no login, or unknown auth) and fixable.
	tierP1 = "P1"
	// Open but no fix yet, or behind a login and fixable.
	tierP2 = "P2"
	// In KEV, whatever the exposure (lateral movement; scanners and
	// databases count too).
	tierP3 = "P3"
)

// hot: known-exploited or likely to be. A Go finding counts only when
// govulncheck found the vulnerable function called: a linked package whose
// vulnerable code is never reached isn't exploitable through it.
func hot(v vuln) bool {
	if v.Reachability != "" && v.Reachability != "called" {
		return false
	}
	return v.KEV || (v.EPSS != nil && *v.EPSS >= highEPSS)
}

func tierOf(v vuln, class string) string {
	if !hot(v) {
		return ""
	}
	fix := v.Fixed != ""
	switch {
	case openToInternet(class) && fix:
		return tierP1
	case openToInternet(class), class == exInternetLogin && fix:
		return tierP2
	case v.KEV:
		return tierP3
	}
	return ""
}

func reasons(v vuln) []string {
	var r []string
	if v.KEV {
		s := "in CISA KEV since " + v.KEVAdded
		if v.KEVRansomware {
			s += ", used in ransomware campaigns"
		}
		r = append(r, s)
	}
	if v.EPSS != nil && *v.EPSS >= highEPSS {
		r = append(r, "EPSS at or above 0.1")
	}
	if v.Reachability == "called" {
		r = append(r, "Go: govulncheck found the vulnerable function called in "+v.Binary)
	}
	if v.Fixed != "" {
		r = append(r, "fix available")
	} else {
		r = append(r, "no fix released")
	}
	return r
}

type priorityFinding struct {
	vuln
	Reasons []string `json:"reasons"`
}

type priorityGroup struct {
	Tier      string `json:"tier"`
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
	Container string `json:"container"`
	Image     string `json:"image"`
	exposure
	Findings []priorityFinding `json:"findings"`
	kevCount int
	maxEPSS  float64
}

// unscannedAfter: rollouts are normally scanned within minutes, so an hour
// without a report means the scan failed.
const unscannedAfter = time.Hour

const priorityScope = "unscanned_over_1h lists running containers with no vulnerability report for over an hour: their priority is unknown, never none. " +
	"P1: open to the internet (internet_direct, internet_no_login or internet_unknown_auth), " +
	"known-exploited (CISA KEV) or EPSS at or above 0.1, and a fix is available. " +
	"P2: the same with no fix released yet, or behind a login (internet_login) with a fix available. " +
	"P3: in KEV, whatever the exposure. Everything else is in list_vulnerabilities. " +
	"Exposure is per container: a Service or Ingress reaches the container whose declared port its targetPort names (every container, if none declares it). " +
	"accepted lists findings the cluster's owner has accepted in the vuln-policy ConfigMap, with the reason and expiry; they are left out of the tiers. " +
	"An expired acceptance, or one for another image, puts the finding back with that as a reason. accepted_unused lists acceptances that match no finding. " +
	"auth app (vuln-policy) on a route means the owner recorded that the app requires its own sign-in. " +
	"A finding means a vulnerable package is present, not that it is reachable in the app. "

func (h *handlers) priority(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		IncludeP3 *bool `json:"include_p3"`
		Limit     int   `json:"limit"`
	}
	if err := mcp.Decode(args, &in); err != nil {
		return nil, err
	}
	if in.Limit <= 0 || in.Limit > 100 {
		in.Limit = 40
	}
	includeP3 := in.IncludeP3 == nil || *in.IncludeP3
	sn, err := h.ix.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	ts, run, intel, pol, at := sn.targets, sn.running, sn.intel, sn.policy, sn.at
	if !intel.usable {
		return nil, mcp.Errorf("no exploit intelligence (status %s): priorities can't be computed; list_vulnerabilities still works. The vuln-intel CronJob writes it daily", intel.Status)
	}
	ex, exAt, err := h.ex.get(ctx, sn.pods, pol.appLogin)
	if err != nil {
		return nil, err
	}
	now := h.now()
	groups := map[string]*priorityGroup{}
	accepted := []acceptedFinding{}
	used := map[string]bool{} // acceptance keys that match a finding
	for _, t := range latest(ts) {
		e := ex[t.Namespace+"/"+t.Workload+"/"+t.Container]
		if e == nil {
			// Scanned but not running now (a CronJob between runs, or a
			// scaled-down workload): reachable only when it runs.
			e = &exposure{Class: exLANOnly, Via: []string{"not running now"}}
		}
		for _, v := range t.Vulns {
			used[t.Namespace+"/"+t.Workload+"/"+t.Container+"/"+v.ID] = true
			tier := tierOf(v, e.Class)
			if tier == "" || (tier == tierP3 && !includeP3) {
				continue
			}
			a, lapsed := pol.acceptanceFor(t, v.ID, now)
			if a != nil {
				accepted = append(accepted, acceptedFinding{Tier: tier, Namespace: t.Namespace, Workload: t.Workload, Container: t.Container,
					ID: v.ID, Package: v.Package, Image: t.Image, Reason: a.Reason, Expires: a.Expires})
				continue
			}
			k := tier + "/" + t.Namespace + "/" + t.Workload + "/" + t.Container
			g := groups[k]
			if g == nil {
				g = &priorityGroup{Tier: tier, Namespace: t.Namespace, Workload: t.Workload, Container: t.Container, Image: t.Image, exposure: *e}
				groups[k] = g
			}
			rs := reasons(v)
			if lapsed != "" {
				rs = append(rs, lapsed)
			}
			g.Findings = append(g.Findings, priorityFinding{vuln: v, Reasons: rs})
			if v.KEV {
				g.kevCount++
			}
			if v.EPSS != nil && *v.EPSS > g.maxEPSS {
				g.maxEPSS = *v.EPSS
			}
		}
	}
	out := make([]*priorityGroup, 0, len(groups))
	counts := map[string]int{tierP1: 0, tierP2: 0, tierP3: 0}
	for _, g := range groups {
		sort.SliceStable(g.Findings, func(i, j int) bool {
			a, b := g.Findings[i], g.Findings[j]
			if a.KEV != b.KEV {
				return a.KEV
			}
			ae, be := 0.0, 0.0
			if a.EPSS != nil {
				ae = *a.EPSS
			}
			if b.EPSS != nil {
				be = *b.EPSS
			}
			if ae != be {
				return ae > be
			}
			return a.ID+a.Package < b.ID+b.Package
		})
		counts[g.Tier]++
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Tier != b.Tier {
			return a.Tier < b.Tier
		}
		if exRank[a.Class] != exRank[b.Class] {
			return exRank[a.Class] > exRank[b.Class]
		}
		if a.kevCount != b.kevCount {
			return a.kevCount > b.kevCount
		}
		if a.maxEPSS != b.maxEPSS {
			return a.maxEPSS > b.maxEPSS
		}
		return a.Namespace+a.Workload+a.Container < b.Namespace+b.Workload+b.Container
	})
	total := len(out)
	if len(out) > in.Limit {
		out = out[:in.Limit]
	}
	// Running containers with no report for over unscannedAfter: their
	// priority is unknown, and a fix can't be confirmed (found 2026-11-28:
	// a scan that raced the kubelet's image pull left a fixed image
	// unscanned, and only vulnerability_summary said so).
	unscanned := []running{}
	for _, r := range notScanned(latest(ts), run) {
		if !r.started.IsZero() && h.now().Sub(r.started) >= unscannedAfter {
			unscanned = append(unscanned, r)
		}
	}
	counts["unscanned"] = len(unscanned)
	counts["accepted"] = len(accepted)
	sort.Slice(accepted, func(i, j int) bool {
		a, b := accepted[i], accepted[j]
		return a.Namespace+a.Workload+a.Container+a.ID < b.Namespace+b.Workload+b.Container+b.ID
	})
	// Acceptances that match no current finding: fixed, or mistyped.
	unused := []string{}
	for _, a := range pol.accepted {
		if !used[a.key()] {
			unused = append(unused, a.key())
		}
	}
	res := map[string]any{
		"index_built": at.UTC().Format(time.RFC3339), "exposure_built": exAt.UTC().Format(time.RFC3339),
		"intel": intel, "go_reachability": h.ix.goInfo(), "counts": counts, "groups": out, "truncated": total > len(out),
		"unscanned_over_1h": unscanned,
		"accepted":          accepted,
		"policy":            pol.status,
		"scope":             priorityScope + exposureCaveat + " " + scope,
	}
	if len(unused) > 0 {
		res["accepted_unused"] = unused
	}
	if n := intel.note(); n != "" {
		res["intel_note"] = n
	}
	return res, nil
}
