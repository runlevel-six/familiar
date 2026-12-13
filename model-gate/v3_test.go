// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeControlPlane answers /b/decide by model and records the requests.
type fakeControlPlane struct {
	mu       sync.Mutex
	srv      *httptest.Server
	bodies   []map[string]any
	auth     []string
	outcomes map[string]string // model → outcome; missing = allow
	settled  []map[string]any
	live     bool
	liveAsks int
}

func newFakeCP(t *testing.T) *fakeControlPlane {
	f := &fakeControlPlane{outcomes: map[string]string{}, live: true}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		switch r.URL.Path {
		case "/b/settle":
			f.mu.Lock()
			f.settled = append(f.settled, m)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
			return
		case "/b/live":
			f.mu.Lock()
			f.liveAsks++
			live := f.live
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]bool{"live": live})
			return
		}
		f.mu.Lock()
		f.bodies = append(f.bodies, m)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		model := strings.TrimPrefix(m["resource"].(map[string]any)["id"].(string), "model:")
		out := f.outcomes[model]
		f.mu.Unlock()
		if out == "" {
			out = "allow"
		}
		if out == "500" {
			w.WriteHeader(500)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"outcome": out, "reason": "test " + out, "assignment": "deps-1", "execution": 7, "policy_version": "v1@abc"})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func tokenHarness(t *testing.T, cp *fakeControlPlane) *harness {
	h := newHarness(t, jsonUpstream(okJSON), func(c *Config) {
		c.ControlPlane = &ControlPlane{DecideURL: cp.srv.URL + "/b/decide", BrokerKeyFile: "unused", Destination: "frontier-api"}
		c.Roles[0].ExecutionTokens = true
	})
	h.gate.cfg.ControlPlane.key = "broker-key"
	h.gate.cpClient = cp.srv.Client()
	return h
}

func TestExecutionTokenAuthorization(t *testing.T) {
	cp := newFakeCP(t)
	h := tokenHarness(t, cp)
	body := `{"model":"claude-opus-5-5","max_tokens":100}`
	tok := map[string]string{"X-Api-Key": "e1.worker-token"}

	if rr := h.do(t, "POST", "/v1/messages", body, nil); rr.Code != 401 || h.calls.Load() != 0 {
		t.Fatalf("no token: %d, upstream calls %d", rr.Code, h.calls.Load())
	}
	rr := h.do(t, "POST", "/v1/messages", body, tok)
	if rr.Code != 200 || h.calls.Load() != 1 {
		t.Fatalf("allowed: %d %s", rr.Code, rr.Body)
	}
	// What the gate asked, and that the token never went upstream.
	cp.mu.Lock()
	got, auth := cp.bodies[0], cp.auth[0]
	cp.mu.Unlock()
	res := got["resource"].(map[string]any)
	if got["action"] != "model.invoke" || res["id"] != "model:claude-opus-5-5" || got["destination_id"] != "frontier-api" ||
		got["execution_token"] != "e1.worker-token" || auth != "Bearer broker-key" || got["context_class"] != nil {
		t.Fatalf("decide request = %v (auth %q)", got, auth)
	}
	if k := h.lastReq.Load().Header.Get("X-Api-Key"); k != roleKey {
		t.Fatalf("upstream key %q", k)
	}
	if a := h.lastAudit(t); a["assignment"] != "deps-1" || a["execution"] != float64(7) || a["policy_version"] != "v1@abc" {
		t.Fatalf("audit = %v", a)
	}
	// Bearer form works too.
	if rr := h.do(t, "POST", "/v1/messages", body, map[string]string{"Authorization": "Bearer e1.worker-token"}); rr.Code != 200 {
		t.Fatalf("bearer: %d", rr.Code)
	}

	for _, c := range []struct {
		outcome string
		code    int
	}{{"deny", 403}, {"defer", 503}, {"require_approval", 403}, {"something-new", 403}, {"500", 503}} {
		cp.mu.Lock()
		cp.outcomes["claude-opus-5-5"] = c.outcome
		cp.mu.Unlock()
		before := h.calls.Load()
		if rr := h.do(t, "POST", "/v1/messages", body, tok); rr.Code != c.code || h.calls.Load() != before {
			t.Errorf("%s: %d (upstream called: %v)", c.outcome, rr.Code, h.calls.Load() != before)
		}
	}
	cp.mu.Lock()
	cp.outcomes = map[string]string{"claude-sonnet-5-5": "deny"}
	cp.mu.Unlock()
	// A fallback model is a destination too: denied fallback, denied request.
	fb := `{"model":"claude-opus-5-5","max_tokens":100,"fallbacks":[{"model":"claude-sonnet-5-5"}]}`
	if rr := h.do(t, "POST", "/v1/messages", fb, tok); rr.Code != 403 {
		t.Fatalf("denied fallback: %d", rr.Code)
	}
	// count_tokens sends the context upstream as well: authorized the same way.
	cp.mu.Lock()
	cp.outcomes = map[string]string{"claude-opus-5-5": "deny"}
	cp.mu.Unlock()
	if rr := h.do(t, "POST", "/v1/messages/count_tokens", `{"model":"claude-opus-5-5"}`, tok); rr.Code != 403 {
		t.Fatalf("count_tokens: %d", rr.Code)
	}
	// Control plane unreachable: fail closed.
	cp.srv.Close()
	if rr := h.do(t, "POST", "/v1/messages", body, tok); rr.Code != 503 {
		t.Fatalf("control plane down: %d", rr.Code)
	}
}

