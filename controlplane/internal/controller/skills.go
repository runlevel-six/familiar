// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// SkillsSchema is migration 18 (M5.1, ADR-0017): the skill and runbook
// registry. Versions are immutable; only a proposal writes one, only the
// owner approves one, and a revoked version can't start new effects.
// Assignments pin the versions they use.
const SkillsSchema = `
CREATE TABLE IF NOT EXISTS skills(
  name TEXT NOT NULL,
  version INTEGER NOT NULL,
  project TEXT NOT NULL,
  kind TEXT NOT NULL CHECK(kind IN ('skill','runbook')),
  summary TEXT NOT NULL,
  content TEXT NOT NULL,
  digest TEXT NOT NULL,                -- sha256 of the content
  capabilities TEXT NOT NULL,          -- JSON array of action patterns (narrowing only)
  tests TEXT NOT NULL,
  status TEXT NOT NULL CHECK(status IN ('proposed','approved','rejected','revoked')),
  proposed_by TEXT NOT NULL,
  decided_by TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  decided_ns INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(name, version));
CREATE TABLE IF NOT EXISTS skill_pins(
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  name TEXT NOT NULL,
  version INTEGER NOT NULL,
  digest TEXT NOT NULL,
  pinned_ns INTEGER NOT NULL,
  PRIMARY KEY(assignment_id, name));
`

type Skill struct {
	Name         string   `json:"name"`
	Version      int      `json:"version"`
	Project      string   `json:"project"`
	Kind         string   `json:"kind"`
	Summary      string   `json:"summary"`
	Content      string   `json:"content"`
	Digest       string   `json:"digest"`
	Capabilities []string `json:"capabilities"`
	Tests        string   `json:"tests"`
	Status       string   `json:"status"`
	ProposedBy   string   `json:"proposed_by"`
	DecidedBy    string   `json:"decided_by"`
	Created      int64    `json:"created_ns"`
}

var skillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)

const skillCols = `name,version,project,kind,summary,content,digest,capabilities,tests,status,proposed_by,decided_by,created_ns`

func scanSkill(row interface{ Scan(...any) error }) (Skill, error) {
	var s Skill
	var caps string
	err := row.Scan(&s.Name, &s.Version, &s.Project, &s.Kind, &s.Summary, &s.Content, &s.Digest, &caps, &s.Tests, &s.Status, &s.ProposedBy, &s.DecidedBy, &s.Created)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(caps), &s.Capabilities)
	}
	return s, err
}

func SkillDigest(content string) string {
	h := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(h[:])
}

// ProposeSkill records a new version proposed by a live execution.
func (c *Controller) ProposeSkill(ctx context.Context, fence int64, s Skill) (Skill, error) {
	switch {
	case !skillNameRe.MatchString(s.Name):
		return s, fmt.Errorf("%w: name: 2-48 lowercase letters, digits and dashes", ErrPolicy)
	case s.Kind != "skill" && s.Kind != "runbook":
		return s, fmt.Errorf("%w: kind: skill or runbook", ErrPolicy)
	case strings.TrimSpace(s.Summary) == "" || len(s.Summary) > 300:
		return s, fmt.Errorf("%w: summary: 1-300 bytes", ErrPolicy)
	case strings.TrimSpace(s.Content) == "" || len(s.Content) > 32<<10:
		return s, fmt.Errorf("%w: content: 1 byte to 32 KiB", ErrPolicy)
	case len(s.Tests) > 16<<10 || len(s.Capabilities) > 32:
		return s, fmt.Errorf("%w: tests up to 16 KiB, up to 32 capabilities", ErrPolicy)
	}
	for _, c := range s.Capabilities {
		if c == "" || len(c) > 100 || strings.ContainsAny(c, " \n") {
			return s, fmt.Errorf("%w: capabilities are action patterns", ErrPolicy)
		}
	}
	if s.Capabilities == nil {
		s.Capabilities = []string{}
	}
	caps, _ := json.Marshal(s.Capabilities)
	s.Digest, s.Status = SkillDigest(s.Content), "proposed"
	err := c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var project string
		if err := tx.QueryRowContext(ctx, `SELECT project FROM assignments WHERE id=?`, id).Scan(&project); err != nil {
			return err
		}
		var other string
		if err := tx.QueryRowContext(ctx, `SELECT project FROM skills WHERE name=? LIMIT 1`, s.Name).Scan(&other); err == nil && other != project {
			return fmt.Errorf("%w: the name %s belongs to another project", ErrPolicy, s.Name)
		}
		var pending int
		_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM skills WHERE name=? AND status='proposed'`, s.Name).Scan(&pending)
		if pending > 0 {
			return fmt.Errorf("%w: a version of %s already waits for the owner", ErrConflict, s.Name)
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(version),0)+1 FROM skills WHERE name=?`, s.Name).Scan(&s.Version); err != nil {
			return err
		}
		s.Project, s.ProposedBy, s.Created = project, "assignment:"+id, c.Now().UnixNano()
		_, err = tx.ExecContext(ctx, `INSERT INTO skills(`+skillCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			s.Name, s.Version, s.Project, s.Kind, s.Summary, s.Content, s.Digest, string(caps), s.Tests, s.Status, s.ProposedBy, "", s.Created)
		return err
	})
	return s, err
}

