// SPDX-License-Identifier: Apache-2.0

package history

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/rightsize"
)

const Mi = 1 << 20

var ctx = context.Background()

// --- histogram ---

func TestHistogramAccuracyMergeAndMax(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var all []float64
	whole := New(MemV1)
	days := make([]*Hist, 7)
	for d := range days {
		days[d] = New(MemV1)
		for range 5000 {
			v := math.Exp(r.NormFloat64()*0.5) * 200 * Mi
			all = append(all, v)
			whole.Add(v)
			days[d].Add(v)
		}
	}
	sort.Float64s(all)
	merged := New(MemV1)
	for _, h := range days {
		if err := merged.Merge(h); err != nil {
			t.Fatal(err)
		}
	}
	// Merging daily histograms is exactly the histogram of all samples.
	if merged.N != whole.N || len(merged.Counts) != len(whole.Counts) {
		t.Fatalf("merge differs: %d/%d buckets %d/%d", merged.N, whole.N, len(merged.Counts), len(whole.Counts))
	}
	for i, c := range whole.Counts {
		if merged.Counts[i] != c {
			t.Fatalf("bucket %d: %d vs %d", i, merged.Counts[i], c)
		}
	}
	for _, q := range []float64{0.5, 0.95, 0.99} {
		exact := all[int(math.Ceil(q*float64(len(all))))-1]
		got := merged.Quantile(q)
		if got < exact || got > exact*1.1 {
			t.Errorf("q%.2f: %v not within [exact, exact×1.1] of %v", q, got, exact)
		}
	}
	if merged.Max != all[len(all)-1] {
		t.Fatalf("max %v vs %v (must be exact)", merged.Max, all[len(all)-1])
	}
	// Round trip.
	back, err := Decode(merged.Encode())
	if err != nil || back.N != merged.N || back.Quantile(0.99) != merged.Quantile(0.99) || back.Max != merged.Max {
		t.Fatalf("decode: %v", err)
	}
	if err := merged.Merge(New(CPUV1)); err != nil {
		t.Fatal("empty merge must be a no-op")
	}
	c := New(CPUV1)
	c.Add(1)
	if err := merged.Merge(c); err == nil {
		t.Fatal("merged different bucket versions")
	}
}

func TestDailyPercentilesAreNotAveraged(t *testing.T) {
	// Six quiet days at 100Mi and one busy day at 400Mi.
	merged := New(MemV1)
	var avgP99 float64
	for d := range 7 {
		h := New(MemV1)
		v := 100.0 * Mi
		if d == 6 {
			v = 400 * Mi
		}
		for range 288 {
			h.Add(v)
		}
		avgP99 += h.Quantile(0.99) / 7
		_ = merged.Merge(h)
	}
	if p := merged.Quantile(0.99); p < 400*Mi || avgP99 > 160*Mi {
		t.Fatalf("merged P99 %v MiB, averaged daily P99s %v MiB", p/Mi, avgP99/Mi)
	}
}

// --- collector fixtures ---

type pod struct {
	labels   map[string]string
	from, to time.Time
	mem      func(time.Time) float64 // NaN = no sample
	restarts func(time.Time) float64
}

type fakeSource struct {
	now       func() time.Time
	retention time.Duration
	pods      []pod
	queries   atomic.Int32
	delay     time.Duration
	extra     int // extra series to return (limit tests)
}

func metricOf(q string) string {
	for m, s := range DefaultQueries {
		if s == q {
			return m
		}
	}
	for m, s := range DefaultClusterQueries {
		if s[0] == q || s[1] == q {
			return "cluster:" + m
		}
	}
	return "?"
}

func (f *fakeSource) Range(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	f.queries.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	m := metricOf(q)
	oldest := f.now().Add(-f.retention)
	var out []Series
	if strings.HasPrefix(m, "cluster:") {
		s := Series{Labels: map[string]string{}}
		for t := start; !t.After(end); t = t.Add(step) {
			if t.After(oldest) {
				s.Samples = append(s.Samples, rightsize.Sample{T: t, V: 1})
			}
		}
		return []Series{s}, nil
	}
	for _, p := range f.pods {
		s := Series{Labels: p.labels}
		for t := start; !t.After(end); t = t.Add(step) {
			if t.Before(oldest) || t.Before(p.from) || !t.Before(p.to) {
				continue
			}
			var v float64
			switch m {
			case "mem_ws":
				v = p.mem(t)
			case "mem_rss":
				v = p.mem(t) * 0.8
			case "cpu":
				v = 0.05
			case "request":
				v = 256 * Mi
			case "limit":
				v = 512 * Mi
			case "restarts":
				if p.restarts == nil {
					continue
				}
				v = p.restarts(t)
			case "oom", "throttle":
				continue // unavailable in this fixture
			}
			if !math.IsNaN(v) {
				s.Samples = append(s.Samples, rightsize.Sample{T: t, V: v})
			}
		}
		if len(s.Samples) > 0 {
			out = append(out, s)
		}
	}
	for i := range f.extra {
		out = append(out, Series{Labels: map[string]string{"x": string(rune('a' + i%26))}})
	}
	return out, nil
}

