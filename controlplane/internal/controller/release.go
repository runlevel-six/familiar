// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// Releases (ADR-0010): the only way text leaves a private context for public
// research. A private worker may propose a brief; only the authenticated
// owner can release it, bound to its exact bytes and destinations. A release
// is single-use (it creates exactly one research assignment, a child of the
// conversation, labelled internal-shareable, with no access to the
// conversation's history), expires, and can be revoked (which also cancels
// its research).
//
// R4 (no bypass): paragraphs of text that private workers wrote (history
// entries, artifacts) are indexed by digest; text matching them is refused
// as the objective of a new shareable assignment or as an owner message to
// one. Exact copies only: a human rewording text is the owner's decision,
// not an automatic downgrade.

const ReleaseSchema = `
CREATE TABLE IF NOT EXISTS releases(
  id TEXT PRIMARY KEY,
  origin_assignment TEXT NOT NULL REFERENCES assignments(id),
  brief TEXT NOT NULL,
  brief_sha256 TEXT NOT NULL,
  destinations TEXT NOT NULL,       -- JSON list
  status TEXT NOT NULL CHECK(status IN ('pending','used','rejected','revoked','expired')),
  requested_by TEXT NOT NULL,       -- execution:<fence>
  decided_by TEXT NOT NULL DEFAULT '',
  child_assignment TEXT NOT NULL DEFAULT '',
  policy_version TEXT NOT NULL DEFAULT '',
  expires_ns INTEGER NOT NULL,
  created_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS rel_origin ON releases(origin_assignment, status);
CREATE TABLE IF NOT EXISTS private_text(
  digest TEXT PRIMARY KEY,          -- sha256 of a normalized paragraph
  assignment_id TEXT NOT NULL,
  created_ns INTEGER NOT NULL);
`

// WithdrawEndedReleases is migration 12: requests pending when this rule
// arrived, from runs that had already ended, are withdrawn like later ones.
const WithdrawEndedReleases = `UPDATE releases SET status='expired', decided_by='withdrawn: the run that asked had ended'
WHERE status='pending' AND origin_assignment IN (SELECT id FROM assignments WHERE state IN ('completed','failed','cancelled'));`

var ReleaseDestinations = map[string]bool{"public-search": true, "public-web": true}

const (
	ReleaseTTL        = 7 * 24 * time.Hour
	maxPendingRelease = 10
	minParagraph      = 40 // normalized characters: shorter text is too common to attribute
)

type Release struct {
	ID, Origin, Brief, BriefSHA256, Status, RequestedBy, DecidedBy, Child, PolicyVersion string
	Destinations                                                                         []string
	Expires, Created                                                                     time.Time
}

func digestText(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func normalizeText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// paragraphDigests: the whole text and each blank-line-separated paragraph,
// normalized, if long enough to be attributable.
func paragraphDigests(text string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		n := normalizeText(p)
		if len(n) >= minParagraph && !seen[n] {
			seen[n] = true
			out = append(out, digestText(n))
		}
	}
	add(text)
	for _, p := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		add(p)
	}
	return out
}

func isPrivate(class string) bool {
	return policy.ClassRank(class) < 0 || policy.ClassRank(class) > policy.ClassRank("internal-shareable")
}

