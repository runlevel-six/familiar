// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/runlevel-six/familiar/controlplane/internal/db"
	"regexp"
	"strings"
	"time"
)

var (
	ErrNotFound    = errors.New("not found")
	ErrTransition  = errors.New("transition not allowed")
	ErrConflict    = errors.New("conflict")
	ErrFenced      = errors.New("fenced: execution is no longer current")
	ErrBudget      = errors.New("budget exceeded")
	ErrRateLimited = errors.New("rate limited")
	ErrBusy        = errors.New("a run of this origin is still live")
	ErrPolicy      = errors.New("rejected by data policy")
)

type Config struct {
	MaxHeavyRunning  int           // concurrent heavy assignments (admitted/running/verifying)
	LeaseTTL         time.Duration // worker lease; renewed by Heartbeat
	OriginWindow     time.Duration // per-origin rate window for triggered work
	OriginLimit      int           // assignments per origin per window
	RetryBase        time.Duration // backoff base (doubles per attempt)
	RetryMax         time.Duration // backoff cap
	MaxStartFailures int           // sandbox start failures before the assignment fails
	// ApprovalLifetime (ADR-0022 §2): how long the owner's last approval or
	// message keeps their builds and conversations alive. Each owner action
	// on one extends its deadline to at least now plus this; when it lapses,
	// the work expires (cancelled, "expired"), it doesn't fail. 0: off.
	ApprovalLifetime time.Duration
	// BuildWorkTime (ADR-0022 §2): a build's work time, counted only while
	// it holds compute. Reaching it suspends the build until the owner gives
	// it more time or ends it. 0: no limit.
	BuildWorkTime time.Duration
	// ReplyPause: how long after the owner's message a conversation's turn
	// starts, so several quick messages are read together (2026-12-20).
	ReplyPause time.Duration
	// ParkTime: how long a run of scheduled work that stopped for the owner
	// (its spend limit, the provider's limit) waits for them, by its origin.
	// Its deadline moves out to at least that when it stops, so a review
	// paused after a minute isn't failed two hours later. nil or
	// 0: the run's own deadline stands.
	ParkTime func(origin string) time.Duration
	// Effects is the trusted per-kind effect policy; unknown kinds are refused.
	Effects map[string]EffectPolicy
}

type Controller struct {
	db    *sql.DB
	owned *db.DB
	// Witness receives the journal high-water before each write commits
	// (restore safety); nil only in tests and tools.
	Witness Witness
	cfg     Config
	Now     func() time.Time
	// Crash, if set, is called at named points so tests can kill the
	// process exactly there.
	Crash func(point string)
	// Revalidate is the trusted policy check run before every attempt of an
	// effect: current policy, revocations, grant, exact effect, digest,
	// preconditions, admission, budget. An error stops the operation.
	Revalidate func(ctx context.Context, op Op) error
	// Audit receives effect and recovery decisions for the independent sink.
	Audit func(AuditEvent)
}

// Open opens a database at path with only the controller's schema (tests and
// tools; the control plane uses New on its own database).
func Open(path string, cfg Config) (*Controller, error) {
	d, err := db.Open(path, db.Options{Migrations: Migrations})
	if err != nil {
		return nil, err
	}
	c := New(d, cfg)
	c.owned = d
	return c, nil
}

func defaults(cfg Config) Config {
	if cfg.MaxHeavyRunning == 0 {
		cfg.MaxHeavyRunning = 1 // design §6.1: one heavy background execution initially
	}
	if cfg.LeaseTTL == 0 {
		cfg.LeaseTTL = 2 * time.Minute
	}
	if cfg.OriginWindow == 0 {
		cfg.OriginWindow = time.Hour
	}
	if cfg.OriginLimit == 0 {
		cfg.OriginLimit = 10
	}
	if cfg.RetryBase == 0 {
		cfg.RetryBase = 10 * time.Second
	}
	if cfg.RetryMax == 0 {
		cfg.RetryMax = 10 * time.Minute
	}
	if cfg.MaxStartFailures == 0 {
		cfg.MaxStartFailures = 3
	}
	if cfg.Effects == nil {
		cfg.Effects = map[string]EffectPolicy{}
	}
	return cfg
}

// New uses an open control plane database (whose migrations include Schema).
func New(d *db.DB, cfg Config) *Controller {
	cfg = defaults(cfg)
	return &Controller{db: d.W, cfg: cfg, Now: time.Now}
}

// Close closes the database if Open opened it.
func (c *Controller) Close() error {
	if c.owned != nil {
		return c.owned.Close()
	}
	return nil
}

func (c *Controller) crash(p string) {
	if c.Crash != nil {
		c.Crash(p)
	}
}

func (c *Controller) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		tx.Rollback()
		return err
	}
	if err := c.bumpJournal(ctx, tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// rtx is a transaction for reads: it doesn't move the journal.
func (c *Controller) rtx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return f(tx)
}

// move transitions an assignment if the edge is allowed, recording an event.
func (c *Controller) move(ctx context.Context, tx *sql.Tx, id string, to State, reason string, set string, args ...any) error {
	var from State
	var v int64
	if err := tx.QueryRowContext(ctx, `SELECT state, version FROM assignments WHERE id=?`, id).Scan(&from, &v); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if !allowed(from, to) {
		return fmt.Errorf("%w: %s -> %s", ErrTransition, from, to)
	}
	now := c.Now().UnixNano()
	q := `UPDATE assignments SET state=?, version=version+1, reason=?, updated_ns=?`
	a := []any{to, reason, now}
	// Work time (ADR-0022 §2) counts only while the work holds compute.
	switch {
	case working(from) && !working(to):
		// Work running since before migration 26 has no start: it isn't charged.
		q += `, work_used_ns=work_used_ns+CASE WHEN active_since_ns>0 THEN max(0, ?-active_since_ns) ELSE 0 END, active_since_ns=0`
		a = append(a, now)
	case !working(from) && working(to):
		q += `, active_since_ns=?`
		a = append(a, now)
	}
	if (to == Suspended || to == Blocked) && c.cfg.ParkTime != nil {
		var origin string
		if err := tx.QueryRowContext(ctx, `SELECT origin FROM assignments WHERE id=?`, id).Scan(&origin); err != nil {
			return err
		}
		if d := c.cfg.ParkTime(origin); d > 0 {
			q += `, deadline_ns=max(deadline_ns, ?)`
			a = append(a, c.Now().Add(d).UnixNano())
		}
	}
	if set != "" {
		q += ", " + set
		a = append(a, args...)
	}
	q += ` WHERE id=? AND version=?`
	a = append(a, id, v)
	res, err := tx.ExecContext(ctx, q, a...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(assignment_id,from_state,to_state,reason,at_ns) VALUES(?,?,?,?,?)`,
		id, from, to, reason, now); err != nil {
		return err
	}
	if to.Terminal() {
		// Terminal: no further authority. Unused approvals end; effects not
		// in flight are cancelled (requested retries were proven not applied
		// or never attempted). Dispatched/uncertain effects stay for
		// reconciliation, which continues after the assignment ends.
		if _, err := tx.ExecContext(ctx, `UPDATE approvals SET status='cancelled' WHERE assignment_id=? AND status IN ('pending','approved')`, id); err != nil {
			return err
		}
		// Research it asked for has nowhere to go: withdrawn (owner decision
		// 2026-12-13; the status set predates it, so "expired" with the reason).
		if _, err := tx.ExecContext(ctx, `UPDATE releases SET status='expired', decided_by=? WHERE origin_assignment=? AND status='pending'`,
			"withdrawn: the run that asked ended ("+string(to)+")", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE operations SET status='cancelled' WHERE assignment_id=? AND status IN ('requested','abandoned')`, id); err != nil {
			return err
		}
		return c.settleWithParent(ctx, tx, id)
	}
	return nil
}

