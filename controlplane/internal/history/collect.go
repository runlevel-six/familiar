// SPDX-License-Identifier: Apache-2.0

package history

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/rightsize"
)

// Series is one labelled series from the metrics source.
type Series struct {
	Labels  map[string]string
	Samples []rightsize.Sample
}

// Source is the read-only metrics backend (Prometheus through a broker).
type Source interface {
	Range(ctx context.Context, query string, start, end time.Time, step time.Duration) ([]Series, error)
}

// Identity is a stable workload identity: never a pod name.
type Identity struct{ Workload, Container, Revision string }

// Resolver maps a series' labels to a stable identity using ownership
// records (pod → ReplicaSet → Deployment, revision hash). false = skip
// (batch, unknown, or a pause container).
type Resolver func(labels map[string]string) (Identity, bool)

// Limits bound what one run may cost the shared metrics backend.
type Limits struct {
	MaxQueriesPerRun  int
	MaxSamplesPerRun  int
	MaxSeriesPerQuery int
	QueryTimeout      time.Duration
	MaxDaysPerRun     int // incremental backfill: a few days per run
}

var (
	ErrBudget   = errors.New("collection budget exhausted; resumes next run")
	ErrDeferred = errors.New("collection deferred by admission")
)

// Workload metrics (gauges sampled at each step's peak; CPU as a server-side
// rate, which handles counter resets) and fact queries. Placeholders are
// generic; production configuration supplies the site's selectors.
var DefaultQueries = map[string]string{
	"mem_ws":   `max_over_time(container_memory_working_set_bytes{container!="",container!="POD"}[5m])`,
	"mem_rss":  `max_over_time(container_memory_rss{container!="",container!="POD"}[5m])`,
	"cpu":      `rate(container_cpu_usage_seconds_total{container!="",container!="POD"}[5m])`,
	"request":  `kube_pod_container_resource_requests{resource="memory"}`,
	"limit":    `kube_pod_container_resource_limits{resource="memory"}`,
	"restarts": `kube_pod_container_status_restarts_total`, // raw counter: increase computed here
	"oom":      `kube_pod_container_status_last_terminated_reason{reason="OOMKilled"}`,
	"throttle": `rate(container_cpu_cfs_throttled_periods_total[5m]) / rate(container_cpu_cfs_periods_total[5m])`,
}

// Cluster aggregates at 15 minutes: value = interval max; avg separately.
var DefaultClusterQueries = map[string][2]string{
	// Aggregated across nodes (one point per interval): the tightest node's
	// available memory, the most pressured node.
	"node_mem_available": {`min(min_over_time(node_memory_MemAvailable_bytes[15m]))`, `min(avg_over_time(node_memory_MemAvailable_bytes[15m]))`},
	"workload_mem_ws":    {`max_over_time(sum(container_memory_working_set_bytes{container!="",container!="POD"})[15m:1m])`, `avg_over_time(sum(container_memory_working_set_bytes{container!="",container!="POD"})[15m:1m])`},
	// Requests of pods that hold them, as the scheduler counts: kube-state-metrics keeps exporting
	// finished (Succeeded, Failed) pods' requests, which doubled the sum after a day of builds.
	"requests_mem": {`max_over_time(sum(kube_pod_container_resource_requests{resource="memory"} * on(namespace,pod) group_left() (max by(namespace,pod)(kube_pod_status_phase{phase=~"Pending|Running"}) == 1))[15m:5m])`,
		`avg_over_time(sum(kube_pod_container_resource_requests{resource="memory"} * on(namespace,pod) group_left() (max by(namespace,pod)(kube_pod_status_phase{phase=~"Pending|Running"}) == 1))[15m:5m])`},
	"cpu_util":           {`max_over_time(sum(rate(node_cpu_seconds_total{mode!="idle"}[5m]))[15m:1m])`, `avg_over_time(sum(rate(node_cpu_seconds_total{mode!="idle"}[5m]))[15m:1m])`},
	"mem_pressure":       {`max(max_over_time(rate(node_pressure_memory_waiting_seconds_total[5m])[15m:1m]))`, `max(avg_over_time(rate(node_pressure_memory_waiting_seconds_total[5m])[15m:1m]))`},
}

type Collector struct {
	Store   *Store
	Src     Source
	Resolve Resolver
	// ResolveFrom, when set, builds each day's resolver from ownership
	// records read through the collector's budget (production: Owners).
	ResolveFrom     func(ctx context.Context, q func(query string) ([]Series, error)) (Resolver, error)
	Lim             Limits
	SourceRetention time.Duration // how far back the source still has data
	FirstDay        time.Time     // nothing is expected before this (first deployment's backfill start)
	StepSeconds     int
	Admit           func() (bool, string) // cluster health / resource admission
	Now             func() time.Time
	Queries         map[string]string
	ClusterQueries  map[string][2]string

	queries, samples int
}

