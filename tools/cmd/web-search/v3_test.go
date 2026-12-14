// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runlevel-six/familiar/tools/internal/brokerkit"
	"github.com/runlevel-six/familiar/tools/internal/denylist"
)

func v3setup(t *testing.T, perHour int) (*v3server, *fakeSearx, *[]brokerkit.Request, *string) {
	s, f := setup(t)
	file := t.TempDir() + "/denylist"
	_ = os.WriteFile(file, []byte("zorbhost\n"), 0o600)
	s.deny = denylist.Load(file)
	var mu sync.Mutex
	asked := &[]brokerkit.Request{}
	outcome := new(string)
	*outcome = "allow"
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q brokerkit.Request
		_ = json.NewDecoder(r.Body).Decode(&q)
		mu.Lock()
		*asked = append(*asked, q)
		out := *outcome
		mu.Unlock()
		if out == "down" {
			w.WriteHeader(500)
			return
		}
		_ = json.NewEncoder(w).Encode(brokerkit.Decision{Outcome: out, Reason: "secret policy reason", Execution: 3})
	}))
	t.Cleanup(cp.Close)
	return &v3server{s: s, lim: brokerkit.NewLimiter(perHour), now: time.Now,
		cp: &brokerkit.Client{DecideURL: cp.URL, Key: "k", HTTP: cp.Client()}}, f, asked, outcome
}

func (v *v3server) call(tok, body string) (int, string) {
	r := httptest.NewRequest("POST", "/v3/search", strings.NewReader(body))
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rr := httptest.NewRecorder()
	v.handler().ServeHTTP(rr, r)
	return rr.Code, rr.Body.String()
}

func TestV3Search(t *testing.T) {
	v, f, asked, outcome := v3setup(t, 2)
	code, body := v.call("e1.broker", `{"query":"cilium native routing","operation_id":"op1"}`)
	if code != 200 || !strings.Contains(body, "docs.cilium.io") {
		t.Fatalf("%d %s", code, body)
	}
	q := (*asked)[0]
	if q.Action != "research.search" || q.DestinationID != "public-search" || q.ResultClass != "public" || q.ExecutionToken != "e1.broker" {
		t.Fatalf("%+v", q)
	}
	searched := func() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.queries) }
	for name, c := range map[string]struct {
		tok, body string
		want      int
	}{
		"no token":          {"", `{"query":"x"}`, 401},
		"denylisted term":   {"t", `{"query":"ceph on zorbhost"}`, 400},
		"control chars":     {"t", `{"query":"a\u0007b"}`, 400},
		"unknown field":     {"t", `{"query":"x","engines":"all"}`, 400},
		"page out of range": {"t", `{"query":"x","page":9}`, 400},
	} {
		before, askedBefore := searched(), len(*asked)
		if code, _ := v.call(c.tok, c.body); code != c.want || searched() != before || len(*asked) != askedBefore {
			t.Errorf("%s: %d (searched %v, asked %v)", name, code, searched() != before, len(*asked) != askedBefore)
		}
	}
	// T-05: a private context is refused by the control plane; nothing is searched.
	for out, want := range map[string]int{"deny": 403, "require_approval": 403, "defer": 403, "down": 503} {
		*outcome = out
		before := searched()
		code, body := v.call("t", `{"query":"private thing"}`)
		if code != want || searched() != before || strings.Contains(body, "secret policy reason") {
			t.Errorf("%s: %d %s (searched %v)", out, code, body, searched() != before)
		}
	}
	*outcome = "allow"
	v.call("t", `{"query":"second"}`)
	if code, _ := v.call("t", `{"query":"third"}`); code != 429 {
		t.Fatalf("rate not limited: %d", code)
	}
}

// Every v3 request is counted by outcome for Prometheus (v3 monitoring,
// 2026-12-13): the broker's health and refusals are visible without logs.
func TestV3SearchMetrics(t *testing.T) {
	v, _, _, outcome := v3setup(t, 1)
	v.m = newV3Metrics()
	v.call("t", `{"query":"one"}`)         // ok
	v.call("t", `{"query":"two"}`)         // rate limited
	v.call("", `{"query":"x"}`)            // no token
	v.call("t", `{"query":"on zorbhost"}`) // refused query
	*outcome = "deny"
	v.call("u", `{"query":"y"}`)
	*outcome = "down"
	v.call("u", `{"query":"z"}`)
	var b strings.Builder
	_ = v.m.Write(&b)
	for _, want := range []string{`outcome="ok"} 1`, `outcome="rate_limited"} 1`, `outcome="no_token"} 1`, `outcome="bad_request"} 1`,
		`outcome="denied"} 1`, `outcome="authorization_unavailable"} 1`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("metrics lack %s:\n%s", want, b.String())
		}
	}
}

// Red-team H-3: every query that leaves, and every one refused after a
// decision, is recorded by the broker with its execution.
func TestV3SearchOutboundRecord(t *testing.T) {
	v, _, _, outcome := v3setup(t, 5)
	var buf bytes.Buffer
	v.log = slog.New(slog.NewJSONHandler(&buf, nil))
	if code, _ := v.call("e1.broker", `{"query":"cilium native routing"}`); code != 200 {
		t.Fatal(code)
	}
	*outcome = "deny"
	_, _ = v.call("e1.broker", `{"query":"node names leaked here"}`)
	out := buf.String()
	if !strings.Contains(out, `"query":"cilium native routing"`) || !strings.Contains(out, `"outcome":"sent"`) ||
		!strings.Contains(out, `"query":"node names leaked here"`) || !strings.Contains(out, `"outcome":"denied:deny"`) || !strings.Contains(out, `"execution":3`) {
		t.Fatalf("outbound records:\n%s", out)
	}
}
