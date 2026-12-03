// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/govuln"
	"github.com/runlevel-six/familiar/tools/internal/kube"
)

// Go reachability (design §6.1, D27 step 3). The scanner doesn't analyse
// compiled Go binaries; the govuln CronJob (beside it, outside familiar)
// runs govulncheck on every Go binary in the running images and writes the
// results to a ConfigMap. Its findings are merged into each container's
// scanned findings here, so every tool sees them: called and imported ones
// as findings with a reachability, module-only ("required") ones counted.

// goStaleAfter: the CronJob runs nightly, so two days means it has failed
// at least once (GovulnStale fires too).
const goStaleAfter = 48 * time.Hour

var goCVERe = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,7}$`)

// goStatus is said in results, so "no Go findings" can be told from "not
// checked".
type goStatus struct {
	// Status is ok, stale, missing, unreadable, invalid or not_configured.
	Status      string `json:"status"`
	GeneratedAt string `json:"generated_at,omitempty"`
	DBModified  string `json:"db_last_modified,omitempty"`
	Invalid     int    `json:"invalid_findings,omitempty"`
}

func (ix *index) loadGovuln(ctx context.Context) (map[string][]govuln.BinaryResult, goStatus) {
	if ix.govulnPath == "" {
		return nil, goStatus{Status: "not_configured"}
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := ix.g.Get(ctx, ix.govulnPath, &cm); err != nil {
		if errors.Is(err, kube.ErrNotFound) {
			return nil, goStatus{Status: "missing"}
		}
		return nil, goStatus{Status: "unreadable"}
	}
	raw := cm.Data[govuln.ConfigMapKey]
	if raw == "" {
		return nil, goStatus{Status: "missing"}
	}
	var out govuln.Output
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, goStatus{Status: "invalid"}
	}
	st := goStatus{Status: "ok", GeneratedAt: out.GeneratedAt, DBModified: out.DBModified}
	if t, err := time.Parse(time.RFC3339, out.GeneratedAt); err != nil || ix.now().Sub(t) > goStaleAfter {
		st.Status = "stale"
	}
	byImage := map[string][]govuln.BinaryResult{}
	for _, ir := range out.Images {
		if ir.Status != "ok" {
			continue
		}
		var bins []govuln.BinaryResult
		for _, b := range ir.Binaries {
			if !govuln.PathRe.MatchString(b.Path) {
				b.Path = "(unprintable path)"
			}
			fs := b.Findings[:0]
			for _, f := range b.Findings {
				if govuln.Valid(f) {
					fs = append(fs, f)
				} else {
					st.Invalid++
				}
			}
			b.Findings = fs
			bins = append(bins, b)
		}
		for _, img := range ir.Images {
			byImage[img] = bins
		}
	}
	return byImage, st
}

// mergeGo adds Go findings to the targets of the running containers whose
// image govuln checked. A container without a scanner report gets nothing:
// it must keep reading as not scanned, never as clean.
func mergeGo(ts []target, run []running, byImage map[string][]govuln.BinaryResult) {
	idx := map[string]int{}
	for i, t := range ts {
		k := t.Namespace + "/" + t.Workload + "/" + t.Container
		if j, ok := idx[k]; !ok || t.ScannedAt.After(ts[j].ScannedAt) {
			idx[k] = i
		}
	}
	done := map[string]bool{}
	for _, r := range run {
		k := r.Namespace + "/" + r.Workload + "/" + r.Container
		bins, ok := byImage[r.Image]
		i, scanned := idx[k]
		if !ok || !scanned || done[k] {
			continue
		}
		done[k] = true
		t := &ts[i]
		t.GoChecked = true
		seen := map[string]bool{}
		for _, b := range bins {
			t.GoBinaries++
			for _, f := range b.Findings {
				if f.Level == govuln.Required {
					t.GoRequired++
					continue
				}
				if seen[f.ID+" "+b.Path] {
					continue
				}
				seen[f.ID+" "+b.Path] = true
				id := f.ID
				for _, a := range f.Aliases {
					if goCVERe.MatchString(a) {
						id = a
						break
					}
				}
				t.Vulns = append(t.Vulns, vuln{ID: id, Severity: "UNKNOWN", VendorSeverity: "UNKNOWN",
					Package: f.Module, Installed: f.Found, Fixed: f.Fixed,
					GoID: f.ID, Binary: b.Path, Reachability: f.Level, Symbols: f.Symbols})
			}
		}
	}
}

// goInfo returns the Go reachability status (after a refresh).
func (ix *index) goInfo() goStatus {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.golang
}
