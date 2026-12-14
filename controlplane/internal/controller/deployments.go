// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// DeploymentsSchema is migration 17 (M4.3, ADR-0016): deployments of
// verified pull requests, each one owner-approved by an exact fingerprint,
// and the suspensions a failure leaves.
const DeploymentsSchema = `
CREATE TABLE IF NOT EXISTS deployments(
  id TEXT PRIMARY KEY,
  build TEXT NOT NULL REFERENCES assignments(id),
  repo TEXT NOT NULL,
  upstream TEXT NOT NULL,
  pr_url TEXT NOT NULL,
  pr_number INTEGER NOT NULL,
  base_branch TEXT NOT NULL,
  base_head TEXT NOT NULL,             -- the base branch's commit when proposed
  head TEXT NOT NULL,                  -- the verified commit
  app TEXT NOT NULL,                   -- the Argo application
  diff TEXT NOT NULL,                  -- exactly what changes (bounded)
  fingerprint TEXT NOT NULL,           -- over all of the above: what the owner approves
  observe_ns INTEGER NOT NULL,         -- how long it must stay healthy
  status TEXT NOT NULL CHECK(status IN ('proposed','approved','merging','syncing','observing','succeeded',
                                         'rolling_back','rolled_back','failed','rejected','expired')),
  merge_commit TEXT NOT NULL DEFAULT '',
  prev_revision TEXT NOT NULL DEFAULT '',
  prev_history_id INTEGER NOT NULL DEFAULT 0,
  step_deadline_ns INTEGER NOT NULL DEFAULT 0,
  healthy_since_ns INTEGER NOT NULL DEFAULT 0,
  detail TEXT NOT NULL DEFAULT '',
  decided_by TEXT NOT NULL DEFAULT '',
  revert_build TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  updated_ns INTEGER NOT NULL,
  expires_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS dep_status ON deployments(status, updated_ns);
CREATE TABLE IF NOT EXISTS deploy_suspensions(
  scope TEXT PRIMARY KEY,              -- a repo id, or '*' for every deployment
  reason TEXT NOT NULL,
  deployment TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL);
`

type Deployment struct {
	ID           string `json:"id"`
	Build        string `json:"build"`
	Repo         string `json:"repo"`
	Upstream     string `json:"upstream"`
	PRURL        string `json:"pr_url"`
	PRNumber     int    `json:"pr_number"`
	BaseBranch   string `json:"base_branch"`
	BaseHead     string `json:"base_head"`
	Head         string `json:"head"`
	App          string `json:"app"`
	Diff         string `json:"diff"`
	DiffInfo     string `json:"diff_info"` // JSON DiffInfo: the whole diff's size, hash and files ("" before migration 20)
	Fingerprint  string `json:"fingerprint"`
	ObserveNS    int64  `json:"observe_ns"`
	Status       string `json:"status"`
	MergeCommit  string `json:"merge_commit"`
	PrevRev      string `json:"prev_revision"`
	PrevHistory  int64  `json:"prev_history_id"`
	StepDL       int64  `json:"step_deadline_ns"`
	HealthySince int64  `json:"healthy_since_ns"`
	Detail       string `json:"detail"`
	DecidedBy    string `json:"decided_by"`
	RevertBuild  string `json:"revert_build"`
	Created      int64  `json:"created_ns"`
	Updated      int64  `json:"updated_ns"`
	Expires      int64  `json:"expires_ns"`
}

const depCols = `id,build,repo,upstream,pr_url,pr_number,base_branch,base_head,head,app,diff,fingerprint,observe_ns,status,merge_commit,
prev_revision,prev_history_id,step_deadline_ns,healthy_since_ns,detail,decided_by,revert_build,created_ns,updated_ns,expires_ns,diff_info`

