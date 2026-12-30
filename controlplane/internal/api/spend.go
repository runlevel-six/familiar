// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"time"
)

// What GIDEON has spent this month, and what builds have cost (owner,
// 2026-12-30): before this, the first sign of a budget running out was the
// provider refusing a call. It informs; the gateway's caps and each
// assignment's limit are what stop spending.

// monthStart is when the current budget month began: day `day` (1-28) of the
// month, UTC, to match a provider's billing cycle.
func monthStart(now time.Time, day int) time.Time {
	now = now.UTC()
	day = min(max(day, 1), 28)
	t := time.Date(now.Year(), now.Month(), day, 0, 0, 0, 0, time.UTC)
	if t.After(now) {
		t = t.AddDate(0, -1, 0)
	}
	return t
}

func (s *Service) spendRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/spend", s.owner(func(w http.ResponseWriter, r *http.Request, _ string) {
		from := monthStart(s.now(), s.MonthDay)
		usd, err := s.Ctl.SpentSince(r.Context(), from)
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		costs, err := s.Ctl.BuildCosts(r.Context())
		if err != nil {
			fail(w, 500, "internal error")
			return
		}
		writeJSON(w, 200, map[string]any{"from": from.Format(time.RFC3339), "resets": from.AddDate(0, 1, 0).Format(time.RFC3339),
			"spent_usd": usd, "budget_usd": s.MonthlyUSD, "builds": costs})
	}))
}
