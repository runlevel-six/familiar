// SPDX-License-Identifier: Apache-2.0

// Package rightsize is the E-07 spike: the deterministic part of design
// §9.2's right-sizing method. It turns per-pod memory series into
// per-workload statistics and a recommendation under an owner-approved
// policy (data, not code). It never applies anything; the agent interprets
// the result and the owner approves exact diffs. Not production code.
package rightsize

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"
)

// Sample is one point. For memory, V is the peak within the step
// (max_over_time at query time), so downsampling can't hide spikes.
type Sample struct {
	T time.Time
	V float64
}

// PodSeries is one pod's usage. Pods are ephemeral: a workload's history is
// the union of its pods' series (rollouts, restarts, replicas).
type PodSeries struct {
	Pod     string
	Samples []Sample
}

// Workload is everything the method knows about one workload-container.
type Workload struct {
	ID          string // canonical, e.g. deploy:ns/name/container
	Namespace   string
	Criticality string // from the endorsed inventory: low | medium | high | protected
	// Requests and limits now (bytes); LimitBytes 0 = no limit.
	RequestBytes, LimitBytes float64
	// Guaranteed means every container's requests equal limits today.
	Guaranteed bool
	// PodLevel: usage comes from the pod cgroup (Kata: the VM, which includes
	// the runtime overhead); compare with RequestBytes + OverheadBytes.
	PodLevel      bool
	OverheadBytes float64
	Pods          []PodSeries
	Restarts      int // container restarts in the window
	OOMKills      int // OOMKilled terminations in the window
	// The last approved change (OD-9 requirement 8): no further reduction
	// until the observation period has passed with enough coverage and the
	// workload stayed healthy; an unhealthy result recommends rollback.
	LastChangeAt       time.Time
	PreviousRequest    float64 // request before the last change (rollback target)
	PostChangeCoverage float64
	PostChangeHealthy  *bool
}

// Policy is owner-approved configuration (design §9.2, ADR-0006): data,
// not code. No universal rule.
type Policy struct {
	Window       time.Duration // analysis window requested
	Step         time.Duration // sample step
	MinWindow    time.Duration // shorter history ⇒ defer (a minimum, not a guarantee)
	MinCoverage  float64       // fraction of steps with data ⇒ else defer
	Margin       float64       // target ≥ P99 × (1+Margin)
	PeakMargin   float64       // target ≥ max × (1+PeakMargin)
	FloorBytes   float64       // never propose below
	MaxStepDown  float64       // one reduction may cut at most this fraction
	MinChange    float64       // smaller reductions are not worth a rollout (never applied to increases)
	ProposalOnly []string      // criticalities that are proposal-only (owner review)
	Exclude      []string      // criticalities never touched
	RoundToBytes float64       // round proposals up to this (e.g. 16 MiB)
	MinSamples   int
	// Cycles not yet observed twice (e.g. a weekly job seen once) get an
	// extra margin (OD-3 requirement 10, OD-9 requirement 4).
	CycleDays          int
	ShortHistoryMargin float64
	ObservationPeriod  time.Duration // after an approved change
	MinPostCoverage    float64
}

type Action string

const (
	Decrease Action = "decrease"
	Increase Action = "increase"
	Keep     Action = "keep"
	Defer    Action = "defer"   // not enough evidence
	Exclude  Action = "exclude" // policy excludes it
)

type Stats struct {
	Samples           int           `json:"samples"`
	Coverage          float64       `json:"coverage"` // fraction of steps with at least one pod sample
	Span              time.Duration `json:"-"`
	P50               float64       `json:"p50"`
	P95               float64       `json:"p95"`
	P99               float64       `json:"p99"`
	Max               float64       `json:"max"`
	Pods              int           `json:"revisions_or_pods"`
	MaxConcurrentPods int           `json:"-"`
}

type Recommendation struct {
	Workload        string   `json:"-"`
	Action          Action   `json:"action"`
	CurrentBytes    float64  `json:"current_bytes"`  // request (+ overhead when pod-level)
	TargetBytes     float64  `json:"target_bytes"`   // where the evidence points (request, without overhead)
	ProposedBytes   float64  `json:"proposed_bytes"` // next incremental request (without overhead)
	Stats           Stats    `json:"stats"`
	Reasons         []string `json:"reasons"`
	OwnerReview     bool     `json:"owner_review"`     // proposal-only criticality, QoS change, limit change
	QoSChange       bool     `json:"qos_change"`       // Guaranteed → Burstable if only the request drops
	LimitReview     bool     `json:"limit_review"`     // the limit would be below the proposal or must change with it
	SchedulingDelta float64  `json:"scheduling_delta"` // bytes of requests freed (positive) or added (negative)
}