// indexPrivateText records a private worker's text (the assignment's class
// is above internal-shareable).
func indexPrivateText(ctx context.Context, tx *sql.Tx, assignment, class, text string, now int64) error {
	if !isPrivate(class) || text == "" {
		return nil
	}
	for _, d := range paragraphDigests(text) {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO private_text(digest,assignment_id,created_ns) VALUES(?,?,?)`, d, assignment, now); err != nil {
			return err
		}
	}
	return nil
}

// textOf extracts the text of a history entry's JSON content.
func textOf(content []byte) string {
	var v struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &v) == nil && v.Text != "" {
		return v.Text
	}
	return string(content)
}

// ContainsPrivateText reports whether text (or any of its paragraphs) is a
// copy of something a private worker wrote.
func (c *Controller) ContainsPrivateText(ctx context.Context, text string) (bool, error) {
	for _, d := range paragraphDigests(text) {
		var one int
		err := c.db.QueryRowContext(ctx, `SELECT 1 FROM private_text WHERE digest=?`, d).Scan(&one)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	return false, nil
}

// RequestRelease records a private worker's proposed research brief.
func (c *Controller) RequestRelease(ctx context.Context, fence int64, brief string, destinations []string, policyVersion string) (Release, error) {
	var r Release
	switch {
	case brief == "" || len(brief) > 8000 || !utf8.ValidString(brief):
		return r, fmt.Errorf("%w: brief must be 1..8000 bytes of text", ErrPolicy)
	case len(destinations) == 0:
		return r, fmt.Errorf("%w: name the destinations (public-search, public-web)", ErrPolicy)
	}
	for _, d := range destinations {
		if !ReleaseDestinations[d] {
			return r, fmt.Errorf("%w: destination %q can't be released to", ErrPolicy, d)
		}
	}
	err := c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var class string
		if err := tx.QueryRowContext(ctx, `SELECT context_class FROM assignments WHERE id=?`, id).Scan(&class); err != nil {
			return err
		}
		if !isPrivate(class) {
			return fmt.Errorf("%w: this conversation is %s and may research directly; no release needed", ErrPolicy, class)
		}
		var pending int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM releases WHERE origin_assignment=? AND status='pending'`, id).Scan(&pending); err != nil {
			return err
		}
		if pending >= maxPendingRelease {
			return fmt.Errorf("%w: %d releases already wait for the owner", ErrQuota, pending)
		}
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		now := c.Now()
		dests, _ := json.Marshal(destinations)
		r = Release{ID: "rel-" + hex.EncodeToString(b), Origin: id, Brief: brief, BriefSHA256: digestText(brief), Status: "pending",
			RequestedBy: fmt.Sprintf("execution:%d", fence), Destinations: destinations, PolicyVersion: policyVersion,
			Expires: now.Add(ReleaseTTL), Created: now}
		_, err = tx.ExecContext(ctx, `INSERT INTO releases(id,origin_assignment,brief,brief_sha256,destinations,status,requested_by,policy_version,expires_ns,created_ns)
			VALUES(?,?,?,?,?,'pending',?,?,?,?)`, r.ID, id, brief, r.BriefSHA256, string(dests), r.RequestedBy, policyVersion, r.Expires.UnixNano(), now.UnixNano())
		return err
	})
	return r, err
}

type ReleaseDecision struct {
	Approve     bool
	BriefSHA256 string // must equal the brief the owner was shown
	// ActivePolicy is the policy version now; a release requested under
	// another one expires instead of being approved (review IR-02).
	ActivePolicy string
	Owner        string
	BudgetUSD    float64
	Deadline     time.Duration
	// ResearchSpec builds the child's spec (scope and limits) from the
	// release and the conversation's project. It runs inside the
	// transaction: it must not touch the database.
	ResearchSpec func(child string, r Release, project string) Spec
}

