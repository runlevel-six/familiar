// SPDX-License-Identifier: Apache-2.0

package history

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"
	"net/url"
	"os"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
)

// RecollectCluster is the control plane's migration 11: the cluster request
// sum counted finished pods (up to twice the scheduler's figure), so the
// cluster aggregates are dropped and collected again with the corrected
// query, as far back as the source still keeps (older days become gaps).
const RecollectCluster = `DELETE FROM cluster_15m;
DELETE FROM history_collection WHERE kind='cluster';`

// Schema is the resource history (ADR-0008): the control plane's migration 9.
const Schema = `
-- One row per day, stable workload, container, revision and metric.
CREATE TABLE IF NOT EXISTS workload_daily(
  day TEXT NOT NULL,            -- UTC date
  workload TEXT NOT NULL,       -- stable id, e.g. deploy:ns/name (never a pod name)
  container TEXT NOT NULL,      -- container name, or "(pod)" for VM pods
  revision TEXT NOT NULL,       -- pod-template / controller revision
  metric TEXT NOT NULL,         -- mem_ws | mem_rss | cpu
  hist TEXT NOT NULL,           -- versioned histogram (JSON)
  n INTEGER NOT NULL,
  max REAL NOT NULL,
  steps_seen TEXT NOT NULL,     -- bitmap of 5-minute steps with data (hex)
  step_seconds INTEGER NOT NULL,
  collected_at INTEGER NOT NULL,
  query TEXT NOT NULL,          -- provenance
  PRIMARY KEY(day, workload, container, revision, metric));
CREATE INDEX IF NOT EXISTS wd_workload ON workload_daily(workload, container, metric, day);
-- Facts per day: config and events. NULL = metric unavailable (never zero).
CREATE TABLE IF NOT EXISTS workload_day_facts(
  day TEXT NOT NULL, workload TEXT NOT NULL, container TEXT NOT NULL, revision TEXT NOT NULL,
  request_bytes REAL, limit_bytes REAL, restarts INTEGER, oom_kills INTEGER, throttled_ratio REAL,
  PRIMARY KEY(day, workload, container, revision));
-- 15-minute cluster aggregates (max and representative value per interval).
CREATE TABLE IF NOT EXISTS cluster_15m(
  ts INTEGER NOT NULL, metric TEXT NOT NULL, max REAL NOT NULL, avg REAL NOT NULL,
  PRIMARY KEY(ts, metric));
-- Collection bookkeeping: idempotency, gaps, provenance and cost.
CREATE TABLE IF NOT EXISTS history_collection(
  day TEXT NOT NULL, kind TEXT NOT NULL,     -- workload | cluster
  status TEXT NOT NULL,                      -- complete | gap (irrecoverable)
  finished_at INTEGER NOT NULL, queries INTEGER NOT NULL, samples INTEGER NOT NULL, note TEXT NOT NULL,
  PRIMARY KEY(day, kind));
-- Right-sizing outcomes (OD-9 requirement 11).
CREATE TABLE IF NOT EXISTS rightsizing_outcomes(
  proposal_id TEXT PRIMARY KEY, workload TEXT NOT NULL, container TEXT NOT NULL,
  proposed_bytes REAL NOT NULL, decision TEXT NOT NULL,     -- accepted | modified | rejected
  applied_bytes REAL, decided_at INTEGER NOT NULL, applied_at INTEGER,
  healthy_after INTEGER, note TEXT NOT NULL DEFAULT '');
`

type Store struct{ db *sql.DB }

