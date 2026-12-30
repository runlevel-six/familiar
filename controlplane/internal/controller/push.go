package controller

import (
	"context"
	"database/sql"
	"time"
)

// PushSchema (ADR-0023 §6): the owner's devices subscribed to notices, and
// which things a notice has already been sent for, so each is sent once,
// across restarts.
var PushSchema = `
CREATE TABLE IF NOT EXISTS push_subscriptions(
  endpoint TEXT PRIMARY KEY,
  label TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  last_ok_ns INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS push_sent(
  key TEXT PRIMARY KEY,
  at_ns INTEGER NOT NULL);
`

// SavePushSubscription records (or refreshes) a device's subscription.
func (c *Controller) SavePushSubscription(ctx context.Context, endpoint, label string) error {
	_, err := c.db.ExecContext(ctx, `INSERT INTO push_subscriptions(endpoint, label, created_ns) VALUES(?,?,?)
		ON CONFLICT(endpoint) DO UPDATE SET label=excluded.label`, endpoint, label, c.Now().UnixNano())
	return err
}

// DeletePushSubscription forgets a device (the owner turned notices off, or
// the push service says it is gone).
func (c *Controller) DeletePushSubscription(ctx context.Context, endpoint string) error {
	_, err := c.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint=?`, endpoint)
	return err
}

// PushSubscriptions lists the subscribed endpoints.
func (c *Controller) PushSubscriptions(ctx context.Context) ([]string, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT endpoint FROM push_subscriptions ORDER BY created_ns`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PushOK records a delivered notice for an endpoint.
func (c *Controller) PushOK(ctx context.Context, endpoint string) error {
	_, err := c.db.ExecContext(ctx, `UPDATE push_subscriptions SET last_ok_ns=? WHERE endpoint=?`, c.Now().UnixNano(), endpoint)
	return err
}

// PushItem is one thing a notice is about: something that needs the owner,
// or work of theirs that finished or stopped.
type PushItem struct {
	Key   string // stable: one notice per key
	Needs bool   // needs the owner (else: finished or stopped)
	// Failed: scheduled work that ended without its report. Nobody was
	// watching it, so a notice is the only way the owner hears.
	Failed bool
}

// PushItems lists what the owner should hear about now (ADR-0023 §6): GIDEON's
// pending requests and proposals, the owner's work stopped for them (a limit,
// a fault, a stopped build), the owner's builds that ended in the last day,
// and scheduled work that stopped for them or failed.
func (c *Controller) PushItems(ctx context.Context) ([]PushItem, error) {
	since := c.Now().Add(-24 * time.Hour).UnixNano()
	q := `SELECT 'step:'||id, 1, 0 FROM thread_proposals WHERE status='pending'
	UNION ALL SELECT 'build-proposal:'||id, 1, 0 FROM build_proposals WHERE status='pending'
	UNION ALL SELECT 'approval:'||id, 1, 0 FROM approvals WHERE status='pending'
	UNION ALL SELECT 'deployment:'||id, 1, 0 FROM deployments WHERE status='proposed'
	UNION ALL SELECT 'release:'||id, 1, 0 FROM releases WHERE status='pending'
	UNION ALL SELECT 'access:'||id, 1, 0 FROM access_requests WHERE status='pending'
	UNION ALL SELECT 'stopped:'||id||':'||state||':'||updated_ns, 1, 0 FROM assignments
		WHERE origin LIKE 'owner:%' AND (state IN ('suspended','awaiting_approval')
		OR (state='blocked' AND (reason LIKE 'familiar: %' OR EXISTS(SELECT 1 FROM builds WHERE builds.assignment_id=assignments.id))))
	UNION ALL SELECT 'stopped:'||id||':'||state||':'||updated_ns, 1, 0 FROM assignments
		WHERE origin LIKE 'responsibility:%' AND state IN ('suspended','blocked')
	UNION ALL SELECT 'ended:'||a.id, 0, 0 FROM assignments a JOIN builds b ON b.assignment_id=a.id
		WHERE a.origin LIKE 'owner:%' AND a.state IN ('completed','failed') AND a.updated_ns>=?
	UNION ALL SELECT 'failed:'||id, 0, 1 FROM assignments
		WHERE origin LIKE 'responsibility:%' AND state='failed' AND updated_ns>=?`
	rows, err := c.db.QueryContext(ctx, q, since, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushItem
	for rows.Next() {
		var it PushItem
		if err := rows.Scan(&it.Key, &it.Needs, &it.Failed); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// TakeNewPushItems returns the items no notice was sent for yet, and records
// them as sent in the same step. The first call on an empty record (the
// first start with notices) records everything and returns nothing, so
// turning notices on doesn't announce the past.
func (c *Controller) TakeNewPushItems(ctx context.Context, items []PushItem) ([]PushItem, error) {
	var fresh []PushItem
	err := c.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM push_sent`).Scan(&n); err != nil {
			return err
		}
		now := c.Now().UnixNano()
		for _, it := range items {
			res, err := tx.ExecContext(ctx, `INSERT INTO push_sent(key, at_ns) VALUES(?,?) ON CONFLICT(key) DO NOTHING`, it.Key, now)
			if err != nil {
				return err
			}
			if k, _ := res.RowsAffected(); k == 1 && n > 0 {
				fresh = append(fresh, it)
			}
		}
		if n == 0 && len(items) == 0 {
			// Mark that the record has started, so the next item is new.
			_, err := tx.ExecContext(ctx, `INSERT INTO push_sent(key, at_ns) VALUES('started', ?) ON CONFLICT(key) DO NOTHING`, now)
			return err
		}
		// Old keys fall away after 30 days.
		_, err := tx.ExecContext(ctx, `DELETE FROM push_sent WHERE at_ns<? AND key<>'started'`, c.Now().Add(-30*24*time.Hour).UnixNano())
		return err
	})
	return fresh, err
}
