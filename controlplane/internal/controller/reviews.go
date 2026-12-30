// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// ReviewSchema is migration 32 (ADR-0027): the review of each candidate a
// build offered. It advises the owner; no decision reads it.
const ReviewSchema = `
CREATE TABLE IF NOT EXISTS build_reviews(
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  candidate TEXT NOT NULL,       -- the commit it read (40 hex)
  review TEXT NOT NULL,          -- JSON (Review): text written in the builder's sandbox, untrusted
  at_ns INTEGER NOT NULL,
  PRIMARY KEY(assignment_id, candidate));
`

// Review is what a second reader of a build's change reported (ADR-0027).
type Review struct {
	Status   string    `json:"status"` // done, skipped, failed
	Reason   string    `json:"reason,omitempty"`
	Summary  string    `json:"summary,omitempty"`
	Findings []Finding `json:"findings"`
	SentBack int       `json:"sent_back,omitempty"` // serious findings the builder was sent back with first
}

type Finding struct {
	Severity string `json:"severity"` // high, medium, low
	Kind     string `json:"kind"`     // bug, security
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

func (r Review) check() error {
	switch {
	case !slices.Contains([]string{"done", "skipped", "failed"}, r.Status):
		return errors.New("review: status done, skipped or failed")
	case len(r.Reason) > 500 || len(r.Summary) > 4000 || len(r.Findings) > 20 || r.SentBack < 0 || r.SentBack > 20:
		return errors.New("review: too long")
	}
	for _, f := range r.Findings {
		if !slices.Contains([]string{"high", "medium", "low"}, f.Severity) || !slices.Contains([]string{"bug", "security"}, f.Kind) ||
			f.Line < 0 || len(f.File) > 1200 || len(f.Title) > 800 || len(f.Detail) > 6000 {
			return errors.New("review: a finding's severity, kind or size")
		}
	}
	return nil
}

func (c *Controller) saveReview(ctx context.Context, tx *sql.Tx, id, commit string, r *Review) error {
	if r == nil {
		return nil
	}
	if err := r.check(); err != nil {
		return fmt.Errorf("%w: %v", ErrPolicy, err)
	}
	if r.Findings == nil {
		r.Findings = []Finding{}
	}
	b, _ := json.Marshal(r)
	_, err := tx.ExecContext(ctx, `INSERT INTO build_reviews(assignment_id,candidate,review,at_ns) VALUES(?,?,?,?)
		ON CONFLICT(assignment_id,candidate) DO UPDATE SET review=excluded.review, at_ns=excluded.at_ns`, id, commit, string(b), c.Now().UnixNano())
	return err
}

// ReviewOf is the review of a build's candidate (nil: none was recorded).
func (c *Controller) ReviewOf(ctx context.Context, id, commit string) (*Review, error) {
	var s string
	err := c.db.QueryRowContext(ctx, `SELECT review FROM build_reviews WHERE assignment_id=? AND candidate=?`, id, commit).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var r Review
	return &r, json.Unmarshal([]byte(s), &r)
}