// NewStore uses the control plane's database, whose migration 9 holds Schema.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Open is a standalone store with ADR-0004's settings (tests and tools).
func Open(path string) (*Store, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	q := url.Values{}
	for _, p := range []string{"auto_vacuum(incremental)", "journal_mode(wal)", "synchronous(full)", "busy_timeout(5000)", "foreign_keys(on)", "temp_store(memory)"} {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite3", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(Schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func dayKey(t time.Time) string { return t.UTC().Format("2006-01-02") }

func dayStart(day string) time.Time {
	t, _ := time.Parse("2006-01-02", day)
	return t
}

// Steps is a day's bitmap of observed steps.
type Steps []byte

func NewSteps(n int) Steps { return make(Steps, (n+7)/8) }
func (b Steps) Set(i int)  { b[i/8] |= 1 << (i % 8) }
func (b Steps) Or(o Steps) {
	for i := range b {
		if i < len(o) {
			b[i] |= o[i]
		}
	}
}
func (b Steps) Count() (n int) {
	for _, x := range b {
		n += bits.OnesCount8(x)
	}
	return
}

// DayRow is one workload-container-revision-metric day.
type DayRow struct {
	Day, Workload, Container, Revision, Metric string
	Hist                                       *Hist
	Steps                                      Steps
	StepSeconds                                int
	Query                                      string
}

type DayFacts struct {
	Workload, Container, Revision string
	RequestBytes, LimitBytes      *float64
	Restarts, OOMKills            *int
	ThrottledRatio                *float64
}

type ClusterPoint struct {
	TS       time.Time
	Metric   string
	Max, Avg float64
}

// WriteDay replaces a day's workload rows and facts atomically and marks the
// day complete: collecting the same day again yields the same state.
func (s *Store) WriteDay(ctx context.Context, day string, rows []DayRow, facts []DayFacts, queries, samples int, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM workload_daily WHERE day=?`, `DELETE FROM workload_day_facts WHERE day=?`} {
		if _, err := tx.ExecContext(ctx, q, day); err != nil {
			return err
		}
	}
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO workload_daily VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			day, r.Workload, r.Container, r.Revision, r.Metric, r.Hist.Encode(), r.Hist.N, r.Hist.Max,
			hex.EncodeToString(r.Steps), r.StepSeconds, now.Unix(), r.Query); err != nil {
			return err
		}
	}
	for _, f := range facts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO workload_day_facts VALUES(?,?,?,?,?,?,?,?,?)`,
			day, f.Workload, f.Container, f.Revision, f.RequestBytes, f.LimitBytes, f.Restarts, f.OOMKills, f.ThrottledRatio); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO history_collection VALUES(?, 'workload', 'complete', ?, ?, ?, '')`, day, now.Unix(), queries, samples); err != nil {
		return err
	}
	return tx.Commit()
}

// WriteCluster upserts a day's 15-minute points and marks it complete.
func (s *Store) WriteCluster(ctx context.Context, day string, pts []ClusterPoint, queries, samples int, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range pts {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO cluster_15m VALUES(?,?,?,?)`, p.TS.Unix(), p.Metric, p.Max, p.Avg); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO history_collection VALUES(?, 'cluster', 'complete', ?, ?, ?, '')`, day, now.Unix(), queries, samples); err != nil {
		return err
	}
	return tx.Commit()
}

// MarkGap records a day whose source data is gone: an explicit, permanent gap.
func (s *Store) MarkGap(ctx context.Context, day, kind, note string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO history_collection VALUES(?,?,'gap',?,0,0,?) ON CONFLICT(day,kind) DO NOTHING`, day, kind, now.Unix(), note)
	return err
}

func (s *Store) Status(ctx context.Context, day, kind string) (string, error) {
	var st string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM history_collection WHERE day=? AND kind=?`, day, kind).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return st, err
}

// Prune applies retention: daily rows and facts after workloadDays, cluster
// points after clusterDays. Bookkeeping rows go with their data.
func (s *Store) Prune(ctx context.Context, now time.Time, workloadDays, clusterDays int) (int64, error) {
	var total int64
	wcut := dayKey(now.AddDate(0, 0, -workloadDays))
	for _, q := range []string{`DELETE FROM workload_daily WHERE day<?`, `DELETE FROM workload_day_facts WHERE day<?`, `DELETE FROM history_collection WHERE kind='workload' AND day<?`} {
		r, err := s.db.ExecContext(ctx, q, wcut)
		if err != nil {
			return total, err
		}
		n, _ := r.RowsAffected()
		total += n
	}
	ccut := now.AddDate(0, 0, -clusterDays)
	for _, q := range []struct {
		sql string
		arg any
	}{{`DELETE FROM cluster_15m WHERE ts<?`, ccut.Unix()}, {`DELETE FROM history_collection WHERE kind='cluster' AND day<?`, dayKey(ccut)}} {
		r, err := s.db.ExecContext(ctx, q.sql, q.arg)
		if err != nil {
			return total, err
		}
		n, _ := r.RowsAffected()
		total += n
	}
	_, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum`)
	return total, err
}

