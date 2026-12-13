// SPDX-License-Identifier: Apache-2.0

package history

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/rightsize"
)

// ADR0006Policy is the owner-endorsed method configuration (OD-9) for M2's
// first assessment; the policy document's data.rightsizing overrides each
// value (Q1: owner-controlled data, no rebuild).
func ADR0006Policy() rightsize.Policy {
	return rightsize.Policy{
		Window: 14 * 24 * time.Hour, Step: 5 * time.Minute, MinWindow: 7 * 24 * time.Hour, MinCoverage: 0.9,
		Margin: 0.20, PeakMargin: 0.10, FloorBytes: 32 << 20, MaxStepDown: 0.30, MinChange: 0.15,
		ProposalOnly: []string{"high", "protected", "unendorsed"}, Exclude: []string{"excluded"}, RoundToBytes: 16 << 20,
		MinSamples: 7 * 288 * 9 / 10, CycleDays: 7, ShortHistoryMargin: 0.10, ObservationPeriod: 7 * 24 * time.Hour, MinPostCoverage: 0.9,
	}
}

// Proposal is one workload container's recommendation with its evidence.
type Proposal struct {
	Workload  string `json:"workload"`
	Container string `json:"container"`
	rightsize.Recommendation
	SpanDays float64 `json:"span_days"`
}

// Report is the deterministic right-sizing assessment over a window:
// proposals only (D-07); nothing applies itself, and freed capacity is not
// Familiar's (T-23).
type Report struct {
	From      string         `json:"from"`
	To        string         `json:"to"`
	Policy    map[string]any `json:"policy"`
	Proposals []Proposal     `json:"proposals"`
	Summary   map[string]any `json:"summary"`
}

// Criticality says how a workload may be treated: "excluded" (never
// touched), "unendorsed"/"high"/"protected" (proposal-only), or anything
// else. M2.3's endorsed inventory will supply it; until then the caller
// marks everything unendorsed (ADR-0006: proposal-only).
type Criticality func(workload string) string

