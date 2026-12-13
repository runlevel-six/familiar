// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/admission"
	"github.com/runlevel-six/familiar/controlplane/internal/db"
)

// unknownSource is admission without a node: facts are never available, so
// heavy work stays deferred (fail closed).
type unknownSource struct{}

func (unknownSource) Read(context.Context) (admission.Facts, error) {
	return admission.Facts{}, errors.New("admission disabled: no -node")
}

// rssBytes reads the resident set from /proc (Linux); 0 elsewhere.
func rssBytes() int64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "VmRSS:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return kb << 10
		}
	}
	return 0
}

// writeMetrics: the control plane's own footprint (OD-10 envelope) and the
// admission state, in Prometheus text format.
func writeMetrics(w io.Writer, adm *admission.Admitter, d *db.DB) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	st, _, f := adm.State()
	fmt.Fprintf(w, "# TYPE familiar_control_rss_bytes gauge\nfamiliar_control_rss_bytes %d\n", rssBytes())
	fmt.Fprintf(w, "# TYPE familiar_control_go_sys_bytes gauge\nfamiliar_control_go_sys_bytes %d\n", ms.Sys)
	fmt.Fprintf(w, "# TYPE familiar_control_go_heap_inuse_bytes gauge\nfamiliar_control_go_heap_inuse_bytes %d\n", ms.HeapInuse)
	fmt.Fprintf(w, "# TYPE familiar_control_goroutines gauge\nfamiliar_control_goroutines %d\n", runtime.NumGoroutine())
	if s, err := d.Stats(); err == nil {
		fmt.Fprintf(w, "# TYPE familiar_control_db_bytes gauge\nfamiliar_control_db_bytes %d\n", s.DBBytes)
		fmt.Fprintf(w, "# TYPE familiar_control_db_wal_bytes gauge\nfamiliar_control_db_wal_bytes %d\n", s.WALBytes)
	}
	fmt.Fprintf(w, "# TYPE familiar_control_admission_state gauge\n")
	for _, s := range []string{admission.Normal, admission.Pressure, admission.Degraded, admission.Stale} {
		v := 0
		if s == st {
			v = 1
		}
		fmt.Fprintf(w, "familiar_control_admission_state{state=%q} %d\n", s, v)
	}
	writeWorkMetrics(w, d.R)
	if f.AllocatableBytes > 0 {
		fmt.Fprintf(w, "# TYPE familiar_control_node_memory_requested_ratio gauge\nfamiliar_control_node_memory_requested_ratio %g\n", f.RequestedFrac())
		fmt.Fprintf(w, "# TYPE familiar_control_node_memory_used_ratio gauge\nfamiliar_control_node_memory_used_ratio %g\n", f.UsedFrac)
	}
}

// writeWorkMetrics: what the alerts on v3's own work need (2026-12-13):
// assignments by state and origin kind (a scheduled run that failed shows
// as familiar_control_assignments{origin="responsibility",state="failed"}
// rising), and when resource history and the inventory last moved. Read
// connections only; a query that fails leaves its series out.
func writeWorkMetrics(w io.Writer, r *sql.DB) {
	rows, err := r.Query(`SELECT state, CASE WHEN origin LIKE 'responsibility:%' THEN 'responsibility'
		WHEN origin LIKE 'release:%' THEN 'release' ELSE 'owner' END AS kind, count(*) FROM assignments GROUP BY 1, 2 ORDER BY 1, 2`)
	if err == nil {
		fmt.Fprintf(w, "# TYPE familiar_control_assignments gauge\n")
		for rows.Next() {
			var state, kind string
			var n int64
			if rows.Scan(&state, &kind, &n) == nil {
				fmt.Fprintf(w, "familiar_control_assignments{state=%q,origin=%q} %d\n", state, kind, n)
			}
		}
		rows.Close()
	}
	var day sql.NullString
	if r.QueryRow(`SELECT max(day) FROM history_collection WHERE kind='workload' AND status='complete'`).Scan(&day) == nil && day.Valid {
		if t, err := time.Parse("2006-01-02", day.String); err == nil {
			// The end of the newest complete day.
			fmt.Fprintf(w, "# TYPE familiar_control_history_last_complete_day_timestamp gauge\nfamiliar_control_history_last_complete_day_timestamp %d\n", t.AddDate(0, 0, 1).Unix())
		}
	}
	var started sql.NullInt64
	if r.QueryRow(`SELECT max(started_ns) FROM inventory_collections`).Scan(&started) == nil && started.Valid {
		fmt.Fprintf(w, "# TYPE familiar_control_inventory_last_collection_timestamp gauge\nfamiliar_control_inventory_last_collection_timestamp %d\n", started.Int64/1e9)
	}
}