// working reports whether an assignment in state s holds compute, so its
// work time runs (ADR-0022 §2).
func working(s State) bool { return s == Admitted || s == Running }

// ownerWork: the owner's builds and conversations. Familiar's faults make
// them wait for the owner (ADR-0022 §3), and their deadline is the approval's
// lifetime (§2). Scheduled and triggered work fails, and keeps its
// wall-clock deadline.
func (c *Controller) ownerWork(origin, responsibility string, build bool) bool {
	return strings.HasPrefix(origin, "owner:") && (build || responsibility == "conversation")
}

// lifetimeWork: the owner's work whose deadline is the approval's lifetime
// (only when the lifetime is set).
func (c *Controller) lifetimeWork(origin, responsibility string, build bool) bool {
	return c.cfg.ApprovalLifetime > 0 && c.ownerWork(origin, responsibility, build)
}

// touch extends an owner's build or conversation's deadline to at least the
// approval's lifetime from now: the owner acted on it (ADR-0022 §2).
func (c *Controller) touch(ctx context.Context, tx *sql.Tx, id string) error {
	if c.cfg.ApprovalLifetime <= 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE assignments SET deadline_ns=max(deadline_ns, ?)
		WHERE id=? AND origin LIKE 'owner:%' AND state NOT IN ('completed','failed','cancelled')
		AND (responsibility='conversation' OR EXISTS(SELECT 1 FROM builds WHERE builds.assignment_id=assignments.id))`,
		c.Now().Add(c.cfg.ApprovalLifetime).UnixNano(), id)
	return err
}

// WorkTimeSuspension starts the reason of a build suspended at its work time;
// giving it more time resumes it (ADR-0022 §2).
const WorkTimeSuspension = "work time: "

// RaiseWorkTime sets an assignment's work-time limit to d (never lowers it;
// at most max). A build suspended at its work time goes back to the queue in
// the same step if no effects are unresolved and budget remains. It is an
// owner action, so the approval's lifetime starts again.
func (c *Controller) RaiseWorkTime(ctx context.Context, id string, d, maxD time.Duration) (resumed bool, err error) {
	if d <= 0 || d > maxD {
		return false, fmt.Errorf("%w: work time must be in (0, %s]", ErrPolicy, maxD)
	}
	err = c.tx(ctx, func(tx *sql.Tx) error {
		var state, reason string
		var limit, open int64
		var budget, spent, children float64
		err := tx.QueryRowContext(ctx, `SELECT state, reason, work_limit_ns, budget_usd, spent_usd, children_reserved_usd,
			(SELECT count(*) FROM operations WHERE assignment_id=? AND status IN ('needs_owner','conflict','dispatched','uncertain'))
			FROM assignments WHERE id=?`, id, id).Scan(&state, &reason, &limit, &budget, &spent, &children, &open)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case State(state).Terminal():
			return fmt.Errorf("%w: assignment is %s", ErrTransition, state)
		case limit == 0:
			return fmt.Errorf("%w: this work has no work-time limit", ErrConflict)
		case int64(d) <= limit:
			return fmt.Errorf("%w: the work time is already %s; it can only be raised", ErrConflict, time.Duration(limit))
		}
		if _, err := tx.ExecContext(ctx, `UPDATE assignments SET work_limit_ns=? WHERE id=?`, int64(d), id); err != nil {
			return err
		}
		if err := c.touch(ctx, tx, id); err != nil {
			return err
		}
		if State(state) == Suspended && strings.HasPrefix(reason, WorkTimeSuspension) && spent+children < budget && open == 0 {
			resumed = true
			return c.move(ctx, tx, id, Queued, "work time raised to "+hours(d), "")
		}
		return nil
	})
	return resumed, err
}

// ExpiredReason starts the reason of the owner's work closed because the
// approval's lifetime lapsed (ADR-0022 §2): cancelled, not failed.
const ExpiredReason = "expired: "

// hours renders a duration for the owner: "30 days", "9h", "1h30m", "45m".
func hours(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case m == 0 && h >= 48 && h%24 == 0:
		return fmt.Sprintf("%d days", h/24)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	case h == 0:
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%02dm", h, m)
}

// --- submission, triggers, budgets ---

type Spec struct {
	ID             string
	ParentID       string
	Origin         string
	DedupeKey      string
	Priority       int
	Light          bool   // no sandbox: not limited by MaxHeavyRunning
	Objective      string // owner-written text (bounded); workers never set it
	Project        string // policy project (grants are resolved for it)
	Responsibility string
	ContextClass   string // owner-set data class floor (design §4.1)
	Scope          Scope  // owner-set task scope (ADR-0002 assignment layer)
	MaxAttempts    int
	Deadline       time.Duration
	BudgetUSD      float64
	Model          string // owner's model choice ("" = the worker's default); policy and the gateway still decide
	// Exclusive: Trigger creates nothing while another assignment of the
	// same origin is live (ErrBusy); checked in the creating transaction.
	Exclusive bool
	// Evidence: entries Trigger appends in the creating transaction (an
	// alert's details, M4.1), so the first execution always sees them.
	// Evidence is data for the model, never instructions.
	Evidence []HistoryEntry
	// Build makes this a build assignment (M3.1): its repository, base,
	// success criteria and verification commands, all owner-set.
	Build *BuildSpec
}

func (c *Controller) Submit(ctx context.Context, s Spec) error {
	return c.tx(ctx, func(tx *sql.Tx) error { return c.submit(ctx, tx, s) })
}

func (c *Controller) submit(ctx context.Context, tx *sql.Tx, s Spec) error {
	if s.ID == "" || s.Origin == "" || s.MaxAttempts < 1 || s.MaxAttempts > 10 || s.Deadline <= 0 || s.BudgetUSD <= 0 {
		return fmt.Errorf("%w: invalid spec", ErrPolicy)
	}
	now := c.Now()
	var parent any
	if s.ParentID != "" {
		// A child can't get more budget than the parent has left; the
		// reservation happens in the same transaction (no double spend).
		var st State
		var budget, spent, reserved float64
		err := tx.QueryRowContext(ctx, `SELECT state,budget_usd,spent_usd,children_reserved_usd FROM assignments WHERE id=?`, s.ParentID).
			Scan(&st, &budget, &spent, &reserved)
		if err != nil {
			return fmt.Errorf("parent: %w", err)
		}
		if st.Terminal() {
			return fmt.Errorf("%w: parent is %s", ErrConflict, st)
		}
		if spent+reserved+s.BudgetUSD > budget+1e-9 {
			return fmt.Errorf("%w: parent has %.4f left, child asks %.4f", ErrBudget, budget-spent-reserved, s.BudgetUSD)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE assignments SET children_reserved_usd=children_reserved_usd+? WHERE id=?`, s.BudgetUSD, s.ParentID); err != nil {
			return err
		}
		parent = s.ParentID
	}
	heavy := 1
	if s.Light {
		heavy = 0
	}
	if len(s.Objective) > 8000 {
		return fmt.Errorf("%w: objective over 8000 bytes", ErrPolicy)
	}
	if !modelRe.MatchString(s.Model) {
		return fmt.Errorf("%w: model id", ErrPolicy)
	}
	deadline, workLimit := s.Deadline, time.Duration(0)
	if c.lifetimeWork(s.Origin, s.Responsibility, s.Build != nil) {
		// ADR-0022 §2: the deadline is the approval's lifetime; a build's
		// running is bounded by its work time instead.
		deadline = max(deadline, c.cfg.ApprovalLifetime)
		if s.Build != nil {
			workLimit = c.cfg.BuildWorkTime
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO assignments(id,parent_id,state,origin,objective,project,responsibility,context_class,scope,dedupe_key,priority,heavy,max_attempts,deadline_ns,budget_usd,created_ns,updated_ns,model,work_limit_ns)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, s.ID, parent, Queued, s.Origin, s.Objective, s.Project, s.Responsibility, contextClass(s.ContextClass), s.Scope.json(), s.DedupeKey, s.Priority, heavy, s.MaxAttempts,
		now.Add(deadline).UnixNano(), s.BudgetUSD, now.UnixNano(), now.UnixNano(), s.Model, int64(workLimit))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	if s.Build != nil {
		if err := c.insertBuild(ctx, tx, s.ID, *s.Build, now.UnixNano()); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO events(assignment_id,from_state,to_state,reason,at_ns) VALUES(?,?,?,?,?)`, s.ID, "", Queued, "submitted by "+s.Origin, now.UnixNano())
	return err
}

// settleWithParent returns a finished child's unspent reservation to its
// parent and charges what it spent.
func (c *Controller) settleWithParent(ctx context.Context, tx *sql.Tx, id string) error {
	var parent sql.NullString
	var budget, spent float64
	if err := tx.QueryRowContext(ctx, `SELECT parent_id,budget_usd,spent_usd FROM assignments WHERE id=?`, id).Scan(&parent, &budget, &spent); err != nil {
		return err
	}
	if !parent.Valid {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE assignments SET children_reserved_usd=children_reserved_usd-?, spent_usd=spent_usd+? WHERE id=?`, budget, spent, parent.String)
	return err
}

