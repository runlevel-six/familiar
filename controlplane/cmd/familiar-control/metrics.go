// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"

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
	if f.AllocatableBytes > 0 {
		fmt.Fprintf(w, "# TYPE familiar_control_node_memory_requested_ratio gauge\nfamiliar_control_node_memory_requested_ratio %g\n", f.RequestedFrac())
		fmt.Fprintf(w, "# TYPE familiar_control_node_memory_used_ratio gauge\nfamiliar_control_node_memory_used_ratio %g\n", f.UsedFrac)
	}
}
