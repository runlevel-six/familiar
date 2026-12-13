// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeProm answers each KSM query by matching a distinctive fragment.
type fakeProm struct {
	answers map[string]string // fragment -> JSON result array
}

func (f *fakeProm) server(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		for frag, res := range f.answers {
			if strings.Contains(q, frag) {
				fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":%s}}`, res)
				return
			}
		}
		t.Errorf("unexpected query %q", q)
		w.WriteHeader(500)
	}))
	t.Cleanup(s.Close)
	return s
}

func vec(pairs ...any) string {
	var out []map[string]any
	for i := 0; i+1 < len(pairs); i += 2 {
		m := map[string]string{}
		if k, ok := pairs[i].(string); ok && k != "" {
			ns, pod, _ := strings.Cut(k, "/")
			m["namespace"], m["pod"] = ns, pod
		}
		out = append(out, map[string]any{"metric": m, "value": []any{1765000000.0, fmt.Sprint(pairs[i+1])}})
	}
	b, _ := json.Marshal(out)
	if out == nil {
		return "[]"
	}
	return string(b)
}

const mi = 1 << 20

func baseAnswers() map[string]string {
	return map[string]string{
		`phase=~"Running|Pending"`:                 vec("a/web", 1, "b/job", 1, "c/kata", 1, "d/side", 1, "e/norequests", 1, "f/pending", 1),
		"sum by(namespace,pod)(kube_pod_container": vec("a/web", 100*mi, "b/job", 50*mi, "c/kata", 200*mi, "d/side", 100*mi, "f/pending", 64*mi),
		`restart_policy="Always"`:                  "", // filled per test (sidecars and inits both mention it)
		"max by(namespace,pod)(kube_pod_overhead":  vec("c/kata", 160*mi),
		"kube_node_status_allocatable":             vec("", 4096*mi),
		"kube_node_status_condition":               vec("", 0),
		`up{job="kube-state-metrics"}`:             vec("", 1),
		"min(timestamp(kube_pod_info":              vec("", 20),
		"node_memory_MemAvailable_bytes) / sum":    vec("", 0.5),
		"max(timestamp(node_memory_MemAvailable":   vec("", 10),
	}
}

func ksmSource(t *testing.T, ans map[string]string) *KSMSource {
	// The sidecar and regular-init queries share `restart_policy="Always"`;
	// split them by their own fragments.
	delete(ans, `restart_policy="Always"`)
	if _, ok := ans["sum by(namespace,pod)(kube_pod_init"]; !ok {
		ans["sum by(namespace,pod)(kube_pod_init"] = vec("d/side", 32*mi)
	}
	if _, ok := ans["max by(namespace,pod)(kube_pod_init"]; !ok {
		ans["max by(namespace,pod)(kube_pod_init"] = vec("b/job", 300*mi, "d/side", 50*mi)
	}
	s := (&fakeProm{answers: ans}).server(t)
	return &KSMSource{PromURL: s.URL, Node: "n1", Client: s.Client(),
		UsedQuery: "1 - sum(node_memory_MemAvailable_bytes) / sum(node_memory_MemTotal_bytes)",
		AgeQuery:  "time() - max(timestamp(node_memory_MemAvailable_bytes))"}
}

func TestKSMSchedulerAccounting(t *testing.T) {
	f, err := ksmSource(t, baseAnswers()).Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// a: 100; b: max(50, init 300) = 300; c: 200 + 160 overhead; d: max(100+32, 50+32) = 132;
	// e: no request series = 0; f: Pending (no node yet) 64.
	want := int64((100 + 300 + 360 + 132 + 0 + 64) * mi)
	if f.RequestedBytes != want || f.AllocatableBytes != 4096*mi || !f.NodeHealthy || f.UsedFrac != 0.5 || f.SampleAge != 20*time.Second {
		t.Fatalf("%+v (want requested %d MiB)", f, want/mi)
	}
}

func TestKSMFailsClosed(t *testing.T) {
	for name, tweak := range map[string]func(map[string]string){
		"exporter down":         func(a map[string]string) { a[`up{job="kube-state-metrics"}`] = vec("", 0) },
		"exporter missing":      func(a map[string]string) { a[`up{job="kube-state-metrics"}`] = "[]" },
		"no pods":               func(a map[string]string) { a[`phase=~"Running|Pending"`] = "[]" },
		"no allocatable":        func(a map[string]string) { a["kube_node_status_allocatable"] = "[]" },
		"two allocatable":       func(a map[string]string) { a["kube_node_status_allocatable"] = vec("", 1, "", 2) },
		"NaN usage":             func(a map[string]string) { a["node_memory_MemAvailable_bytes) / sum"] = vec("", "NaN") },
		"usage over 1":          func(a map[string]string) { a["node_memory_MemAvailable_bytes) / sum"] = vec("", 1.5) },
		"negative request":      func(a map[string]string) { a["sum by(namespace,pod)(kube_pod_container"] = vec("a/web", -5) },
		"no exporter freshness": func(a map[string]string) { a["min(timestamp(kube_pod_info"] = "[]" },
	} {
		a := baseAnswers()
		tweak(a)
		if _, err := ksmSource(t, a).Read(context.Background()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	a := baseAnswers()
	a["kube_node_status_condition"] = vec("", 1)
	if f, err := ksmSource(t, a).Read(context.Background()); err != nil || f.NodeHealthy {
		t.Fatalf("adverse condition: %+v %v", f, err)
	}
	// The older sample decides freshness.
	a = baseAnswers()
	a["max(timestamp(node_memory_MemAvailable"] = vec("", 300)
	if f, _ := ksmSource(t, a).Read(context.Background()); f.SampleAge != 300*time.Second {
		t.Fatalf("age %v", f.SampleAge)
	}
}

func TestPendingReservations(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	src := &fixed{f: Facts{AllocatableBytes: 100 * mi, RequestedBytes: 80 * mi, UsedFrac: 0.5, SampleAge: 20 * time.Second, NodeHealthy: true}}
	var asked time.Time
	pending := int64(0)
	a := &Admitter{Source: src, HeavyRequestBytes: 8 * mi, Now: func() time.Time { return now },
		Thresholds: func() (Thresholds, bool) {
			return Thresholds{MaxRequestedFrac: 0.92, MaxUsedFrac: 0.85, MaxAge: 2 * time.Minute}, true
		},
		Pending: func(since time.Time) int64 { asked = since; return pending }}
	_ = a.Refresh(context.Background())
	if ok, _, _ := a.Admit("x", true); !ok { // 80 + 8 = 88%
		t.Fatal("refused with room")
	}
	if !asked.Equal(now.Add(-20 * time.Second)) {
		t.Fatalf("pending asked since %v, want the sample time", asked)
	}
	pending = 8 * mi // a heavy execution started after the sample: 80 + 8 + 8 = 96%
	if ok, _, why := a.Admit("y", true); ok {
		t.Fatal("admitted on top of an uncounted execution")
	} else if why == "" {
		t.Fatal("no reason")
	}
}