func TestExecutionTokenConfig(t *testing.T) {
	base := func() *Config {
		return &Config{Prices: testPrices, Roles: []Role{{Name: "w", Listen: ":1", Models: []string{"claude-opus-5-5"},
			MaxTokensPerRequest: 100, AllowedBetas: []string{}, ExecutionTokens: true}},
			ControlPlane: &ControlPlane{DecideURL: "http://cp:8083/b/decide", BrokerKeyFile: "k", Destination: "frontier-api"}}
	}
	if err := base().validate(); err != nil {
		t.Fatal(err)
	}
	for name, tweak := range map[string]func(*Config){
		"no control plane":       func(c *Config) { c.ControlPlane = nil },
		"no destination":         func(c *Config) { c.ControlPlane.Destination = "" },
		"no broker key":          func(c *Config) { c.ControlPlane.BrokerKeyFile = "" },
		"bad url":                func(c *Config) { c.ControlPlane.DecideURL = "cp:8083" },
		"server-picked fallback": func(c *Config) { c.Roles[0].AllowDefaultFallbacks = true },
		"negative slack":         func(c *Config) { c.CancelOutputSlackTokens = -1 },
	} {
		c := base()
		tweak(c)
		if err := c.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A client that cancels a stream is charged its reservation: the
// provider's final usage never arrived (owner decision 2026-12-13, which
// supersedes the E-01 partial-charging follow-up).
func TestClientCancelKeepsReservation(t *testing.T) {
	start := `data: {"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1000,"output_tokens":1}}}` + "\n\n"
	// 300 deltas of 20 text bytes: 6000 bytes, which is 2400 tokens at the
	// default 2.5 bytes per token. As in the real API, no message_delta
	// arrives before the cut.
	var deltas strings.Builder
	for range 300 {
		deltas.WriteString(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + strings.Repeat("y", 20) + `"}}` + "\n\n")
	}
	for _, tc := range []struct {
		name      string
		events    string
		wantSlack bool
		maxTokens int
		wantOut   int // output tokens charged (estimate + slack, capped)
	}{
		{"long output cut before message_delta", start + deltas.String(), true, 8000, 2400 + 1024},
		{"capped by max_tokens", start + deltas.String(), true, 3000, 3000},
		{"reported usage above the estimate", start + `data: {"type":"message_delta","usage":{"output_tokens":4000}}` + "\n\n", true, 8000, 4000 + 1024},
		{"before any usage", `event: ping` + "\n\n" + `data: {"type":"ping"}` + "\n\n", false, 8000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.events)
				w.(http.Flusher).Flush()
				select { // hold the stream open until the client goes
				case <-r.Context().Done():
				case <-release:
				}
			}, nil)
			defer close(release)
			done := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				h.gate.handler(h.role).ServeHTTP(w, r)
			}))
			defer srv.Close()

			ctx, cancel := context.WithCancel(context.Background())
			body := `{"model":"claude-opus-5-5","max_tokens":` + itoa(tc.maxTokens) + `,"stream":true}`
			req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/v1/messages", strings.NewReader(body))
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			// Read until the last event the upstream sent has arrived.
			br := bufio.NewReader(resp.Body)
			want := strings.Count(tc.events, "\n\n")
			for seen := 0; seen < want; {
				line, err := br.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				if line == "\n" {
					seen++
				}
			}
			cancel()
			resp.Body.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("gate did not finish after the client left")
			}
			a := h.lastAudit(t)
			if a["error"] != "client_disconnected" {
				t.Fatalf("audit = %v", a)
			}
			reserved, cost := a["reserved_usd"].(float64), a["cost_usd"].(float64)
			// No final usage: the reservation stands (owner, 2026-12-13); what
			// was relayed is recorded, not charged.
			if a["charged_reservation"] != true || cost != reserved {
				t.Fatalf("cancelled stream not charged its reservation: %v", a)
			}
			if tc.wantSlack && a["estimated_output_tokens"] == nil {
				t.Fatalf("relayed content not recorded: %v", a)
			}
			if s := h.gate.budgets.Snapshot("watch-officer", time.Now()); !near(s.HourUSD, reserved) {
				t.Fatalf("spend %v want %v", s.HourUSD, reserved)
			}
		})
	}
}