func resolve(l map[string]string) (Identity, bool) {
	if l["workload"] == "" {
		return Identity{}, false
	}
	return Identity{Workload: l["workload"], Container: l["container"], Revision: l["rev"]}, true
}

type env struct {
	c   *Collector
	src *fakeSource
	now time.Time
}

func newEnv(t *testing.T, firstDaysAgo int, pods ...pod) *env {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{now: time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)}
	e.src = &fakeSource{now: func() time.Time { return e.now }, retention: 15 * 24 * time.Hour, pods: pods}
	e.c = &Collector{Store: st, Src: e.src, Resolve: resolve, StepSeconds: 300,
		Lim:             Limits{MaxQueriesPerRun: 1000, MaxSamplesPerRun: 10_000_000, MaxSeriesPerQuery: 500, QueryTimeout: time.Second, MaxDaysPerRun: 100},
		SourceRetention: 15 * 24 * time.Hour, FirstDay: e.now.AddDate(0, 0, -firstDaysAgo), Now: func() time.Time { return e.now },
		Queries: DefaultQueries, ClusterQueries: DefaultClusterQueries}
	return e
}

func steady(v float64) func(time.Time) float64 { return func(time.Time) float64 { return v } }

func appPod(rev string, from, to time.Time, mem func(time.Time) float64) pod {
	return pod{labels: map[string]string{"workload": "deploy:app/web", "container": "web", "rev": rev, "pod": "web-" + rev},
		from: from, to: to, mem: mem}
}

