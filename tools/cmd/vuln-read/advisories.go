// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"are kept only when they match an image running in the cluster (running lists where), and scanner_found_in " +
	"lists containers where the scanner independently found one of the CVE IDs, which corroborates the claim. " +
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
	Products        []advisory.Product `json:"products"`
	Unmatched       int                `json:"products_not_running,omitempty"`
	Running         []advRunning       `json:"running"`
	ScannerFoundIn  []advRunning       `json:"scanner_found_in"`
	Line            string             `json:"line"`
}

func (h *handlers) advisories(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		IncludeNotRunning bool `json:"include_not_running"`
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
		for _, n := range imageNames(r.Image) {
			byName[n] = append(byName[n], advRunning{r.Namespace, r.Workload, r.Container, r.Image})
		}
	}
	byCVE := map[string][]advRunning{}
	for _, t := range latest(ts) {
		for _, v := range t.Vulns {
			byCVE[v.ID] = append(byCVE[v.ID], advRunning{t.Namespace, t.Workload, t.Container, t.Image})
		}
	}

	out := []advOut{}
	notRunning := 0
	for _, r := range recs {
		if r.Published < cutoff {
			continue
		}
		o := advOut{ItemID: r.ItemID, Source: r.Source, Published: time.Unix(r.Published, 0).UTC().Format(time.RFC3339),
			VulnClass: r.VulnClass, AttackVector: r.AttackVector, AuthRequired: r.AuthRequired,
			ExploitedInWild: r.ExploitedInWild, Severity: r.Severity, CVEIDs: r.CVEIDs,
			Products: []advisory.Product{}, Running: []advRunning{}, ScannerFoundIn: []advRunning{}}
		seen := map[string]bool{}
		for _, p := range r.Products {
			where, ok := byName[p.Name]
			if !ok {
				o.Unmatched++
				continue
			}
			o.Products = append(o.Products, p)
			for _, w := range where {
				if k := w.Namespace + "/" + w.Workload + "/" + w.Container; !seen[k] {
					seen[k] = true
					o.Running = append(o.Running, w)
				}
			}
		}
		for _, id := range r.CVEIDs {
			o.ScannerFoundIn = append(o.ScannerFoundIn, byCVE[id]...)
		}
		if len(o.Running) == 0 && len(o.ScannerFoundIn) == 0 {
			notRunning++
			if !in.IncludeNotRunning {
				continue
			}
		}
		o.Line = advisory.Render(r, o.Products)
		out = append(out, o)
	}
	// Corroborated first, then exploited, then by severity claimed, newest first.
	rank := map[string]int{"critical": 0, "high": 1, "medium": 2, "low": 3, "unknown": 4}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (len(a.ScannerFoundIn) > 0) != (len(b.ScannerFoundIn) > 0) {
			return len(a.ScannerFoundIn) > 0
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
		"not_affecting_running_images": notRunning, "since_days": in.SinceDays, "scope": advisoriesScope}, nil
}

func advisoriesTool(h *handlers) mcp.Tool {
	return mcp.Tool{
		Name: "advisories", Title: "Security advisories",
		Description: "Security advisories from feeds, as fixed fields recorded by familiar's quarantined reader: " +
			"vulnerability class, attack vector, whether authentication is required, whether exploited in the wild, " +
			"severity as claimed, CVE IDs and affected products with versions. Only advisories whose products match " +
			"a running image, or whose CVE IDs the scanner found in a running container, are listed unless " +
			"include_not_running is set. Corroborated by the scanner first. " + advisoriesScope,
		InputSchema: mcp.Object(map[string]any{
			"include_not_running": mcp.Bool("Also list advisories that match nothing running (default false)"),
			"since_days":          mcp.Int("Only advisories published in the last N days (default 30)", 1, 365),
			"limit":               mcp.Int("Maximum advisories (default 20)", 1, 100),
		}),
		Handler: h.advisories,
	}
}
