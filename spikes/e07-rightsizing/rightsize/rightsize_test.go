// SPDX-License-Identifier: Apache-2.0

package rightsize

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

const Mi = 1 << 20

var (
	t0   = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	step = 5 * time.Minute
	days = 14
	end  = t0.Add(time.Duration(days) * 24 * time.Hour)
)

func policy() Policy {
	return Policy{Window: 14 * 24 * time.Hour, Step: step, MinWindow: 7 * 24 * time.Hour, MinCoverage: 0.9,
		Margin: 0.15, PeakMargin: 0, FloorBytes: 32 * Mi, MaxStepDown: 0.5, MinChange: 0.10,
		ProposalOnly: []string{"high"}, Exclude: []string{"protected"}, RoundToBytes: 16 * Mi, MinSamples: 500}
}

// series makes one pod's samples from f(t) over [a,b).
func series(pod string, a, b time.Time, f func(time.Time) float64) PodSeries {
	ps := PodSeries{Pod: pod}
	for t := a; t.Before(b); t = t.Add(step) {
		if v := f(t); !math.IsNaN(v) {
			ps.Samples = append(ps.Samples, Sample{T: t, V: v})
		}
	}
	return ps
}

func flat(v float64) func(time.Time) float64 { return func(time.Time) float64 { return v } }

func wl(id string, req float64, pods ...PodSeries) Workload {
	return Workload{ID: id, Namespace: "app", Criticality: "low", RequestBytes: req, Pods: pods}
}

func rec(t *testing.T, w Workload) Recommendation {
	t.Helper()
	r := Recommend(w, policy(), t0, end)
	t.Logf("%s: %s %s → %s (%v)", w.ID, r.Action, mib(r.CurrentBytes), mib(r.ProposedBytes), r.Reasons)
	return r
}

