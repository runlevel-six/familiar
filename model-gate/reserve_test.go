// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// usageJSON returns a response whose priced cost is below its reservation
// for a request with max_tokens 1024 on Opus (test prices).
const smallUsageJSON = `{"id":"m","type":"message","model":"claude-opus-5-5","content":[],"stop_reason":"end_turn",
"usage":{"input_tokens":20,"output_tokens":1000}}`

const opusBody = `{"model":"claude-opus-5-5","max_tokens":1024}`

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// T-10: concurrent requests can't jointly overspend a window. Before
// reservations every one of these passed the "already spent?" check.
func TestConcurrentRequestsCannotOverspend(t *testing.T) {
	release := make(chan struct{})
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		jsonUpstream(smallUsageJSON)(w, r)
	}, func(c *Config) { c.Roles[0].HourlyUSD = 0.1; c.Roles[0].MaxConcurrent = 20 })

	const n = 10
	var ok, refused atomic.Int32
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch rr := h.do(t, "POST", "/v1/messages", opusBody, nil); rr.Code {
			case 200:
				ok.Add(1)
			case 429:
				refused.Add(1)
			}
		}()
	}
	// Reservation ≈ 0.0206 each: four fit in 0.1, the fifth would not.
	waitFor(t, "admissions", func() bool { return h.calls.Load()+refused.Load() == n })
	close(release)
	wg.Wait()
	if ok.Load() != 4 || refused.Load() != 6 {
		t.Fatalf("ok %d refused %d, want 4 and 6", ok.Load(), refused.Load())
	}
	s := h.gate.budgets.Snapshot("watch-officer", time.Now())
	if s.HourUSD > 0.1 {
		t.Fatalf("window overspent: %v", s.HourUSD)
	}
	if len(h.gate.budgets.Pending) != 0 {
		t.Fatalf("reservations left: %v", h.gate.budgets.Pending)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	release := make(chan struct{})
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		jsonUpstream(smallUsageJSON)(w, r)
	}, func(c *Config) { c.Roles[0].HourlyUSD = 100; c.Roles[0].DailyUSD = 100; c.Roles[0].MaxConcurrent = 2 })
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); h.do(t, "POST", "/v1/messages", opusBody, nil) }()
	}
	waitFor(t, "two in flight", func() bool { return h.calls.Load() == 2 })
	rr := h.do(t, "POST", "/v1/messages", opusBody, nil)
	if rr.Code != 429 || h.lastAudit(t)["rejected"] != "concurrency_limit" {
		t.Fatalf("third request: %d %v", rr.Code, h.lastAudit(t))
	}
	close(release)
	wg.Wait()
	if rr := h.do(t, "POST", "/v1/messages", opusBody, nil); rr.Code != 200 {
		t.Fatalf("after release: %d", rr.Code)
	}
}

func TestDefaultConcurrencyLimit(t *testing.T) {
	h := newHarness(t, jsonUpstream(okJSON), nil)
	if h.role.MaxConcurrent != defaultMaxConcurrent {
		t.Fatalf("default %d", h.role.MaxConcurrent)
	}
}

func TestSettleChargesActualCost(t *testing.T) {
	h := newHarness(t, jsonUpstream(smallUsageJSON), nil)
	h.do(t, "POST", "/v1/messages", opusBody, nil)
	a := h.lastAudit(t)
	want := (20*4 + 1000*20) / 1e6
	if !near(a["cost_usd"].(float64), want) || a["reserved_usd"].(float64) < want || a["charged_reservation"] != nil {
		t.Fatalf("audit = %v", a)
	}
	if s := h.gate.budgets.Snapshot("watch-officer", time.Now()); !near(s.HourUSD, want) {
		t.Fatalf("spend %v want %v", s.HourUSD, want)
	}
}

func TestUncertainOutcomesChargeTheReservation(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"stream cut after message_start": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":1}}}`+"\n\n")
		},
		"200 without usage": jsonUpstream(`{"id":"m","type":"message","content":[]}`),
	}
	for name, up := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, up, nil)
			body := `{"model":"claude-opus-5-5","max_tokens":1024,"stream":true}`
			h.do(t, "POST", "/v1/messages", body, nil)
			a := h.lastAudit(t)
			if a["charged_reservation"] != true || a["cost_usd"] != a["reserved_usd"] {
				t.Fatalf("audit = %v", a)
			}
			s := h.gate.budgets.Snapshot("watch-officer", time.Now())
			if !near(s.HourUSD, a["reserved_usd"].(float64)) {
				t.Fatalf("spend %v", s.HourUSD)
			}
		})
	}
}

func TestDialFailureReleasesReservation(t *testing.T) {
	h := newHarness(t, jsonUpstream(okJSON), nil)
	h.upstream.Close() // connection refused: nothing was sent
	if rr := h.do(t, "POST", "/v1/messages", opusBody, nil); rr.Code != http.StatusBadGateway {
		t.Fatalf("status %d", rr.Code)
	}
	if s := h.gate.budgets.Snapshot("watch-officer", time.Now()); s.HourUSD != 0 || len(h.gate.budgets.Pending) != 0 {
		t.Fatalf("charged %v pending %v", s.HourUSD, h.gate.budgets.Pending)
	}
}

func TestLeftoverReservationsAreChargedAtStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	b, err := newBudgets(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &Role{Name: "watch-officer", HourlyUSD: 1, DailyUSD: 5, MaxConcurrent: 4}
	if reason := b.Reserve(r, "req-1", 0.3, time.Now()); reason != "" {
		t.Fatal(reason)
	}
	// model-gate dies here, mid-request.
	b2, err := newBudgets(path)
	if err != nil {
		t.Fatal(err)
	}
	s := b2.Snapshot("watch-officer", time.Now())
	if b2.Recovered != 1 || !near(s.HourUSD, 0.3) || len(b2.Pending) != 0 {
		t.Fatalf("recovered %d spend %v pending %v", b2.Recovered, s.HourUSD, b2.Pending)
	}
	b3, _ := newBudgets(path) // charged once, not again
	if s := b3.Snapshot("watch-officer", time.Now()); !near(s.HourUSD, 0.3) || b3.Recovered != 0 {
		t.Fatalf("charged twice: %v", s.HourUSD)
	}
}

func TestRequestLargerThanTheBudget(t *testing.T) {
	h := newHarness(t, jsonUpstream(okJSON), func(c *Config) { c.Roles[0].HourlyUSD = 0.5 })
	// 32000 × $20/M = $0.64 of output alone.
	rr := h.do(t, "POST", "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":32000}`, nil)
	if rr.Code != 429 || h.lastAudit(t)["rejected"] != "request_exceeds_budget" || h.calls.Load() != 0 {
		t.Fatalf("%d %v", rr.Code, h.lastAudit(t))
	}
}

func TestImagesAreEstimatedByBlockNotBytes(t *testing.T) {
	img := base64.StdEncoding.EncodeToString(make([]byte, 1<<20)) // 1 MiB image
	withImage := fmt.Sprintf(`{"model":"claude-opus-5-5","max_tokens":10,"messages":[{"role":"user","content":[`+
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":%q}},{"type":"text","text":"what is this"}]}]}`, img)
	got := estimateInputTokens([]byte(withImage), defaultBytesPerToken)
	if got < imageTokensUpperBound || got > imageTokensUpperBound+200 {
		t.Fatalf("image estimate %d", got)
	}
	// The same bytes as text are counted in full.
	asText := fmt.Sprintf(`{"model":"claude-opus-5-5","max_tokens":10,"messages":[{"role":"user","content":%q}]}`, img)
	if est := estimateInputTokens([]byte(asText), defaultBytesPerToken); est < int64(len(img))/3 {
		t.Fatalf("text estimate %d", est)
	}
	// A base64 block claiming a non-image type is counted as bytes.
	doc := strings.Replace(withImage, "image/png", "application/pdf", 1)
	if est := estimateInputTokens([]byte(doc), defaultBytesPerToken); est < int64(len(img))/3 {
		t.Fatalf("document estimate %d", est)
	}
}

func TestFallbacksMultiplyTheReservation(t *testing.T) {
	h := newHarness(t, jsonUpstream(okJSON), nil)
	cfg := h.gate.cfg
	one := cfg.reservationUSD(h.role, &requestInfo{Model: "claude-opus-5-5", MaxTokens: 1000}, []byte(opusBody))
	two := cfg.reservationUSD(h.role, &requestInfo{Model: "claude-opus-5-5", MaxTokens: 1000,
		Fallbacks: []byte(`[{"model":"claude-sonnet-5-5"}]`)}, []byte(opusBody))
	if !(two > one && two < 2*one) { // sonnet is cheaper than opus
		t.Fatalf("one %v two %v", one, two)
	}
	def := cfg.reservationUSD(h.role, &requestInfo{Model: "claude-opus-5-5", MaxTokens: 1000, Fallbacks: []byte(`"default"`)}, []byte(opusBody))
	if def < 2*one { // two role models at the highest configured rates, on top of the first attempt
		t.Fatalf("default %v one %v", def, one)
	}
}

func TestLongContextReservationUsesHigherTier(t *testing.T) {
	p := testPrices["claude-haiku-5-5"]
	in, out := worstRates(p, 50_000, true)
	inLC, outLC := worstRates(p, 200_000, true)
	if !(inLC > in && outLC > out) || in != 0.2 || inLC != 1 {
		t.Fatalf("rates %v %v / %v %v", in, out, inLC, outLC)
	}
}

func TestReservationConfigValidation(t *testing.T) {
	base := func() *Config {
		return &Config{Upstream: "https://api.example", Prices: testPrices, Roles: []Role{{Name: "r", Listen: ":1", KeyFile: "k",
			Models: []string{"claude-opus-5-5"}, MaxTokensPerRequest: 10, AllowedBetas: []string{}}}}
	}
	for name, mut := range map[string]func(*Config){
		"negative concurrency": func(c *Config) { c.Roles[0].MaxConcurrent = -1 },
		"bytes per token < 1":  func(c *Config) { c.BytesPerToken = 0.5 },
		"bytes per token > 8":  func(c *Config) { c.BytesPerToken = 9 },
	} {
		c := base()
		mut(c)
		if err := c.validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c := base()
	if err := c.validate(); err != nil || c.BytesPerToken != defaultBytesPerToken || c.Roles[0].MaxConcurrent != defaultMaxConcurrent {
		t.Fatalf("defaults: %v %v %v", err, c.BytesPerToken, c.Roles[0].MaxConcurrent)
	}
}