// Trigger turns an authenticated event (alert, schedule) into at most one
// assignment per fingerprint: duplicates while it is live are counted, not
// re-run; after it ends, a cooldown suppresses repeats; and each origin has
// a rate limit (no self-triggered loops). Event content is evidence, not
// instruction: only the fingerprint and the spec are used here.
func (c *Controller) Trigger(ctx context.Context, fingerprint string, cooldown time.Duration, s Spec) (id string, created bool, err error) {
	err = c.tx(ctx, func(tx *sql.Tx) error {
		now := c.Now().UnixNano()
		var aid string
		var cd int64
		e := tx.QueryRowContext(ctx, `SELECT assignment_id, cooldown_ns FROM triggers WHERE fingerprint=?`, fingerprint).Scan(&aid, &cd)
		if e == nil {
			var st State
			var ended int64
			if err := tx.QueryRowContext(ctx, `SELECT state, updated_ns FROM assignments WHERE id=?`, aid).Scan(&st, &ended); err != nil {
				return err
			}
			if !st.Terminal() || now < ended+cd {
				id = aid
				_, err := tx.ExecContext(ctx, `UPDATE triggers SET last_ns=?, count=count+1 WHERE fingerprint=?`, now, fingerprint)
				return err
			}
		} else if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if s.Exclusive {
			var live string
			e := tx.QueryRowContext(ctx, `SELECT id FROM assignments WHERE origin=? AND state NOT IN (?,?,?) LIMIT 1`,
				s.Origin, Completed, Failed, Cancelled).Scan(&live)
			if e == nil {
				id = live
				return ErrBusy
			} else if !errors.Is(e, sql.ErrNoRows) {
				return e
			}
		}
		var recent int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE origin=? AND created_ns>?`,
			s.Origin, now-c.cfg.OriginWindow.Nanoseconds()).Scan(&recent); err != nil {
			return err
		}
		if recent >= c.cfg.OriginLimit {
			return ErrRateLimited
		}
		s.DedupeKey = fingerprint
		if err := c.submit(ctx, tx, s); err != nil {
			return err
		}
		if len(s.Evidence) > 0 {
			if _, err := c.appendTx(ctx, tx, s.ID, "trigger", s.Evidence, HistoryLimits{MaxEntryBytes: 64 << 10, MaxBatch: 8, MaxTotalBytes: 1 << 20}); err != nil {
				return err
			}
		}
		id, created = s.ID, true
		_, err := tx.ExecContext(ctx, `INSERT INTO triggers(fingerprint,assignment_id,first_ns,last_ns,count,cooldown_ns) VALUES(?,?,?,?,1,?)
			ON CONFLICT(fingerprint) DO UPDATE SET assignment_id=excluded.assignment_id, last_ns=excluded.last_ns, count=count+1, cooldown_ns=excluded.cooldown_ns`,
			fingerprint, s.ID, now, now, cooldown.Nanoseconds())
		return err
	})
	return id, created, err
}

// ReserveSpend charges usd against the running execution's assignment, before
// the spend happens (e.g. a model call). Children's reservations count.
func (c *Controller) ReserveSpend(ctx context.Context, fence int64, usd float64) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE assignments SET spent_usd=spent_usd+?
			WHERE id=? AND spent_usd+children_reserved_usd+? <= budget_usd+1e-9`, usd, id, usd)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrBudget
		}
		return nil
	})
}

// --- scheduling ---

// AdmitFunc is the independent resource admission (design §9.1): it sees
// current trusted state, never the agent's view. defer > 0 means retry then.
type AdmitFunc func(id string, heavy bool) (admit bool, retryAfter time.Duration, reason string)

