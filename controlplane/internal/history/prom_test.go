// SPDX-License-Identifier: Apache-2.0

package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeProm answers query_range like Prometheus: ownership from
// kube-state-metrics, memory for two pods of a Deployment (two revisions),
// a StatefulSet pod, a static pod and a Job pod (skipped).
func fakeProm(t *testing.T) *httptest.Server {
	t.Helper()
	type ser struct {
		labels map[string]string
		v      float64
	}
	pod := func(ns, pod, c string, v float64) ser {
		return ser{map[string]string{"namespace": ns, "pod": pod, "container": c}, v}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query_range" {
			http.Error(w, "no", 404)
			return
		}
		q := r.URL.Query()
		start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
		end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
		step, _ := strconv.ParseInt(q.Get("step"), 10, 64)
		var out []ser
		switch qq := q.Get("query"); {
		case qq == rsOwnerQuery:
			out = []ser{{map[string]string{"namespace": "shop", "replicaset": "web-aaa", "owner_kind": "Deployment", "owner_name": "web"}, 1},
				{map[string]string{"namespace": "shop", "replicaset": "web-bbb", "owner_kind": "Deployment", "owner_name": "web"}, 1}}
		case qq == podOwnerQuery:
			out = []ser{
				{map[string]string{"namespace": "shop", "pod": "web-aaa-1", "owner_kind": "ReplicaSet", "owner_name": "web-aaa"}, 1},
				{map[string]string{"namespace": "shop", "pod": "web-bbb-1", "owner_kind": "ReplicaSet", "owner_name": "web-bbb"}, 1},
				{map[string]string{"namespace": "db", "pod": "pg-0", "owner_kind": "StatefulSet", "owner_name": "pg"}, 1},
				{map[string]string{"namespace": "kube-system", "pod": "etcd-n1", "owner_kind": "Node", "owner_name": "n1"}, 1},
				{map[string]string{"namespace": "shop", "pod": "migrate-x", "owner_kind": "Job", "owner_name": "migrate"}, 1}}
		case strings.Contains(qq, "container_memory_working_set_bytes") && strings.HasPrefix(qq, "max_over_time(container"):
			out = []ser{pod("shop", "web-aaa-1", "web", 100<<20), pod("shop", "web-bbb-1", "web", 120<<20), pod("db", "pg-0", "pg", 1<<30),
				pod("kube-system", "etcd-n1", "etcd", 200<<20), pod("shop", "migrate-x", "m", 50<<20), pod("shop", "web-aaa-1", "POD", 1)}
		}
		// An OOM kill long ago: the indicator stays 1, the restart counter
		// doesn't move today. Throttling: one idle step (NaN), then real.
		qq := q.Get("query")
		if strings.Contains(qq, "last_terminated_reason") {
			out = []ser{pod("shop", "web-aaa-1", "web", 1)}
		} else if strings.HasPrefix(qq, "kube_pod_container_status_restarts_total") {
			out = []ser{pod("shop", "web-aaa-1", "web", 3)}
		} else if strings.Contains(qq, "cfs_throttled") {
			out = []ser{pod("shop", "web-aaa-1", "web", -1)} // -1: NaN first, then 0.25
		}
		type res struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		}
		var rs []res
		for _, s := range out {
			x := res{Metric: s.labels}
			for ts := start; ts <= end; ts += step {
				v := fmt.Sprint(s.v)
				if s.v == -1 {
					v = "0.25"
					if ts == start {
						v = "NaN"
					}
				}
				x.Values = append(x.Values, [2]any{float64(ts), v})
			}
			rs = append(rs, x)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": rs}})
	}))
}

func TestPromOwnersEndToEnd(t *testing.T) {
	srv := fakeProm(t)
	defer srv.Close()
	st, err := Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	c := &Collector{Store: st, Src: &Prom{URL: srv.URL, Client: srv.Client()}, ResolveFrom: Owners, StepSeconds: 300,
		Lim:             Limits{MaxQueriesPerRun: 100, MaxSamplesPerRun: 10_000_000, MaxSeriesPerQuery: 500, QueryTimeout: 5 * time.Second, MaxDaysPerRun: 2},
		SourceRetention: 15 * 24 * time.Hour, FirstDay: now.AddDate(0, 0, -1), Now: func() time.Time { return now },
		Queries: DefaultQueries, ClusterQueries: DefaultClusterQueries}
	rep := c.RunOnce(context.Background())
	if rep.Stopped != nil || rep.DaysCollected != 1 || rep.Queries == 0 || rep.Samples == 0 {
		t.Fatalf("%+v", rep)
	}
	day := now.Truncate(24 * time.Hour)
	get := func(workload, container, rev string) WindowResult {
		w, err := st.Window(context.Background(), workload, container, "mem_ws", rev, day.AddDate(0, 0, -1), day, MemV1, 300)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	// Revisions apart; the StatefulSet and the static pod as workloads.
	if w := get("workload/shop/Deployment/web", "web", "web-aaa"); w.Hist.N != 288 || w.Hist.Max != 100<<20 {
		t.Fatalf("web-aaa: n=%d max=%v", w.Hist.N, w.Hist.Max)
	}
	if w := get("workload/shop/Deployment/web", "web", "web-bbb"); w.Hist.Max != 120<<20 {
		t.Fatalf("web-bbb max %v", w.Hist.Max)
	}
	if w := get("workload/db/StatefulSet/pg", "pg", ""); w.Hist.Max != 1<<30 {
		t.Fatalf("pg max %v", w.Hist.Max)
	}
	if w := get("workload/kube-system/StaticPod/etcd-n1", "etcd", ""); w.Hist.Max != 200<<20 {
		t.Fatalf("etcd max %v", w.Hist.Max)
	}
	var oom, restarts sql.NullInt64
	var thr sql.NullFloat64
	if err := st.db.QueryRow(`SELECT oom_kills, restarts, throttled_ratio FROM workload_day_facts WHERE workload='workload/shop/Deployment/web' AND revision='web-aaa'`).Scan(&oom, &restarts, &thr); err != nil {
		t.Fatal(err)
	}
	if !oom.Valid || oom.Int64 != 0 || restarts.Int64 != 0 {
		t.Fatalf("an old OOM kill counted today: oom=%v restarts=%v", oom, restarts)
	}
	if !thr.Valid || thr.Float64 != 0.25 {
		t.Fatalf("one NaN step erased the day's throttling: %v", thr)
	}
	var jobs, pause int
	_ = st.db.QueryRow(`SELECT count(*) FROM workload_daily WHERE workload LIKE '%migrate%'`).Scan(&jobs)
	_ = st.db.QueryRow(`SELECT count(*) FROM workload_daily WHERE container='POD'`).Scan(&pause)
	if jobs != 0 || pause != 0 {
		t.Fatalf("jobs %d, pause containers %d recorded", jobs, pause)
	}
}

func TestPromLimits(t *testing.T) {
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[` + strings.Repeat(`{"metric":{},"values":[]},`, 5000) + `{"metric":{},"values":[]}]}}`))
	}))
	defer big.Close()
	p := &Prom{URL: big.URL, Client: big.Client(), MaxBytes: 1024}
	if _, err := p.Range(context.Background(), "up", time.Now().Add(-time.Hour), time.Now(), time.Minute); err == nil || !strings.Contains(err.Error(), "over 1024 bytes") {
		t.Fatalf("oversized answer: %v", err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 503) }))
	defer bad.Close()
	if _, err := (&Prom{URL: bad.URL, Client: bad.Client()}).Range(context.Background(), "up", time.Now(), time.Now(), time.Minute); err == nil {
		t.Fatal("503 accepted")
	}
}
