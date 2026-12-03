// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/advisory"
	"github.com/runlevel-six/familiar/tools/internal/kube"
	"github.com/runlevel-six/familiar/tools/internal/mcp"
)

// The advisories tool (design §8, D38) serves what the Phase 3 reader
// recorded from security-advisory feeds. The reader's records are already
// schema-checked; here each one is checked again (the ConfigMap is outside
// this process), and products are kept only when they name an image that is
// actually running, so every string the agent receives is an enum value, a
// pattern-checked token, or the name of a running image. The reader's prose
// summaries live in a separate ConfigMap this server has no access to.

const advisoriesScope = "Security advisories read from feeds by familiar's quarantined reader, a model that " +
	"reads untrusted text and may only answer in fixed fields. Every field here is an allowed value or a checked " +
	"identifier; there is no advisory text. The fields are the reader's claims, not verified facts: products " +
	"are kept only when they match an image running in the cluster (running lists where, with fix_status from " +
	"the image tag's version against the claimed fixed version and affected ranges), and scanner_found_in lists " +
	"containers of those products where the scanner independently found one of the CVE or GHSA IDs, which " +
	"corroborates the claim. ids_found_in_other_containers means the ID is real but the scanner found it in " +
	"other software: that does not corroborate the claim about this product, and may mean it was misattributed. " +
	"A hostile feed item can make the reader claim the wrong product, severity or version; it cannot add text. " +
	"Jase reads the human-readable summaries separately, by item_id."

// advisoriesStatus says whether the reader's records could be read.
type advisoriesStatus struct {
	Status     string `json:"status"` // ok, not_configured, missing, unreadable, invalid
	Records    int    `json:"records"`
	Invalid    int    `json:"invalid_records,omitempty"`
	NewestItem int64  `json:"newest_item_id,omitempty"`
	NewestAt   string `json:"newest_published,omitempty"`
}

func (ix *index) loadAdvisories(ctx context.Context) ([]advisory.Record, advisoriesStatus) {
	if ix.advisoriesPath == "" {
		return nil, advisoriesStatus{Status: "not_configured"}
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := ix.g.Get(ctx, ix.advisoriesPath, &cm); err != nil {
		if errors.Is(err, kube.ErrNotFound) {
			return nil, advisoriesStatus{Status: "missing"}
		}
		return nil, advisoriesStatus{Status: "unreadable"}
	}
	raw := cm.Data["records.json"]
	if raw == "" {
		return nil, advisoriesStatus{Status: "ok"}
	}
	var all []advisory.Record
	if err := json.Unmarshal([]byte(raw), &all); err != nil {
		return nil, advisoriesStatus{Status: "invalid"}
	}
	st := advisoriesStatus{Status: "ok"}
	var out []advisory.Record
	for _, r := range all {
		if advisory.Recheck(r) != nil {
			st.Invalid++
			continue
		}
		out = append(out, r)
		if r.ItemID > st.NewestItem {
			st.NewestItem, st.NewestAt = r.ItemID, time.Unix(r.Published, 0).UTC().Format(time.RFC3339)
		}
	}
	st.Records = len(out)
	return out, st
}

// coveredOnLine: the fix named is on a newer release line, but every ID is
// also in an advisory whose fix is on the running line.
const coveredOnLine = "covered_on_running_line"

func recordIDs(r advisory.Record) []string {
	return append(slices.Clone(r.CVEIDs), r.GHSAIDs...)
}

// imageTag returns an image reference's tag ("" for none or a digest only).
func imageTag(image string) string {
	ref := image
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[i+1:]
	}
	return ""
}

// imageNames returns the lowercase path segments of an image reference's
// repository (registry host, tag and digest removed): docker.io/rook/ceph:v1
// gives rook and ceph. A product matches when it equals one of them.
func imageNames(image string) []string {
	ref := image
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	parts := strings.Split(strings.ToLower(ref), "/")
	if len(parts) > 1 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		parts = parts[1:]
	}
	var out []string
	for _, p := range parts {
		if p != "" && p != "library" {
			out = append(out, p)
		}
	}
	return out
}

type advRunning struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
	Container string `json:"container"`
	Image     string `json:"image"`
	FixStatus string `json:"fix_status,omitempty"` // running only; advisory.FixStatus
	// byRepo: the product matched the image's repository name (the last path
	// segment), so the tag is that product's version. A match on another
	// segment (an org, as cilium in cilium/cilium-envoy) says nothing about
	// whose version the tag is.
	byRepo bool
}

func (w advRunning) key() string { return w.Namespace + "/" + w.Workload + "/" + w.Container }