func window(t *testing.T, e *env, rev string, days int) WindowResult {
	t.Helper()
	to := e.now.Truncate(24 * time.Hour)
	w, err := e.c.Store.Window(ctx, "deploy:app/web", "web", "mem_ws", rev, to.AddDate(0, 0, -days), to, MemV1, 300)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// --- collector tests ---

func TestBackfillRecordsGapsAndIsIdempotent(t *testing.T) {
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEnv(t, 20, appPod("a", far, far.AddDate(2, 0, 0), steady(100*Mi)))
	r := e.c.RunOnce(ctx)
	if r.Stopped != nil {
		t.Fatal(r.Stopped)
	}
	// 20 days expected; the source keeps 15 ⇒ the oldest days are explicit gaps.
	if len(r.GapsRecorded) != 2*6 || r.DaysCollected != 14 || r.ClusterDays != 14 {
		t.Fatalf("%+v", r)
	}
	w := window(t, e, "", 20)
	if len(w.GapDays) != 6 || w.DaysWithData != 14 || len(w.UncollectedDays) != 0 {
		t.Fatalf("window %+v", w)
	}
	before := w.Hist.Encode()
	q := e.src.queries.Load()
	r2 := e.c.RunOnce(ctx)
	if r2.DaysCollected != 0 || len(r2.GapsRecorded) != 0 || e.src.queries.Load() != q {
		t.Fatalf("second run did work: %+v", r2)
	}
	if after := window(t, e, "", 20).Hist.Encode(); after != before {
		t.Fatal("re-run changed the data")
	}
}

func TestIncrementalBackfillIsBounded(t *testing.T) {
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEnv(t, 14, appPod("a", far, far.AddDate(2, 0, 0), steady(100*Mi)))
	e.c.Lim.MaxDaysPerRun = 4
	runs := 0
	for {
		runs++
		r := e.c.RunOnce(ctx)
		if r.Stopped != nil {
			t.Fatal(r.Stopped)
		}
		if r.Queries > 4*8+2*10 {
			t.Fatalf("run used %d queries", r.Queries)
		}
		if r.DaysCollected+r.ClusterDays == 0 {
			break
		}
	}
	if runs < 7 {
		t.Fatalf("backfill not incremental: %d runs", runs)
	}
	// A query budget smaller than a day: stops without writing a partial day,
	// and the next run with budget completes it.
	e2 := newEnv(t, 1, appPod("a", far, far.AddDate(2, 0, 0), steady(100*Mi)))
	e2.c.Lim.MaxQueriesPerRun = 3
	if r := e2.c.RunOnce(ctx); !errors.Is(r.Stopped, ErrBudget) || r.DaysCollected != 0 {
		t.Fatalf("%+v", r)
	}
	if st, _ := e2.c.Store.Status(ctx, dayKey(e2.now.AddDate(0, 0, -1)), "workload"); st != "" {
		t.Fatalf("partial day marked %q", st)
	}
	e2.c.Lim.MaxQueriesPerRun = 1000
	if r := e2.c.RunOnce(ctx); r.DaysCollected != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestMissedCollectionRecovered(t *testing.T) {
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEnv(t, 3, appPod("a", far, far.AddDate(2, 0, 0), steady(100*Mi)))
	e.c.RunOnce(ctx)
	// The collector is down for 4 days: the next run catches up.
	e.now = e.now.AddDate(0, 0, 4)
	r := e.c.RunOnce(ctx)
	if r.DaysCollected != 4 || len(r.GapsRecorded) != 0 {
		t.Fatalf("%+v", r)
	}
	// Down for 20 days: what the source still has is recovered, older days
	// become explicit gaps.
	e.now = e.now.AddDate(0, 0, 20)
	r = e.c.RunOnce(ctx)
	if r.DaysCollected != 14 || len(r.GapsRecorded) != 2*6 {
		t.Fatalf("%+v", r)
	}
}

func TestMissingSamplesAreNotZero(t *testing.T) {
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	half := func(t time.Time) float64 {
		if t.Hour() < 12 {
			return math.NaN() // scrape failures
		}
		return 150 * Mi
	}
	e := newEnv(t, 7, appPod("a", far, far.AddDate(2, 0, 0), half))
	e.c.RunOnce(ctx)
	w := window(t, e, "", 7)
	if c := w.Coverage(); c < 0.49 || c > 0.51 {
		t.Fatalf("coverage %.2f", c)
	}
	if w.Hist.Min < 150*Mi || w.Hist.N != 7*144 {
		t.Fatalf("gaps counted as values: min %v n %d", w.Hist.Min, w.Hist.N)
	}
	st := Stats(w)
	if st.Coverage >= 0.9 {
		t.Fatal("low coverage not visible to the method")
	}
	p := rightsize.Policy{Step: 5 * time.Minute, MinWindow: 7 * 24 * time.Hour, MinCoverage: 0.9, MinSamples: 100}
	if r := rightsize.RecommendFromStats("deploy:app/web/web", st, rightsize.Workload{RequestBytes: 512 * Mi, Criticality: "low"}, p); r.Action != rightsize.Defer {
		t.Fatalf("recommended on half the data: %+v", r)
	}
}

func TestRevisionsAreKeptApart(t *testing.T) {
	cut := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEnv(t, 14,
		appPod("rev-a", far, cut, steady(100*Mi)),
		appPod("rev-b", cut, far.AddDate(2, 0, 0), steady(200*Mi)))
	e.c.RunOnce(ctx)
	all := window(t, e, "", 14)
	if len(all.Revisions) != 2 || all.Hist.Max != 200*Mi {
		t.Fatalf("%+v", all)
	}
	rev, since, err := e.c.Store.CurrentRevision(ctx, "deploy:app/web", "web")
	if err != nil || rev != "rev-b" || since != "2026-12-13" {
		t.Fatalf("current revision %q since %q (%v)", rev, since, err)
	}
	cur := window(t, e, rev, 14)
	if cur.DaysWithData != 7 || cur.Hist.Quantile(0.5) < 200*Mi {
		t.Fatalf("current revision window %+v", cur)
	}
	// The current revision has 7 days: enough by policy minimum, but it isn't
	// mixed with the old revision's lower usage.
	if q := all.Hist.Quantile(0.5); q > cur.Hist.Quantile(0.5) {
		t.Fatal("old revision distorts current behaviour")
	}
}

func TestRestartCounterResetsAndUnavailableFacts(t *testing.T) {
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := appPod("a", far, far.AddDate(2, 0, 0), steady(100*Mi))
	// Counter climbs 3 during the day, then the pod is replaced (counter
	// resets to 0) and climbs 2 more.
	p.restarts = func(t time.Time) float64 {
		h := float64(t.Hour())
		switch {
		case h < 6:
			return 10
		case h < 12:
			return 13
		case h < 18:
			return 0
		}
		return 2
	}
	e := newEnv(t, 1, p)
	e.c.RunOnce(ctx)
	var restarts *int
	var throttle, oom any
	err := e.c.Store.db.QueryRow(`SELECT restarts, throttled_ratio, oom_kills FROM workload_day_facts WHERE workload='deploy:app/web'`).Scan(&restarts, &throttle, &oom)
	if err != nil {
		t.Fatal(err)
	}
	if restarts == nil || *restarts != 5 {
		t.Fatalf("restarts %v", restarts)
	}
	if throttle != nil || oom != nil {
		t.Fatalf("unavailable metrics stored as values: %v %v", throttle, oom)
	}
	if Increase([]rightsize.Sample{{V: 5}, {V: 7}, {V: 1}, {V: 4}}) != 2+1+3 {
		t.Fatal("Increase")
	}
}

func TestRetention(t *testing.T) {
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEnv(t, 14, appPod("a", far, far.AddDate(2, 0, 0), steady(100*Mi)))
	e.c.RunOnce(ctx)
	n, err := e.c.Store.Prune(ctx, e.now, 7, 3)
	if err != nil || n == 0 {
		t.Fatalf("pruned %d %v", n, err)
	}
	w := window(t, e, "", 14)
	if w.DaysWithData > 7 {
		t.Fatalf("%d days kept beyond retention", w.DaysWithData)
	}
	var clusterDays int
	_ = e.c.Store.db.QueryRow(`SELECT count(DISTINCT ts/86400) FROM cluster_15m`).Scan(&clusterDays)
	if clusterDays > 4 {
		t.Fatalf("cluster days kept: %d", clusterDays)
	}
}

func TestAdmissionAndQueryLimits(t *testing.T) {
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEnv(t, 3, appPod("a", far, far.AddDate(2, 0, 0), steady(100*Mi)))
	e.c.Admit = func() (bool, string) { return false, "node memory pressure" }
	if r := e.c.RunOnce(ctx); !errors.Is(r.Stopped, ErrDeferred) || e.src.queries.Load() != 0 {
		t.Fatalf("collected under pressure: %+v", r)
	}
	e.c.Admit = nil
	e.src.extra = 600 // a selector that matches too much
	if r := e.c.RunOnce(ctx); r.Stopped == nil || !strings.Contains(r.Stopped.Error(), "series") {
		t.Fatalf("series limit not enforced: %+v", r)
	}
	e.src.extra = 0
	e.src.delay = 2 * time.Second // slower than QueryTimeout
	if r := e.c.RunOnce(ctx); r.Stopped == nil || !errors.Is(r.Stopped, context.DeadlineExceeded) {
		t.Fatalf("timeout not enforced: %+v", r.Stopped)
	}
}

func TestOutcomes(t *testing.T) {
	e := newEnv(t, 1)
	v := 192.0 * Mi
	if err := e.c.Store.RecordOutcome(ctx, "p1", "deploy:app/web", "web", 192*Mi, "modified", &v, e.now); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Store.RecordOutcome(ctx, "p2", "deploy:app/web", "web", 192*Mi, "maybe", nil, e.now); err == nil {
		t.Fatal("unknown decision accepted")
	}
}

// Migration 11 drops the cluster aggregates (their request sum counted
// finished pods): the next run collects those days again, and only those.
func TestRecollectCluster(t *testing.T) {
	far := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEnv(t, 10, appPod("a", far, far.AddDate(2, 0, 0), steady(100*Mi)))
	if r := e.c.RunOnce(ctx); r.Stopped != nil || r.ClusterDays != 10 {
		t.Fatalf("%+v", r)
	}
	if _, err := e.c.Store.db.ExecContext(ctx, RecollectCluster); err != nil {
		t.Fatal(err)
	}
	r := e.c.RunOnce(ctx)
	if r.Stopped != nil || r.ClusterDays != 10 || r.DaysCollected != 0 {
		t.Fatalf("after migration 11: %+v", r)
	}
	if !strings.Contains(DefaultClusterQueries["requests_mem"][0], `kube_pod_status_phase{phase=~"Pending|Running"}`) {
		t.Fatal("the request sum must count only pods that hold their requests")
	}
}
