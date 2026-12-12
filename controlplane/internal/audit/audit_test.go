// SPDX-License-Identifier: Apache-2.0

package audit

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func TestEventsAreOrderedTypedAndSanitized(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	e := New(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) }))
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() { defer wg.Done(); e.Emit(Event{Kind: "decision", Decision: "deny"}) }()
	}
	wg.Wait()
	// A value from an untrusted source with an injected log line and bidi control.
	e.Emit(Event{Kind: "decision", Resource: "repo:a\n{\"audit\":true,\"kind\":\"forged\"}‮", Reason: strings.Repeat("x", 1000)})
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 51 {
		t.Fatalf("%d lines (an injected newline must not create a line)", len(lines))
	}
	seen := map[int64]bool{}
	for _, l := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		if m["audit"] != true || m["kind"] == "forged" {
			t.Fatalf("bad line %s", l)
		}
		seen[int64(m["seq"].(float64))] = true
	}
	if len(seen) != 51 {
		t.Fatal("sequence numbers not unique")
	}
	last := lines[len(lines)-1]
	if strings.Contains(last, "\\u202e") || len(last) > 900 {
		t.Fatalf("not sanitized: %s", last)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