type TickReport struct {
	LeasesExpired, Retried, Failed, DeadlinesHit, WorkTimeHit, Watchdog, Woken, ApprovalsExpired, Admitted, Deferred int
	Kill                                                                                                             []string // holders whose sandboxes must be terminated
}

// Tick runs one scheduler pass. Each step is its own transaction, so a crash
// between steps leaves consistent state and the next Tick redoes the work.
func (c *Controller) Tick(ctx context.Context, admit AdmitFunc) (TickReport, error) {
	var r TickReport
	now := c.Now().UnixNano()

	// 1. Lost workers: a running/verifying assignment whose lease expired.
	err := c.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT e.fence, e.assignment_id, e.holder, a.failures, a.max_attempts FROM executions e
			JOIN assignments a ON a.id=e.assignment_id WHERE e.ended_ns=0 AND e.lease_expires_ns<=? AND a.state IN ('running','verifying')`, now)
		if err != nil {
			return err
		}
		type lost struct {
			fence            int64
			id, holder       string
			failed, maxTries int // lost executions so far, and the bound
		}
		var ls []lost
		for rows.Next() {
			var l lost
			if err := rows.Scan(&l.fence, &l.id, &l.holder, &l.failed, &l.maxTries); err != nil {
				rows.Close()
				return err
			}
			ls = append(ls, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, l := range ls {
			if err := c.endExecution(ctx, tx, l.fence, "lease_expired"); err != nil {
				return err
			}
			r.LeasesExpired++
			r.Kill = append(r.Kill, l.holder)
			// max_attempts bounds executions that were lost, not the
			// turns of a conversation (each a normal execution).
			if err := c.leaseLost(ctx, tx, l.fence, l.id, l.failed, l.maxTries, &r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return r, err
	}
	c.crash("tick.after-leases")

	// 2. Deadlines, 3. timers, 4. approval expiry, 5. cooldown starts.
	err = c.tx(ctx, func(tx *sql.Tx) error {
		ids, err := c.ids(ctx, tx, `SELECT id FROM assignments WHERE state NOT IN ('completed','failed','cancelled') AND deadline_ns<=?`, now)
		if err != nil {
			return err
		}
		for _, id := range ids {
			holders, err := c.closeOpen(ctx, tx, id, "deadline")
			if err != nil {
				return err
			}
			r.Kill = append(r.Kill, holders...)
			if err := c.cancelOps(ctx, tx, id); err != nil {
				return err
			}
			// ADR-0022 §2: the owner's builds and conversations expire when
			// the approval's lifetime lapses; that isn't a failure.
			var origin, resp, state, reason string
			var build bool
			if err := tx.QueryRowContext(ctx, `SELECT origin, responsibility, state, reason, EXISTS(SELECT 1 FROM builds WHERE assignment_id=?) FROM assignments WHERE id=?`, id, id).
				Scan(&origin, &resp, &state, &reason, &build); err != nil {
				return err
			}
			to, why := Failed, "deadline passed"
			if st := State(state); (st == Suspended || st == Blocked) && reason != "" {
				why += " while it waited for you: " + reason // why it stopped, not only that time ran out
			}
			if c.lifetimeWork(origin, resp, build) {
				to, why = Cancelled, fmt.Sprintf("%sno owner action for %s", ExpiredReason, hours(c.cfg.ApprovalLifetime))
			}
			if err := c.move(ctx, tx, id, to, why, ""); err != nil {
				return err
			}
			r.DeadlinesHit++
		}
		// Work time (ADR-0022 §2): a running build that has used its work
		// time stops and waits for the owner, its saved work kept.
		if ids, err = c.ids(ctx, tx, `SELECT id FROM assignments WHERE state='running' AND work_limit_ns>0 AND active_since_ns>0
			AND work_used_ns+(?-active_since_ns)>=work_limit_ns`, now); err != nil {
			return err
		}
		for _, id := range ids {
			var limit int64
			if err := tx.QueryRowContext(ctx, `SELECT work_limit_ns FROM assignments WHERE id=?`, id).Scan(&limit); err != nil {
				return err
			}
			fence, err := openFence(ctx, tx, id)
			if err != nil {
				return err
			}
			if err := c.resumeNote(ctx, tx, id, fence, "it reached its work time of "+hours(time.Duration(limit)),
				"it waits for the owner to give it more time (a new run then continues from the saved work) or end it"); err != nil {
				return err
			}
			holders, err := c.closeOpen(ctx, tx, id, "work time")
			if err != nil {
				return err
			}
			r.Kill = append(r.Kill, holders...)
			if err := c.cancelOps(ctx, tx, id); err != nil {
				return err
			}
			if err := c.move(ctx, tx, id, Suspended, WorkTimeSuspension+"it has worked "+hours(time.Duration(limit))+
				", its limit. Its work is saved: give it more time to continue, or end it.", ""); err != nil {
				return err
			}
			r.WorkTimeHit++
		}
		// A build waiting for a check that never started (ADR-0022 §3).
		n, err := c.watchVerifiers(ctx, tx, now)
		if err != nil {
			return err
		}
		r.Watchdog += n
		if ids, err = c.ids(ctx, tx, `SELECT id FROM assignments WHERE state='deferred' AND wake_ns<=?`, now); err != nil {
			return err
		}
		for _, id := range ids {
			if err := c.move(ctx, tx, id, Queued, "retry admission", ""); err != nil {
				return err
			}
			r.Woken++
		}
		if ids, err = c.ids(ctx, tx, `SELECT assignment_id FROM approvals WHERE status='pending' AND expires_ns<=?`, now); err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE approvals SET status='expired' WHERE assignment_id=? AND status='pending'`, id); err != nil {
				return err
			}
			if err := c.move(ctx, tx, id, Blocked, "approval expired", ""); err != nil {
				return err
			}
			r.ApprovalsExpired++
		}
		return nil
	})
	if err != nil {
		return r, err
	}

	// 6. Admission, highest priority first, one transaction per decision.
	for {
		var id string
		var heavy bool
		var running int
		err := c.db.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE heavy=1 AND state IN ('admitted','running','verifying')`).Scan(&running)
		if err != nil {
			return r, err
		}
		q := fmt.Sprintf(`SELECT id, heavy FROM assignments WHERE state='queued' AND not_before_ns<=%d`, c.Now().UnixNano())
		if running >= c.cfg.MaxHeavyRunning {
			q += ` AND heavy=0` // backpressure: only light work while heavy slots are full
		}
		err = c.db.QueryRowContext(ctx, q+` ORDER BY priority DESC, created_ns LIMIT 1`).Scan(&id, &heavy)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return r, err
		}
		ok, after, why := admit(id, heavy)
		err = c.tx(ctx, func(tx *sql.Tx) error {
			if ok {
				r.Admitted++
				return c.move(ctx, tx, id, Admitted, "admitted", "")
			}
			r.Deferred++
			return c.move(ctx, tx, id, Deferred, "deferred: "+why, "wake_ns=?", c.Now().Add(after).UnixNano())
		})
		if err != nil {
			return r, err
		}
	}
	return r, nil
}

func (c *Controller) ids(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// --- executions and fencing ---

// Start begins an attempt of an admitted assignment and returns its fence.
func (c *Controller) Start(ctx context.Context, id, holder string) (fence int64, checkpoint string, err error) {
	err = c.tx(ctx, func(tx *sql.Tx) error {
		if err := c.move(ctx, tx, id, Running, "started by "+holder, "attempt=attempt+1"); err != nil {
			return err
		}
		var attempt int
		if err := tx.QueryRowContext(ctx, `SELECT attempt, checkpoint FROM assignments WHERE id=?`, id).Scan(&attempt, &checkpoint); err != nil {
			return err
		}
		now := c.Now()
		res, err := tx.ExecContext(ctx, `INSERT INTO executions(assignment_id,attempt,holder,lease_expires_ns,started_ns) VALUES(?,?,?,?,?)`,
			id, attempt, holder, now.Add(c.cfg.LeaseTTL).UnixNano(), now.UnixNano())
		if err != nil {
			return err
		}
		fence, err = res.LastInsertId()
		return err
	})
	return fence, checkpoint, err
}

// liveFence returns the assignment of a fence that is open, unexpired and
// belongs to a running or verifying, non-cancelled assignment.
func (c *Controller) liveFence(ctx context.Context, tx *sql.Tx, fence int64) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT e.assignment_id FROM executions e JOIN assignments a ON a.id=e.assignment_id
		WHERE e.fence=? AND e.ended_ns=0 AND e.lease_expires_ns>? AND a.state IN ('running','verifying') AND a.cancel_requested=0`,
		fence, c.Now().UnixNano()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrFenced
	}
	return id, err
}

