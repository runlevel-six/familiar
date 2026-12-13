// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// M2.4 (ADR-0008): the real control plane collects resource history from
// Prometheus on start: the oldest day the source still holds, attributed to
// the stable workload through ownership records, never to a pod.
func TestResourceHistoryCollected(t *testing.T) {
	s := newStack(t)
	deadline := time.Now().Add(20 * time.Second)
	for {
		c, b := s.ownerDo("GET", "/api/resources/collections", "")
		if c == 200 && strings.Contains(mustJSON(b), `"status":"complete"`) {
			break
		}
		if time.Now().After(deadline) {
			var hist []string
			for _, l := range strings.Split(s.cp.out.String(), "\n") {
				if strings.Contains(l, "history") {
					hist = append(hist, l)
				}
			}
			t.Fatalf("no complete day: %d %v\n%s", c, b, strings.Join(hist, "\n"))
		}
		time.Sleep(200 * time.Millisecond)
	}
	c, b := s.ownerDo("GET", "/api/resources/usage?days=30", "")
	if c != 200 || !strings.Contains(mustJSON(b), `"workload":"workload/shop/Deployment/web"`) || strings.Contains(mustJSON(b), "web-aaa-1") {
		t.Fatalf("usage: %d %v", c, b)
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
