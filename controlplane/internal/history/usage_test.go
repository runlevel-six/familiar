// SPDX-License-Identifier: Apache-2.0

package history

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// On a rollout day both revisions have facts; the request reported is the
// one deployed at the end of the day (the revision seen last), whatever
// the revisions are called.
func TestUsageRequestFromRevisionSeenLast(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	day := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	row := func(rev string, from, to int) DayRow {
		h, steps := New(MemV1), NewSteps(288)
		for i := from; i < to; i++ {
			h.Add(100 << 20)
			steps.Set(i)
		}
		return DayRow{Day: dayKey(day), Workload: "w", Container: "c", Revision: rev, Metric: "mem_ws", Hist: h, Steps: steps, StepSeconds: 300, Query: "q"}
	}
	oldReq, newReq := float64(512<<20), float64(1<<30)
	rows := []DayRow{row("zzz-old", 0, 144), row("aaa-new", 144, 288)}
	facts := []DayFacts{{Workload: "w", Container: "c", Revision: "zzz-old", RequestBytes: &oldReq}, {Workload: "w", Container: "c", Revision: "aaa-new", RequestBytes: &newReq}}
	if err := st.WriteDay(context.Background(), dayKey(day), rows, facts, 1, 1, day); err != nil {
		t.Fatal(err)
	}
	us, err := st.Usage(context.Background(), day, day.AddDate(0, 0, 1), "", 10, 300)
	if err != nil || len(us) != 1 {
		t.Fatal(us, err)
	}
	if us[0].Request == nil || *us[0].Request != newReq {
		t.Fatalf("request %v, want the new revision's %v", us[0].Request, newReq)
	}
}
