// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ThreadProposalsSchema is migration 23 (ADR-0021 §4–§6): the next steps
// GIDEON proposes in a conversation besides a new build, for the owner to
// decide. "changes": a follow-up build on a build's pull request (the "Ask for
// changes" button, proposed with its text). "owner_action": a change GIDEON
// may not make itself, written out exactly (a CI workflow, a repository
// setting); the owner does it, then marks it done. "tag": a release tag on the
// merge commit of a merged build (commit_sha, fixed when proposed). A created
// tag's release runs are watched (release_watch) until they finish.
const ThreadProposalsSchema = `
CREATE TABLE IF NOT EXISTS thread_proposals(
  id TEXT PRIMARY KEY,
  conversation TEXT NOT NULL REFERENCES assignments(id),
  kind TEXT NOT NULL CHECK(kind IN ('changes','owner_action','tag')),
  build TEXT NOT NULL DEFAULT '',          -- changes: the build whose pull request changes; tag: the merged build
  title TEXT NOT NULL,
  body TEXT NOT NULL,                      -- changes: the request; owner_action: the exact change; tag: the tag
  commit_sha TEXT NOT NULL DEFAULT '',     -- tag: the commit it goes on
  why TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL CHECK(status IN ('pending','approved','rejected','done')),
  result TEXT NOT NULL DEFAULT '',         -- changes: the follow-up build it started
  decided_by TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  decided_ns INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS tp_status ON thread_proposals(status, created_ns);
CREATE TABLE IF NOT EXISTS release_watch(
  proposal TEXT PRIMARY KEY REFERENCES thread_proposals(id),
  conversation TEXT NOT NULL,
  build TEXT NOT NULL,
  repo TEXT NOT NULL,
  tag TEXT NOT NULL,
  commit_sha TEXT NOT NULL,
  done INTEGER NOT NULL DEFAULT 0,
  checked_ns INTEGER NOT NULL DEFAULT 0,
  created_ns INTEGER NOT NULL);
`