// Analyze computes statistics over the pooled samples of all the workload's
// pods: percentiles of the raw distribution, never an average of per-pod
// percentiles.
func Analyze(w Workload, p Policy, from, to time.Time) Stats {
	var vals []float64
	steps := map[int64]int{} // step index → pods with a sample (concurrency, coverage)
	var first, last time.Time
	for _, ps := range w.Pods {
		for _, s := range ps.Samples {
			if s.T.Before(from) || s.T.After(to) || math.IsNaN(s.V) {
				continue
			}
			vals = append(vals, s.V)
			steps[s.T.Sub(from).Milliseconds()/p.Step.Milliseconds()]++
			if first.IsZero() || s.T.Before(first) {
				first = s.T
			}
			if s.T.After(last) {
				last = s.T
			}
		}
	}
	st := Stats{Samples: len(vals), Pods: len(w.Pods)}
	total := int(to.Sub(from)/p.Step) + 1
	st.Coverage = float64(len(steps)) / float64(total)
	if !first.IsZero() {
		st.Span = last.Sub(first) + p.Step // each sample covers one step
	}
	for _, n := range steps {
		st.MaxConcurrentPods = max(st.MaxConcurrentPods, n)
	}
	if len(vals) == 0 {
		return st
	}
	sort.Float64s(vals)
	q := func(f float64) float64 { // nearest-rank
		return vals[int(math.Ceil(f*float64(len(vals))))-1]
	}
	st.P50, st.P95, st.P99, st.Max = q(0.50), q(0.95), q(0.99), vals[len(vals)-1]
	return st
}

func roundUp(v, to float64) float64 {
	if to <= 0 {
		return v
	}
	return math.Ceil(v/to) * to
}

// Recommend applies the policy to a workload's raw samples.
func Recommend(w Workload, p Policy, from, to time.Time) Recommendation {
	return RecommendFromStats(w.ID, Analyze(w, p, from, to), w, p)
}

