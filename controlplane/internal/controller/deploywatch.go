// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// DeployWatchSchema is migration 24 (ADR-0021 §7, the Watch tier): after the
// owner merges a deploy build's pull request on a deploy repository with a
// watched application, Familiar follows the application until it runs the
// merge commit healthily for the observation window, or isn't healthy, or
// never gets there. It only reads; the owner merged, and Argo CD synced.
const DeployWatchSchema = `
CREATE TABLE IF NOT EXISTS deploy_watch(
  build TEXT PRIMARY KEY REFERENCES assignments(id),
  conversation TEXT NOT NULL,
  repo TEXT NOT NULL,
  app TEXT NOT NULL,
  commit_sha TEXT NOT NULL,
  observe_ns INTEGER NOT NULL,
  healthy_since_ns INTEGER NOT NULL DEFAULT 0,
  done INTEGER NOT NULL DEFAULT 0,
  checked_ns INTEGER NOT NULL DEFAULT 0,
  created_ns INTEGER NOT NULL);
`

// DeployWatch is one merged deploy whose rollout is being followed.
type DeployWatch struct {
	Build, Conversation, Repo, App, Commit string
	Observe                                time.Duration
	HealthySince, Created                  int64
}

// deployQuiet: how long after the merge the application may take to run the
// merge commit before the watch stops and says so.
const deployQuiet = 30 * time.Minute

// StartDeployWatch begins following a merged deploy (idempotent).
func (c *Controller) StartDeployWatch(ctx context.Context, build, repo, app, commit string, observe time.Duration) error {
	thread, err := c.ThreadOf(ctx, build)
	if err != nil {
		return err
	}
	_, err = c.db.ExecContext(ctx, `INSERT OR IGNORE INTO deploy_watch(build,conversation,repo,app,commit_sha,observe_ns,created_ns) VALUES(?,?,?,?,?,?,?)`,
		build, thread, repo, app, commit, int64(observe), c.Now().UnixNano())
	return err
}

// DeployWatchDue lists deploy watches not looked at for `every`.
func (c *Controller) DeployWatchDue(ctx context.Context, every time.Duration) ([]DeployWatch, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT build,conversation,repo,app,commit_sha,observe_ns,healthy_since_ns,created_ns FROM deploy_watch
		WHERE done=0 AND checked_ns < ? ORDER BY checked_ns LIMIT 20`, c.Now().Add(-every).UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeployWatch
	for rows.Next() {
		var d DeployWatch
		var obs int64
		if err := rows.Scan(&d.Build, &d.Conversation, &d.Repo, &d.App, &d.Commit, &obs, &d.HealthySince, &d.Created); err != nil {
			return nil, err
		}
		d.Observe = time.Duration(obs)
		out = append(out, d)
	}
	return out, rows.Err()
}

// ObserveDeploy records one look at a watched application. Running the merge
// commit, synced and healthy for the observation window: "deployed" (reported,
// not waking). Running it but not healthy (Degraded, Missing), or not running
// it after deployQuiet: "deploy_unhealthy" or "deploy_not_seen", which wake
// the conversation (GIDEON diagnoses, and may propose a revert). It returns
// the event, if any.
func (c *Controller) ObserveDeploy(ctx context.Context, d DeployWatch, sync, health, revision string, lim HistoryLimits) (string, error) {
	kind := ""
	err := c.tx(ctx, func(tx *sql.Tx) error {
		now := c.Now()
		since := d.HealthySince
		running := revision == d.Commit
		switch {
		case running && sync == "Synced" && health == "Healthy":
			if since == 0 {
				since = now.UnixNano()
			}
			if now.Sub(time.Unix(0, since)) >= d.Observe {
				kind = "deployed"
			}
		case running && (health == "Degraded" || health == "Missing"):
			kind = "deploy_unhealthy"
		default:
			since = 0
			if now.Sub(time.Unix(0, d.Created)) > deployQuiet {
				kind = "deploy_not_seen"
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deploy_watch SET checked_ns=?, healthy_since_ns=?, done=?, outcome=? WHERE build=?`,
			now.UnixNano(), since, boolInt(kind != ""), kind, d.Build); err != nil {
			return err
		}
		if kind == "" {
			return nil
		}
		var class string
		if err := tx.QueryRowContext(ctx, `SELECT context_class FROM assignments WHERE id=?`, d.Build).Scan(&class); err != nil {
			return err
		}
		ev := ForgeEvent{Kind: kind, Build: d.Build, Commit: d.Commit, App: d.App, Health: health, Note: forgeNote}
		content, _ := json.Marshal(ev)
		if _, err := c.appendTx(ctx, tx, d.Conversation, "forge:"+d.Build, []HistoryEntry{{Kind: "evidence", Content: content, Class: class}}, lim); err != nil {
			return err
		}
		if kind == "deployed" || d.Conversation == d.Build {
			return nil
		}
		var st State
		if err := tx.QueryRowContext(ctx, `SELECT state FROM assignments WHERE id=?`, d.Conversation).Scan(&st); err != nil {
			return err
		}
		if st == Blocked {
			return c.move(ctx, tx, d.Conversation, Queued, "forge: "+kind+" "+d.App, "")
		}
		return nil
	})
	return kind, err
}

// WatchedRollout is a watched rollout for the Deployments page: an app the
// owner deploys by merging its deploy pull request, which Familiar follows
// until it runs healthy (ADR-0021 §7).
type WatchedRollout struct {
	Build        string `json:"build"`
	Conversation string `json:"conversation"`
	Repo         string `json:"repo"`
	App          string `json:"app"`
	Commit       string `json:"commit"`
	Objective    string `json:"objective"`
	PRURL        string `json:"pr_url,omitempty"`
	Outcome      string `json:"outcome"` // "" while watching; deployed, deploy_unhealthy, deploy_not_seen, ended
	HealthySince int64  `json:"healthy_since_ns,omitempty"`
	CreatedNS    int64  `json:"created_ns"`
	CheckedNS    int64  `json:"checked_ns,omitempty"`
}

// WatchedRollouts lists watched rollouts, newest first.
func (c *Controller) WatchedRollouts(ctx context.Context, limit int) ([]WatchedRollout, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT w.build, w.conversation, w.repo, w.app, w.commit_sha, a.objective, COALESCE(b.pr_url,''),
		w.outcome, w.healthy_since_ns, w.created_ns, w.checked_ns
		FROM deploy_watch w JOIN assignments a ON a.id=w.build LEFT JOIN builds b ON b.assignment_id=w.build
		ORDER BY w.created_ns DESC LIMIT ?`, min(max(limit, 1), 200))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WatchedRollout{}
	for rows.Next() {
		var w WatchedRollout
		if err := rows.Scan(&w.Build, &w.Conversation, &w.Repo, &w.App, &w.Commit, &w.Objective, &w.PRURL, &w.Outcome, &w.HealthySince, &w.CreatedNS, &w.CheckedNS); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}