// Window merges a workload-container's daily histograms over [from, to)
// days. revision "" = all revisions. Coverage is the union of observed steps
// over the expected steps of the days in range; days without any collection
// are reported, not treated as zero usage.
type WindowResult struct {
	Hist                     *Hist
	Days, DaysWithData       int
	StepsSeen, StepsExpected int
	Revisions                []string
	GapDays, UncollectedDays []string
	FirstDay, LastDay        string
}

func (r WindowResult) Coverage() float64 {
	if r.StepsExpected == 0 {
		return 0
	}
	return float64(r.StepsSeen) / float64(r.StepsExpected)
}

func (s *Store) Window(ctx context.Context, workload, container, metric, revision string, from, to time.Time, b Bounds, stepSeconds int) (WindowResult, error) {
	res := WindowResult{Hist: New(b)}
	perDay := 86400 / stepSeconds
	seenRev := map[string]bool{}
	for d := from.UTC().Truncate(24 * time.Hour); d.Before(to); d = d.AddDate(0, 0, 1) {
		day := dayKey(d)
		res.Days++
		res.StepsExpected += perDay
		st, err := s.Status(ctx, day, "workload")
		if err != nil {
			return res, err
		}
		switch st {
		case "gap":
			res.GapDays = append(res.GapDays, day)
			continue
		case "":
			res.UncollectedDays = append(res.UncollectedDays, day)
			continue
		}
		q := `SELECT revision, hist, steps_seen FROM workload_daily WHERE day=? AND workload=? AND container=? AND metric=?`
		args := []any{day, workload, container, metric}
		if revision != "" {
			q += ` AND revision=?`
			args = append(args, revision)
		}
		rows, err := s.db.QueryContext(ctx, q, args...)
		if err != nil {
			return res, err
		}
		day0 := NewSteps(perDay)
		any := false
		for rows.Next() {
			var rev, hs, steps string
			if err := rows.Scan(&rev, &hs, &steps); err != nil {
				rows.Close()
				return res, err
			}
			h, err := Decode(hs)
			if err != nil {
				rows.Close()
				return res, err
			}
			if err := res.Hist.Merge(h); err != nil {
				rows.Close()
				return res, err
			}
			bm, _ := hex.DecodeString(steps)
			day0.Or(bm)
			seenRev[rev] = true
			any = true
		}
		rows.Close()
		if any {
			res.DaysWithData++
			res.StepsSeen += day0.Count()
			if res.FirstDay == "" {
				res.FirstDay = day
			}
			res.LastDay = day
		}
	}
	for r := range seenRev {
		res.Revisions = append(res.Revisions, r)
	}
	return res, nil
}

// CurrentRevision is the revision seen on the latest day with data.
func (s *Store) CurrentRevision(ctx context.Context, workload, container string) (rev, since string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT revision, min(day) FROM workload_daily WHERE workload=? AND container=? AND revision=
		(SELECT revision FROM workload_daily WHERE workload=? AND container=? ORDER BY day DESC, revision LIMIT 1)`,
		workload, container, workload, container).Scan(&rev, &since)
	return rev, since, err
}

// RecordOutcome stores what happened to a proposal (OD-9 requirement 11).
func (s *Store) RecordOutcome(ctx context.Context, id, workload, container string, proposed float64, decision string, applied *float64, now time.Time) error {
	switch decision {
	case "accepted", "modified", "rejected":
	default:
		return fmt.Errorf("unknown decision %q", decision)
	}
	var appliedAt any
	if applied != nil {
		appliedAt = now.Unix()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO rightsizing_outcomes(proposal_id,workload,container,proposed_bytes,decision,applied_bytes,decided_at,applied_at)
		VALUES(?,?,?,?,?,?,?,?)`, id, workload, container, proposed, decision, applied, now.Unix(), appliedAt)
	return err
}