// A client that goes away before the upstream answers (its worker stopped
// mid-call, as in the S7 cluster test) is recorded as a disconnect, not an
// unreachable upstream, and the request stays charged its reservation.
func TestClientGoneBeforeResponse(t *testing.T) {
	release := make(chan struct{})
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		select { // never answers until the client goes
		case <-r.Context().Done():
		case <-release:
		}
	}, nil)
	defer close(release)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		h.gate.handler(h.role).ServeHTTP(w, r)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/v1/messages", strings.NewReader(`{"model":"claude-opus-5-5","max_tokens":1000,"stream":true}`))
	if resp, err := srv.Client().Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("request finished although the upstream never answered")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("gate did not finish after the client left")
	}
	a := h.lastAudit(t)
	if a["error"] != "client_disconnected" {
		t.Fatalf("audit = %v", a)
	}
	if a["charged_reservation"] != true || a["cost_usd"].(float64) != a["reserved_usd"].(float64) {
		t.Fatalf("not charged its reservation: %v", a)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// OD-15: the gate's reservation is held against the assignment in the
// control plane with the primary model's decision and settled afterwards.
func TestControlPlaneReservationAndSettlement(t *testing.T) {
	cp := newFakeCP(t)
	h := tokenHarness(t, cp)
	fb := `{"model":"claude-opus-5-5","max_tokens":1000,"fallbacks":[{"model":"claude-sonnet-5-5"}]}`
	if rr := h.do(t, "POST", "/v1/messages", fb, map[string]string{"X-Api-Key": "e1.tok"}); rr.Code != 200 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if len(cp.bodies) != 2 || cp.bodies[0]["reserve_usd"] == nil || cp.bodies[1]["reserve_usd"] != nil {
		t.Fatalf("reservation must ride on the primary model's decision only: %v", cp.bodies)
	}
	a := h.lastAudit(t)
	if len(cp.settled) != 1 || cp.settled[0]["operation_id"] != a["id"].(string)+":claude-opus-5-5" ||
		!near(cp.settled[0]["charged_usd"].(float64), a["cost_usd"].(float64)) {
		t.Fatalf("settled %v (audit %v)", cp.settled, a)
	}
}

// Review finding 7: a stream whose execution ends is cut, keeping its
// reservation.
func TestStreamCutWhenExecutionEnds(t *testing.T) {
	cp := newFakeCP(t)
	release := make(chan struct{})
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1000,"output_tokens":1}}}`+"\n\n"+
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+strings.Repeat("y", 250)+`"}}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}, func(c *Config) {
		c.ControlPlane = &ControlPlane{DecideURL: cp.srv.URL + "/b/decide", BrokerKeyFile: "unused", Destination: "frontier-api", LiveCheckSeconds: 1}
		c.Roles[0].ExecutionTokens = true
	})
	defer close(release)
	h.gate.cfg.ControlPlane.key = "broker-key"
	h.gate.cpClient = cp.srv.Client()
	go func() {
		time.Sleep(1500 * time.Millisecond)
		cp.mu.Lock()
		cp.live = false // the owner cancelled
		cp.mu.Unlock()
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.do(t, "POST", "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":8000,"stream":true}`, map[string]string{"X-Api-Key": "e1.tok"})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("stream not cut after the execution ended")
	}
	a := h.lastAudit(t)
	want := a["reserved_usd"].(float64) // no final usage: the reservation stands
	if a["error"] != "execution_revoked" || !near(a["cost_usd"].(float64), want) || a["detail"] != "execution no longer live" {
		t.Fatalf("audit %v (want cost %v)", a, want)
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if len(cp.settled) != 1 || !near(cp.settled[0]["charged_usd"].(float64), want) {
		t.Fatalf("settled %v", cp.settled)
	}
}

// Fail closed: if liveness can't be confirmed during a stream, the stream
// is cut (owner, 2026-12-13).
func TestStreamCutWhenLivenessUnconfirmed(t *testing.T) {
	cp := newFakeCP(t)
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/b/live" {
			w.WriteHeader(500)
			return
		}
		cp.srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(broken.Close)
	release := make(chan struct{})
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":1}}}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}, func(c *Config) {
		c.ControlPlane = &ControlPlane{DecideURL: broken.URL + "/b/decide", BrokerKeyFile: "unused", Destination: "frontier-api", LiveCheckSeconds: 1}
		c.Roles[0].ExecutionTokens = true
	})
	defer close(release)
	h.gate.cfg.ControlPlane.key = "broker-key"
	h.gate.cpClient = broken.Client()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.do(t, "POST", "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":100,"stream":true}`, map[string]string{"X-Api-Key": "e1.tok"})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("stream kept running without confirmed liveness")
	}
	a := h.lastAudit(t)
	if a["error"] != "execution_revoked" || !strings.HasPrefix(a["detail"].(string), "liveness check failed") || a["charged_reservation"] != true {
		t.Fatalf("audit %v", a)
	}
}
