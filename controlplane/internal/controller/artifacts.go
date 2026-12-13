// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// Artifacts are content-addressed outputs of an assignment's executions
// (reports, patches, checkpoints), stored in the control plane database
// with a label (design §4.1, S-07): the class of the data they may contain,
// never lower than the assignment's class when they were written, and who
// produced them. They are scoped to one assignment: a worker reads and
// writes only its own assignment's, and the digest of another assignment's
// artifact is indistinguishable from one that doesn't exist.

// ArtifactsSchema is appended to the controller's schema (artifacts belong
// to assignments).
const ArtifactsSchema = `
CREATE TABLE IF NOT EXISTS artifacts(
  assignment_id TEXT NOT NULL REFERENCES assignments(id),
  digest TEXT NOT NULL,
  class TEXT NOT NULL,
  producer TEXT NOT NULL,          -- execution:<fence> | owner | verifier
  media_type TEXT NOT NULL,
  size INTEGER NOT NULL,
  content BLOB NOT NULL,
  created_ns INTEGER NOT NULL,
  PRIMARY KEY(assignment_id, digest));
`

type Artifact struct {
	Assignment, Digest, Class, Producer, MediaType string
	Size                                           int64
	Created                                        time.Time
	Content                                        []byte `json:"-"`
}

type ArtifactLimits struct {
	MaxBytes   int64 // one artifact
	QuotaBytes int64 // all of one assignment's artifacts
	MaxCount   int
}

var ErrQuota = errors.New("artifact quota exceeded")

// higher returns the higher of two classes; unknown counts as restricted.
func higher(a, b string) string {
	norm := func(c string) string {
		if policy.ClassRank(c) < 0 {
			return "restricted"
		}
		return c
	}
	a, b = norm(a), norm(b)
	if policy.ClassRank(b) > policy.ClassRank(a) {
		return b
	}
	return a
}

// raiseClassTx raises an assignment's class (never lowers it).
func raiseClassTx(ctx context.Context, tx *sql.Tx, id, class string) (string, error) {
	var cur string
	if err := tx.QueryRowContext(ctx, `SELECT context_class FROM assignments WHERE id=?`, id).Scan(&cur); err != nil {
		return "", err
	}
	if class == "" { // nothing reported: unchanged
		return cur, nil
	}
	h := higher(cur, class)
	if h != cur {
		if _, err := tx.ExecContext(ctx, `UPDATE assignments SET context_class=? WHERE id=?`, h, id); err != nil {
			return "", err
		}
	}
	return h, nil
}

// RaiseClass records that an assignment's context now holds data of class
// (S-07: labels propagate conservatively; nothing lowers them).
func (c *Controller) RaiseClass(ctx context.Context, assignment, class string) (string, error) {
	var out string
	err := c.tx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = raiseClassTx(ctx, tx, assignment, class)
		return err
	})
	return out, err
}

// PutArtifact stores content for the live execution's assignment. Its class
// is the higher of the assignment's and the requested one, and a higher
// requested class raises the assignment's. Storing the same content again
// keeps one copy at the higher of the two labels.
func (c *Controller) PutArtifact(ctx context.Context, fence int64, content []byte, mediaType, class string, lim ArtifactLimits) (Artifact, error) {
	var a Artifact
	if int64(len(content)) > lim.MaxBytes {
		return a, fmt.Errorf("%w: artifact over %d bytes", ErrQuota, lim.MaxBytes)
	}
	sum := sha256.Sum256(content)
	a.Digest, a.MediaType, a.Size, a.Producer = "sha256:"+hex.EncodeToString(sum[:]), mediaType, int64(len(content)), fmt.Sprintf("execution:%d", fence)
	err := c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		a.Assignment = id
		if a.Class, err = raiseClassTx(ctx, tx, id, class); err != nil {
			return err
		}
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT class FROM artifacts WHERE assignment_id=? AND digest=?`, id, a.Digest).Scan(&existing)
		if err == nil {
			a.Class = higher(existing, a.Class)
			_, err = tx.ExecContext(ctx, `UPDATE artifacts SET class=? WHERE assignment_id=? AND digest=?`, a.Class, id, a.Digest)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var used int64
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(size),0), count(*) FROM artifacts WHERE assignment_id=?`, id).Scan(&used, &n); err != nil {
			return err
		}
		if used+a.Size > lim.QuotaBytes || n+1 > lim.MaxCount {
			return fmt.Errorf("%w: assignment holds %d bytes in %d artifacts", ErrQuota, used, n)
		}
		a.Created = c.Now()
		if utf8.Valid(content) {
			if err := indexPrivateText(ctx, tx, id, a.Class, string(content), a.Created.UnixNano()); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO artifacts(assignment_id,digest,class,producer,media_type,size,content,created_ns) VALUES(?,?,?,?,?,?,?,?)`,
			id, a.Digest, a.Class, a.Producer, mediaType, a.Size, content, a.Created.UnixNano())
		return err
	})
	return a, err
}

// GetArtifact returns one of an assignment's artifacts, with content.
func (c *Controller) GetArtifact(ctx context.Context, assignment, digest string) (Artifact, error) {
	a := Artifact{Assignment: assignment, Digest: digest}
	var ns int64
	err := c.db.QueryRowContext(ctx, `SELECT class, producer, media_type, size, content, created_ns FROM artifacts WHERE assignment_id=? AND digest=?`,
		assignment, digest).Scan(&a.Class, &a.Producer, &a.MediaType, &a.Size, &a.Content, &ns)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	a.Created = time.Unix(0, ns).UTC()
	return a, err
}

// ListArtifacts returns an assignment's artifacts without content.
func (c *Controller) ListArtifacts(ctx context.Context, assignment string) ([]Artifact, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT digest, class, producer, media_type, size, created_ns FROM artifacts WHERE assignment_id=? ORDER BY created_ns`, assignment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		a := Artifact{Assignment: assignment}
		var ns int64
		if err := rows.Scan(&a.Digest, &a.Class, &a.Producer, &a.MediaType, &a.Size, &ns); err != nil {
			return nil, err
		}
		a.Created = time.Unix(0, ns).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// ExpireArtifacts deletes artifacts of assignments that finished (completed,
// failed or cancelled) before cutoff; ADR-0004 bounded growth.
func (c *Controller) ExpireArtifacts(ctx context.Context, cutoff time.Time) (int64, error) {
	var n int64
	err := c.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM artifacts WHERE assignment_id IN
		(SELECT id FROM assignments WHERE state IN ('completed','failed','cancelled') AND updated_ns < ?)`, cutoff.UnixNano())
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, err
	}
	if n > 0 {
		_, _ = c.db.ExecContext(ctx, `PRAGMA incremental_vacuum`)
	}
	return n, nil
}
