// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/history"
)

func TestNextWait(t *testing.T) {
	h := time.Hour
	for _, c := range []struct {
		rep  history.RunReport
		want time.Duration
	}{
		{history.RunReport{DaysCollected: 1}, 5 * time.Minute},
		{history.RunReport{DaysCollected: 1, Stopped: history.ErrBudget}, 5 * time.Minute}, // progress, budget ran out: continue
		{history.RunReport{Stopped: history.ErrBudget}, h},                                 // no progress: don't hammer Prometheus
		{history.RunReport{Deferred: "admission stale"}, time.Minute},
		{history.RunReport{}, h},
	} {
		if got := nextWait(c.rep, h); got != c.want {
			t.Errorf("%+v: %v, want %v", c.rep, got, c.want)
		}
	}
}
