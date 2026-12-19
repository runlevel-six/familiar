package controller

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ADR-0022 §3 (owner, 2026-12-19): Familiar's own faults retry only when a
// retry has good reason to turn out differently, and stop early when it
// would spend model money on a likely repeat. The owner's work then waits
// ("needs you", blocked) with the reason; it never fails for Familiar's
// fault. Scheduled and triggered work keeps failing as before.

// FaultReason starts the reason of the owner's work parked for a fault in
// Familiar; the owner's reply tries again.
const FaultReason = "familiar: "

// verifyWatchdog: a build in verifying with no verifier started this long is
// Familiar's fault (2026-12-18: such a build waited all night).
const verifyWatchdog = 30 * time.Minute

var statusRe = regexp.MustCompile(`status (\d{3})`)

// transientFault reports whether a fault may clear by itself, so trying
// again could turn out differently: the API being busy or briefly away, or
// a network error. A refusal (an admission policy, an invalid object, no
// builder configured) repeats until someone changes something; an unknown
// fault is treated as one (owner, 2026-12-19).
func transientFault(reason string) bool {
	if m := statusRe.FindStringSubmatch(reason); m != nil {
		code, _ := strconv.Atoi(m[1])
		return code == 408 || code == 409 || code == 429 || code >= 500
	}
	r := strings.ToLower(reason)
	for _, s := range []string{"timeout", "timed out", "connection refused", "connection reset", "eof", "no such host", "temporarily unavailable", "tls handshake"} {
		if strings.Contains(r, s) {
			return true
		}
	}
	return false
}

// startFailure handles a sandbox that didn't start. It costs no model money,
// so a transient fault retries with backoff up to MaxStartFailures; the
// owner's work then waits, and a refusal makes it wait at once.
func (c *Controller) startFailure(ctx context.Context, tx *sql.Tx, id, reason string) error {
	var n int
	var origin, resp string
	var build bool
	if err := tx.QueryRowContext(ctx, `SELECT start_failures, origin, responsibility, EXISTS(SELECT 1 FROM builds WHERE assignment_id=?) FROM assignments WHERE id=?`, id, id).
		Scan(&n, &origin, &resp, &build); err != nil {
		return err
	}
	n++
	if c.ownerWork(origin, resp, build) {
		switch {
		case !transientFault(reason):
			return c.move(ctx, tx, id, Blocked, FaultReason+"it couldn't start: "+reason+". Trying again won't change that until Familiar is fixed; reply here to try again after.",
				"start_failures=0")
		case n >= c.cfg.MaxStartFailures:
			return c.move(ctx, tx, id, Blocked, fmt.Sprintf("%sit couldn't start %d times: %s. Reply here to try again.", FaultReason, n, reason), "start_failures=0")
		}
	} else if n >= c.cfg.MaxStartFailures {
		return c.move(ctx, tx, id, Failed, "sandbox start failed "+fmt.Sprint(n)+" times: "+reason, "start_failures=?", n)
	}
	return c.move(ctx, tx, id, Queued, "sandbox start failed: "+reason, "start_failures=?, not_before_ns=?", n, c.Now().Add(c.backoff(n)).UnixNano())
}

// leaseLost handles a running execution that stopped answering (its pod
// gone or stopped at its lifetime). For the owner's work: if the run saved
// progress (its record reached the history, as the builder's 5-minute saves
// send it with the workspace push, or a checkpoint), it continues from there and
// the count starts again; a run that saved nothing is tried once more, since
// that repeats its model work, and then the work waits for the owner.
func (c *Controller) leaseLost(ctx context.Context, tx *sql.Tx, fence int64, id string, failed, maxTries int, r *TickReport) error {
	var origin, resp string
	var build, progress bool
	if err := tx.QueryRowContext(ctx, `SELECT a.origin, a.responsibility, EXISTS(SELECT 1 FROM builds WHERE assignment_id=a.id),
		EXISTS(SELECT 1 FROM history h WHERE h.assignment_id=a.id AND h.source=?)
		OR EXISTS(SELECT 1 FROM artifacts ar, executions e WHERE ar.assignment_id=a.id AND ar.digest=a.checkpoint AND e.fence=? AND ar.created_ns>=e.started_ns)
		FROM assignments a WHERE a.id=?`, fmt.Sprintf("execution:%d", fence), fence, id).Scan(&origin, &resp, &build, &progress); err != nil {
		return err
	}
	failures := failed + 1
	if c.ownerWork(origin, resp, build) {
		const why = "its sandbox stopped answering (it reached its 2-hour lifetime, or was lost)"
		switch {
		case progress:
			r.Retried++
			if err := c.resumeNote(ctx, tx, id, fence, why, "a new run continues from the saved work; this stop doesn't count against it"); err != nil {
				return err
			}
			return c.move(ctx, tx, id, Queued, "its run stopped after saving its work; continuing from there", "failures=0")
		case failures < 2:
			r.Retried++
			if err := c.resumeNote(ctx, tx, id, fence, why, "it is tried once more"); err != nil {
				return err
			}
			return c.move(ctx, tx, id, Queued, "lease expired; retry", "failures=?, not_before_ns=?", failures, c.Now().Add(c.backoff(failures)).UnixNano())
		}
		if err := c.resumeNote(ctx, tx, id, fence, why, "it waits for the owner, as two runs in a row saved nothing; the owner's reply starts a new run"); err != nil {
			return err
		}
		return c.move(ctx, tx, id, Blocked, FaultReason+"its run stopped twice without saving any progress, so it isn't tried a third time. Reply here to try again.", "failures=0")
	}
	if failures < maxTries {
		r.Retried++
		return c.move(ctx, tx, id, Queued, "lease expired; retry", "failures=?, not_before_ns=?", failures, c.Now().Add(c.backoff(failures)).UnixNano())
	}
	r.Failed++
	return c.move(ctx, tx, id, Failed, "lease expired; attempts exhausted", "failures=?", failures)
}

// watchVerifiers makes a build that has waited in verifying with no verifier
// started for verifyWatchdog wait for the owner instead, with the reason: a
// fault in Familiar, visible within half an hour, not a silent overnight wait.
func (c *Controller) watchVerifiers(ctx context.Context, tx *sql.Tx, now int64) (int, error) {
	ids, err := c.ids(ctx, tx, `SELECT a.id FROM assignments a JOIN builds b ON b.assignment_id=a.id
		WHERE a.state='verifying' AND b.verify_pod='' AND a.origin LIKE 'owner:%'
		AND COALESCE((SELECT max(e.at_ns) FROM events e WHERE e.assignment_id=a.id AND e.to_state='verifying'),0) <= ?
		AND NOT EXISTS(SELECT 1 FROM executions x WHERE x.assignment_id=a.id AND x.ended_ns=0)`, now-int64(verifyWatchdog))
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := c.resumeNote(ctx, tx, id, 0, "no check started on its candidate in the 30 minutes after it finished: a fault in Familiar, not in the work",
			"it waits for the owner; their reply starts a new run from the branch, which can offer the same candidate again"); err != nil {
			return 0, err
		}
		if err := c.move(ctx, tx, id, Blocked, FaultReason+"no check started in the 30 minutes after it finished. Reply here to try again.", ""); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}
