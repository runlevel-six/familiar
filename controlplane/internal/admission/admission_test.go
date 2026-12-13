// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
	"github.com/runlevel-six/familiar/controlplane/internal/policy/pred"
)

func TestParseBytes(t *testing.T) {
	for q, want := range map[string]int64{
		"": 0, "0": 0, "128974848": 128974848, "129e6": 129000000, "129M": 129000000, "123Mi": 128974848,
		"1Gi": 1 << 30, "1.5Gi": 3 << 29, "160Mi": 160 << 20, "100k": 100000, "1Ki": 1024, "1500m": 2,
	} {
		if got, err := ParseBytes(q); err != nil || got != want {
			t.Errorf("%q: %d %v, want %d", q, got, err, want)
		}
	}
	for _, q := range []string{"1GB", "-1Gi", "Gi", "lots", "0x10", "0x1p3", "Inf", "NaN", "+1Gi", "1_000"} {
		if _, err := ParseBytes(q); err == nil {
			t.Errorf("%q accepted", q)
		}
	}
}

type fakeCluster struct {
	node       string
	pods       []string // JSON pod objects, served in pages of 2
	used, age  string
	promSeries int
	token      string
	fail       string
}

func (fc *fakeCluster) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/query" && r.Header.Get("Authorization") != "" {
			t.Errorf("service account token sent to Prometheus")
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/") && r.URL.Path != "/api/v1/query" && r.Header.Get("Authorization") != "Bearer "+fc.token {
			w.WriteHeader(401)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("non-GET request %s %s", r.Method, r.URL)
		}
		switch {
		case fc.fail != "" && strings.Contains(r.URL.String(), fc.fail):
			w.WriteHeader(500)
		case r.URL.Path == "/api/v1/nodes/node-a":
			_, _ = w.Write([]byte(fc.node))
		case r.URL.Path == "/api/v1/pods":
			if r.URL.Query().Get("fieldSelector") != "spec.nodeName=node-a" {
				t.Errorf("pods not filtered by node: %s", r.URL.RawQuery)
			}
			start := 0
			if c := r.URL.Query().Get("continue"); c != "" {
				start = int(c[0] - '0')
			}
			end := min(start+2, len(fc.pods))
			cont := ""
			if end < len(fc.pods) {
				cont = string(rune('0' + end))
			}
			_, _ = w.Write([]byte(`{"items":[` + strings.Join(fc.pods[start:end], ",") + `],"metadata":{"continue":"` + cont + `"}}`))
		case r.URL.Path == "/api/v1/query":
			v := fc.used
			if strings.Contains(r.URL.Query().Get("query"), "timestamp") {
				v = fc.age
			}
			series := []string{}
			for i := 0; i < fc.promSeries; i++ {
				series = append(series, `{"metric":{},"value":[1765000000,"`+v+`"]}`)
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(series, ",") + `]}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const healthyNode = `{"status":{"allocatable":{"memory":"16Gi","cpu":"8"},"conditions":[{"type":"MemoryPressure","status":"False"},{"type":"Ready","status":"True"}]}}`

func pod(phase string, containers []string, init []string, overhead string) string {
	cs := func(rs []string) string {
		var out []string
		for _, r := range rs {
			out = append(out, `{"resources":{"requests":{"memory":"`+r+`"}}}`)
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	oh := ""
	if overhead != "" {
		oh = `,"overhead":{"memory":"` + overhead + `"}`
	}
	return `{"spec":{"containers":` + cs(containers) + `,"initContainers":` + cs(init) + oh + `},"status":{"phase":"` + phase + `"}}`
}

func source(t *testing.T, fc *fakeCluster) *KubeProm {
	dir := t.TempDir()
	tf := filepath.Join(dir, "token")
	_ = os.WriteFile(tf, []byte(fc.token+"\n"), 0o600)
	srv := fc.server(t)
	return &KubeProm{APIServer: srv.URL, TokenFile: tf, Node: "node-a", PromURL: srv.URL,
		UsedQuery: "node_used", AgeQuery: "time() - timestamp(x)", Client: srv.Client(), PromClient: srv.Client()}
}

func TestKubePromRead(t *testing.T) {
	fc := &fakeCluster{node: healthyNode, token: "sa-token", used: "0.5", age: "15", promSeries: 1, pods: []string{
		pod("Running", []string{"1Gi", "512Mi"}, []string{"2Gi"}, "160Mi"), // max(1.5Gi, 2Gi) + 160Mi
		pod("Running", []string{"1Gi"}, nil, ""),
		pod("Succeeded", []string{"8Gi"}, nil, ""), // finished: holds nothing
		pod("Pending", []string{"256Mi", ""}, nil, ""),
		pod("Failed", []string{"8Gi"}, nil, ""),
	}}
	f, err := source(t, fc).Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := int64(2<<30 + 160<<20 + 1<<30 + 256<<20)
	if f.AllocatableBytes != 16<<30 || f.RequestedBytes != want || f.UsedFrac != 0.5 || f.SampleAge != 15*time.Second || !f.NodeHealthy {
		t.Fatalf("%+v (want requested %d)", f, want)
	}

	for name, tweak := range map[string]func(*fakeCluster){
		"bad token":            func(fc *fakeCluster) { fc.token = "" },
		"unreadable quantity":  func(fc *fakeCluster) { fc.pods = append(fc.pods, pod("Running", []string{"2GB"}, nil, "")) },
		"no allocatable":       func(fc *fakeCluster) { fc.node = `{"status":{"allocatable":{}}}` },
		"ambiguous prometheus": func(fc *fakeCluster) { fc.promSeries = 2 },
		"no prometheus series": func(fc *fakeCluster) { fc.promSeries = 0 },
		"NaN usage":            func(fc *fakeCluster) { fc.used = "NaN" },
		"usage out of range":   func(fc *fakeCluster) { fc.used = "1.7" },
		"pods API failing":     func(fc *fakeCluster) { fc.fail = "/api/v1/pods" },
	} {
		c := *fc
		tweak(&c)
		s := source(t, &c)
		if name == "bad token" {
			_ = os.WriteFile(s.TokenFile, []byte("wrong"), 0o600)
		}
		if _, err := s.Read(context.Background()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	fc.node = `{"status":{"allocatable":{"memory":"16Gi"},"conditions":[{"type":"MemoryPressure","status":"True"}]}}`
	if f, err := source(t, fc).Read(context.Background()); err != nil || f.NodeHealthy || f.Unhealthy != "MemoryPressure=True" {
		t.Fatalf("pressure condition: %+v %v", f, err)
	}
}

type fixed struct {
	f   Facts
	err error
}

func (s *fixed) Read(context.Context) (Facts, error) { return s.f, s.err }

func TestAdmitter(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	th := Thresholds{MaxRequestedFrac: 0.92, MaxUsedFrac: 0.85, MaxAge: 120 * time.Second}
	src := &fixed{f: Facts{AllocatableBytes: 100 << 30, RequestedBytes: 80 << 30, UsedFrac: 0.6, SampleAge: 10 * time.Second, NodeHealthy: true}}
	haveTh := true
	a := &Admitter{Source: src, HeavyRequestBytes: 4 << 30, Now: func() time.Time { return now },
		Thresholds: func() (Thresholds, bool) { return th, haveTh }}

	check := func(name, wantState string, wantHeavy bool) {
		t.Helper()
		st, why, _ := a.State()
		ok, after, reason := a.Admit("x", true)
		if st != wantState || ok != wantHeavy || (!ok && (after <= 0 || reason == "")) {
			t.Errorf("%s: state %s (%s), heavy admit %v %v %q", name, st, why, ok, after, reason)
		}
		if light, _, _ := a.Admit("x", false); !light {
			t.Errorf("%s: light work refused", name)
		}
		if env := a.Environment(); env.Admission != wantState {
			t.Errorf("%s: environment %s", name, env.Admission)
		}
	}
	check("before any facts", Stale, false)
	_ = a.Refresh(context.Background())
	check("normal", Normal, true)

	src.f.RequestedBytes = 90 << 30 // 90% now, 94% with the new execution
	_ = a.Refresh(context.Background())
	check("would cross the requested threshold", Normal, false)
	src.f.RequestedBytes = 93 << 30
	_ = a.Refresh(context.Background())
	check("requested over threshold", Pressure, false)
	src.f.RequestedBytes, src.f.UsedFrac = 80<<30, 0.9
	_ = a.Refresh(context.Background())
	check("used over threshold", Pressure, false)
	src.f.UsedFrac, src.f.NodeHealthy, src.f.Unhealthy = 0.6, false, "Ready=False"
	_ = a.Refresh(context.Background())
	check("node not ready", Degraded, false)
	src.f.NodeHealthy = true
	_ = a.Refresh(context.Background())
	check("healthy again", Normal, true)

	// Reads fail: the last facts are kept but age into stale.
	src.err = errors.New("api down")
	_ = a.Refresh(context.Background())
	check("failed read, facts still fresh", Normal, true)
	now = now.Add(2 * time.Minute)
	check("failed reads, facts aged out", Stale, false)
	src.err = nil
	src.f.SampleAge = 5 * time.Minute // Prometheus itself is behind
	_ = a.Refresh(context.Background())
	check("old metric sample", Stale, false)
	src.f.SampleAge = 0
	_ = a.Refresh(context.Background())
	haveTh = false
	check("policy without thresholds", Stale, false)
	haveTh = true
	a.HeavyRequestBytes = 0
	check("heavy size unknown", Normal, false)
}

func TestThresholdsFromPolicy(t *testing.T) {
	doc, err := os.ReadFile("../policy/testdata/v3-policy.json")
	if err != nil {
		t.Fatal(err)
	}
	e := policy.NewEngine(pred.New(), policy.FailClosed)
	if _, ok := ThresholdsFrom(e); ok {
		t.Fatal("thresholds without a policy")
	}
	if err := e.Load(doc); err != nil {
		t.Fatal(err)
	}
	th, ok := ThresholdsFrom(e)
	if !ok || th.MaxRequestedFrac != 0.92 || th.MaxUsedFrac != 0.85 || th.MaxAge != 120*time.Second {
		t.Fatalf("%+v %v", th, ok)
	}
	var m map[string]any
	_ = json.Unmarshal(doc, &m)
	m["data"].(map[string]any)["admission"].(map[string]any)["max_memory_used_frac"] = 1.5
	bad, _ := json.Marshal(m)
	if err := e.Load(bad); err != nil {
		t.Fatal(err)
	}
	if _, ok := ThresholdsFrom(e); ok {
		t.Fatal("out-of-range threshold accepted")
	}
}

// Over the requested-memory guard while real use is low (owner, 2026-12-13):
// admitted up to the hard maximum; not when use is high; off unless set.
func TestAdmitOverRequestWhileUseLow(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	th := Thresholds{MaxRequestedFrac: 0.96, MaxUsedFrac: 0.85, MaxAge: 120 * time.Second, OverRequestMaxUsed: 0.70, HardMaxRequested: 1.0}
	src := &fixed{f: Facts{AllocatableBytes: 100 << 30, RequestedBytes: 95 << 30, UsedFrac: 0.48, SampleAge: 10 * time.Second, NodeHealthy: true}}
	a := &Admitter{Source: src, HeavyRequestBytes: 2 << 30, Now: func() time.Time { return now },
		Thresholds: func() (Thresholds, bool) { return th, true }}
	_ = a.Refresh(context.Background())
	if ok, _, why := a.Admit("x", true); !ok {
		t.Fatalf("95%%+2 requested at 48%% use refused: %s", why)
	}
	src.f.RequestedBytes = 97 << 30 // over the guard already
	_ = a.Refresh(context.Background())
	if st, why, _ := a.State(); st != Normal {
		t.Fatalf("state over the guard at low use: %s %s", st, why)
	}
	if ok, _, why := a.Admit("x", true); !ok {
		t.Fatalf("97%%+2 at low use refused: %s", why)
	}
	src.f.RequestedBytes = 99 << 30 // 101% with the new execution
	_ = a.Refresh(context.Background())
	if ok, _, _ := a.Admit("x", true); ok {
		t.Fatal("admitted past the hard maximum")
	}
	src.f.RequestedBytes, src.f.UsedFrac = 95<<30, 0.75 // use too high for the exception
	_ = a.Refresh(context.Background())
	if ok, _, why := a.Admit("x", true); ok || !strings.Contains(why, "use is 75.0%") {
		t.Fatalf("admitted over the guard at 75%% use (%s)", why)
	}
	th.OverRequestMaxUsed, th.HardMaxRequested = 0, 0 // off
	src.f.UsedFrac = 0.48
	_ = a.Refresh(context.Background())
	if ok, _, _ := a.Admit("x", true); ok {
		t.Fatal("exception applied while off")
	}
}
