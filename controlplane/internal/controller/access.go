package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ADR-0025 (owner, 2026-12-20): GIDEON may ask to see another project in a
// conversation; the owner decides. An approval lets that conversation read
// the other project's repositories (under the usual repository and class
// rules) and its confirmed notes, until the conversation ends or the owner
// removes it. Nothing else widens, and no other conversation.
var AccessSchema = `
CREATE TABLE IF NOT EXISTS access_requests(
  id TEXT PRIMARY KEY,
  conversation TEXT NOT NULL REFERENCES assignments(id),
  project TEXT NOT NULL,
  why TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',     -- what approving would and wouldn't let it read, as the card shows it
  status TEXT NOT NULL CHECK(status IN ('pending','approved','rejected','removed')),
  decided_by TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  decided_ns INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS ar_conv ON access_requests(conversation, status);
`

// AccessRequest is one request, as the owner's card shows it.
type AccessRequest struct {
	ID           string `json:"id"`
	Conversation string `json:"conversation"`
	Project      string `json:"project"`
	Why          string `json:"why"`
	Detail       string `json:"detail"`
	Status       string `json:"status"`
	DecidedBy    string `json:"decided_by,omitempty"`
	CreatedNS    int64  `json:"created_ns"`
	DecidedNS    int64  `json:"decided_ns,omitempty"`
}

// RequestAccess records GIDEON's request from a live execution of a
// conversation. One open request or approval per project.
func (c *Controller) RequestAccess(ctx context.Context, fence int64, id, project, why, detail string) error {
	if len(why) > MaxProposalWhy || len(detail) > MaxProposalBody || project == "" || len(project) > 100 {
		return fmt.Errorf("%w: project 1-100 bytes, why at most %d", ErrPolicy, MaxProposalWhy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		conv, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var own, resp string
		if err := tx.QueryRowContext(ctx, `SELECT project, responsibility FROM assignments WHERE id=?`, conv).Scan(&own, &resp); err != nil {
			return err
		}
		switch {
		case resp != "conversation":
			return fmt.Errorf("%w: only a conversation asks to see another project", ErrPolicy)
		case project == own:
			return fmt.Errorf("%w: %s is this conversation's own project", ErrPolicy, project)
		}
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM access_requests WHERE conversation=? AND project=? AND status IN ('pending','approved')`,
			conv, project).Scan(&open); err != nil {
			return err
		}
		if open > 0 {
			return fmt.Errorf("%w: a request for %s is already pending or approved here", ErrConflict, project)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO access_requests(id, conversation, project, why, detail, status, created_ns) VALUES(?,?,?,?,?,'pending',?)`,
			id, conv, project, why, detail, c.Now().UnixNano())
		return err
	})
}

// AccessRequests lists requests, newest first, by status and conversation ("" for any).
func (c *Controller) AccessRequests(ctx context.Context, status, conversation string) ([]AccessRequest, error) {
	// A request still pending when its conversation ended is moot: not listed.
	rows, err := c.db.QueryContext(ctx, `SELECT r.id, r.conversation, r.project, r.why, r.detail, r.status, r.decided_by, r.created_ns, r.decided_ns
		FROM access_requests r JOIN assignments a ON a.id=r.conversation
		WHERE (?='' OR r.status=?) AND (?='' OR r.conversation=?)
		  AND NOT (r.status='pending' AND a.state IN ('completed','failed','cancelled'))
		ORDER BY r.created_ns DESC LIMIT 200`, status, status, conversation, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AccessRequest{}
	for rows.Next() {
		var a AccessRequest
		if err := rows.Scan(&a.ID, &a.Conversation, &a.Project, &a.Why, &a.Detail, &a.Status, &a.DecidedBy, &a.CreatedNS, &a.DecidedNS); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DecideAccess records the owner's decision (approved, rejected) or removal
// of an approval (removed), and tells the conversation.
func (c *Controller) DecideAccess(ctx context.Context, id, to, by string) error {
	from := "pending"
	switch to {
	case "approved", "rejected":
	case "removed":
		from = "approved"
	default:
		return fmt.Errorf("%w: approved, rejected or removed", ErrPolicy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		var conv, project string
		err := tx.QueryRowContext(ctx, `SELECT r.conversation, r.project FROM access_requests r JOIN assignments a ON a.id=r.conversation
			WHERE r.id=? AND r.status=? AND a.state NOT IN ('completed','failed','cancelled')`, id, from).Scan(&conv, &project)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		} else if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE access_requests SET status=?, decided_by=?, decided_ns=? WHERE id=?`, to, by, c.Now().UnixNano(), id); err != nil {
			return err
		}
		if err := c.touch(ctx, tx, conv); err != nil {
			return err
		}
		note := map[string]string{"approved": "You may now read this project's repositories (under the usual rules) and its confirmed notes, in this conversation only.",
			"rejected": "The owner declined: work from this project's own material, or ask what you need to know.",
			"removed":  "The owner removed this access: this conversation can no longer read that project."}[to]
		content, _ := json.Marshal(map[string]string{"proposal": id, "kind": "access", "title": "See the " + project + " project here", "outcome": to, "result": project, "note": note})
		_, err = c.appendTx(ctx, tx, conv, by, []HistoryEntry{{Kind: "evidence", Content: content}}, DefaultHistoryLimits)
		if errors.Is(err, ErrQuota) || errors.Is(err, ErrPolicy) {
			return nil
		}
		return err
	})
}

// GrantedProjects lists the other projects a conversation may see now:
// approved and not removed, while the conversation hasn't ended.
func (c *Controller) GrantedProjects(ctx context.Context, conversation string) ([]string, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT DISTINCT r.project FROM access_requests r JOIN assignments a ON a.id=r.conversation
		WHERE r.conversation=? AND r.status='approved' AND a.state NOT IN ('completed','failed','cancelled') ORDER BY r.project`, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Granted reports whether a conversation may see project.
func (c *Controller) Granted(ctx context.Context, conversation, project string) (bool, error) {
	ps, err := c.GrantedProjects(ctx, conversation)
	if err != nil {
		return false, err
	}
	for _, p := range ps {
		if strings.EqualFold(p, project) {
			return true, nil
		}
	}
	return false, nil
}