func (c *Collector) query(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	if c.queries >= c.Lim.MaxQueriesPerRun {
		return nil, ErrBudget
	}
	c.queries++
	qctx, cancel := context.WithTimeout(ctx, c.Lim.QueryTimeout)
	defer cancel()
	ss, err := c.Src.Range(qctx, q, start, end, step)
	if err != nil {
		return nil, fmt.Errorf("query %q: %w", q, err)
	}
	if len(ss) > c.Lim.MaxSeriesPerQuery {
		return nil, fmt.Errorf("query %q returned %d series (limit %d): narrow the selector", q, len(ss), c.Lim.MaxSeriesPerQuery)
	}
	for _, s := range ss {
		c.samples += len(s.Samples)
	}
	if c.samples > c.Lim.MaxSamplesPerRun {
		return nil, ErrBudget
	}
	return ss, nil
}

// Increase is a counter's increase over its samples, treating a decrease as
// a reset (the value after a reset is the increase since it).
func Increase(s []rightsize.Sample) float64 {
	var inc float64
	for i := 1; i < len(s); i++ {
		d := s[i].V - s[i-1].V
		if d < 0 {
			d = s[i].V
		}
		inc += d
	}
	return inc
}

type RunReport struct {
	DaysCollected, ClusterDays int
	GapsRecorded               []string
	Deferred                   string
	Queries, Samples           int
	Stopped                    error
}

// RunOnce plans and runs one bounded, idempotent collection pass: record
// irrecoverable gaps, then collect missing days oldest first, a few per run.
func (c *Collector) RunOnce(ctx context.Context) (r RunReport) {
	c.queries, c.samples = 0, 0
	defer func() { r.Queries, r.Samples = c.queries, c.samples }() // named result: the caller sees the counts
	if c.Admit != nil {
		if ok, why := c.Admit(); !ok {
			r.Deferred, r.Stopped = why, ErrDeferred
			return r
		}
	}
	now := c.Now().UTC()
	today := now.Truncate(24 * time.Hour)
	oldest := now.Add(-c.SourceRetention).Truncate(24*time.Hour).AddDate(0, 0, 1) // first fully available day
	for d := c.FirstDay.UTC().Truncate(24 * time.Hour); d.Before(today); d = d.AddDate(0, 0, 1) {
		day := dayKey(d)
		for _, kind := range []string{"workload", "cluster"} {
			st, err := c.Store.Status(ctx, day, kind)
			if err != nil {
				r.Stopped = err
				return r
			}
			if st != "" {
				continue
			}
			if d.Before(oldest) {
				if err := c.Store.MarkGap(ctx, day, kind, "source data no longer retained", now); err != nil {
					r.Stopped = err
					return r
				}
				r.GapsRecorded = append(r.GapsRecorded, kind+":"+day)
				continue
			}
			if r.DaysCollected+r.ClusterDays >= c.Lim.MaxDaysPerRun {
				continue
			}
			var err2 error
			if kind == "workload" {
				err2 = c.collectWorkloadDay(ctx, d)
				if err2 == nil {
					r.DaysCollected++
				}
			} else {
				err2 = c.collectClusterDay(ctx, d)
				if err2 == nil {
					r.ClusterDays++
				}
			}
			if err2 != nil {
				r.Stopped = err2 // nothing partial was written; the day is retried next run
				return r
			}
		}
	}
	return r
}

func idKey(id Identity, metric string) string {
	return strings.Join([]string{id.Workload, id.Container, id.Revision, metric}, "\x00")
}

