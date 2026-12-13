// SPDX-License-Identifier: Apache-2.0

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/runlevel-six/familiar/controlplane/internal/controller"
	"github.com/runlevel-six/familiar/controlplane/internal/db"
)

// The series the v3 alerts read: assignments by state and origin kind, and
// when history and the inventory last moved.
func TestWorkMetrics(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "c.db"), db.Options{Migrations: controller.Migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	for _, a := range []struct{ id, origin, state string }{
		{"r1", "responsibility:rightsizing-review", "failed"},
		{"r2", "responsibility:rightsizing-review", "completed"},
		{"c1", "", "blocked"},
		{"x1", "release:rel-1", "completed"},
	} {
		if _, err := d.W.Exec(`INSERT INTO assignments(id, origin, state, objective, project, context_class, created_ns, updated_ns, deadline_ns, budget_usd, max_attempts)
			VALUES(?,?,?,'x','p','internal-private',1,1,1,1,1)`, a.id, a.origin, a.state); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.W.Exec(`INSERT INTO history_collection VALUES('2026-12-12','workload','complete',1,1,1,'')`); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	writeWorkMetrics(&b, d.R)
	out := b.String()
	for _, want := range []string{
		`familiar_control_assignments{state="failed",origin="responsibility"} 1`,
		`familiar_control_assignments{state="completed",origin="responsibility"} 1`,
		`familiar_control_assignments{state="blocked",origin="owner"} 1`,
		`familiar_control_assignments{state="completed",origin="release"} 1`,
		`familiar_control_history_last_complete_day_timestamp 1797120000`, // 2026-12-13T00:00Z
	} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %s:\n%s", want, out)
		}
	}
}
