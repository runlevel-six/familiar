// SPDX-License-Identifier: Apache-2.0

package history

import (
	"context"
	"database/sql"
	"encoding/hex"
	"strings"
	"time"
)

// Usage summarizes one workload container over a window: statistics from
// the merged daily histograms (quantiles are bucket upper edges, at most 10%
// high; the max is exact), coverage, and the latest configuration facts.
// Unavailable facts are nil, never zero (H3).
type Usage struct {
	Workload  string   `json:"workload"`
	Container string   `json:"container"`
	Revisions int      `json:"revisions"`
	Days      int      `json:"days_with_data"`
	Coverage  float64  `json:"coverage"`
	Mem       Quant    `json:"memory_working_set_bytes"`
	CPU       Quant    `json:"cpu_cores"`
	Request   *float64 `json:"memory_request_bytes"`
	Limit     *float64 `json:"memory_limit_bytes"`
	Restarts  *int     `json:"restarts"`
	OOMDays   *int     `json:"oom_days"`
	Throttled *float64 `json:"max_throttled_ratio"`
	Gaps      []string `json:"gap_days,omitempty"`
	Missing   []string `json:"uncollected_days,omitempty"`
}

type Quant struct {
	Samples uint64  `json:"samples"`
	P50     float64 `json:"p50"`
	P95     float64 `json:"p95"`
	P99     float64 `json:"p99"`
	Max     float64 `json:"max"`
}

func quant(w WindowResult) Quant {
	if w.Hist.N == 0 {
		return Quant{}
	}
	return Quant{Samples: w.Hist.N, P50: w.Hist.Quantile(0.5), P95: w.Hist.Quantile(0.95), P99: w.Hist.Quantile(0.99), Max: w.Hist.Max}
}

// Usage lists workload containers with data in [from, to), whose workload
// id starts with prefix ("" = all), at most limit.
func (s *Store) Usage(ctx context.Context, from, to time.Time, prefix string, limit int, stepSeconds int) ([]Usage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT workload, container FROM workload_daily WHERE day>=? AND day<? AND substr(workload,1,?)=?
		ORDER BY workload, container LIMIT ?`, dayKey(from), dayKey(to), len(prefix), prefix, limit)
	if err != nil {
		return nil, err
	}
	type key struct{ w, c string }
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.w, &k.c); err != nil {
			rows.Close()
			return nil, err
		}
		keys = append(keys, k)
	}
	rows.Close()
	out := []Usage{}
	for _, k := range keys {
		mem, err := s.Window(ctx, k.w, k.c, "mem_ws", "", from, to, MemV1, stepSeconds)
		if err != nil {
			return nil, err
		}
		cpu, err := s.Window(ctx, k.w, k.c, "cpu", "", from, to, CPUV1, stepSeconds)
		if err != nil {
			return nil, err
		}
		u := Usage{Workload: k.w, Container: k.c, Revisions: len(mem.Revisions), Days: mem.DaysWithData, Coverage: mem.Coverage(),
			Mem: quant(mem), CPU: quant(cpu), Gaps: mem.GapDays, Missing: mem.UncollectedDays}
		if err := s.facts(ctx, &u, from, to); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

// facts: request and limit from the latest day; restarts and OOM days
// summed and the worst throttling over the window. NULL rows stay nil.
func (s *Store) facts(ctx context.Context, u *Usage, from, to time.Time) error {
	// Request and limit as deployed now: the latest day's facts of the
	// revision seen last that day (on a rollout day both revisions have
	// rows; the old one's request is no longer deployed).
	var req, lim sql.NullFloat64
	var day sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT max(day) FROM workload_day_facts WHERE workload=? AND container=? AND day>=? AND day<?`,
		u.Workload, u.Container, dayKey(from), dayKey(to)).Scan(&day); err != nil {
		return err
	}
	if day.Valid {
		rev, err := s.lastRevision(ctx, u.Workload, u.Container, day.String)
		if err != nil {
			return err
		}
		err = s.db.QueryRowContext(ctx, `SELECT request_bytes, limit_bytes FROM workload_day_facts WHERE workload=? AND container=? AND day=?
			ORDER BY revision=? DESC, revision LIMIT 1`, u.Workload, u.Container, day.String, rev).Scan(&req, &lim)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
	}
	if req.Valid {
		u.Request = &req.Float64
	}
	if lim.Valid {
		u.Limit = &lim.Float64
	}
	var restarts, oom sql.NullInt64
	var thr sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `SELECT sum(restarts), sum(oom_kills), max(throttled_ratio) FROM workload_day_facts
		WHERE workload=? AND container=? AND day>=? AND day<?`, u.Workload, u.Container, dayKey(from), dayKey(to)).Scan(&restarts, &oom, &thr); err != nil {
		return err
	}
	if restarts.Valid {
		n := int(restarts.Int64)
		u.Restarts = &n
	}
	if oom.Valid {
		n := int(oom.Int64)
		u.OOMDays = &n
	}
	if thr.Valid {
		u.Throttled = &thr.Float64
	}
	return nil
}

// DayStatus is one day's collection record.
type DayStatus struct {
	Day      string `json:"day"`
	Kind     string `json:"kind"`
	Status   string `json:"status"`
	Finished string `json:"finished"`
	Queries  int    `json:"queries"`
	Samples  int    `json:"samples"`
	Note     string `json:"note,omitempty"`
}

// Collections lists the newest day records.
func (s *Store) Collections(ctx context.Context, limit int) ([]DayStatus, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT day, kind, status, finished_at, queries, samples, note FROM history_collection ORDER BY day DESC, kind LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DayStatus{}
	for rows.Next() {
		var d DayStatus
		var fin int64
		if err := rows.Scan(&d.Day, &d.Kind, &d.Status, &fin, &d.Queries, &d.Samples, &d.Note); err != nil {
			return nil, err
		}
		d.Finished = time.Unix(fin, 0).UTC().Format(time.RFC3339)
		out = append(out, d)
	}
	return out, rows.Err()
}

// HiddenWorkload: familiar's own namespaces aren't shown to workers.
func HiddenWorkload(id string) bool {
	_, rest, _ := strings.Cut(id, "/")
	ns, _, _ := strings.Cut(rest, "/")
	return strings.HasPrefix(ns, "familiar-")
}

// lastRevision is the revision with data at the latest step of day (from
// the memory rows' step bitmaps); "" if none.
func (s *Store) lastRevision(ctx context.Context, workload, container, day string) (string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT revision, steps_seen FROM workload_daily WHERE workload=? AND container=? AND day=? AND metric='mem_ws'`,
		workload, container, day)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	best, bestStep := "", -1
	for rows.Next() {
		var rev, steps string
		if err := rows.Scan(&rev, &steps); err != nil {
			return "", err
		}
		bm, _ := hex.DecodeString(steps)
		for i := len(bm)*8 - 1; i >= 0; i-- {
			if bm[i/8]&(1<<(i%8)) != 0 {
				if i > bestStep {
					best, bestStep = rev, i
				}
				break
			}
		}
	}
	return best, rows.Err()
}