func (c *Controller) endExecution(ctx context.Context, tx *sql.Tx, fence int64, outcome string) error {
	_, err := tx.ExecContext(ctx, `UPDATE executions SET ended_ns=?, outcome=? WHERE fence=? AND ended_ns=0`, c.Now().UnixNano(), outcome, fence)
	return err
}

// closeOpen ends any open execution of an assignment and returns holders.
func (c *Controller) closeOpen(ctx context.Context, tx *sql.Tx, id, outcome string) ([]string, error) {
	holders, err := c.ids(ctx, tx, `SELECT holder FROM executions WHERE assignment_id=? AND ended_ns=0`, id)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE executions SET ended_ns=?, outcome=? WHERE assignment_id=? AND ended_ns=0`, c.Now().UnixNano(), outcome, id)
	return holders, err
}

// Heartbeat renews the lease; cancel reports a pending cancellation.
func (c *Controller) Heartbeat(ctx context.Context, fence int64) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		if _, err := c.liveFence(ctx, tx, fence); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE executions SET lease_expires_ns=? WHERE fence=?`, c.Now().Add(c.cfg.LeaseTTL).UnixNano(), fence)
		return err
	})
}

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Checkpoint stores a reference to a checkpoint artifact (never content).
func (c *Controller) Checkpoint(ctx context.Context, fence int64, artifact string) error {
	if !digestRe.MatchString(artifact) {
		return fmt.Errorf("%w: checkpoint must be an artifact digest", ErrPolicy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM artifacts WHERE assignment_id=? AND digest=?`, id, artifact).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: checkpoint must name a stored artifact of this assignment", ErrPolicy)
			}
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE assignments SET checkpoint=? WHERE id=?`, artifact, id)
		return err
	})
}

// Finish moves the execution's assignment on and ends the execution:
// to Verifying (work done, independent verification next), Blocked, or Failed.
func (c *Controller) Finish(ctx context.Context, fence int64, to State, reason string) error {
	if to != Verifying && to != Blocked && to != Failed {
		return fmt.Errorf("%w: finish to %s", ErrTransition, to)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		// The owner wrote while this turn ran (2026-12-20: three quick answers;
		// the turn read only the first, and the other two sat unanswered until
		// the owner wrote again). The turn didn't see them, so another starts.
		if to == Blocked {
			var unseen bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM history h, executions e, assignments a
				WHERE e.fence=? AND h.assignment_id=e.assignment_id AND a.id=e.assignment_id AND a.responsibility='conversation'
				AND h.kind='user' AND h.created_ns>e.started_ns)`, fence).Scan(&unseen); err != nil {
				return err
			}
			if unseen {
				if err := c.endExecution(ctx, tx, fence, string(to)); err != nil {
					return err
				}
				return c.move(ctx, tx, id, Queued, "the owner wrote during the turn", "")
			}
		}
		if err := c.endExecution(ctx, tx, fence, string(to)); err != nil {
			return err
		}
		return c.move(ctx, tx, id, to, reason, "")
	})
}

// Verified records the independent verifier's verdict (not the worker's).
func (c *Controller) Verified(ctx context.Context, id string, passed bool, detail string) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		if passed {
			return c.move(ctx, tx, id, Completed, "verified: "+detail, "")
		}
		var n, max int
		if err := tx.QueryRowContext(ctx, `SELECT corrections, max_corrections FROM assignments WHERE id=?`, id).Scan(&n, &max); err != nil {
			return err
		}
		if n >= max {
			return c.move(ctx, tx, id, Failed, "verification failed; corrections exhausted: "+detail, "")
		}
		// The correction changes the artifact: approvals not yet used are void.
		if _, err := tx.ExecContext(ctx, `UPDATE approvals SET status='invalidated' WHERE assignment_id=? AND status IN ('pending','approved')`, id); err != nil {
			return err
		}
		return c.move(ctx, tx, id, Queued, "verification failed; correction: "+detail, "corrections=corrections+1")
	})
}

// --- approvals: durable waits with no live worker ---

// RequestApproval parks the assignment: the execution ends (the sandbox can
// go), the approval waits durably, and a new attempt resumes after a decision.
func (c *Controller) RequestApproval(ctx context.Context, fence int64, approvalID, fingerprint string, ttl time.Duration) error {
	return c.requestApproval(ctx, fence, approvalID, fingerprint, "", "", ttl)
}

func (c *Controller) requestApproval(ctx context.Context, fence int64, approvalID, fingerprint, policyVersion, summary string, ttl time.Duration) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		if err := c.endExecution(ctx, tx, fence, "parked_for_approval"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO approvals(id,assignment_id,fingerprint,status,expires_ns,policy_version,summary) VALUES(?,?,?,'pending',?,?,?)`,
			approvalID, id, fingerprint, c.Now().Add(ttl).UnixNano(), policyVersion, summary); err != nil {
			return err
		}
		return c.move(ctx, tx, id, AwaitingApproval, "approval "+approvalID, "")
	})
}

