// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"math"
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
	mux.HandleFunc("GET /api/resources/patches", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		s.patches(w, r, false)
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
	mux.HandleFunc("GET /w/resources/patches", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		// Patches carry inventory facts (live requests, sources): both reads.
		if s.siteRead(w, r, wc, "history.read", "history:site", "resource history") &&
			s.siteRead(w, r, wc, "inventory.read", "inventory:site", "the inventory") {
			s.patches(w, r, true)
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

// report computes the right-sizing report for ?days= and ?action=; hide
// drops familiar's own workloads (the worker's view).
func (s *Service) report(w http.ResponseWriter, r *http.Request, hide bool) (history.Report, bool) {
	days := 14
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			fail(w, 400, "days: 1-365")
			return history.Report{}, false
		}
		days = n
	}
	to := s.now().UTC().Truncate(24 * time.Hour)
	cu, err := s.Ctl.Curated(r.Context())
	if err != nil {
		fail(w, 500, "internal error")
		return history.Report{}, false
	}
	rep, err := s.historyStore().Report(r.Context(), to.AddDate(0, 0, -days), to, s.rightsizingPolicy(), criticality(cu))
	if err != nil {
		fail(w, 500, "internal error")
		return history.Report{}, false
	}
	var actions []string // ?action=increase,decrease: only these (the summary still counts all)
	if v := r.URL.Query().Get("action"); v != "" {
		actions = strings.Split(v, ",")
	}
	prefix := r.URL.Query().Get("workload")
	out := rep.Proposals[:0]
	for _, p := range rep.Proposals {
		if hide && history.HiddenWorkload(p.Workload) {
			continue
		}
		if actions != nil && !slices.Contains(actions, string(p.Action)) {
			continue
		}
		if !strings.HasPrefix(p.Workload, prefix) {
			continue
		}
		out = append(out, p)
	}
	rep.Proposals = out
	return rep, true
}

func (s *Service) rightsizingReport(w http.ResponseWriter, r *http.Request, hide bool) {
	rep, ok := s.report(w, r, hide)
	if !ok {
		return
	}
	if r.URL.Query().Get("format") == "compact" {
		writeJSON(w, 200, compactReport(rep))
		return
	}
	writeJSON(w, 200, rep)
}

// compactReport is the report as rows of Mi figures: about a third of the
// JSON, for the model's context (every later call carries it again).
func compactReport(rep history.Report) map[string]any {
	m := func(b float64) int64 { return int64(math.Ceil(b / (1 << 20))) }
	rows := make([][]any, 0, len(rep.Proposals))
	for _, p := range rep.Proposals {
		var flags []string
		for _, f := range []struct {
			on   bool
			name string
		}{{p.OwnerReview, "owner_review"}, {p.QoSChange, "qos_change"}, {p.LimitReview, "limit_review"}} {
			if f.on {
				flags = append(flags, f.name)
			}
		}
		rows = append(rows, []any{p.Workload, p.Container, p.Action, m(p.CurrentBytes), m(p.ProposedBytes), m(p.TargetBytes),
			m(p.Stats.P95), m(p.Stats.P99), m(p.Stats.Max), math.Round(p.Stats.Coverage * 100), math.Round(p.SpanDays*10) / 10,
			strings.Join(flags, ","), strings.Join(p.Reasons, "; ")})
	}
	return map[string]any{"from": rep.From, "to": rep.To, "policy": rep.Policy, "summary": rep.Summary,
		"columns": []string{"workload", "container", "action", "current_mi", "proposed_mi", "target_mi", "p95_mi", "p99_mi", "max_mi",
			"coverage_pct", "span_days", "flags", "reasons"},
		"rows": rows}
}

// patches renders each increase and decrease as an exact, reviewable patch
// (M2.5), with what the inventory knows of the live request, limit and
// GitOps source. Proposals that can't be rendered are listed with why.
func (s *Service) patches(w http.ResponseWriter, r *http.Request, hide bool) {
	q := r.URL.Query()
	if q.Get("action") == "" {
		q.Set("action", "increase,decrease")
		r.URL.RawQuery = q.Encode()
	}
	rep, ok := s.report(w, r, hide)
	if !ok {
		return
	}
	out, skipped := []history.Patch{}, []string{}
	for _, p := range rep.Proposals {
		live, err := s.liveContainer(r.Context(), p.Workload, p.Container)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		pt, err := history.RenderPatch(p, live)
		if err != nil {
			skipped = append(skipped, err.Error())
			continue
		}
		out = append(out, pt)
	}
	writeJSON(w, 200, map[string]any{"from": rep.From, "to": rep.To, "patches": out, "skipped": skipped,
		"note": "strategic-merge patches of the memory request only, rendered from the report; nothing applies them. Apply through the source repository (kustomize patches, or the chart's values) after review."})
}

// liveContainer: the container's memory request and limit as the inventory
// last saw them, and the Argo CD application (and its source) deploying the
// workload.
func (s *Service) liveContainer(ctx context.Context, workload, container string) (history.Live, error) {
	var live history.Live
	parts := strings.Split(workload, "/")
	if len(parts) != 4 {
		return live, nil
	}
	ents, err := s.Ctl.Inventory(ctx, "workload", parts[1], workload, 5)
	if err != nil {
		return live, err
	}
	for _, e := range ents {
		if e.ID != workload {
			continue
		}
		cs, _ := e.Attrs["containers"].([]any)
		for _, c := range cs {
			cm, _ := c.(map[string]any)
			if cm["name"] != container {
				continue
			}
			res, _ := cm["resources"].(map[string]any)
			get := func(k string) string {
				v, _ := res[k].(map[string]any)
				m, _ := v["memory"].(string)
				return m
			}
			live.Found, live.Request, live.Limit = true, get("requests"), get("limits")
		}
	}
	rels, err := s.Ctl.InventoryRelations(ctx, workload)
	if err != nil {
		return live, err
	}
	for _, rel := range rels {
		if rel.Rel != "deploys" || rel.To != workload || !strings.HasPrefix(rel.From, "argoapp/") || rel.Stale {
			continue
		}
		app := strings.Split(rel.From, "/")
		live.App = app[len(app)-1]
		apps, err := s.Ctl.Inventory(ctx, "argoapp", "", rel.From, 5)
		if err != nil {
			return live, err
		}
		for _, a := range apps {
			if a.ID == rel.From {
				live.Path, _ = a.Attrs["path"].(string)
			}
		}
		srcs, err := s.Ctl.InventoryRelations(ctx, rel.From)
		if err != nil {
			return live, err
		}
		for _, x := range srcs {
			if x.From == rel.From && x.Rel == "source" {
				live.Repo = strings.TrimPrefix(x.To, "repo/")
			}
		}
		break
	}
	return live, nil
}
