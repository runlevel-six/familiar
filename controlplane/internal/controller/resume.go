package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ADR-0022 §4: whenever the owner's work stops part-way (a lost run, its
// work time, a fault), Familiar records where it stopped. The next run reads
// it with the build's record: what was saved, what was cut off, and why, so
// it reruns what didn't finish instead of guessing. Facts only, written by
// the control plane; an orderly stop (a step or spend limit) already carries
// the run's own report.

// resumeNote appends the note to the assignment's history as evidence
// ({"resume": true, "text": …}). It never stops what it records: a history
// that is full or refuses the entry goes without it.
func (c *Controller) resumeNote(ctx context.Context, tx *sql.Tx, id string, fence int64, stopped, next string) error {
	now := c.Now()
	var b strings.Builder
	b.WriteString("Where the last run stopped (Familiar's note, from its records):\n")
	if fence > 0 {
		var started, saved int64
		if err := tx.QueryRowContext(ctx, `SELECT e.started_ns, COALESCE((SELECT max(h.created_ns) FROM history h WHERE h.assignment_id=e.assignment_id AND h.source=?),0)
			FROM executions e WHERE e.fence=?`, fmt.Sprintf("execution:%d", fence), fence).Scan(&started, &saved); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if started > 0 {
			fmt.Fprintf(&b, "- The run that started at %s stopped at %s: %s.\n", hhmm(started), hhmm(now.UnixNano()), stopped)
		} else {
			fmt.Fprintf(&b, "- It stopped at %s: %s.\n", hhmm(now.UnixNano()), stopped)
		}
		if saved > 0 {
			fmt.Fprintf(&b, "- Its record (and, for a build, its workspace) was last saved at %s, %s before it stopped. "+
				"Whatever came after that, including any command it was running, didn't finish, and its output is lost: rerun what you need.\n",
				hhmm(saved), hours(now.Sub(time.Unix(0, saved))))
		} else {
			b.WriteString("- It saved nothing during that run: nothing it did then is kept.\n")
		}
	} else {
		fmt.Fprintf(&b, "- It stopped at %s: %s.\n", hhmm(now.UnixNano()), stopped)
	}
	var branch, candidate string
	if err := tx.QueryRowContext(ctx, `SELECT branch, candidate FROM builds WHERE assignment_id=?`, id).Scan(&branch, &candidate); err == nil {
		fmt.Fprintf(&b, "- The saved workspace is on the build's branch %s", branch)
		if candidate != "" {
			fmt.Fprintf(&b, "; the last candidate offered was %s", candidate[:min(12, len(candidate))])
		}
		b.WriteString(".\n")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	fmt.Fprintf(&b, "- Next: %s.", next)
	content, _ := json.Marshal(map[string]any{"resume": true, "text": b.String()})
	_, err := c.appendTx(ctx, tx, id, "control-plane", []HistoryEntry{{Kind: "evidence", Content: content}}, DefaultHistoryLimits)
	if errors.Is(err, ErrQuota) || errors.Is(err, ErrPolicy) {
		return nil
	}
	return err
}

// openFence is an assignment's open execution, 0 if none.
func openFence(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	var f int64
	err := tx.QueryRowContext(ctx, `SELECT fence FROM executions WHERE assignment_id=? AND ended_ns=0 ORDER BY fence DESC LIMIT 1`, id).Scan(&f)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return f, err
}

func hhmm(ns int64) string { return time.Unix(0, ns).UTC().Format("15:04 UTC") }