// DecideSkill approves (exactly this digest) or rejects a proposed version.
func (c *Controller) DecideSkill(ctx context.Context, name string, version int, approve bool, digest, by string) error {
	st := "rejected"
	if approve {
		st = "approved"
	}
	res, err := c.db.ExecContext(ctx, `UPDATE skills SET status=?, decided_by=?, decided_ns=? WHERE name=? AND version=? AND status='proposed' AND (?=0 OR digest=?)`,
		st, by, c.Now().UnixNano(), name, version, boolInt(approve), digest)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: not a proposed version, or a different digest", ErrConflict)
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// RevokeSkill revokes an approved version: it can't start new effects, and
// the previous approved version (if any) becomes current.
func (c *Controller) RevokeSkill(ctx context.Context, name string, version int, by string) error {
	res, err := c.db.ExecContext(ctx, `UPDATE skills SET status='revoked', decided_by=?, decided_ns=? WHERE name=? AND version=? AND status='approved'`,
		by, c.Now().UnixNano(), name, version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Skills lists versions by status ('' = all), newest first.
func (c *Controller) Skills(ctx context.Context, status string) ([]Skill, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT `+skillCols+` FROM skills WHERE (?='' OR status=?) ORDER BY created_ns DESC LIMIT 200`, status, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Skill{}
	for rows.Next() {
		s, err := scanSkill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// CurrentSkills: each name's newest approved version in a project.
func (c *Controller) CurrentSkills(ctx context.Context, project string) ([]Skill, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT `+skillCols+` FROM skills s WHERE project=? AND status='approved'
		AND version=(SELECT max(version) FROM skills t WHERE t.name=s.name AND t.status='approved') ORDER BY name`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Skill{}
	for rows.Next() {
		s, err := scanSkill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// UseSkill pins a project's current approved version of name to the live
// execution's assignment and returns it. A pin stays (a later version
// doesn't replace it within the assignment).
func (c *Controller) UseSkill(ctx context.Context, fence int64, name string) (Skill, error) {
	var s Skill
	err := c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var project string
		if err := tx.QueryRowContext(ctx, `SELECT project FROM assignments WHERE id=?`, id).Scan(&project); err != nil {
			return err
		}
		var pinned int
		perr := tx.QueryRowContext(ctx, `SELECT version FROM skill_pins WHERE assignment_id=? AND name=?`, id, name).Scan(&pinned)
		if perr == nil {
			s, err = scanSkill(tx.QueryRowContext(ctx, `SELECT `+skillCols+` FROM skills WHERE name=? AND version=?`, name, pinned))
			if err == nil && s.Status != "approved" {
				return fmt.Errorf("%w: %s v%d was revoked", ErrPolicy, name, pinned)
			}
			return err
		}
		s, err = scanSkill(tx.QueryRowContext(ctx, `SELECT `+skillCols+` FROM skills WHERE project=? AND name=? AND status='approved' ORDER BY version DESC LIMIT 1`, project, name))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO skill_pins(assignment_id,name,version,digest,pinned_ns) VALUES(?,?,?,?,?)`, id, s.Name, s.Version, s.Digest, c.Now().UnixNano())
		return err
	})
	return s, err
}

// PinnedSkills are an assignment's pinned versions with their current status.
func (c *Controller) PinnedSkills(ctx context.Context, assignment string) ([]Skill, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT s.name,s.version,s.project,s.kind,s.summary,'',s.digest,s.capabilities,'',s.status,s.proposed_by,s.decided_by,s.created_ns
		FROM skill_pins p JOIN skills s ON s.name=p.name AND s.version=p.version WHERE p.assignment_id=?`, assignment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Skill
	for rows.Next() {
		s, err := scanSkill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
