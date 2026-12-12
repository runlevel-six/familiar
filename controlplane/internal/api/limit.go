// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"sync"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/audit"
)

// Limit bounds concurrent requests to h; excess requests get 503 at once
// rather than queueing (a worker can't tie up the control plane, whose
// database has one writer).
func Limit(h http.Handler, n int) http.Handler {
	sem := make(chan struct{}, n)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
			h.ServeHTTP(w, r)
		default:
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusServiceUnavailable, "busy")
		}
	})
}

// refusals rate-limits refusal audit events: at most burst per minute are
// written; the rest are counted and reported in the next written one, so
// anything that can reach a listener can't flood the audit log.
type refusals struct {
	mu         sync.Mutex
	window     time.Time
	n          int
	suppressed int
}

const refusalBurst = 60

func (s *Service) refuse(ev audit.Event) {
	r := &s.refusals
	r.mu.Lock()
	now := s.now()
	if now.Sub(r.window) >= time.Minute {
		r.window, r.n = now, 0
	}
	r.n++
	if r.n > refusalBurst {
		r.suppressed++
		r.mu.Unlock()
		return
	}
	if r.suppressed > 0 {
		ev.Outcome = "after " + itoa(r.suppressed) + " unlogged refusals"
		r.suppressed = 0
	}
	r.mu.Unlock()
	s.Audit.Emit(ev)
}

func itoa(n int) string {
	b := []byte{}
	for n > 0 || len(b) == 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
