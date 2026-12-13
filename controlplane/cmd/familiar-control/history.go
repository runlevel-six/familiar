// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/admission"
	"github.com/runlevel-six/familiar/controlplane/internal/audit"
	"github.com/runlevel-six/familiar/controlplane/internal/history"
)

// runHistory collects resource history (ADR-0008, M2.4) on a bounded,
// idempotent schedule: a few days per run, oldest first, from what
// Prometheus still keeps; read-only; deferred unless admission is normal or
// under pressure (the collector is light and in-process, but stale or
// degraded metrics would be recorded as if real). Retention is pruned daily.
// Evidence only (H11): nothing here reaches policy, admission or grants.
func runHistory(ctx context.Context, log *slog.Logger, au *audit.Emitter, db *sql.DB, promURL string, every, sourceRetention time.Duration, adm *admission.Admitter) {
	st := history.NewStore(db)
	c := &history.Collector{
		Store: st, Src: &history.Prom{URL: promURL, Client: &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{Proxy: nil}}},
		ResolveFrom: history.Owners, StepSeconds: 300,
		Lim: history.Limits{MaxQueriesPerRun: 60, MaxSamplesPerRun: 5_000_000, MaxSeriesPerQuery: 3000,
			QueryTimeout: 90 * time.Second, MaxDaysPerRun: 2},
		SourceRetention: sourceRetention, Now: time.Now,
		Queries: history.DefaultQueries, ClusterQueries: history.DefaultClusterQueries,
		Admit: func() (bool, string) {
			switch a := adm.Environment().Admission; a {
			case admission.Normal, admission.Pressure:
				return true, ""
			default:
				return false, "admission " + a
			}
		},
	}
	// Admission samples metrics shortly after start; until then it is stale.
	for i := 0; i < 120 && ctx.Err() == nil; i++ {
		if a := adm.Environment().Admission; a == admission.Normal || a == admission.Pressure {
			break
		}
		time.Sleep(time.Second)
	}
	lastPrune := time.Time{}
	for {
		// The backfill horizon: the first day the source still holds fully.
		c.FirstDay = time.Now().UTC().Add(-sourceRetention).Truncate(24*time.Hour).AddDate(0, 0, 1)
		rep := c.RunOnce(ctx)
		if rep.DaysCollected+rep.ClusterDays > 0 || len(rep.GapsRecorded) > 0 || rep.Stopped != nil || rep.Deferred != "" {
			reason := ""
			if rep.Stopped != nil {
				reason = rep.Stopped.Error()
			}
			au.Emit(audit.Event{Kind: "history.collected", Actor: "control-plane", Reason: reason, Outcome: fmt.Sprintf(
				"workload_days=%d cluster_days=%d gaps=%d queries=%d samples=%d deferred=%q",
				rep.DaysCollected, rep.ClusterDays, len(rep.GapsRecorded), rep.Queries, rep.Samples, rep.Deferred)})
		}
		if time.Since(lastPrune) > 24*time.Hour {
			if n, err := st.Prune(ctx, time.Now(), 365, 180); err != nil {
				log.Error("history prune", "err", err)
			} else {
				lastPrune = time.Now()
				if n > 0 {
					au.Emit(audit.Event{Kind: "history.pruned", Actor: "control-plane", Outcome: fmt.Sprintf("%d rows", n)})
				}
			}
		}
		// Backfill continues soon while days remain (a few per run), and
		// after a run that stopped on its budget; otherwise wait.
		wait := every
		switch {
		case rep.DaysCollected+rep.ClusterDays > 0 || errors.Is(rep.Stopped, history.ErrBudget):
			wait = min(every, 5*time.Minute)
		case rep.Deferred != "":
			wait = min(every, time.Minute)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
