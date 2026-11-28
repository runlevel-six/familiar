// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/kube"
	"github.com/runlevel-six/familiar/tools/internal/vulnintel"
)

// intelStaleAfter: the CronJob runs daily, so three days means it has
// failed at least twice (its own alert fires too).
const intelStaleAfter = 72 * time.Hour

// intelStatus is said in every result, so the agent knows whether "not in
// KEV" means checked or unknown.
type intelStatus struct {
	// Status is ok, stale (older than three days), missing (no ConfigMap or
	// no data yet), unreadable (API error), invalid (didn't decode) or
	// not_configured.
	Status         string `json:"status"`
	FetchedAt      string `json:"fetched_at,omitempty"`
	KEVCatalog     string `json:"kev_catalog,omitempty"`
	KEVEntries     int    `json:"kev_entries,omitempty"`
	EPSSScoreDate  string `json:"epss_score_date,omitempty"`
	EPSSModel      string `json:"epss_model,omitempty"`
	usable         bool
	fetchedAtValue time.Time
}

func (s intelStatus) note() string {
	switch s.Status {
	case "ok":
		return ""
	case "stale":
		return "Exploit intelligence is more than three days old: the vuln-intel CronJob is failing. KEV and EPSS fields may be out of date."
	default:
		return "No exploit intelligence (status " + s.Status + "): kev and epss fields are absent because they are unknown, not because a finding is unlisted."
	}
}

// loadIntel reads the vuln-intel ConfigMap. Failures are reported in the
// status, never fatal: the reports are still useful without it.
func (ix *index) loadIntel(ctx context.Context) (vulnintel.Intel, intelStatus) {
	if ix.intelPath == "" {
		return vulnintel.Intel{}, intelStatus{Status: "not_configured"}
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := ix.g.Get(ctx, ix.intelPath, &cm); err != nil {
		if errors.Is(err, kube.ErrNotFound) {
			return vulnintel.Intel{}, intelStatus{Status: "missing"}
		}
		return vulnintel.Intel{}, intelStatus{Status: "unreadable"}
	}
	raw, ok := cm.Data[vulnintel.ConfigMapKey]
	if !ok || raw == "" {
		return vulnintel.Intel{}, intelStatus{Status: "missing"}
	}
	in, err := vulnintel.Load([]byte(raw))
	if err != nil {
		return vulnintel.Intel{}, intelStatus{Status: "invalid"}
	}
	st := intelStatus{Status: "ok", usable: true, fetchedAtValue: in.FetchedAt,
		FetchedAt: in.FetchedAt.UTC().Format(time.RFC3339), KEVCatalog: in.KEV.CatalogVersion, KEVEntries: len(in.KEV.Entries),
		EPSSScoreDate: in.EPSS.ScoreDate, EPSSModel: in.EPSS.ModelVersion}
	if ix.now().Sub(in.FetchedAt) > intelStaleAfter {
		st.Status = "stale"
	}
	return in, st
}

// enrich adds KEV and EPSS to every finding, in place.
func enrich(ts []target, in vulnintel.Intel) {
	for i := range ts {
		for j := range ts[i].Vulns {
			v := &ts[i].Vulns[j]
			if e, ok := in.KEV.Entries[v.ID]; ok {
				v.KEV, v.KEVAdded, v.KEVRansomware = true, e.Added, e.Ransomware
			}
			if s, ok := in.EPSS.Scores[v.ID]; ok {
				p, q := s.Probability(), s.Percentile()
				v.EPSS, v.EPSSPercentile = &p, &q
			}
		}
	}
}
