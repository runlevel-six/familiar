// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/history"
)

// Resource history (M2.4, ADR-0008): what workloads used, from the
// control plane's own collection. Evidence only (H11): nothing here reaches
// policy, admission or grants.

func (s *Service) historyStore() *history.Store { return history.NewStore(s.Ctl.DB()) }

// usageWindow reads ?days= (1..365, default 14) and ?workload= (an id
// prefix, e.g. workload/<namespace>/).
func (s *Service) usage(w http.ResponseWriter, r *http.Request, limit int) ([]history.Usage, bool) {
	days := 14
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			fail(w, 400, "days: 1-365")
			return nil, false
		}
		days = n
	}
	prefix := r.URL.Query().Get("workload")
	if len(prefix) > 300 {
		fail(w, 400, "workload: an id prefix")
		return nil, false
	}
	to := s.now().UTC().Truncate(24 * time.Hour)
	us, err := s.historyStore().Usage(r.Context(), to.AddDate(0, 0, -days), to, prefix, limit, 300)
	if err != nil {
		fail(w, 500, "internal error")
		return nil, false
	}
	return us, true
}

func (s *Service) ownerResources(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/resources/usage", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		if us, ok := s.usage(w, r, 1000); ok {
			writeJSON(w, 200, map[string]any{"usage": us})
		}
	}))
	mux.HandleFunc("GET /api/resources/collections", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		cs, err := s.historyStore().Collections(r.Context(), 60)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"days": cs})
	}))
}

func (s *Service) workerResourceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /w/resources/usage", s.worker(func(w http.ResponseWriter, r *http.Request, wc workerCtx) {
		if !s.siteRead(w, r, wc, "history.read", "history:site", "resource history") {
			return
		}
		us, ok := s.usage(w, r, 400)
		if !ok {
			return
		}
		out := us[:0]
		for _, u := range us {
			if !history.HiddenWorkload(u.Workload) {
				out = append(out, u)
			}
		}
		writeJSON(w, 200, map[string]any{"usage": out, "note": "quantiles are histogram bucket upper edges (at most 10% high); max is exact; nil facts are unavailable, not zero"})
	}))
}
