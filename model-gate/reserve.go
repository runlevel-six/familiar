// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// Spend reservation (v3 design §4.3, T-10; evaluation/e06-model-gateway.md).
//
// Before a /v1/messages request is forwarded, model-gate reserves an
// estimate of its cost against the role's hour and day windows, counting
// every other reservation still in flight, and refuses the request if the
// windows can't hold it. On completion the reservation is replaced by the
// priced usage. When the outcome is uncertain (stream cut, response without
// usage, transport error after sending, or model-gate restarting mid-request)
// the reservation itself is charged.
//
// The estimate is not a strict bound: input tokens are estimated from the
// body's size (image blocks count a fixed amount instead of their base64
// bytes), so a pathological prompt can cost more than reserved. The per-role
// concurrency limit bounds how many such misses can be outstanding at once.

const (
	defaultBytesPerToken  = 2.5  // conservative: English prose is ~4 bytes/token
	imageTokensUpperBound = 5000 // per image block; images are resized server-side
	defaultMaxConcurrent  = 4
)

// estimateInputTokens counts body bytes, excluding base64 image data, at
// bytesPerToken, plus a fixed allowance per image.
func estimateInputTokens(body []byte, bytesPerToken float64) int64 {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return int64(float64(len(body)) / bytesPerToken)
	}
	var imageBytes, images int64
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			if t["type"] == "base64" {
				if mt, _ := t["media_type"].(string); strings.HasPrefix(mt, "image/") {
					if d, ok := t["data"].(string); ok {
						imageBytes += int64(len(d))
						images++
						return
					}
				}
			}
			for _, sub := range t {
				walk(sub)
			}
		case []any:
			for _, sub := range t {
				walk(sub)
			}
		}
	}
	walk(v)
	rest := max(int64(len(body))-imageBytes, 0)
	return int64(float64(rest)/bytesPerToken) + images*imageTokensUpperBound
}

// worstRates returns the highest input-side rate (input or cache write) and
// the output rate that can apply to a prompt of inTokens at model's prices.
// The one-hour cache's higher write price counts only if the request asks
// for that cache: holding at it for every call paused work that had room
// left.
func worstRates(p Price, inTokens int64, hourCache bool) (in, out float64) {
	tier := p.forPrompt(inTokens)
	in = max(tier.Input, tier.CacheWrite5m)
	if hourCache {
		in = max(in, tier.CacheWrite1h)
	}
	return in, tier.Output
}

// asksHourCache: the body has the string "1h" somewhere (a cache_control ttl
// is that exact value). Too broad is only cautious.
func asksHourCache(body []byte) bool { return bytes.Contains(body, []byte(`"1h"`)) }

// reservationUSD estimates a request's cost: each attempt (the model plus
// each listed fallback, or every role model for "default") is priced at its
// worst input rate on the estimated prompt plus max_tokens of output.
func (c *Config) reservationUSD(role *Role, info *requestInfo, body []byte) float64 {
	inTokens := estimateInputTokens(body, c.BytesPerToken)
	attempt := func(model string) float64 {
		p, _ := c.priceFor(model) // unknown models get the highest configured rates
		in, out := worstRates(p, inTokens, asksHourCache(body))
		return (float64(inTokens)*in + float64(info.MaxTokens)*out) / 1e6
	}
	usd := attempt(info.Model)
	if nonEmptyJSON(info.Fallbacks) {
		var list []struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(info.Fallbacks, &list) == nil {
			for _, f := range list {
				usd += attempt(f.Model)
			}
		} else { // "default": the server may try any model, at any price
			for range role.Models {
				usd += attempt("")
			}
		}
	}
	return usd
}

// Pending is a reservation not yet settled; persisted so that a restart
// charges it rather than forgetting it.
type Pending struct {
	Role    string  `json:"role"`
	USD     float64 `json:"usd"`
	Started string  `json:"started"`
}

// Reserve admits a request if the role is under its concurrency limit and
// both windows can hold the reservation on top of spend and other pending
// reservations. Returns a rejection reason, or "" when reserved under id.
func (b *Budgets) Reserve(r *Role, id string, usd float64, now time.Time) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.rollLocked(r.Name, now)
	var pending float64
	var inflight int
	for _, p := range b.Pending {
		if p.Role == r.Name {
			pending += p.USD
			inflight++
		}
	}
	switch {
	case r.MaxConcurrent > 0 && inflight >= r.MaxConcurrent:
		return "concurrency_limit"
	case r.HourlyUSD > 0 && usd > r.HourlyUSD, r.DailyUSD > 0 && usd > r.DailyUSD:
		return "request_exceeds_budget"
	case r.HourlyUSD > 0 && s.HourUSD+pending+usd > r.HourlyUSD:
		return "hourly_budget_exhausted"
	case r.DailyUSD > 0 && s.DayUSD+pending+usd > r.DailyUSD:
		return "daily_budget_exhausted"
	}
	if b.Pending == nil {
		b.Pending = map[string]Pending{}
	}
	b.Pending[id] = Pending{Role: r.Name, USD: usd, Started: now.UTC().Format(time.RFC3339)}
	b.saveLocked()
	return ""
}

// Settle replaces reservation id with the charged amount (0 releases it).
func (b *Budgets) Settle(role, id string, usd float64, now time.Time) (hourUSD, dayUSD float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.Pending, id)
	s := b.rollLocked(role, now)
	s.HourUSD += usd
	s.DayUSD += usd
	s.TotalUSD += usd
	s.UpdatedAt = now.UTC().Format(time.RFC3339)
	b.saveLocked()
	return s.HourUSD, s.DayUSD
}

// chargeLeftoversLocked charges reservations left by a previous process:
// their outcome is unknown, so the estimate is assumed spent.
func (b *Budgets) chargeLeftoversLocked(now time.Time) int {
	n := len(b.Pending)
	for id, p := range b.Pending {
		s := b.rollLocked(p.Role, now)
		s.HourUSD += p.USD
		s.DayUSD += p.USD
		s.TotalUSD += p.USD
		s.UpdatedAt = now.UTC().Format(time.RFC3339)
		delete(b.Pending, id)
	}
	if n > 0 {
		b.saveLocked()
	}
	return n
}