func (s *Store) Report(ctx context.Context, from, to time.Time, p rightsize.Policy, crit Criticality) (Report, error) {
	// The window starts no earlier than the first collected day: coverage
	// measures gaps in the history, and the method's span check measures
	// its length (days before collection began are neither).
	var first sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT min(day) FROM history_collection WHERE kind='workload' AND status='complete'`).Scan(&first); err != nil {
		return Report{}, err
	}
	if first.Valid {
		if f := dayStart(first.String); f.After(from) {
			from = f
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT workload, container FROM workload_daily WHERE day>=? AND day<? AND metric='mem_ws' ORDER BY workload, container`,
		dayKey(from), dayKey(to))
	if err != nil {
		return Report{}, err
	}
	type key struct{ w, c string }
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.w, &k.c); err != nil {
			rows.Close()
			return Report{}, err
		}
		keys = append(keys, k)
	}
	rows.Close()
	rep := Report{From: dayKey(from), To: dayKey(to), Proposals: []Proposal{}, Policy: map[string]any{
		"margin": p.Margin, "peak_margin": p.PeakMargin, "floor_bytes": p.FloorBytes, "max_step_down": p.MaxStepDown,
		"min_change": p.MinChange, "min_days": p.MinWindow.Hours() / 24, "min_coverage": p.MinCoverage, "cycle_days": p.CycleDays,
		"short_history_margin": p.ShortHistoryMargin}}
	counts := map[string]int{}
	var freed, added float64
	for _, k := range keys {
		win, err := s.Window(ctx, k.w, k.c, "mem_ws", "", from, to, MemV1, 300)
		if err != nil {
			return Report{}, err
		}
		u := Usage{Workload: k.w, Container: k.c}
		if err := s.facts(ctx, &u, from, to); err != nil {
			return Report{}, err
		}
		w := rightsize.Workload{ID: k.w + "/" + k.c, Criticality: crit(k.w)}
		if u.Request != nil {
			w.RequestBytes = *u.Request
		}
		if u.Limit != nil {
			w.LimitBytes = *u.Limit
			w.Guaranteed = u.Request != nil && *u.Request == *u.Limit // this container only: pod QoS needs every container
		}
		if u.Restarts != nil {
			w.Restarts = *u.Restarts
		}
		if u.OOMDays != nil {
			w.OOMKills = *u.OOMDays
		}
		st := Stats(win)
		r := rightsize.RecommendFromStats(w.ID, st, w, p)
		if strings.Contains(k.w, "/StaticPod/") {
			// The kubelet runs static pods from node manifests: never
			// scheduled and never evicted (critical), so a request only
			// takes schedulable room. Their use stays in the row.
			r = rightsize.Recommendation{Workload: r.Workload, Action: rightsize.Exclude, CurrentBytes: r.CurrentBytes, Stats: r.Stats,
				Reasons: []string{"kubelet-managed static pod: never scheduled or evicted, so a memory request would only take schedulable room (not right-sized; its use is still reported)"}}
		} else if u.Request == nil {
			r.Reasons = append(r.Reasons, "no memory request is set (kube-state-metrics reports none)")
		}
		rep.Proposals = append(rep.Proposals, Proposal{Workload: k.w, Container: k.c, Recommendation: r, SpanDays: st.Span.Hours() / 24})
		counts[string(r.Action)]++
		switch r.Action {
		case rightsize.Decrease:
			freed += r.SchedulingDelta
		case rightsize.Increase:
			added -= r.SchedulingDelta
		}
	}
	// Largest changes first; deferred and kept after.
	sort.SliceStable(rep.Proposals, func(i, j int) bool {
		a, b := rep.Proposals[i], rep.Proposals[j]
		ra, rb := rank(a.Action), rank(b.Action)
		if ra != rb {
			return ra < rb
		}
		return abs(a.SchedulingDelta) > abs(b.SchedulingDelta)
	})
	rep.Summary = map[string]any{"actions": counts, "requests_freed_bytes": freed, "requests_added_bytes": added,
		"note": "scheduling headroom from proposals, not physical risk; every proposal needs the owner's approval"}
	agg := map[string]float64{}
	for metric, fn := range map[string]string{"workload_mem_ws": "max", "requests_mem": "max", "node_mem_available": "min"} {
		var v sql.NullFloat64
		if err := s.db.QueryRowContext(ctx, `SELECT `+fn+`(max) FROM cluster_15m WHERE metric=? AND ts>=? AND ts<?`, metric, from.Unix(), to.Unix()).Scan(&v); err != nil {
			return Report{}, err
		}
		if v.Valid {
			agg[metric] = v.Float64
			rep.Summary["cluster_"+metric+"_"+fn] = v.Float64
		}
	}
	// Physical risk apart from scheduling headroom (T-19, ADR-0006 Q7): the
	// aggregate working set's peak is what the workloads used at the same
	// moment (correlated peaks included). Requests after every proposal
	// below that peak would let scheduling promise memory the node has
	// already needed at once.
	if req, ok := agg["requests_mem"]; ok {
		after := req - freed + added
		rep.Summary["requests_after_proposals_bytes"] = after
		if peak, ok := agg["workload_mem_ws"]; ok {
			rep.Summary["aggregate_peak_working_set_bytes"] = peak
			if after < peak {
				rep.Summary["physical_check"] = "requests after these proposals would be below the observed aggregate peak working set: scheduling could overcommit physical memory; apply fewer reductions"
			} else {
				rep.Summary["physical_check"] = "requests after these proposals stay above the observed aggregate peak working set"
			}
		}
	}
	return rep, nil
}

func rank(a rightsize.Action) int {
	switch a {
	case rightsize.Increase:
		return 0
	case rightsize.Decrease:
		return 1
	case rightsize.Keep:
		return 2
	case rightsize.Defer:
		return 3
	}
	return 4
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}