// RecommendFromStats applies the policy to statistics from any source (raw
// samples, or merged daily histograms whose percentiles are upper bucket
// edges, at most 10% high: conservative, so no extra margin is added for the
// approximation). Only memory requests are sized here; limits are never
// changed by this method (OD-9 requirements 2, 3). Missing data is never
// zero; insufficient evidence defers; restarts and OOM kills block
// reductions; reduction thresholds never suppress a necessary increase.
func RecommendFromStats(id string, st Stats, w Workload, p Policy) Recommendation {
	r := Recommendation{Workload: id, Stats: st, CurrentBytes: w.RequestBytes}
	ov := w.OverheadBytes * b2f(w.PodLevel)
	r.CurrentBytes += ov
	if w.PodLevel {
		r.Reasons = append(r.Reasons, "pod-level usage (includes runtime overhead) compared with request + overhead")
	}
	if slices.Contains(p.Exclude, w.Criticality) {
		r.Action = Exclude
		r.Reasons = append(r.Reasons, "criticality "+w.Criticality+" excluded by policy")
		return r
	}
	switch {
	case st.Samples < p.MinSamples:
		r.Action = Defer
		r.Reasons = append(r.Reasons, fmt.Sprintf("only %d samples", st.Samples))
		return r
	case st.Span < p.MinWindow:
		r.Action = Defer
		r.Reasons = append(r.Reasons, fmt.Sprintf("history %v shorter than %v", st.Span.Round(time.Hour), p.MinWindow))
		return r
	case st.Coverage < p.MinCoverage:
		r.Action = Defer
		r.Reasons = append(r.Reasons, fmt.Sprintf("coverage %.0f%% below %.0f%%", st.Coverage*100, p.MinCoverage*100))
		return r
	}
	margin := p.Margin
	if p.CycleDays > 0 && st.Span < time.Duration(2*p.CycleDays)*24*time.Hour {
		margin += p.ShortHistoryMargin
		r.Reasons = append(r.Reasons, fmt.Sprintf("history %v covers fewer than two %d-day cycles: +%.0f%% margin",
			st.Span.Round(time.Hour), p.CycleDays, p.ShortHistoryMargin*100))
	}
	need := max(st.P99*(1+margin), st.Max*(1+p.PeakMargin), p.FloorBytes+ov)
	if w.OOMKills > 0 {
		// Observed usage is truncated by the limit: the real need is unknown.
		need = max(need, r.CurrentBytes*1.25, st.Max*1.25)
		r.Reasons = append(r.Reasons, fmt.Sprintf("%d OOM kills: usage is capped by the limit, so its peak understates need", w.OOMKills))
	}
	need = roundUp(need, p.RoundToBytes)
	target := need
	delta := (need - r.CurrentBytes) / r.CurrentBytes
	changed := !w.LastChangeAt.IsZero() && p.ObservationPeriod > 0
	switch {
	case changed && w.PostChangeHealthy != nil && !*w.PostChangeHealthy && w.PreviousRequest > w.RequestBytes:
		r.Action = Increase
		need = max(need, roundUp(w.PreviousRequest+ov, p.RoundToBytes))
		target = need
		r.Reasons = append(r.Reasons, "unhealthy after the last change: roll back to the previous request")
	case need > r.CurrentBytes:
		r.Action = Increase
		r.Reasons = append(r.Reasons, fmt.Sprintf("undersized: P99 %s, max %s vs current %s", mib(st.P99), mib(st.Max), mib(r.CurrentBytes)))
	case w.OOMKills > 0 || w.Restarts > 0:
		r.Action, need = Keep, r.CurrentBytes
		r.Reasons = append(r.Reasons, fmt.Sprintf("%d restarts / %d OOM kills in the window: no reduction", w.Restarts, w.OOMKills))
	case delta > -p.MinChange:
		r.Action, need = Keep, r.CurrentBytes
		r.Reasons = append(r.Reasons, "reduction below threshold")
	case changed && (time.Since(w.LastChangeAt) < p.ObservationPeriod || w.PostChangeCoverage < p.MinPostCoverage || w.PostChangeHealthy == nil):
		r.Action, need = Keep, r.CurrentBytes
		r.Reasons = append(r.Reasons, "observing the last change: elapsed time, post-change coverage or health not yet sufficient for another cut")
	default:
		r.Action = Decrease
		if floor := r.CurrentBytes * (1 - p.MaxStepDown); need < floor {
			need = roundUp(floor, p.RoundToBytes)
			r.Reasons = append(r.Reasons, fmt.Sprintf("step limited to %.0f%%; target %s reached in further steps after observation", p.MaxStepDown*100, mib(target-ov)))
		}
		r.Reasons = append(r.Reasons, fmt.Sprintf("P99 %s, max %s, request %s", mib(st.P99), mib(st.Max), mib(r.CurrentBytes)))
	}
	r.ProposedBytes, r.TargetBytes = need-ov, target-ov
	r.SchedulingDelta = r.CurrentBytes - need
	if r.Action == Decrease && w.Guaranteed {
		r.QoSChange, r.LimitReview = true, true
		r.Reasons = append(r.Reasons, "Guaranteed QoS: lowering only the request makes it Burstable (eviction order changes); the limit needs review")
	}
	if w.LimitBytes > 0 && r.ProposedBytes > w.LimitBytes {
		r.LimitReview = true
		r.Reasons = append(r.Reasons, "proposed request above the current limit: a separately justified limit change is needed")
	}
	r.OwnerReview = r.QoSChange || r.LimitReview || slices.Contains(p.ProposalOnly, w.Criticality)
	return r
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func mib(v float64) string { return fmt.Sprintf("%.0fMi", v/(1<<20)) }

// Aggregate is the cumulative view design §9.2 asks for: scheduling headroom
// is not physical memory. Correlated peaks: the maximum, over time, of the
// summed usage of the changed workloads, compared with their summed new
// requests.
type Aggregate struct {
	Workloads            int
	SchedulingFreedBytes float64 // Σ request decreases − Σ increases
	SumOfPeaksBytes      float64 // Σ individual maxima (pessimistic)
	CorrelatedPeakBytes  float64 // max_t Σ usage(t) (actual simultaneous peak)
	SumProposedBytes     float64
	PeakExceedsProposed  bool // simultaneous usage above the summed new requests
	PeakAt               time.Time
}

func AggregateOf(ws []Workload, recs []Recommendation, p Policy, from, to time.Time) Aggregate {
	a := Aggregate{}
	byID := map[string]Recommendation{}
	for _, r := range recs {
		byID[r.Workload] = r
	}
	sum := map[int64]float64{}
	for _, w := range ws {
		r, ok := byID[w.ID]
		if !ok || (r.Action != Decrease && r.Action != Increase) {
			continue
		}
		a.Workloads++
		a.SchedulingFreedBytes += r.SchedulingDelta
		a.SumOfPeaksBytes += r.Stats.Max
		a.SumProposedBytes += r.ProposedBytes + w.OverheadBytes*b2f(w.PodLevel)
		// Per step, the workload's usage is the sum over its concurrent pods.
		per := map[int64]float64{}
		for _, ps := range w.Pods {
			for _, s := range ps.Samples {
				if s.T.Before(from) || s.T.After(to) {
					continue
				}
				per[s.T.Sub(from).Milliseconds()/p.Step.Milliseconds()] += s.V
			}
		}
		for k, v := range per {
			sum[k] += v
		}
	}
	for k, v := range sum {
		if v > a.CorrelatedPeakBytes {
			a.CorrelatedPeakBytes = v
			a.PeakAt = from.Add(time.Duration(k) * p.Step)
		}
	}
	a.PeakExceedsProposed = a.CorrelatedPeakBytes > a.SumProposedBytes
	return a
}

// CounterRate converts a cumulative counter (e.g. CPU seconds) to per-second
// rates, treating a decrease as a reset (the new value is the increase since
// the reset), and skipping gaps longer than maxGap rather than spreading the
// increase over them.
func CounterRate(s []Sample, maxGap time.Duration) []Sample {
	var out []Sample
	for i := 1; i < len(s); i++ {
		dt := s[i].T.Sub(s[i-1].T)
		if dt <= 0 || dt > maxGap {
			continue
		}
		inc := s[i].V - s[i-1].V
		if inc < 0 {
			inc = s[i].V // reset
		}
		out = append(out, Sample{T: s[i].T, V: inc / dt.Seconds()})
	}
	return out
}
