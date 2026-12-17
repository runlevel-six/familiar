// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ThreadProposalsSchema is migration 23 (ADR-0021 §4–§5): the next steps
// GIDEON proposes in a conversation besides a new build, for the owner to
// decide. "changes": a follow-up build on a build's pull request (the "Ask for
// changes" button, proposed with its text). "owner_action": a change GIDEON
// may not make itself, written out exactly (a CI workflow, a repository
// setting); the owner does it, then marks it done.
const ThreadProposalsSchema = `
CREATE TABLE IF NOT EXISTS thread_proposals(
  id TEXT PRIMARY KEY,
  conversation TEXT NOT NULL REFERENCES assignments(id),
  kind TEXT NOT NULL CHECK(kind IN ('changes','owner_action')),
  build TEXT NOT NULL DEFAULT '',          -- changes: the build whose pull request changes
  title TEXT NOT NULL,
  body TEXT NOT NULL,                      -- changes: the request; owner_action: the exact change
  why TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL CHECK(status IN ('pending','approved','rejected','done')),
  result TEXT NOT NULL DEFAULT '',         -- changes: the follow-up build it started
  decided_by TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  decided_ns INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS tp_status ON thread_proposals(status, created_ns);
`

// ThreadProposal is one proposed next step.
type ThreadProposal struct {
	ID           string `json:"id"`
	Conversation string `json:"conversation"`
	Kind         string `json:"kind"`
	Build        string `json:"build,omitempty"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	Why          string `json:"why,omitempty"`
	Status       string `json:"status"`
	Result       string `json:"result,omitempty"`
	CreatedNS    int64  `json:"created_ns"`
}

// Bounds on what GIDEON writes into a proposal.
const (
	MaxProposalTitle = 200
	MaxProposalBody  = 8000
	MaxProposalWhy   = 2000
)

// ProposeThreadStep records a proposal from a live conversation execution.
// A "changes" proposal must name a build of this conversation's thread whose
// pull request is open for changes (completed, with a pull request), so the
// owner is never shown one that can't run.
func (c *Controller) ProposeThreadStep(ctx context.Context, fence int64, id string, p ThreadProposal) error {
	p.Title, p.Body, p.Why = strings.TrimSpace(p.Title), strings.TrimSpace(p.Body), strings.TrimSpace(p.Why)
	switch {
	case p.Kind != "changes" && p.Kind != "owner_action":
		return fmt.Errorf("%w: kind is changes or owner_action", ErrPolicy)
	case p.Title == "" || len(p.Title) > MaxProposalTitle:
		return fmt.Errorf("%w: title 1-%d bytes", ErrPolicy, MaxProposalTitle)
	case p.Body == "" || len(p.Body) > MaxProposalBody:
		return fmt.Errorf("%w: body 1-%d bytes", ErrPolicy, MaxProposalBody)
	case len(p.Why) > MaxProposalWhy:
		return fmt.Errorf("%w: why at most %d bytes", ErrPolicy, MaxProposalWhy)
	case p.Kind == "owner_action" && p.Build != "":
		return fmt.Errorf("%w: an owner action names no build", ErrPolicy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		conv, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		if p.Kind == "changes" {
			thread, err := c.threadOf(ctx, tx, p.Build)
			if err != nil {
				return err
			}
			if thread != conv {
				return fmt.Errorf("%w: %s is not a build of this conversation", ErrPolicy, p.Build)
			}
			var st State
			var pr string
			var noPR bool
			err = tx.QueryRowContext(ctx, `SELECT a.state,b.pr_url,b.no_pr FROM assignments a JOIN builds b ON b.assignment_id=a.id WHERE a.id=?`, p.Build).Scan(&st, &pr, &noPR)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: no build %s", ErrPolicy, p.Build)
			} else if err != nil {
				return err
			}
			if st != Completed || pr == "" || noPR {
				return fmt.Errorf("%w: changes can be asked of a completed build with a pull request (%s is %s)", ErrPolicy, p.Build, st)
			}
		}
		var pending int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM thread_proposals WHERE conversation=? AND status='pending'`, conv).Scan(&pending); err != nil {
			return err
		}
		if pending >= 3 {
			return fmt.Errorf("%w: three proposals already wait for the owner", ErrQuota)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO thread_proposals(id,conversation,kind,build,title,body,why,status,created_ns) VALUES(?,?,?,?,?,?,?,'pending',?)`,
			id, conv, p.Kind, p.Build, p.Title, p.Body, p.Why, c.Now().UnixNano())
		return err
	})
}

// ThreadProposals lists proposals by status ("" for all), newest first.
func (c *Controller) ThreadProposals(ctx context.Context, status string) ([]ThreadProposal, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id,conversation,kind,build,title,body,why,status,result,created_ns FROM thread_proposals
		WHERE ?='' OR status=? ORDER BY created_ns DESC LIMIT 200`, status, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ThreadProposal{}
	for rows.Next() {
		var p ThreadProposal
		if err := rows.Scan(&p.ID, &p.Conversation, &p.Kind, &p.Build, &p.Title, &p.Body, &p.Why, &p.Status, &p.Result, &p.CreatedNS); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetThreadProposal returns one proposal (ErrNotFound if none).
func (c *Controller) GetThreadProposal(ctx context.Context, id string) (ThreadProposal, error) {
	var p ThreadProposal
	err := c.db.QueryRowContext(ctx, `SELECT id,conversation,kind,build,title,body,why,status,result,created_ns FROM thread_proposals WHERE id=?`, id).
		Scan(&p.ID, &p.Conversation, &p.Kind, &p.Build, &p.Title, &p.Body, &p.Why, &p.Status, &p.Result, &p.CreatedNS)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// DecideThreadProposal settles a pending proposal: approved (with the build
// it started), done (an owner action the owner carried out) or rejected. The
// outcome goes into the conversation as evidence, so GIDEON knows it on its
// next turn; it doesn't wake the conversation.
func (c *Controller) DecideThreadProposal(ctx context.Context, id, status, result, by string, lim HistoryLimits) error {
	if status != "approved" && status != "rejected" && status != "done" {
		return fmt.Errorf("%w: status", ErrPolicy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		var conv, kind, title string
		if err := tx.QueryRowContext(ctx, `SELECT conversation, kind, title FROM thread_proposals WHERE id=? AND status='pending'`, id).Scan(&conv, &kind, &title); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrConflict
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE thread_proposals SET status=?, result=?, decided_by=?, decided_ns=? WHERE id=?`,
			status, result, by, c.Now().UnixNano(), id); err != nil {
			return err
		}
		content, _ := json.Marshal(map[string]string{"proposal": id, "kind": kind, "title": title, "outcome": status, "result": result,
			"note": "The owner's decision on a step you proposed."})
		_, err := c.appendTx(ctx, tx, conv, "owner:"+strings.TrimPrefix(by, "owner:"), []HistoryEntry{{Kind: "evidence", Content: content}}, lim)
		return err
	})
}

// ThreadBuild is one build of a conversation's thread, with what the
// watcher last saw of its pull request.
type ThreadBuild struct {
	Assignment  string `json:"assignment"`
	Repo        string `json:"repo"`
	State       string `json:"state"`
	Objective   string `json:"objective"`
	Follows     string `json:"follows,omitempty"`
	PRURL       string `json:"pr_url,omitempty"`
	Candidate   string `json:"candidate,omitempty"`
	HeadVerdict string `json:"head_verdict,omitempty"`
	Merged      bool   `json:"merged"`
	BaseVerdict string `json:"base_verdict,omitempty"`
	CreatedNS   int64  `json:"created_ns"`
}

// ThreadBuilds lists the builds a conversation started, and their
// follow-ups, oldest first (ADR-0021 §1).
func (c *Controller) ThreadBuilds(ctx context.Context, conv string) ([]ThreadBuild, error) {
	rows, err := c.db.QueryContext(ctx, `WITH RECURSIVE t(id) AS (
			SELECT build FROM build_proposals WHERE conversation=? AND status='approved' AND build<>''
			UNION SELECT b.assignment_id FROM builds b JOIN t ON b.follows=t.id)
		SELECT b.assignment_id, b.repo, a.state, a.objective, b.follows, b.pr_url, b.candidate,
		       COALESCE(w.head_verdict,''), COALESCE(w.merged,0), COALESCE(w.base_verdict,''), b.created_ns
		FROM t JOIN builds b ON b.assignment_id=t.id JOIN assignments a ON a.id=b.assignment_id
		LEFT JOIN forge_watch w ON w.assignment_id=b.assignment_id
		ORDER BY b.created_ns LIMIT 100`, conv)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ThreadBuild{}
	for rows.Next() {
		var b ThreadBuild
		var merged int
		if err := rows.Scan(&b.Assignment, &b.Repo, &b.State, &b.Objective, &b.Follows, &b.PRURL, &b.Candidate,
			&b.HeadVerdict, &merged, &b.BaseVerdict, &b.CreatedNS); err != nil {
			return nil, err
		}
		b.Merged = merged == 1
		out = append(out, b)
	}
	return out, rows.Err()
}