func (c *Collector) collectWorkloadDay(ctx context.Context, d time.Time) error {
	day := dayKey(d)
	start, end := d, d.Add(24*time.Hour-time.Duration(c.StepSeconds)*time.Second)
	step := time.Duration(c.StepSeconds) * time.Second
	perDay := 86400 / c.StepSeconds
	resolve := c.Resolve
	if c.ResolveFrom != nil {
		r, err := c.ResolveFrom(ctx, func(q string) ([]Series, error) { return c.query(ctx, q, start, end, 15*time.Minute) })
		if err != nil {
			return err
		}
		resolve = r
	}
	rows := map[string]*DayRow{}
	for _, metric := range []string{"mem_ws", "mem_rss", "cpu"} {
		ss, err := c.query(ctx, c.Queries[metric], start, end, step)
		if err != nil {
			return err
		}
		b := MemV1
		if metric == "cpu" {
			b = CPUV1
		}
		for _, s := range ss {
			id, ok := resolve(s.Labels)
			if !ok {
				continue
			}
			k := idKey(id, metric)
			row := rows[k]
			if row == nil {
				row = &DayRow{Day: day, Workload: id.Workload, Container: id.Container, Revision: id.Revision, Metric: metric,
					Hist: New(b), Steps: NewSteps(perDay), StepSeconds: c.StepSeconds, Query: c.Queries[metric]}
				rows[k] = row
			}
			for _, p := range s.Samples {
				if math.IsNaN(p.V) || p.T.Before(start) || p.T.After(end) {
					continue
				}
				row.Hist.Add(p.V)
				row.Steps.Set(int(p.T.Sub(start) / step))
			}
		}
	}
	facts := map[string]*DayFacts{}
	fact := func(id Identity) *DayFacts {
		k := idKey(id, "")
		if facts[k] == nil {
			facts[k] = &DayFacts{Workload: id.Workload, Container: id.Container, Revision: id.Revision}
		}
		return facts[k]
	}
	for _, metric := range []string{"request", "limit", "restarts", "oom", "throttle"} {
		ss, err := c.query(ctx, c.Queries[metric], start, end, step)
		if err != nil {
			return err
		}
		perID := map[string][]rightsize.Sample{}
		ids := map[string]Identity{}
		for _, s := range ss {
			id, ok := resolve(s.Labels)
			if !ok {
				continue
			}
			k := idKey(id, "")
			ids[k] = id
			perID[k] = append(perID[k], s.Samples...) // pods of one identity: counters handled per series below
			if metric == "restarts" {
				f := fact(id)
				n := int(Increase(s.Samples) + 0.5)
				if f.Restarts == nil {
					f.Restarts = new(int)
				}
				*f.Restarts += n
			}
		}
		for k, smp := range perID {
			f := fact(ids[k])
			switch metric {
			case "request", "limit", "throttle":
				var mx float64
				for _, p := range smp {
					mx = math.Max(mx, p.V)
				}
				v := mx
				switch metric {
				case "request":
					f.RequestBytes = &v
				case "limit":
					f.LimitBytes = &v
				case "throttle":
					f.ThrottledRatio = &v
				}
			case "oom":
				// The indicator stays set until the container terminates again,
				// so on its own it would count one old OOM kill on every later
				// day. A day counts only if the container also restarted that
				// day (the restarts fact is collected first).
				n := 0
				for _, p := range smp {
					if p.V > 0 && f.Restarts != nil && *f.Restarts > 0 {
						n = 1 // days, not events
					}
				}
				f.OOMKills = &n
			}
		}
	}
	out := make([]DayRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	fs := make([]DayFacts, 0, len(facts))
	for _, f := range facts {
		fs = append(fs, *f)
	}
	return c.Store.WriteDay(ctx, day, out, fs, c.queries, c.samples, c.Now())
}

func (c *Collector) collectClusterDay(ctx context.Context, d time.Time) error {
	start, end := d, d.Add(24*time.Hour-15*time.Minute)
	var pts []ClusterPoint
	for metric, qs := range c.ClusterQueries {
		mx, err := c.query(ctx, qs[0], start, end, 15*time.Minute)
		if err != nil {
			return err
		}
		av, err := c.query(ctx, qs[1], start, end, 15*time.Minute)
		if err != nil {
			return err
		}
		avg := map[int64]float64{}
		for _, s := range av {
			for _, p := range s.Samples {
				avg[p.T.Unix()] = p.V
			}
		}
		for _, s := range mx {
			for _, p := range s.Samples {
				pts = append(pts, ClusterPoint{TS: p.T, Metric: metric, Max: p.V, Avg: avg[p.T.Unix()]})
			}
		}
	}
	return c.Store.WriteCluster(ctx, dayKey(d), pts, c.queries, c.samples, c.Now())
}

// Stats turns a window into the method's statistics. Percentiles come from
// the merged histogram (upper bucket edges, ≤10% high); the max is exact.
func Stats(w WindowResult) rightsize.Stats {
	st := rightsize.Stats{Samples: int(w.Hist.N), Coverage: w.Coverage(), Pods: len(w.Revisions)}
	if w.FirstDay != "" {
		st.Span = dayStart(w.LastDay).Add(24 * time.Hour).Sub(dayStart(w.FirstDay))
	}
	if w.Hist.N > 0 {
		st.P50, st.P95, st.P99, st.Max = w.Hist.Quantile(0.5), w.Hist.Quantile(0.95), w.Hist.Quantile(0.99), w.Hist.Max
	}
	return st
}