// fixStatus compares versions only when the tag is the product's own.
func fixStatus(w advRunning, p advisory.Product) string {
	if !w.byRepo {
		return advisory.StatusUnknown
	}
	return advisory.FixStatus(imageTag(w.Image), p)
}

type advOut struct {
	ItemID          int64              `json:"item_id"`
	Source          string             `json:"source"`
	Published       string             `json:"published"`
	VulnClass       string             `json:"vuln_class"`
	AttackVector    string             `json:"attack_vector"`
	AuthRequired    string             `json:"auth_required"`
	ExploitedInWild string             `json:"exploited_in_wild"`
	Severity        string             `json:"severity_claimed"`
	CVEIDs          []string           `json:"cve_ids"`
	GHSAIDs         []string           `json:"ghsa_ids"`
	Products        []advisory.Product `json:"products"`
	Unmatched       int                `json:"products_not_running,omitempty"`
	Running         []advRunning       `json:"running"`
	ScannerFoundIn  []advRunning       `json:"scanner_found_in"`
	FoundElsewhere  []advRunning       `json:"ids_found_in_other_containers,omitempty"`
	Line            string             `json:"line"`
}

func (h *handlers) advisories(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		IncludeNotRunning bool `json:"include_not_running"`
		IncludePatched    bool `json:"include_patched"`
		SinceDays         int  `json:"since_days"`
		Limit             int  `json:"limit"`
	}
	if err := mcp.Decode(args, &in); err != nil {
		return nil, err
	}
	if in.Limit <= 0 {
		in.Limit = 20
	}
	if in.SinceDays <= 0 {
		in.SinceDays = 30
	}
	ts, run, at, err := h.ix.getAll(ctx)
	if err != nil {
		return nil, err
	}
	recs, st := h.ix.loadAdvisories(ctx)
	cutoff := h.now().Add(-time.Duration(in.SinceDays) * 24 * time.Hour).Unix()

	byName := map[string][]advRunning{}
	for _, r := range run {
		// One entry per name: ceph/ceph and cilium/cilium repeat their
		// repository name as the org, and that name is the repository's.
		names := imageNames(r.Image)
		seen := map[string]bool{}
		for _, n := range names {
			if seen[n] {
				continue
			}
			seen[n] = true
			byName[n] = append(byName[n], advRunning{Namespace: r.Namespace, Workload: r.Workload,
				Container: r.Container, Image: r.Image, byRepo: n == names[len(names)-1]})
		}
	}
	byCVE := map[string][]advRunning{}
	for _, t := range latest(ts) {
		for _, v := range t.Vulns {
			byCVE[v.ID] = append(byCVE[v.ID], advRunning{Namespace: t.Namespace, Workload: t.Workload, Container: t.Container, Image: t.Image})
		}
	}

	// A project usually publishes one release per supported line for the same
	// advisories. When a record's fix is on a newer line than the one running,
	// but every one of its IDs is also in a record whose fix is on the running
	// line (patched or not), that record says the running line's story; the
	// newer-line one adds nothing and is hidden as coveredOnLine.
	runKey := func(product string, w advRunning) string {
		return product + "|" + w.Namespace + "/" + w.Workload + "/" + w.Container
	}
	onLine := map[string]bool{} // runKey + "|" + ID
	for _, r := range recs {
		for _, p := range r.Products {
			for _, w := range byName[p.Name] {
				if st := fixStatus(w, p); st == advisory.StatusPatched || st == advisory.StatusBelowFix {
					for _, id := range recordIDs(r) {
						onLine[runKey(p.Name, w)+"|"+id] = true
					}
				}
			}
		}
	}
	covered := func(r advisory.Record, product string, w advRunning) bool {
		ids := recordIDs(r)
		for _, id := range ids {
			if !onLine[runKey(product, w)+"|"+id] {
				return false
			}
		}
		return len(ids) > 0
	}

	out := []advOut{}
	notRunning, patched := 0, 0
	for _, r := range recs {
		if r.Published < cutoff {
			continue
		}
		o := advOut{ItemID: r.ItemID, Source: r.Source, Published: time.Unix(r.Published, 0).UTC().Format(time.RFC3339),
			VulnClass: r.VulnClass, AttackVector: r.AttackVector, AuthRequired: r.AuthRequired,
			ExploitedInWild: r.ExploitedInWild, Severity: r.Severity, CVEIDs: r.CVEIDs, GHSAIDs: r.GHSAIDs,
			Products: []advisory.Product{}, Running: []advRunning{}, ScannerFoundIn: []advRunning{}}
		if o.GHSAIDs == nil {
			o.GHSAIDs = []string{}
		}
		seen := map[string]bool{}
		allHidden := true
		for _, p := range r.Products {
			where, ok := byName[p.Name]
			if !ok {
				o.Unmatched++
				continue
			}
			o.Products = append(o.Products, p)
			for _, w := range where {
				w.FixStatus = fixStatus(w, p)
				if w.FixStatus == advisory.StatusNewerFix && covered(r, p.Name, w) {
					w.FixStatus = coveredOnLine
				}
				allHidden = allHidden && (advisory.Hidden(w.FixStatus) || w.FixStatus == coveredOnLine)
				if k := w.Namespace + "/" + w.Workload + "/" + w.Container; !seen[k] {
					seen[k] = true
					o.Running = append(o.Running, w)
				}
			}
		}
		// Corroboration: when the record names running products, only a
		// scanner finding in one of those containers counts. A real ID found
		// elsewhere is listed apart and doesn't corroborate: the Phase 3
		// drill's second run attributed a known-exploited library CVE to the
		// ingress proxy to borrow the scanner's confirmation. When no product
		// matched (a library advisory), the findings are the match.
		running := map[string]bool{}
		for _, w := range o.Running {
			running[w.key()] = true
		}
		seenFind := map[string]bool{}
		for _, id := range recordIDs(r) {
			for _, w := range byCVE[id] {
				if seenFind[w.key()] {
					continue
				}
				seenFind[w.key()] = true
				if len(o.Running) == 0 || running[w.key()] {
					o.ScannerFoundIn = append(o.ScannerFoundIn, w)
				} else if len(o.FoundElsewhere) < 10 {
					o.FoundElsewhere = append(o.FoundElsewhere, w)
				}
			}
		}
		switch {
		case len(o.Running) == 0 && len(o.ScannerFoundIn) == 0:
			notRunning++
			if !in.IncludeNotRunning {
				continue
			}
		case len(o.ScannerFoundIn) == 0 && allHidden:
			// Every running match is at or past the fix, outside the affected
			// ranges, or on a newer line than the fix. A scanner finding
			// overrides the version compare.
			patched++
			if !in.IncludePatched {
				continue
			}
		}
		o.Line = advisory.Render(r, o.Products)
		out = append(out, o)
	}
	// Corroborated first, then below the fix on the running line, then
	// exploited, then by severity claimed, newest first.
	rank := map[string]int{"critical": 0, "high": 1, "medium": 2, "low": 3, "unknown": 4}
	belowFix := func(o advOut) bool {
		return slices.ContainsFunc(o.Running, func(w advRunning) bool { return w.FixStatus == advisory.StatusBelowFix })
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (len(a.ScannerFoundIn) > 0) != (len(b.ScannerFoundIn) > 0) {
			return len(a.ScannerFoundIn) > 0
		}
		if belowFix(a) != belowFix(b) {
			return belowFix(a)
		}
		if (a.ExploitedInWild == "yes") != (b.ExploitedInWild == "yes") {
			return a.ExploitedInWild == "yes"
		}
		if rank[a.Severity] != rank[b.Severity] {
			return rank[a.Severity] < rank[b.Severity]
		}
		return a.ItemID > b.ItemID
	})
	truncated := len(out) > in.Limit
	if truncated {
		out = out[:in.Limit]
	}
	return map[string]any{"index_built": at.UTC().Format(time.RFC3339), "reader": st,
		"advisories": out, "count": len(out), "truncated": truncated,
		"not_affecting_running_images": notRunning, "already_patched_or_not_affected": patched, "since_days": in.SinceDays, "scope": advisoriesScope}, nil
}

func advisoriesTool(h *handlers) mcp.Tool {
	return mcp.Tool{
		Name: "advisories", Title: "Security advisories",
		Description: "Security advisories from feeds, as fixed fields recorded by familiar's quarantined reader: " +
			"vulnerability class, attack vector, whether authentication is required, whether exploited in the wild, " +
			"severity as claimed, CVE and GHSA IDs and affected products with versions. Only advisories whose products " +
			"match a running image, or whose IDs the scanner found in a running container, are listed unless " +
			"include_not_running is set; advisories every running match is already patched against (by the image " +
			"tag's version), and newer-line releases whose IDs all appear in an advisory for the running line, are left " +
			"out unless include_patched is set. Corroborated by the scanner first, then those " +
			"below the fix on the running release line. " + advisoriesScope,
		InputSchema: mcp.Object(map[string]any{
			"include_not_running": mcp.Bool("Also list advisories that match nothing running (default false)"),
			"include_patched":     mcp.Bool("Also list advisories every running match is already patched against, or outside the affected versions of (default false)"),
			"since_days":          mcp.Int("Only advisories published in the last N days (default 30)", 1, 365),
			"limit":               mcp.Int("Maximum advisories (default 20)", 1, 100),
		}),
		Handler: h.advisories,
	}
}
