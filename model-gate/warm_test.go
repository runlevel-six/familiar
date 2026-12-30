// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const cachedJSON = `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":"end_turn",` +
	`"usage":{"input_tokens":2,"output_tokens":5,"cache_creation_input_tokens":1000,"cache_read_input_tokens":0}}`

// agentBody is an agent's prompt after n rounds, the cache marker on the newest message.
func agentBody(n int, system string) string {
	var m []string
	for i := range n {
		mark := ""
		if i == n-1 {
			mark = `,"cache_control":{"type":"ephemeral"}`
		}
		m = append(m, fmt.Sprintf(`{"role":"user","content":[{"type":"text","text":"%d %s"%s}]}`, i, strings.Repeat("word ", 2000), mark))
	}
	return `{"model":"claude-opus-5-5","max_tokens":1000,"system":"` + system + `","messages":[` + strings.Join(m, ",") + `]}`
}

func (f *fakeControlPlane) lastHold() float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, _ := f.bodies[len(f.bodies)-1]["reserve_usd"].(float64)
	return v
}

func TestARepeatedPromptIsHeldAtTheReadPrice(t *testing.T) {
	cp := newFakeCP(t)
	h := tokenHarness(t, cp)
	h.gate.client.Transport = nil
	now := time.Now()
	h.gate.now = func() time.Time { return now }
	upstream := jsonUpstream(cachedJSON)
	h.upstream.Config.Handler = upstream
	hold := func(token, body string) float64 {
		t.Helper()
		if rr := h.do(t, "POST", "/v1/messages", body, map[string]string{"X-Api-Key": token}); rr.Code != 200 {
			t.Fatalf("%d %s", rr.Code, rr.Body)
		}
		return cp.lastHold()
	}
	first := hold("exec-1", agentBody(10, "s"))
	next := hold("exec-1", agentBody(11, "s"))
	if next > first/3 {
		t.Fatalf("the repeated part is held at the write price: %v then %v", first, next)
	}
	cold := hold("exec-2", agentBody(11, "s")) // another execution's cache isn't this one's
	if cold < first {
		t.Fatalf("another execution's prompt counted as warm: %v", cold)
	}
	if changed := hold("exec-1", agentBody(11, "other")); changed < first {
		t.Fatalf("a changed head counted as warm: %v", changed)
	}
	_ = hold("exec-1", agentBody(11, "s"))
	now = now.Add(warmFor + time.Second)
	if late := hold("exec-1", agentBody(11, "s")); late < first {
		t.Fatalf("an expired cache counted as warm: %v", late)
	}
}

func TestOnlyAnExplicitZeroKeepsTheCacheWarm(t *testing.T) {
	h := newHarness(t, jsonUpstream(okJSON), nil)
	for body, want := range map[string]int{
		`{"model":"claude-opus-5-5","max_tokens":0,"messages":[]}`:               200,
		`{"model":"claude-opus-5-5","max_tokens":0,"stream":true,"messages":[]}`: 400,
		`{"model":"claude-opus-5-5","max_tokens":null,"messages":[]}`:            400,
		`{"model":"claude-opus-5-5","max_tokens":-1,"messages":[]}`:              400,
		`{"model":"claude-opus-5-5","messages":[]}`:                              400,
	} {
		if rr := h.do(t, "POST", "/v1/messages", body, map[string]string{"X-Api-Key": roleKey}); rr.Code != want {
			t.Errorf("%s: %d %s", body, rr.Code, rr.Body)
		}
	}
}

func TestTheHourCachePriceOnlyWhenAsked(t *testing.T) {
	h := newHarness(t, jsonUpstream(okJSON), nil)
	info := &requestInfo{Model: "claude-opus-5-5"}
	five := h.gate.cfg.reservationUSD(h.role, info, []byte(agentBody(5, "s")))
	hour := h.gate.cfg.reservationUSD(h.role, info, []byte(strings.Replace(agentBody(5, "s"), `"ephemeral"`, `"ephemeral","ttl":"1h"`, 1)))
	if hour < five*1.5 {
		t.Fatalf("5m %v, 1h %v", five, hour)
	}
}
