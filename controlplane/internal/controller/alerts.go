// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// AlertsSchema is migration 13 (M4.1): alerts received from Alertmanager.
// One row per Alertmanager fingerprint (stable for an alert's label set);
// only projected labels and annotations are stored. handled_ns records the
// last receipt the trigger logic considered, so a re-fired alert (a later
// last_ns) is considered again, subject to its responsibility's cooldown.
const AlertsSchema = `
CREATE TABLE IF NOT EXISTS alerts(
  fingerprint TEXT PRIMARY KEY,
  alertname TEXT NOT NULL,
  severity TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,                 -- firing | resolved
  labels TEXT NOT NULL,                 -- JSON object, projected
  annotations TEXT NOT NULL,            -- JSON object, projected and bounded
  starts_ns INTEGER NOT NULL,
  ends_ns INTEGER NOT NULL DEFAULT 0,
  first_ns INTEGER NOT NULL,            -- first received
  last_ns INTEGER NOT NULL,             -- when this occurrence began (repeats don't move it)
  received INTEGER NOT NULL DEFAULT 1,
  handled_ns INTEGER NOT NULL DEFAULT 0,
  assignment TEXT NOT NULL DEFAULT '',
  outcome TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS alerts_pending ON alerts(status, handled_ns, last_ns);
`

// Alert is one stored alert.
type Alert struct {
	Fingerprint string            `json:"fingerprint"`
	Alertname   string            `json:"alertname"`
	Severity    string            `json:"severity"`
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    string            `json:"starts_at"`
	EndsAt      string            `json:"ends_at,omitempty"`
	FirstSeen   string            `json:"first_seen"`
	LastSeen    string            `json:"last_seen"`
	Received    int               `json:"received"`
	Assignment  string            `json:"assignment,omitempty"`
	Outcome     string            `json:"outcome,omitempty"`
	lastNs      int64
}

// AlertIn is one alert as received (already validated and projected).
type AlertIn struct {
	Fingerprint, Alertname, Severity, Status string
	Labels, Annotations                      map[string]string
	StartsAt, EndsAt                         time.Time
}

// UpsertAlerts records a batch. A new occurrence (first seen, firing after
// resolved, or a new startsAt) refreshes last_ns, so the trigger logic looks
// at it again; Alertmanager's repeat notifications of the same occurrence
// only count as receipts. A resolved receipt only marks it resolved.
func (c *Controller) UpsertAlerts(ctx context.Context, in []AlertIn) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		now := c.Now().UnixNano()
		for _, a := range in {
			l, _ := json.Marshal(a.Labels)
			an, _ := json.Marshal(a.Annotations)
			var ends int64
			if !a.EndsAt.IsZero() {
				ends = a.EndsAt.UnixNano()
			}
			if a.Status == "resolved" {
				if _, err := tx.ExecContext(ctx, `INSERT INTO alerts(fingerprint,alertname,severity,status,labels,annotations,starts_ns,ends_ns,first_ns,last_ns,handled_ns)
					VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(fingerprint) DO UPDATE SET status='resolved', ends_ns=excluded.ends_ns, received=received+1`,
					a.Fingerprint, a.Alertname, a.Severity, "resolved", l, an, a.StartsAt.UnixNano(), ends, now, now, now); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO alerts(fingerprint,alertname,severity,status,labels,annotations,starts_ns,ends_ns,first_ns,last_ns)
				VALUES(?,?,?,'firing',?,?,?,0,?,?) ON CONFLICT(fingerprint) DO UPDATE SET
				last_ns=CASE WHEN alerts.status<>'firing' OR alerts.starts_ns<>excluded.starts_ns THEN excluded.last_ns ELSE alerts.last_ns END,
				status='firing', alertname=excluded.alertname, severity=excluded.severity, labels=excluded.labels,
				annotations=excluded.annotations, starts_ns=excluded.starts_ns, ends_ns=0, received=received+1`,
				a.Fingerprint, a.Alertname, a.Severity, l, an, a.StartsAt.UnixNano(), now, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// PendingAlerts: firing alerts received since the trigger logic last looked.
func (c *Controller) PendingAlerts(ctx context.Context, limit int) ([]Alert, error) {
	return c.alerts(ctx, `WHERE status='firing' AND last_ns>handled_ns ORDER BY last_ns LIMIT ?`, limit)
}

// RecentAlerts: the newest alerts, firing or resolved.
func (c *Controller) RecentAlerts(ctx context.Context, limit int) ([]Alert, error) {
	return c.alerts(ctx, `ORDER BY last_ns DESC LIMIT ?`, limit)
}

func (c *Controller) alerts(ctx context.Context, where string, limit int) ([]Alert, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT fingerprint,alertname,severity,status,labels,annotations,starts_ns,ends_ns,first_ns,last_ns,received,assignment,outcome
		FROM alerts `+where, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Alert{}
	for rows.Next() {
		var a Alert
		var l, an string
		var starts, ends, first, last int64
		if err := rows.Scan(&a.Fingerprint, &a.Alertname, &a.Severity, &a.Status, &l, &an, &starts, &ends, &first, &last, &a.Received, &a.Assignment, &a.Outcome); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(l), &a.Labels)
		_ = json.Unmarshal([]byte(an), &a.Annotations)
		a.StartsAt, a.FirstSeen, a.LastSeen, a.lastNs = nsTime(starts), nsTime(first), nsTime(last), last
		if ends > 0 {
			a.EndsAt = nsTime(ends)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// HandleAlert records what the trigger logic decided for the receipt it
// looked at (assignment created, deduplicated, skipped and why). A newer
// receipt that arrived meanwhile stays pending.
func (c *Controller) HandleAlert(ctx context.Context, a Alert, assignment, outcome string) error {
	_, err := c.db.ExecContext(ctx, `UPDATE alerts SET handled_ns=?, assignment=CASE WHEN ?<>'' THEN ? ELSE assignment END, outcome=? WHERE fingerprint=?`,
		a.lastNs, assignment, assignment, outcome, a.Fingerprint)
	return err
}

// CountCreatedSince: assignments of an origin created since t (daily caps).
func (c *Controller) CountCreatedSince(ctx context.Context, origin string, t time.Time) (int, error) {
	var n int
	err := c.db.QueryRowContext(ctx, `SELECT count(*) FROM assignments WHERE origin=? AND created_ns>=?`, origin, t.UnixNano()).Scan(&n)
	return n, err
}