// Decide records the owner's authenticated decision (authentication is the
// API's job). Approved → queued for a new attempt, which revalidates.
func (c *Controller) Decide(ctx context.Context, approvalID string, approve bool, approver string) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT assignment_id FROM approvals WHERE id=? AND status='pending' AND expires_ns>?`,
			approvalID, c.Now().UnixNano()).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		status, to := "rejected", Blocked
		if approve {
			status, to = "approved", Queued
		}
		if _, err := tx.ExecContext(ctx, `UPDATE approvals SET status=?, decided_by=? WHERE id=?`, status, approver, approvalID); err != nil {
			return err
		}
		if err := c.touch(ctx, tx, id); err != nil {
			return err
		}
		return c.move(ctx, tx, id, to, "approval "+status+" by "+approver, "")
	})
}

// --- cancellation, suspension ---

// Cancel stops new effects at once: open executions are fenced, undispatched
// operations cancelled. Dispatched or uncertain operations stay for
// reconciliation (committed effects are recorded, not presumed undone).
// Returns holders whose sandboxes must be terminated.
func (c *Controller) Cancel(ctx context.Context, id, reason string) ([]string, error) {
	var kill []string
	err := c.tx(ctx, func(tx *sql.Tx) error {
		var err error
		kill, err = c.cancelTx(ctx, tx, id, reason)
		return err
	})
	return kill, err
}

// cancelTx cancels inside a caller's transaction (release revocation uses
// it so revoking and fencing commit together, review IR-01).
func (c *Controller) cancelTx(ctx context.Context, tx *sql.Tx, id, reason string) ([]string, error) {
	if _, err := tx.ExecContext(ctx, `UPDATE assignments SET cancel_requested=1 WHERE id=?`, id); err != nil {
		return nil, err
	}
	kill, err := c.closeOpen(ctx, tx, id, "cancelled")
	if err != nil {
		return nil, err
	}
	if err := c.cancelOps(ctx, tx, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE approvals SET status='cancelled' WHERE assignment_id=? AND status IN ('pending','approved')`, id); err != nil {
		return nil, err
	}
	return kill, c.move(ctx, tx, id, Cancelled, reason, "")
}

func (c *Controller) cancelOps(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `UPDATE operations SET status='cancelled' WHERE assignment_id=? AND status='requested'`, id)
	return err
}

// Suspend (safety condition or owner pause) fences the worker like Cancel
// but keeps the assignment resumable.
func (c *Controller) Suspend(ctx context.Context, id, reason string) ([]string, error) {
	var kill []string
	err := c.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if kill, err = c.closeOpen(ctx, tx, id, "suspended"); err != nil {
			return err
		}
		if err := c.cancelOps(ctx, tx, id); err != nil {
			return err
		}
		return c.move(ctx, tx, id, Suspended, reason, "")
	})
	return kill, err
}

// Resume returns a suspended or blocked assignment to the queue, only if its
// blockers are resolved, its deadline hasn't passed, budget remains, and the
// trusted check (current authorization) passes. Admission is revalidated when
// it is next admitted. Nothing is reset: deadline, spend and attempts stand.
func (c *Controller) Resume(ctx context.Context, id, reason string, check func(Assignment) error) error {
	a, err := c.Get(ctx, id)
	if err != nil {
		return err
	}
	if st := State(a.State); st != Blocked && st != Suspended {
		return fmt.Errorf("%w: %s can't be resumed", ErrTransition, st)
	}
	if check == nil {
		return fmt.Errorf("%w: resume needs a revalidation check", ErrPolicy)
	}
	if err := check(a); err != nil {
		return fmt.Errorf("%w: %v", ErrPolicy, err)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		var open, deadline int64
		var spent, reserved, budget float64
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM operations WHERE assignment_id=? AND status IN ('needs_owner','conflict','dispatched','uncertain')),
			deadline_ns, spent_usd, children_reserved_usd, budget_usd FROM assignments WHERE id=?`, id, id).Scan(&open, &deadline, &spent, &reserved, &budget); err != nil {
			return err
		}
		switch {
		case open > 0:
			return fmt.Errorf("%w: %d effects still unresolved", ErrConflict, open)
		case deadline <= c.Now().UnixNano():
			return fmt.Errorf("%w: deadline passed", ErrConflict)
		case spent+reserved >= budget:
			return fmt.Errorf("%w: no budget left", ErrBudget)
		}
		return c.move(ctx, tx, id, Queued, reason, "")
	})
}

// StartFailed reports that the sandbox for an admitted assignment never
// started: back to the queue with backoff, or failed after too many. The
// caller cleans up whatever partial resources the provisioner created.
func (c *Controller) StartFailed(ctx context.Context, id, reason string) error {
	return c.tx(ctx, func(tx *sql.Tx) error { return c.startFailure(ctx, tx, id, reason) })
}

// StartAborted undoes a Start whose sandbox could not be created: the
// execution ends (its tokens die with the fence) and the assignment goes back
// to the queue with backoff, or fails after MaxStartFailures (ADR-0005).
func (c *Controller) StartAborted(ctx context.Context, fence int64, reason string) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		if err := c.endExecution(ctx, tx, fence, "start_failed"); err != nil {
			return err
		}
		return c.startFailure(ctx, tx, id, reason)
	})
}

// HeavyCommitted counts heavy work resource facts may not show yet: heavy
// assignments admitted but not started, and heavy executions started at or
// after since (metrics lag behind new pods).
func (c *Controller) HeavyCommitted(ctx context.Context, since time.Time) (int, error) {
	n, _, err := c.HeavyCommittedByKind(ctx, since)
	return n, err
}

// HeavyCommittedByKind is HeavyCommitted split: all heavy work, and how much
// of it is builds (larger pods, M3; admission counts them at their size).
func (c *Controller) HeavyCommittedByKind(ctx context.Context, since time.Time) (all, builds int, err error) {
	err = c.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM assignments WHERE heavy=1 AND state='admitted') +
		(SELECT count(*) FROM executions e JOIN assignments a ON a.id=e.assignment_id
		 WHERE a.heavy=1 AND e.ended_ns=0 AND e.started_ns>=?),
		(SELECT count(*) FROM assignments a JOIN builds b ON b.assignment_id=a.id WHERE a.heavy=1 AND a.state='admitted') +
		(SELECT count(*) FROM executions e JOIN assignments a ON a.id=e.assignment_id JOIN builds b ON b.assignment_id=a.id
		 WHERE a.heavy=1 AND e.ended_ns=0 AND e.started_ns>=?)`, since.UnixNano(), since.UnixNano()).Scan(&all, &builds)
	return all, builds, err
}