func scanDeployment(row interface{ Scan(...any) error }) (Deployment, error) {
	var d Deployment
	err := row.Scan(&d.ID, &d.Build, &d.Repo, &d.Upstream, &d.PRURL, &d.PRNumber, &d.BaseBranch, &d.BaseHead, &d.Head, &d.App, &d.Diff,
		&d.Fingerprint, &d.ObserveNS, &d.Status, &d.MergeCommit, &d.PrevRev, &d.PrevHistory, &d.StepDL, &d.HealthySince, &d.Detail,
		&d.DecidedBy, &d.RevertBuild, &d.Created, &d.Updated, &d.Expires, &d.DiffInfo)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// DeploymentFingerprint covers everything the owner approves.
// From migration 20 (red-team F-1) it also covers the whole diff's
// description: its size, its hash and every changed file, so an approval of
// a diff shown only in part still names everything it lets through.
func DeploymentFingerprint(d Deployment) string {
	diff := sha256.Sum256([]byte(d.Diff))
	parts := []string{"deploy-v1", d.Repo, d.Upstream, d.PRURL, fmt.Sprint(d.PRNumber), d.BaseBranch,
		d.BaseHead, d.Head, d.App, hex.EncodeToString(diff[:]), fmt.Sprint(d.ObserveNS)}
	if d.DiffInfo != "" {
		info := sha256.Sum256([]byte(d.DiffInfo))
		parts[0] = "deploy-v2"
		parts = append(parts, hex.EncodeToString(info[:]))
	}
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "sha256:" + hex.EncodeToString(h[:])
}

// ProposeDeployment records a deployment waiting for the owner (24 h).
func (c *Controller) ProposeDeployment(ctx context.Context, d Deployment) (Deployment, error) {
	if !commitRe.MatchString(d.Head) || !commitRe.MatchString(d.BaseHead) || d.PRNumber <= 0 || d.App == "" || d.ObserveNS <= 0 {
		return d, fmt.Errorf("%w: incomplete deployment", ErrPolicy)
	}
	d.Diff, d.DiffInfo = KeepDiff(d.Diff, d.DiffInfo, MaxDeployDiff)
	now := c.Now()
	d.Status, d.Created, d.Updated, d.Expires = "proposed", now.UnixNano(), now.UnixNano(), now.Add(24*time.Hour).UnixNano()
	d.Fingerprint = DeploymentFingerprint(d)
	_, err := c.db.ExecContext(ctx, `INSERT INTO deployments(id,build,repo,upstream,pr_url,pr_number,base_branch,base_head,head,app,diff,fingerprint,
		observe_ns,status,created_ns,updated_ns,expires_ns,diff_info) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		d.ID, d.Build, d.Repo, d.Upstream, d.PRURL, d.PRNumber, d.BaseBranch, d.BaseHead, d.Head, d.App, d.Diff, d.Fingerprint,
		d.ObserveNS, d.Status, d.Created, d.Updated, d.Expires, d.DiffInfo)
	if err != nil {
		return d, fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return d, nil
}

func (c *Controller) GetDeployment(ctx context.Context, id string) (Deployment, error) {
	return scanDeployment(c.db.QueryRowContext(ctx, `SELECT `+depCols+` FROM deployments WHERE id=?`, id))
}

// Deployments lists by status (” = all), newest first.
func (c *Controller) Deployments(ctx context.Context, status string, limit int) ([]Deployment, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT `+depCols+` FROM deployments WHERE (?='' OR status=?) ORDER BY created_ns DESC LIMIT ?`, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Deployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ActiveDeployments are the ones the orchestrator drives.
func (c *Controller) ActiveDeployments(ctx context.Context) ([]Deployment, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT `+depCols+` FROM deployments WHERE status IN ('approved','merging','syncing','observing','rolling_back') ORDER BY created_ns`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DecideDeployment: the owner approves the exact fingerprint (or rejects).
func (c *Controller) DecideDeployment(ctx context.Context, id string, approve bool, fingerprint, by string) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		d, err := scanDeployment(tx.QueryRowContext(ctx, `SELECT `+depCols+` FROM deployments WHERE id=?`, id))
		if err != nil {
			return err
		}
		now := c.Now().UnixNano()
		switch {
		case d.Status != "proposed":
			return fmt.Errorf("%w: deployment is %s", ErrConflict, d.Status)
		case now >= d.Expires:
			_, err := tx.ExecContext(ctx, `UPDATE deployments SET status='expired', updated_ns=? WHERE id=?`, now, id)
			if err != nil {
				return err
			}
			return fmt.Errorf("%w: the proposal expired", ErrConflict)
		case approve && fingerprint != d.Fingerprint:
			return fmt.Errorf("%w: the approval is for a different effect", ErrConflict)
		}
		st := "rejected"
		if approve {
			st = "approved"
		}
		_, err = tx.ExecContext(ctx, `UPDATE deployments SET status=?, decided_by=?, updated_ns=? WHERE id=? AND status='proposed'`, st, by, now, id)
		return err
	})
}

// DeploymentStep records a transition (from the expected state only).
type DeploymentStep struct {
	From, To                   string
	Detail                     string
	MergeCommit, PrevRev       *string
	PrevHistory                *int64
	StepDeadline, HealthySince *int64
	RevertBuild                *string
}

func (c *Controller) StepDeployment(ctx context.Context, id string, s DeploymentStep) error {
	set := []string{"status=?", "updated_ns=?"}
	args := []any{s.To, c.Now().UnixNano()}
	if s.Detail != "" {
		set, args = append(set, "detail=?"), append(args, s.Detail)
	}
	for col, v := range map[string]*string{"merge_commit": s.MergeCommit, "prev_revision": s.PrevRev, "revert_build": s.RevertBuild} {
		if v != nil {
			set, args = append(set, col+"=?"), append(args, *v)
		}
	}
	for col, v := range map[string]*int64{"prev_history_id": s.PrevHistory, "step_deadline_ns": s.StepDeadline, "healthy_since_ns": s.HealthySince} {
		if v != nil {
			set, args = append(set, col+"=?"), append(args, *v)
		}
	}
	args = append(args, id, s.From)
	res, err := c.db.ExecContext(ctx, `UPDATE deployments SET `+strings.Join(set, ",")+` WHERE id=? AND status=?`, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrTransition
	}
	return nil
}

// ExpireDeployments ends proposals nobody decided in time.
func (c *Controller) ExpireDeployments(ctx context.Context) error {
	now := c.Now().UnixNano()
	_, err := c.db.ExecContext(ctx, `UPDATE deployments SET status='expired', updated_ns=? WHERE status='proposed' AND expires_ns<=?`, now, now)
	return err
}

// --- suspensions ---

func (c *Controller) SuspendDeployments(ctx context.Context, scope, reason, deployment string) error {
	_, err := c.db.ExecContext(ctx, `INSERT INTO deploy_suspensions(scope,reason,deployment,created_ns) VALUES(?,?,?,?)
		ON CONFLICT(scope) DO UPDATE SET reason=excluded.reason, deployment=excluded.deployment, created_ns=excluded.created_ns`,
		scope, reason, deployment, c.Now().UnixNano())
	return err
}

// DeploymentsSuspended: the reason a repo's deployments are suspended (” = not).
func (c *Controller) DeploymentsSuspended(ctx context.Context, repo string) (string, error) {
	var why string
	err := c.db.QueryRowContext(ctx, `SELECT reason FROM deploy_suspensions WHERE scope IN ('*', ?) ORDER BY scope='*' DESC LIMIT 1`, repo).Scan(&why)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return why, err
}

type Suspension struct {
	Scope      string `json:"scope"`
	Reason     string `json:"reason"`
	Deployment string `json:"deployment"`
	Created    int64  `json:"created_ns"`
}

func (c *Controller) Suspensions(ctx context.Context) ([]Suspension, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT scope,reason,deployment,created_ns FROM deploy_suspensions ORDER BY created_ns DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Suspension{}
	for rows.Next() {
		var s Suspension
		if err := rows.Scan(&s.Scope, &s.Reason, &s.Deployment, &s.Created); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (c *Controller) ResumeDeployments(ctx context.Context, scope string) error {
	res, err := c.db.ExecContext(ctx, `DELETE FROM deploy_suspensions WHERE scope=?`, scope)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ProposeDeploymentA3 records a deployment the owner's standing A3 grant
// approves (ADR-0017): it starts approved, decided by the policy.
func (c *Controller) ProposeDeploymentA3(ctx context.Context, d Deployment, policyVersion string) (Deployment, error) {
	d, err := c.ProposeDeployment(ctx, d)
	if err != nil {
		return d, err
	}
	_, err = c.db.ExecContext(ctx, `UPDATE deployments SET status='approved', decided_by=?, updated_ns=? WHERE id=? AND status='proposed'`,
		"policy:"+policyVersion+":A3", c.Now().UnixNano(), d.ID)
	d.Status = "approved"
	return d, err
}

// PromotionEvidence is what Familiar's own records say about deploying one
// repository (M5.3): never a worker's claim.
type PromotionEvidence struct {
	Repo              string         `json:"repo"`
	Deployments       map[string]int `json:"deployments"` // by final status
	PreconditionFails int            `json:"precondition_refusals"`
	Suspensions       int            `json:"suspensions_now"`
	Builds            int            `json:"builds"`
	CorrectionRounds  int            `json:"correction_rounds"`
	OwnerRejections   int            `json:"owner_rejections"`
	LastFailureNS     int64          `json:"last_failure_ns"`
	FirstDeployNS     int64          `json:"first_deploy_ns"`
}

func (c *Controller) PromotionEvidence(ctx context.Context, repo string) (PromotionEvidence, error) {
	ev := PromotionEvidence{Repo: repo, Deployments: map[string]int{}}
	rows, err := c.db.QueryContext(ctx, `SELECT status, count(*), COALESCE(min(created_ns),0) FROM deployments WHERE repo=? GROUP BY status`, repo)
	if err != nil {
		return ev, err
	}
	for rows.Next() {
		var st string
		var n int
		var first int64
		if err := rows.Scan(&st, &n, &first); err != nil {
			rows.Close()
			return ev, err
		}
		ev.Deployments[st] = n
		if first > 0 && (ev.FirstDeployNS == 0 || first < ev.FirstDeployNS) {
			ev.FirstDeployNS = first
		}
	}
	rows.Close()
	ev.OwnerRejections = ev.Deployments["rejected"]
	q := func(sql string, dst any, args ...any) {
		if err == nil {
			err = c.db.QueryRowContext(ctx, sql, args...).Scan(dst)
		}
	}
	q(`SELECT count(*) FROM deployments WHERE repo=? AND status='failed' AND detail LIKE 'precondition:%'`, &ev.PreconditionFails, repo)
	q(`SELECT COALESCE(max(updated_ns),0) FROM deployments WHERE repo=? AND status IN ('failed','rolled_back') AND detail NOT LIKE 'precondition:%'`, &ev.LastFailureNS, repo)
	q(`SELECT count(*) FROM deploy_suspensions WHERE scope IN (?, '*')`, &ev.Suspensions, repo)
	q(`SELECT count(*) FROM builds WHERE repo=?`, &ev.Builds, repo)
	q(`SELECT COALESCE(sum(a.corrections),0) FROM builds b JOIN assignments a ON a.id=b.assignment_id WHERE b.repo=?`, &ev.CorrectionRounds, repo)
	return ev, err
}