// ThreadProposal is one proposed next step.
type ThreadProposal struct {
	ID           string `json:"id"`
	Conversation string `json:"conversation"`
	Kind         string `json:"kind"`
	Build        string `json:"build,omitempty"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	Commit       string `json:"commit,omitempty"`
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
	case p.Kind != "changes" && p.Kind != "owner_action" && p.Kind != "tag":
		return fmt.Errorf("%w: kind is changes, owner_action or tag", ErrPolicy)
	case p.Kind == "tag" && !ReleaseTagRe.MatchString(p.Body):
		return fmt.Errorf("%w: a release tag is vX.Y.Z (optionally -pre)", ErrPolicy)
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
		if p.Kind == "tag" {
			thread, err := c.threadOf(ctx, tx, p.Build)
			if err != nil {
				return err
			}
			if thread != conv {
				return fmt.Errorf("%w: %s is not a build of this conversation", ErrPolicy, p.Build)
			}
			var merged int
			var mergeCommit, baseV string
			err = tx.QueryRowContext(ctx, `SELECT merged, merge_commit, base_verdict FROM forge_watch WHERE assignment_id=?`, p.Build).Scan(&merged, &mergeCommit, &baseV)
			if errors.Is(err, sql.ErrNoRows) || merged != 1 || !commitRe.MatchString(mergeCommit) {
				return fmt.Errorf("%w: %s's pull request isn't merged (as far as Familiar has seen)", ErrPolicy, p.Build)
			} else if err != nil {
				return err
			}
			if baseV == "failed" {
				return fmt.Errorf("%w: the checks after %s's merge failed: fix that before tagging", ErrPolicy, p.Build)
			}
			p.Commit = mergeCommit
		}
		var pending int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM thread_proposals WHERE conversation=? AND status='pending'`, conv).Scan(&pending); err != nil {
			return err
		}
		if pending >= 3 {
			return fmt.Errorf("%w: three proposals already wait for the owner", ErrQuota)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO thread_proposals(id,conversation,kind,build,title,body,commit_sha,why,status,created_ns) VALUES(?,?,?,?,?,?,?,?,'pending',?)`,
			id, conv, p.Kind, p.Build, p.Title, p.Body, p.Commit, p.Why, c.Now().UnixNano())
		return err
	})
}

// ThreadProposals lists proposals by status ("" for all), newest first.
func (c *Controller) ThreadProposals(ctx context.Context, status string) ([]ThreadProposal, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id,conversation,kind,build,title,body,commit_sha,why,status,result,created_ns FROM thread_proposals
		WHERE ?='' OR status=? ORDER BY created_ns DESC LIMIT 200`, status, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ThreadProposal{}
	for rows.Next() {
		var p ThreadProposal
		if err := rows.Scan(&p.ID, &p.Conversation, &p.Kind, &p.Build, &p.Title, &p.Body, &p.Commit, &p.Why, &p.Status, &p.Result, &p.CreatedNS); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetThreadProposal returns one proposal (ErrNotFound if none).
func (c *Controller) GetThreadProposal(ctx context.Context, id string) (ThreadProposal, error) {
	var p ThreadProposal
	err := c.db.QueryRowContext(ctx, `SELECT id,conversation,kind,build,title,body,commit_sha,why,status,result,created_ns FROM thread_proposals WHERE id=?`, id).
		Scan(&p.ID, &p.Conversation, &p.Kind, &p.Build, &p.Title, &p.Body, &p.Commit, &p.Why, &p.Status, &p.Result, &p.CreatedNS)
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
		if err := c.touch(ctx, tx, conv); err != nil {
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
	// ADR-0023 §2–§3: a retried build's original, its last change, and what
	// it needs (the Wait class).
	RetryOf   string `json:"retry_of,omitempty"`
	UpdatedNS int64  `json:"updated_ns"`
	Reason    string `json:"reason,omitempty"`
}

// ThreadBuilds lists the builds a conversation started, and their
// follow-ups, oldest first (ADR-0021 §1).
func (c *Controller) ThreadBuilds(ctx context.Context, conv string) ([]ThreadBuild, error) {
	rows, err := c.db.QueryContext(ctx, `WITH RECURSIVE t(id) AS (
			SELECT build FROM build_proposals WHERE conversation=? AND status='approved' AND build<>''
			UNION SELECT b.assignment_id FROM builds b JOIN t ON b.follows=t.id OR b.retry_of=t.id)
		SELECT b.assignment_id, b.repo, a.state, a.objective, b.follows, b.pr_url, b.candidate,
		       COALESCE(w.head_verdict,''), COALESCE(w.merged,0), COALESCE(w.base_verdict,''), b.created_ns,
		       b.retry_of, a.updated_ns, a.reason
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
			&b.HeadVerdict, &merged, &b.BaseVerdict, &b.CreatedNS, &b.RetryOf, &b.UpdatedNS, &b.Reason); err != nil {
			return nil, err
		}
		b.Merged = merged == 1
		out = append(out, b)
	}
	return out, rows.Err()
}

// ReleaseTagRe is a release tag Familiar may propose: vX.Y.Z, optionally a
// pre-release suffix (the forge broker checks the same).
var ReleaseTagRe = regexp.MustCompile(`^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z][0-9A-Za-z.-]{0,40})?$`)

// StartReleaseWatch records a created tag whose release runs the watcher
// follows (ADR-0021 §6), reported into the tag proposal's conversation.
func (c *Controller) StartReleaseWatch(ctx context.Context, p ThreadProposal, repo string) error {
	_, err := c.db.ExecContext(ctx, `INSERT OR IGNORE INTO release_watch(proposal,conversation,build,repo,tag,commit_sha,created_ns) VALUES(?,?,?,?,?,?,?)`,
		p.ID, p.Conversation, p.Build, repo, p.Body, p.Commit, c.Now().UnixNano())
	return err
}

// ReleaseWatch is a created tag whose release is being followed.
type ReleaseWatch struct {
	Proposal, Conversation, Build, Repo, Tag, Commit string
	CreatedNS                                        int64
}

// ReleaseWatchDue lists release watches not looked at for `every`.
func (c *Controller) ReleaseWatchDue(ctx context.Context, every time.Duration) ([]ReleaseWatch, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT proposal,conversation,build,repo,tag,commit_sha,created_ns FROM release_watch
		WHERE done=0 AND checked_ns < ? ORDER BY checked_ns LIMIT 20`, c.Now().Add(-every).UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReleaseWatch
	for rows.Next() {
		var r ReleaseWatch
		if err := rows.Scan(&r.Proposal, &r.Conversation, &r.Build, &r.Repo, &r.Tag, &r.Commit, &r.CreatedNS); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// releaseQuiet is how long a tag may go without a finished release run
// before the watcher stops and says so.
const releaseQuiet = 2 * time.Hour

// ObserveRelease records one look at a tag's release runs: verdict "" while
// they run (or none has started), passed or failed. A final verdict, or
// releaseQuiet with none, ends the watch and is reported into the
// conversation, waking it (the next step is GIDEON's to propose).
func (c *Controller) ObserveRelease(ctx context.Context, r ReleaseWatch, verdict string, failed []CheckRef, lim HistoryLimits) (string, error) {
	kind := ""
	err := c.tx(ctx, func(tx *sql.Tx) error {
		now := c.Now()
		switch {
		case verdict == "passed":
			kind = "released"
		case verdict == "failed":
			kind = "release_failed"
		case now.Sub(time.Unix(0, r.CreatedNS)) > releaseQuiet:
			kind = "release_not_seen"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE release_watch SET checked_ns=?, done=? WHERE proposal=?`, now.UnixNano(), boolInt(kind != ""), r.Proposal); err != nil {
			return err
		}
		if kind == "" {
			return nil
		}
		var class string
		if err := tx.QueryRowContext(ctx, `SELECT context_class FROM assignments WHERE id=?`, r.Build).Scan(&class); err != nil {
			return err
		}
		content, _ := json.Marshal(ForgeEvent{Kind: kind, Build: r.Build, Tag: r.Tag, Commit: r.Commit, Failed: failed, Note: forgeNote})
		if _, err := c.appendTx(ctx, tx, r.Conversation, "forge:"+r.Build, []HistoryEntry{{Kind: "evidence", Content: content, Class: class}}, lim); err != nil {
			return err
		}
		var st State
		if err := tx.QueryRowContext(ctx, `SELECT state FROM assignments WHERE id=?`, r.Conversation).Scan(&st); err != nil {
			return err
		}
		if st == Blocked {
			return c.move(ctx, tx, r.Conversation, Queued, "forge: "+kind+" "+r.Tag, "")
		}
		return nil
	})
	return kind, err
}

// resumeDeadline: a resumed conversation's deadline is at least this far off,
// or the approval's lifetime if that is set (ADR-0022 §2).
const resumeDeadline = 7 * 24 * time.Hour

// ResumeConversation puts a failed conversation back to waiting for the owner
// (owner, 2026-12-18: faults in Familiar had ended conversations mid-thread).
// Only a conversation (responsibility "conversation", no parent); the failure
// count restarts, and the deadline moves out if it is near. What failing
// ended (pending approvals, research requests, access to other projects)
// stays ended; its history,
// builds and proposals are as they were. The owner's next message runs it.
func (c *Controller) ResumeConversation(ctx context.Context, id, by string) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		var st State
		var resp string
		var parent sql.NullString
		var deadline int64
		var reason string
		err := tx.QueryRowContext(ctx, `SELECT state, responsibility, parent_id, deadline_ns, reason FROM assignments WHERE id=?`, id).Scan(&st, &resp, &parent, &deadline, &reason)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if resp != "conversation" || parent.Valid {
			return fmt.Errorf("%w: only a conversation can be resumed", ErrPolicy)
		}
		// A failed conversation, or one that expired (ADR-0022 §2: the
		// approval's lifetime lapsed; resuming is the owner's fresh approval).
		if st != Failed && !(st == Cancelled && strings.HasPrefix(reason, ExpiredReason)) {
			return fmt.Errorf("%w: the conversation is %s, not failed or expired", ErrTransition, st)
		}
		now := c.Now()
		life := resumeDeadline
		if c.cfg.ApprovalLifetime > 0 {
			life = c.cfg.ApprovalLifetime
		}
		if min := now.Add(life).UnixNano(); deadline < min {
			deadline = min
		}
		// Not through move: terminal states have no exits in the transition
		// table (an invariant its test keeps), and this is the one deliberate
		// exception, taken only here, recorded as an event like any move.
		res, err := tx.ExecContext(ctx, `UPDATE assignments SET state=?, version=version+1, reason=?, updated_ns=?, failures=0, deadline_ns=?
			WHERE id=? AND state=?`, Blocked, "resumed by "+by, now.UnixNano(), deadline, id, st)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO events(assignment_id,from_state,to_state,reason,at_ns) VALUES(?,?,?,?,?)`,
			id, st, Blocked, "resumed by "+by, now.UnixNano())
		if err != nil {
			return err
		}
		// Access to other projects lasted "until it ends" (ADR-0025), and it
		// ended: a resumed conversation asks again (red-team 2026-12-20, C1).
		// Requests still pending when it ended are moot for good.
		_, err = tx.ExecContext(ctx, `UPDATE access_requests SET status='removed', decided_by=?, decided_ns=?
			WHERE conversation=? AND status IN ('pending','approved')`, "ended: "+string(st), now.UnixNano(), id)
		return err
	})
}