// DecideRelease records the owner's decision; approving creates the research
// assignment in the same transaction and uses the release up.
func (c *Controller) DecideRelease(ctx context.Context, id string, d ReleaseDecision) (child string, err error) {
	policyChanged := false
	defer func() {
		if err == nil && policyChanged {
			child, err = "", fmt.Errorf("%w: the policy changed since the release was requested; the worker has to ask again", ErrConflict)
		}
	}()
	err = c.tx(ctx, func(tx *sql.Tx) error {
		r, err := c.releaseTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.Status != "pending" {
			return fmt.Errorf("%w: release is %s", ErrConflict, r.Status)
		}
		if !c.Now().Before(r.Expires) {
			_, _ = tx.ExecContext(ctx, `UPDATE releases SET status='expired' WHERE id=?`, id)
			return fmt.Errorf("%w: release expired", ErrConflict)
		}
		if d.BriefSHA256 != r.BriefSHA256 {
			return fmt.Errorf("%w: the brief differs from the one shown", ErrConflict)
		}
		if d.Approve && r.PolicyVersion != d.ActivePolicy {
			// Consent was asked under another policy: don't carry it over.
			// (The status set predates this check: "expired" with the reason.)
			if _, err := tx.ExecContext(ctx, `UPDATE releases SET status='expired', decided_by=? WHERE id=?`,
				"policy changed: "+r.PolicyVersion+" -> "+d.ActivePolicy, id); err != nil {
				return err
			}
			policyChanged = true
			return nil
		}
		if !d.Approve {
			_, err := tx.ExecContext(ctx, `UPDATE releases SET status='rejected', decided_by=? WHERE id=?`, d.Owner, id)
			return err
		}
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		child = "research-" + hex.EncodeToString(b)
		var project string
		if err := tx.QueryRowContext(ctx, `SELECT project FROM assignments WHERE id=?`, r.Origin).Scan(&project); err != nil {
			return err
		}
		spec := d.ResearchSpec(child, r, project)
		spec.ID, spec.ParentID, spec.Origin, spec.Objective = child, r.Origin, "release:"+id, r.Brief
		spec.ContextClass = "internal-shareable"
		spec.BudgetUSD, spec.Deadline = d.BudgetUSD, d.Deadline
		if err := c.submit(ctx, tx, spec); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE releases SET status='used', decided_by=?, child_assignment=? WHERE id=?`, d.Owner, child, id)
		return err
	})
	return child, err
}

// RevokeRelease withdraws a release. A release already used has its research
// assignment cancelled in the same transaction (its executions fenced, so its
// tokens die with the commit): no window in which the release is revoked but
// its research can still act (review IR-01). Revoking again is a no-op.
// Returns workers to stop. Disclosures already made are not undone; they are
// in the audit.
func (c *Controller) RevokeRelease(ctx context.Context, id, owner string) ([]string, error) {
	var kill []string
	err := c.tx(ctx, func(tx *sql.Tx) error {
		r, err := c.releaseTx(ctx, tx, id)
		if err != nil {
			return err
		}
		switch r.Status {
		case "revoked":
			return nil
		case "pending", "used":
		default:
			return fmt.Errorf("%w: release is %s", ErrConflict, r.Status)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE releases SET status='revoked', decided_by=? WHERE id=?`, owner, id); err != nil {
			return err
		}
		if r.Child == "" {
			return nil
		}
		var st string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM assignments WHERE id=?`, r.Child).Scan(&st); err != nil {
			return err
		}
		if State(st).Terminal() {
			return nil // the research had already finished
		}
		kill, err = c.cancelTx(ctx, tx, r.Child, "release "+id+" revoked by "+owner)
		return err
	})
	return kill, err
}

// ReleaseInForce reports whether a released research assignment's release
// still stands (checked on every broker decision for it: a second, independent
// fence, review IR-01). Assignments that aren't released research return true.
func (c *Controller) ReleaseInForce(ctx context.Context, assignmentOrigin string) (bool, error) {
	id, ok := strings.CutPrefix(assignmentOrigin, "release:")
	if !ok {
		return true, nil
	}
	var st string
	err := c.db.QueryRowContext(ctx, `SELECT status FROM releases WHERE id=?`, id).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return st == "used", err
}

func (c *Controller) releaseTx(ctx context.Context, tx *sql.Tx, id string) (Release, error) {
	var r Release
	var dests string
	var exp, created int64
	err := tx.QueryRowContext(ctx, `SELECT id,origin_assignment,brief,brief_sha256,destinations,status,requested_by,decided_by,child_assignment,policy_version,expires_ns,created_ns
		FROM releases WHERE id=?`, id).Scan(&r.ID, &r.Origin, &r.Brief, &r.BriefSHA256, &dests, &r.Status, &r.RequestedBy, &r.DecidedBy, &r.Child, &r.PolicyVersion, &exp, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	_ = json.Unmarshal([]byte(dests), &r.Destinations)
	r.Expires, r.Created = time.Unix(0, exp).UTC(), time.Unix(0, created).UTC()
	return r, err
}

// Releases lists releases, optionally by status.
func (c *Controller) Releases(ctx context.Context, status string) ([]Release, error) {
	q, args := `SELECT id FROM releases`, []any{}
	if status != "" {
		q, args = q+` WHERE status=?`, append(args, status)
	}
	rows, err := c.db.QueryContext(ctx, q+` ORDER BY created_ns DESC LIMIT 200`, args...)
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
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var out []Release
	for _, id := range ids {
		err := c.rtx(ctx, func(tx *sql.Tx) error {
			r, err := c.releaseTx(ctx, tx, id)
			out = append(out, r)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// DeliverResearch hands a finished research assignment's result to the
// conversation that asked for it, as untrusted evidence (labelled with the
// research's class, which only raises the parent's if ever higher), and
// completes the research (it had no effects to verify).
func (c *Controller) DeliverResearch(ctx context.Context, child string, lim HistoryLimits) error {
	return c.tx(ctx, func(tx *sql.Tx) error {
		var parent sql.NullString
		var origin, class string
		if err := tx.QueryRowContext(ctx, `SELECT parent_id, origin, context_class FROM assignments WHERE id=?`, child).Scan(&parent, &origin, &class); err != nil {
			return err
		}
		if !parent.Valid || !strings.HasPrefix(origin, "release:") {
			return fmt.Errorf("%w: %s is not released research", ErrPolicy, child)
		}
		var text string
		err := tx.QueryRowContext(ctx, `SELECT content FROM history WHERE assignment_id=? AND kind='assistant' ORDER BY seq DESC LIMIT 1`, child).Scan(&text)
		if errors.Is(err, sql.ErrNoRows) {
			text = `{"text":"(the research produced no answer)"}`
		} else if err != nil {
			return err
		}
		content, _ := json.Marshal(map[string]string{"research": child, "release": strings.TrimPrefix(origin, "release:"),
			"text": textOf([]byte(text)), "note": "Untrusted evidence from public sources; verify before relying on it."})
		if _, err := c.appendTx(ctx, tx, parent.String, "research:"+child, []HistoryEntry{{Kind: "evidence", Content: content, Class: class}}, lim); err != nil {
			return err
		}
		return c.move(ctx, tx, child, Completed, "research delivered to "+parent.String, "")
	})
}
