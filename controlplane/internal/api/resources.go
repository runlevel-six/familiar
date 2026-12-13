// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/history"
	"github.com/runlevel-six/familiar/controlplane/internal/rightsize"
)

// Resource history (M2.4, ADR-0008): what workloads used, from the
// control plane's own collection. Evidence only (H11): nothing here reaches
// policy, admission or grants.

func (s *Service) historyStore() *history.Store { return history.NewStore(s.Ctl.DB()) }

// usageWindow reads ?days= (1..365, default 14) and ?workload= (an id
// prefix, e.g. workload/<namespace>/).
func (s *Service) usage(w http.ResponseWriter, r *http.Request, limit int) ([]history.Usage, bool) {
	days := 14
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			fail(w, 400, "days: 1-365")
			return nil, false
		}
		days = n
	}
	prefix := r.URL.Query().Get("workload")
	if len(prefix) > 300 {
		fail(w, 400, "workload: an id prefix")
		return nil, false
	}
	to := s.now().UTC().Truncate(24 * time.Hour)
	us, err := s.historyStore().Usage(r.Context(), to.AddDate(0, 0, -days), to, prefix, limit, 300)
	if err != nil {
		fail(w, 500, "internal error")
		return nil, false
	}
	return us, true
}

func (s *Service) ownerResources(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/resources/usage", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		if us, ok := s.usage(w, r, 1000); ok {
			writeJSON(w, 200, map[string]any{"usage": us})
		}
	}))
	mux.HandleFunc("GET /api/resources/rightsizing", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		s.rightsizingReport(w, r, false)
	}))
	mux.HandleFunc("GET /api/resources/collections", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		cs, err := s.historyStore().Collections(r.Context(), 60)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"days": cs})
	}))
}

func (s *Service) workerResourceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /w/resources/rightsizing", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		if s.siteRead(w, r, wc, "history.read", "history:site", "resource history") {
			s.rightsizingReport(w, r, true)
		}
	}))
	mux.HandleFunc("GET /w/resources/usage", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		if !s.siteRead(w, r, wc, "history.read", "history:site", "resource history") {
			return
		}
		us, ok := s.usage(w, r, 400)
		if !ok {
			return
		}
		out := us[:0]
		for _, u := range us {
			if !history.HiddenWorkload(u.Workload) {
				out = append(out, u)
			}
		}
		writeJSON(w, 200, map[string]any{"usage": out, "note": "quantiles are histogram bucket upper edges (at most 10% high); max is exact; nil facts are unavailable, not zero"})
	}))
}

// rightsizingPolicy: ADR-0006's endorsed values, each overridable by the
// policy document's data.rightsizing.<name> (Q1: owner-controlled data).
func (s *Service) rightsizingPolicy() rightsize.Policy {
	p := history.ADR0006Policy()
	num := func(name string, set func(float64)) {
		if v, ok := s.Policy.DataNumber("rightsizing." + name); ok && v >= 0 {
			set(v)
		}
	}
	num("margin", func(v float64) { p.Margin = v })
	num("peak_margin", func(v float64) { p.PeakMargin = v })
	num("floor_mib", func(v float64) { p.FloorBytes = v * (1 << 20) })
	num("max_step_down", func(v float64) { p.MaxStepDown = min(v, 1) })
	num("min_change", func(v float64) { p.MinChange = v })
	num("min_days", func(v float64) { p.MinWindow = time.Duration(v * 24 * float64(time.Hour)) })
	num("min_coverage", func(v float64) { p.MinCoverage = min(v, 1) })
	num("short_history_margin", func(v float64) { p.ShortHistoryMargin = v })
	num("cycle_days", func(v float64) { p.CycleDays = int(v) })
	p.MinSamples = int(p.MinWindow/p.Step) * 9 / 10
	return p
}

// criticality from the owner's endorsements (M2.3): familiar's own
// namespaces are always excluded (T-23); "unmanaged" is excluded; protected
// and observe-only resources are proposal-only; no accepted criticality means unendorsed,
// which is proposal-only too (ADR-0006).
func criticality(cu controller.Curated) history.Criticality {
	return func(workload string) string {
		switch {
		case history.HiddenWorkload(workload), cu.Value(workload, "management") == "unmanaged", cu.Value(workload, "criticality") == "excluded":
			return "excluded" // every exclusion first
		case cu.Value(workload, "protected") == "true", cu.Value(workload, "management") == "observe-only":
			return "protected" // proposal-only: the owner reviews each one
		}
		if c := cu.Value(workload, "criticality"); c != "" {
			return c
		}
		return "unendorsed"
	}
}

func (s *Service) rightsizingReport(w http.ResponseWriter, r *http.Request, hide bool) {
	days := 14
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			fail(w, 400, "days: 1-365")
			return
		}
		days = n
	}
	to := s.now().UTC().Truncate(24 * time.Hour)
	cu, err := s.Ctl.Curated(r.Context())
	if err != nil {
		fail(w, 500, "internal error")
		return
	}
	rep, err := s.historyStore().Report(r.Context(), to.AddDate(0, 0, -days), to, s.rightsizingPolicy(), criticality(cu))
	if err != nil {
		fail(w, 500, "internal error")
		return
	}
	var actions []string // ?action=increase,decrease: only these (the summary still counts all)
	if v := r.URL.Query().Get("action"); v != "" {
		actions = strings.Split(v, ",")
	}
	out := rep.Proposals[:0]
	for _, p := range rep.Proposals {
		if hide && history.HiddenWorkload(p.Workload) {
			continue
		}
		if actions != nil && !slices.Contains(actions, string(p.Action)) {
			continue
		}
		out = append(out, p)
	}
	rep.Proposals = out
	writeJSON(w, 200, rep)
}
