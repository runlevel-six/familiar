// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"math"
	"sync"
	"time"
)

// An agent's next call repeats its last one and adds a little. The provider
// bills the repeated part at the cache-read price, a small fraction of the
// price a hold assumes, so a long build was paused for money it wasn't about
// to spend. The gate remembers a fingerprint of each execution's last prompt (hashes and
// sizes, never text) and holds the repeated part at the read price.
//
// The hold stays an estimate: if the provider has dropped its cache early, a
// call costs more than was held. That is charged when the call settles, and
// the next call is then refused, so a run can pass its limit by about one
// prompt's write.

// warmFor is how long a prompt counts as cached: under the provider's five
// minutes, from the start of the call that wrote or read it.
const warmFor = 4*time.Minute + 30*time.Second

// promptPrint is a prompt as the cache sees it: a head (model, system, tools,
// thinking) and the messages in order.
type promptPrint struct {
	head     [32]byte
	headTok  int64
	messages [][32]byte
	tokens   []int64
}

type warmEntry struct {
	at time.Time
	p  promptPrint
}

type warmth struct {
	mu sync.Mutex
	m  map[string]warmEntry
}

func tokenKey(token string) string { h := sha256.Sum256([]byte(token)); return string(h[:]) }

// The cache marker moves to the newest message on every call; it isn't part
// of the prompt. Quotes inside a JSON string are escaped, so these byte
// sequences are only ever structure.
var cacheMarks = [][]byte{
	[]byte(`,"cache_control":{"type":"ephemeral"}`), []byte(`"cache_control":{"type":"ephemeral"},`),
	[]byte(`,"cache_control":{"type":"ephemeral","ttl":"5m"}`), []byte(`"cache_control":{"type":"ephemeral","ttl":"5m"},`),
	[]byte(`,"cache_control":{"ttl":"5m","type":"ephemeral"}`), []byte(`"cache_control":{"ttl":"5m","type":"ephemeral"},`),
}

func compactJSON(raw json.RawMessage) []byte {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return raw
	}
	out := b.Bytes()
	for _, m := range cacheMarks {
		out = bytes.ReplaceAll(out, m, nil)
	}
	return out
}

func fingerprint(body []byte, bytesPerToken float64) promptPrint {
	var top map[string]json.RawMessage
	var p promptPrint
	if json.Unmarshal(body, &top) != nil {
		return p
	}
	h := sha256.New()
	for _, k := range []string{"model", "system", "tools", "tool_choice", "thinking", "output_config"} {
		b := compactJSON(top[k])
		_, _ = h.Write([]byte(k + "\x00"))
		_, _ = h.Write(b)
		_, _ = h.Write([]byte{0})
		p.headTok += estimateInputTokens(b, bytesPerToken)
	}
	h.Sum(p.head[:0])
	var msgs []json.RawMessage
	if json.Unmarshal(top["messages"], &msgs) != nil {
		return p
	}
	for _, m := range msgs {
		b := compactJSON(m)
		p.messages = append(p.messages, sha256.Sum256(b))
		p.tokens = append(p.tokens, estimateInputTokens(b, bytesPerToken))
	}
	return p
}

// cached is how many of p's estimated tokens repeat the execution's last
// prompt, while that is still warm.
func (w *warmth) cached(key string, p promptPrint, now time.Time) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	e, ok := w.m[key]
	if !ok || now.Sub(e.at) > warmFor || e.p.head != p.head {
		return 0
	}
	n := p.headTok
	for i := range p.messages {
		if i >= len(e.p.messages) || e.p.messages[i] != p.messages[i] {
			break
		}
		n += p.tokens[i]
	}
	return n
}

func (w *warmth) keep(key string, p promptPrint, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.m == nil {
		w.m = map[string]warmEntry{}
	}
	for k, e := range w.m {
		if at.Sub(e.at) > warmFor {
			delete(w.m, k)
		}
	}
	if e, ok := w.m[key]; !ok || at.After(e.at) {
		w.m[key] = warmEntry{at: at, p: p}
	}
}

// warmReservationUSD is reservationUSD for one attempt whose first `cached`
// tokens are read from the provider's cache; +Inf when none are.
func (c *Config) warmReservationUSD(info *requestInfo, body []byte, cached int64) float64 {
	if cached <= 0 {
		return math.Inf(1)
	}
	total := estimateInputTokens(body, c.BytesPerToken)
	cached = min(cached, total)
	p, known := c.priceFor(info.Model)
	if !known {
		return math.Inf(1)
	}
	in, out := worstRates(p, total, asksHourCache(body))
	return (float64(cached)*p.forPrompt(total).CacheRead + float64(total-cached)*in + float64(info.MaxTokens)*out) / 1e6
}

// explicitZeroMaxTokens: "max_tokens": 0 is written out, not missing.
func explicitZeroMaxTokens(body []byte) bool {
	var v struct {
		M *int64 `json:"max_tokens"`
	}
	return json.Unmarshal(body, &v) == nil && v.M != nil && *v.M == 0
}