// RevokeApproval revokes an approval, also one consumed by an operation that
// may still be retried: further attempts then need fresh authorization.
func (c *Controller) RevokeApproval(ctx context.Context, approvalID, by string) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE approvals SET status='revoked', decided_by=? WHERE id=? AND status IN ('pending','approved','consumed')`, by, approvalID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		return nil
	})
}

// MarkSeen records that the owner has the assignment open now (ADR-0023 §2).
func (c *Controller) MarkSeen(ctx context.Context, id string) error {
	res, err := c.db.ExecContext(ctx, `INSERT INTO seen(assignment_id, seen_ns) SELECT id, ? FROM assignments WHERE id=?
		ON CONFLICT(assignment_id) DO UPDATE SET seen_ns=excluded.seen_ns`, c.Now().UnixNano(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- reads ---

type Assignment struct {
	ID, State, Reason, Checkpoint, Parent, Origin, Objective, Project, Responsibility, ContextClass, Model string
	Scope                                                                                                  Scope
	Attempt, MaxAttempts, Corrections                                                                      int
	BudgetUSD, SpentUSD, ChildrenUSD                                                                       float64
	// HeldUSD: the part of SpentUSD that is still a reservation for a call
	// in progress (settled to the real cost when it ends); for display.
	HeldUSD float64
	Heavy   bool // runs in a sandbox (a worker pod)
	// ADR-0022 §2: when the approval's lifetime lapses (DeadlineNS), and
	// work time used (including the current run) of its limit (0: none).
	DeadlineNS, WorkUsedNS, WorkLimitNS int64
	Build                               bool  // a build assignment
	UpdatedNS                           int64 // its last change
	SeenNS                              int64 // when the owner last had it open (0: never recorded)
	// Wait (ADR-0022 §1, ADR-0023 §1): what the work needs, for Home.
	Wait string
}

// What work needs (ADR-0022 §1, ADR-0023 §1), from its state and reason.
const (
	WaitNeedsYou = "needs_you" // a limit reached, an approval, a stopped build: the owner continues it
	WaitFamiliar = "familiar"  // waiting because of a fault in Familiar; the owner's reply tries again
	WaitYourTurn = "your_turn" // a conversation whose turn is the owner's
	WaitWorking  = "working"   // holding compute now
	WaitWaiting  = "waiting"   // queued or deferred: it goes on by itself
	WaitDone     = "done"
)

// WaitClass says what an assignment needs. Pending cards (proposals,
// approvals of effects) are the front door's to add.
func WaitClass(a Assignment) string {
	switch State(a.State) {
	case Completed, Failed, Cancelled:
		return WaitDone
	case Admitted, Running, Verifying:
		return WaitWorking
	case Queued, Deferred:
		return WaitWaiting
	case Blocked:
		switch {
		case strings.HasPrefix(a.Reason, FaultReason):
			return WaitFamiliar
		case a.Responsibility == "conversation" && !a.Build:
			return WaitYourTurn
		}
	}
	return WaitNeedsYou // suspended, awaiting approval, a blocked build
}

// heldSQL is an assignments row's open spend reservations (a column
// expression; the row's table must be named assignments).
const heldSQL = `COALESCE((SELECT sum(reserved_usd) FROM spend WHERE spend.assignment_id=assignments.id AND spend.status='reserved'),0)`

func (c *Controller) Get(ctx context.Context, id string) (Assignment, error) {
	var a Assignment
	var p sql.NullString
	var scope string
	err := c.db.QueryRowContext(ctx, `SELECT id,state,reason,checkpoint,parent_id,origin,objective,project,responsibility,context_class,scope,heavy,attempt,max_attempts,corrections,budget_usd,spent_usd,children_reserved_usd,model,`+heldSQL+`,
		deadline_ns, work_used_ns+CASE WHEN active_since_ns>0 THEN max(0, ?-active_since_ns) ELSE 0 END, work_limit_ns,
		EXISTS(SELECT 1 FROM builds WHERE builds.assignment_id=assignments.id), updated_ns,
		COALESCE((SELECT seen_ns FROM seen WHERE seen.assignment_id=assignments.id),0)
		FROM assignments WHERE id=?`, c.Now().UnixNano(), id).Scan(&a.ID, &a.State, &a.Reason, &a.Checkpoint, &p, &a.Origin, &a.Objective, &a.Project, &a.Responsibility, &a.ContextClass, &scope, &a.Heavy, &a.Attempt, &a.MaxAttempts, &a.Corrections,
		&a.BudgetUSD, &a.SpentUSD, &a.ChildrenUSD, &a.Model, &a.HeldUSD, &a.DeadlineNS, &a.WorkUsedNS, &a.WorkLimitNS, &a.Build, &a.UpdatedNS, &a.SeenNS)
	a.Wait = WaitClass(a)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	a.Parent = p.String
	_ = json.Unmarshal([]byte(scope), &a.Scope)
	return a, err
}

// Events returns an assignment's transition history (states and reasons
// only: no payloads, prompts or context).
func (c *Controller) Events(ctx context.Context, id string) ([]string, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT from_state, to_state FROM events WHERE assignment_id=? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var f, t string
		if err := rows.Scan(&f, &t); err != nil {
			return nil, err
		}
		out = append(out, f+">"+t)
	}
	return out, rows.Err()
}

// Live reports the assignment of a live fence (an open, unexpired execution
// of a running or verifying, non-cancelled assignment), or ErrFenced. Token
// holders are checked with it on every call: a dead fence is a revoked token.
func (c *Controller) Live(ctx context.Context, fence int64) (string, error) {
	var id string
	err := c.rtx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = c.liveFence(ctx, tx, fence)
		return err
	})
	return id, err
}

// List returns assignments, newest first, optionally filtered by state.
func (c *Controller) List(ctx context.Context, state string, limit int) ([]Assignment, error) {
	q := `SELECT id FROM assignments`
	args := []any{}
	if state != "" {
		q += ` WHERE state=?`
		args = append(args, state)
	}
	q += ` ORDER BY created_ns DESC LIMIT ?`
	args = append(args, min(max(limit, 1), 500))
	rows, err := c.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := make([]Assignment, 0, len(ids))
	for _, id := range ids {
		a, err := c.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type ApprovalRecord struct {
	ID, Assignment, Fingerprint, Status, DecidedBy, PolicyVersion, Summary string
	Expires                                                                time.Time
}

// Approvals lists approval records, optionally by status.
func (c *Controller) Approvals(ctx context.Context, status string) ([]ApprovalRecord, error) {
	q := `SELECT id, assignment_id, fingerprint, status, decided_by, policy_version, summary, expires_ns FROM approvals`
	args := []any{}
	if status != "" {
		q += ` WHERE status=?`
		args = append(args, status)
	}
	rows, err := c.db.QueryContext(ctx, q+` ORDER BY expires_ns`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ApprovalRecord
	for rows.Next() {
		var a ApprovalRecord
		var ns int64
		if err := rows.Scan(&a.ID, &a.Assignment, &a.Fingerprint, &a.Status, &a.DecidedBy, &a.PolicyVersion, &a.Summary, &ns); err != nil {
			return nil, err
		}
		a.Expires = time.Unix(0, ns).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// DecideExact records the owner's decision only if the approval still
// carries the fingerprint the owner was shown (S-05): a changed effect can't
// ride on an approval given for another.
func (c *Controller) DecideExact(ctx context.Context, approvalID, fingerprint string, approve bool, approver string) error {
	var fp string
	err := c.db.QueryRowContext(ctx, `SELECT fingerprint FROM approvals WHERE id=?`, approvalID).Scan(&fp)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if fp != fingerprint {
		return fmt.Errorf("%w: approval is for a different effect", ErrConflict)
	}
	return c.Decide(ctx, approvalID, approve, approver)
}

// Scope is the owner-set scope of one assignment: action and resource
// patterns and namespaces. It can only narrow what grants allow.
type Scope struct {
	Actions    []string `json:"actions"`
	Resources  []string `json:"resources"`
	Namespaces []string `json:"namespaces"`
}

func (s Scope) json() string {
	b, _ := json.Marshal(s)
	return string(b)
}

// ApprovalFor finds an approval for an assignment's exact effect that is
// approved, or consumed by this very operation in this very execution (a
// retry of the same call), and unexpired. A consumed approval never carries
// over to another execution: retries across executions go through the
// outbox's reconciliation. ok=false when none.
func (c *Controller) ApprovalFor(ctx context.Context, assignment, fingerprint, opID string, fence int64) (rec ApprovalRecord, ok bool, err error) {
	var ns int64
	err = c.db.QueryRowContext(ctx, `SELECT id, assignment_id, fingerprint, status, decided_by, expires_ns, policy_version FROM approvals
		WHERE assignment_id=? AND fingerprint=? AND expires_ns>? AND (status='approved' OR (status='consumed' AND consumed_by=? AND consumed_fence=?))
		ORDER BY expires_ns DESC LIMIT 1`, assignment, fingerprint, c.Now().UnixNano(), opID, fence).
		Scan(&rec.ID, &rec.Assignment, &rec.Fingerprint, &rec.Status, &rec.DecidedBy, &ns, &rec.PolicyVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return rec, false, nil
	}
	rec.Expires = time.Unix(0, ns).UTC()
	return rec, err == nil, err
}

// ConsumeApproval marks an approval consumed by an operation, atomically;
// repeating it for the same operation is a no-op, for another one a conflict.
func (c *Controller) ConsumeApproval(ctx context.Context, approvalID, fingerprint, opID string, fence int64) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		if _, err := c.liveFence(ctx, tx, fence); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE approvals SET status='consumed', consumed_by=?, consumed_fence=?
			WHERE id=? AND fingerprint=? AND expires_ns>? AND (status='approved' OR (status='consumed' AND consumed_by=? AND consumed_fence=?))`,
			opID, fence, approvalID, fingerprint, c.Now().UnixNano(), opID, fence)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		return nil
	})
}