func TestSteadyOverallocationDecreasesWithMarginAndStepLimit(t *testing.T) {
	r := rec(t, wl("steady", 512*Mi, series("p1", t0, end, flat(100*Mi))))
	// need = max(100×1.15, 100) = 115 → 128 rounded; step limit 50% ⇒ 256.
	if r.Action != Decrease || r.ProposedBytes != 256*Mi || r.SchedulingDelta != 256*Mi {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(strings.Join(r.Reasons, " "), "step limited") {
		t.Fatal("step limit not reported")
	}
	r = rec(t, wl("steady2", 160*Mi, series("p1", t0, end, flat(100*Mi))))
	if r.Action != Decrease || r.ProposedBytes != 128*Mi {
		t.Fatalf("%+v", r)
	}
}

func TestUndersizedIncreases(t *testing.T) {
	r := rec(t, wl("hungry", 128*Mi, series("p1", t0, end, flat(200*Mi))))
	if r.Action != Increase || r.ProposedBytes < 230*Mi || r.SchedulingDelta >= 0 {
		t.Fatalf("%+v", r)
	}
}

func TestPeakIsNeverCutBelowTheObservedMaximum(t *testing.T) {
	// A nightly backup spike to 400Mi for 10 minutes, otherwise 100Mi: P99
	// misses it; the observed max must still be covered.
	spiky := func(t time.Time) float64 {
		if t.Hour() == 3 && t.Minute() < 10 {
			return 400 * Mi
		}
		return 100 * Mi
	}
	r := rec(t, wl("backup-spike", 1024*Mi, series("p1", t0, end, spiky)))
	if r.Stats.P99 >= 400*Mi || r.ProposedBytes < 400*Mi {
		t.Fatalf("spike not covered: P99 %s max %s proposed %s", mib(r.Stats.P99), mib(r.Stats.Max), mib(r.ProposedBytes))
	}
}

func TestRestartsAndOOMBlockDecreases(t *testing.T) {
	w := wl("restarting", 512*Mi, series("p1", t0, end, flat(100*Mi)))
	w.Restarts = 2
	if r := rec(t, w); r.Action != Keep {
		t.Fatalf("decrease despite restarts: %+v", r)
	}
	w = wl("oom", 256*Mi, series("p1", t0, end, flat(250*Mi)))
	w.OOMKills, w.LimitBytes = 3, 256*Mi
	r := rec(t, w)
	if r.Action != Increase || r.ProposedBytes < 320*Mi || !r.LimitReview {
		t.Fatalf("OOM not treated as truncated usage: %+v", r)
	}
}

func TestMissingDataDefersNeverZero(t *testing.T) {
	// Data for only the last 3 days: span too short.
	r := rec(t, wl("young", 512*Mi, series("p1", end.Add(-72*time.Hour), end, flat(50*Mi))))
	if r.Action != Defer {
		t.Fatalf("%+v", r)
	}
	// Full span, but gaps (scrape failures): every other hour missing.
	gappy := func(t time.Time) float64 {
		if t.Hour()%2 == 0 {
			return math.NaN()
		}
		return 50 * Mi
	}
	r = rec(t, wl("gappy", 512*Mi, series("p1", t0, end, gappy)))
	if r.Action != Defer || r.Stats.Coverage > 0.6 {
		t.Fatalf("gaps not deferring: %+v", r)
	}
	// No data at all is not "zero usage".
	if r := rec(t, wl("silent", 512*Mi)); r.Action != Defer || r.ProposedBytes != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestEphemeralPodsAcrossARollout(t *testing.T) {
	mid := t0.Add(7 * 24 * time.Hour)
	// Old pod for the first week, new pod (after a rollout) for the second,
	// with 10 minutes of overlap; the new version uses more memory.
	w := wl("rolled", 512*Mi,
		series("app-aaa", t0, mid.Add(10*time.Minute), flat(100*Mi)),
		series("app-bbb", mid, end, flat(180*Mi)))
	r := rec(t, w)
	if r.Stats.Coverage < 0.99 || r.Stats.Pods != 2 || r.Stats.MaxConcurrentPods != 2 {
		t.Fatalf("pods not joined: %+v", r.Stats)
	}
	if r.Stats.Max != 180*Mi || r.ProposedBytes < 208*Mi {
		t.Fatalf("new version's usage not covered: %+v", r)
	}
}

func TestPercentilesArePooledNotAveraged(t *testing.T) {
	// Two replicas: one idle at 50Mi, one busy at 300Mi. Averaging per-pod
	// P99s gives 175Mi, which is below what the busy replica needs.
	w := wl("replicas", 1024*Mi,
		series("r1", t0, end, flat(50*Mi)),
		series("r2", t0, end, flat(300*Mi)))
	r := rec(t, w)
	if r.Stats.P99 != 300*Mi || r.ProposedBytes < 300*Mi {
		t.Fatalf("pooled P99 %s, proposed %s", mib(r.Stats.P99), mib(r.ProposedBytes))
	}
}

func TestGuaranteedQoSChangeAndCriticality(t *testing.T) {
	w := wl("guaranteed", 512*Mi, series("p1", t0, end, flat(100*Mi)))
	w.Guaranteed, w.LimitBytes = true, 512*Mi
	r := rec(t, w)
	if !r.QoSChange || !r.LimitReview || !r.OwnerReview {
		t.Fatalf("QoS change not flagged: %+v", r)
	}
	w = wl("db", 512*Mi, series("p1", t0, end, flat(100*Mi)))
	w.Criticality = "high"
	if r := rec(t, w); !r.OwnerReview || r.Action != Decrease {
		t.Fatalf("high criticality not proposal-only: %+v", r)
	}
	w.Criticality = "protected"
	if r := rec(t, w); r.Action != Exclude {
		t.Fatalf("protected not excluded: %+v", r)
	}
}

func TestKataPodLevelIncludesOverhead(t *testing.T) {
	// VM-level usage 380Mi; request 512Mi + 320Mi overhead = 832Mi effective.
	w := wl("kata-agent", 512*Mi, series("vm", t0, end, flat(380*Mi)))
	w.PodLevel, w.OverheadBytes = true, 320*Mi
	r := rec(t, w)
	if r.CurrentBytes != 832*Mi || r.Action != Decrease {
		t.Fatalf("%+v", r)
	}
	// Proposed request excludes the overhead again; never below the floor.
	if r.ProposedBytes+320*Mi < 380*Mi || r.ProposedBytes < 32*Mi {
		t.Fatalf("proposed %s", mib(r.ProposedBytes))
	}
}

func TestCorrelatedPeaksVersusRequests(t *testing.T) {
	// Two workloads that each idle at 100Mi but both spike to 300Mi at 03:00
	// (same backup window).
	spike := func(t time.Time) float64 { // one 5-minute sample a day: below P99
		if t.Hour() == 3 && t.Minute() < 5 {
			return 300 * Mi
		}
		return 100 * Mi
	}
	ws := []Workload{
		wl("a", 400*Mi, series("a1", t0, end, spike)),
		wl("b", 400*Mi, series("b1", t0, end, spike)),
	}
	var recs []Recommendation
	for _, w := range ws {
		recs = append(recs, rec(t, w))
	}
	a := AggregateOf(ws, recs, policy(), t0, end)
	t.Logf("%+v", a)
	if a.CorrelatedPeakBytes != 600*Mi || a.PeakAt.Hour() != 3 {
		t.Fatalf("correlated peak %s at %v", mib(a.CorrelatedPeakBytes), a.PeakAt)
	}
	if a.SchedulingFreedBytes <= 0 || a.PeakExceedsProposed {
		t.Fatalf("%+v", a)
	}
	// A policy that ignores peaks (P99 only, no max floor) would fall below
	// the simultaneous peak: the aggregate must say so.
	p := policy()
	p.PeakMargin = -0.6 // allows max×0.4: below the spike
	recs = nil
	for _, w := range ws {
		recs = append(recs, Recommend(w, p, t0, end))
	}
	if a := AggregateOf(ws, recs, p, t0, end); !a.PeakExceedsProposed {
		t.Fatalf("simultaneous peak above new requests not flagged: %+v", a)
	}
}

func TestCounterRateHandlesResetsAndGaps(t *testing.T) {
	var s []Sample
	v := 0.0
	for i := range 20 {
		if i == 10 {
			v = 0 // process restarted: counter reset
		}
		if i == 15 {
			continue // missed scrape
		}
		v += 30 // 0.1 CPU over 5 minutes
		s = append(s, Sample{T: t0.Add(time.Duration(i) * step), V: v})
	}
	r := CounterRate(s, 2*step+time.Second)
	for _, x := range r {
		if math.Abs(x.V-0.1) > 1e-9 && math.Abs(x.V-0.05) > 1e-9 {
			t.Fatalf("rate %v at %v", x.V, x.T)
		}
	}
	// The sample after the gap spans 10 minutes for 30 s: 0.05, not 0.1;
	// the reset yields 30/300 = 0.1, not a negative rate.
	if len(r) != 18 {
		t.Fatalf("%d rates", len(r))
	}
	_ = fmt.Sprint
}

// --- OD-9 behaviours ---

func TestIncreaseNotSuppressedByReductionThreshold(t *testing.T) {
	// Needs +12% (below the 15% "worth a rollout" threshold for reductions).
	r := rec(t, wl("tight", 100*Mi, series("p1", t0, end, flat(90*Mi))))
	if r.Action != Increase || r.ProposedBytes < 104*Mi {
		t.Fatalf("necessary increase suppressed: %+v", r)
	}
}

func TestTargetAndNextStep(t *testing.T) {
	r := rec(t, wl("big", 1024*Mi, series("p1", t0, end, flat(100*Mi))))
	if r.TargetBytes != 128*Mi || r.ProposedBytes != 512*Mi {
		t.Fatalf("target %s next %s", mib(r.TargetBytes), mib(r.ProposedBytes))
	}
}

func TestShortHistoryGetsExtraMargin(t *testing.T) {
	p := policy()
	p.CycleDays, p.ShortHistoryMargin = 7, 0.1
	w := wl("young", 512*Mi, series("p1", t0, end, flat(100*Mi))) // 14 days = two 7-day cycles
	if r := Recommend(w, p, t0, end); strings.Contains(strings.Join(r.Reasons, " "), "fewer than two") {
		t.Fatalf("two cycles treated as short: %v", r.Reasons)
	}
	// A workload that has existed for 10 days, analysed over its lifetime.
	start := end.Add(-10 * 24 * time.Hour)
	w = wl("younger", 512*Mi, series("p1", start, end, flat(100*Mi)))
	r := Recommend(w, p, start, end)
	if !strings.Contains(strings.Join(r.Reasons, " "), "fewer than two") || r.TargetBytes < 100*Mi*1.25 {
		t.Fatalf("short history not more conservative: %+v", r)
	}
}

func TestPostChangeObservationAndRollback(t *testing.T) {
	p := policy()
	p.ObservationPeriod, p.MinPostCoverage = 7*24*time.Hour, 0.9
	base := wl("changed", 512*Mi, series("p1", t0, end, flat(100*Mi)))
	yes, no := true, false

	recent := base
	recent.LastChangeAt, recent.PostChangeCoverage, recent.PostChangeHealthy = time.Now().Add(-2*24*time.Hour), 1, &yes
	if r := Recommend(recent, p, t0, end); r.Action != Keep {
		t.Fatalf("cut again during observation: %+v", r)
	}
	thin := base
	thin.LastChangeAt, thin.PostChangeCoverage, thin.PostChangeHealthy = time.Now().Add(-10*24*time.Hour), 0.5, &yes
	if r := Recommend(thin, p, t0, end); r.Action != Keep {
		t.Fatalf("cut again on thin post-change evidence: %+v", r)
	}
	unknown := base
	unknown.LastChangeAt, unknown.PostChangeCoverage = time.Now().Add(-10*24*time.Hour), 1
	if r := Recommend(unknown, p, t0, end); r.Action != Keep {
		t.Fatalf("cut again without a health assessment: %+v", r)
	}
	ok := base
	ok.LastChangeAt, ok.PostChangeCoverage, ok.PostChangeHealthy = time.Now().Add(-10*24*time.Hour), 1, &yes
	if r := Recommend(ok, p, t0, end); r.Action != Decrease {
		t.Fatalf("healthy, observed change blocked the next step: %+v", r)
	}
	bad := base
	bad.LastChangeAt, bad.PostChangeCoverage, bad.PostChangeHealthy, bad.PreviousRequest = time.Now().Add(-3*24*time.Hour), 1, &no, 768*Mi
	if r := Recommend(bad, p, t0, end); r.Action != Increase || r.ProposedBytes != 768*Mi {
		t.Fatalf("regression not rolled back: %+v", r)
	}
}

func TestLimitsAreNotSizedHere(t *testing.T) {
	w := wl("limited", 128*Mi, series("p1", t0, end, flat(200*Mi)))
	w.LimitBytes = 192 * Mi
	r := rec(t, w)
	if r.Action != Increase || !r.LimitReview || !r.OwnerReview {
		t.Fatalf("%+v", r)
	}
}