// InvalidatePolicyApprovals voids approved, unused approvals given under any
// policy version but the active one, so reverting the policy can't revive
// them. Returns how many.
func (c *Controller) InvalidatePolicyApprovals(ctx context.Context, activeVersion string) (int64, error) {
	var n int64
	err := c.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE approvals SET status='invalidated' WHERE status='approved' AND policy_version<>?`, activeVersion)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// ParkForApproval ends the live execution and creates a pending approval
// for the exact effect (ADR-0005: the wait holds no worker), recording the
// policy version the fingerprint was computed under.
// summary is the exact effect as the owner will see it (S-05).
func (c *Controller) ParkForApproval(ctx context.Context, fence int64, approvalID, fingerprint, policyVersion, summary string, ttl time.Duration) error {
	return c.requestApproval(ctx, fence, approvalID, fingerprint, policyVersion, summary, ttl)
}

// RecordVerification stores the trusted verifier's result for an artifact
// of an assignment; a later result for the same artifact replaces it.
func (c *Controller) RecordVerification(ctx context.Context, assignment, digest, status, verifier string) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO verifications(assignment_id,artifact_digest,status,verifier,recorded_ns) VALUES(?,?,?,?,?)
		ON CONFLICT(assignment_id,artifact_digest) DO UPDATE SET status=excluded.status, verifier=excluded.verifier, recorded_ns=excluded.recorded_ns`,
			assignment, digest, status, verifier, c.Now().UnixNano())
		return err
	})
}

// VerificationOf returns the recorded status of an assignment's artifact
// ("" when none).
func (c *Controller) VerificationOf(ctx context.Context, assignment, digest string) (string, error) {
	var st string
	err := c.db.QueryRowContext(ctx, `SELECT status FROM verifications WHERE assignment_id=? AND artifact_digest=?`, assignment, digest).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return st, err
}

// contextClass stores an unset class as restricted: an assignment whose
// data nobody classified can't be sent anywhere (S-20).
func contextClass(c string) string {
	if c == "" {
		return "restricted"
	}
	return c
}

// DB is the controller's database handle (tests and tools only).
func (c *Controller) DB() *sql.DB { return c.db }

// modelRe: an empty choice (the worker's default) or a provider model id.
var modelRe = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]{0,63})?$`)

// SetModel changes the owner's model choice for a live assignment; the next
// execution uses it. Policy and the gateway still decide every call.
func (c *Controller) SetModel(ctx context.Context, id, model string) error {
	if !modelRe.MatchString(model) {
		return fmt.Errorf("%w: model id", ErrPolicy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM assignments WHERE id=?`, id).Scan(&state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if State(state).Terminal() {
			return fmt.Errorf("%w: assignment is %s", ErrTransition, state)
		}
		_, err := tx.ExecContext(ctx, `UPDATE assignments SET model=? WHERE id=?`, model, id)
		return err
	})
}

// Run is one assignment a responsibility created (M2.1).
type Run struct {
	ID, State, Reason string
	CreatedNS         int64
	SpentUSD, HeldUSD float64
}

// RunsByOrigin lists the newest assignments an origin created, newest first.
func (c *Controller) RunsByOrigin(ctx context.Context, origin string, limit int) ([]Run, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id,state,reason,created_ns,spent_usd,`+heldSQL+` FROM assignments WHERE origin=? ORDER BY created_ns DESC LIMIT ?`, origin, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.State, &r.Reason, &r.CreatedNS, &r.SpentUSD, &r.HeldUSD); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LiveByOrigin returns an assignment of origin that hasn't ended ("" if none):
// a responsibility doesn't start a run while its last one is live.
func (c *Controller) LiveByOrigin(ctx context.Context, origin string) (string, error) {
	var id string
	err := c.db.QueryRowContext(ctx, `SELECT id FROM assignments WHERE origin=? AND state NOT IN (?,?,?) ORDER BY created_ns LIMIT 1`,
		origin, Completed, Failed, Cancelled).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
