// SPDX-License-Identifier: Apache-2.0

package controller

// Inventory endorsement (M2.3, design §9.2): the owner's curated facts about
// what the inventory observed: how critical something is, whether Familiar
// may manage it, whether it is protected. Rules:
//
//   - Workers (GIDEON, from inventory evidence) only propose; the owner
//     accepts or rejects. The owner may also record facts directly.
//   - A subject is an inventory entity id, or "namespace/<ns>" for every
//     workload in it; an entity's own fact beats its namespace's.
//   - Accepting a fact supersedes the previously accepted one for the same
//     subject and key (history kept).
//   - Collections never write here: curated intent isn't overwritten by
//     observation.
//   - Endorsement grants nothing (S-20): "managed" makes a resource eligible
//     to be proposed for, never permitted; policy decides every action.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// EndorsementSchema is migration 10.
const EndorsementSchema = `
CREATE TABLE IF NOT EXISTS inventory_endorsements(
  id TEXT PRIMARY KEY,
  subject TEXT NOT NULL,               -- an inventory entity id, or namespace/<ns>
  key TEXT NOT NULL,                   -- criticality | management | protected
  value TEXT NOT NULL,
  rationale TEXT NOT NULL,
  status TEXT NOT NULL,                -- proposed | accepted | rejected | superseded
  source TEXT NOT NULL,                -- owner:<user> | execution:<fence>
  assignment_id TEXT NOT NULL DEFAULT '',
  decided_by TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL,
  updated_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS endorse_subject ON inventory_endorsements(subject, key, status);
`

// EndorsementValues are the allowed values per key.
var EndorsementValues = map[string][]string{
	"criticality": {"low", "medium", "high", "protected", "excluded"},
	"management":  {"managed", "observe-only", "unmanaged"},
	"protected":   {"true", "false"},
}

var subjectRe = regexp.MustCompile(`^(namespace|workload|service|pvc|ingress|storageclass|image|argoapp|repo)/[^\x00-\x1f]{1,500}$`)

type Endorsement struct {
	ID         string `json:"id"`
	Subject    string `json:"subject"`
	Key        string `json:"key"`
	Value      string `json:"value"`
	Rationale  string `json:"rationale"`
	Status     string `json:"status"`
	Source     string `json:"source"`
	Assignment string `json:"assignment,omitempty"`
	DecidedBy  string `json:"decided_by,omitempty"`
	Created    string `json:"created"`
}

// EndorsementInput is a proposed or recorded fact.
type EndorsementInput struct {
	Subject, Key, Value, Rationale string
}

func (in EndorsementInput) check() error {
	switch {
	case !subjectRe.MatchString(in.Subject):
		return fmt.Errorf("%w: subject must be an inventory id or namespace/<ns>", ErrPolicy)
	case !slices.Contains(EndorsementValues[in.Key], in.Value):
		return fmt.Errorf("%w: %s must be one of %s", ErrPolicy, in.Key, strings.Join(EndorsementValues[in.Key], ", "))
	case len(in.Rationale) > 4000:
		return fmt.Errorf("%w: rationale over 4000 bytes", ErrPolicy)
	}
	return nil
}

func endorsementID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "e-" + hex.EncodeToString(b[:])
}

const endorseCols = `id,subject,key,value,rationale,status,source,assignment_id,decided_by,created_ns`

func scanEndorsements(rows *sql.Rows) ([]Endorsement, error) {
	defer rows.Close()
	out := []Endorsement{}
	for rows.Next() {
		var e Endorsement
		var at int64
		if err := rows.Scan(&e.ID, &e.Subject, &e.Key, &e.Value, &e.Rationale, &e.Status, &e.Source, &e.Assignment, &e.DecidedBy, &at); err != nil {
			return nil, err
		}
		e.Created = time.Unix(0, at).UTC().Format(time.RFC3339)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ProposeEndorsement records a worker's proposal (the live execution's
// assignment is its provenance). At most 200 open proposals.
func (c *Controller) ProposeEndorsement(ctx context.Context, fence int64, in EndorsementInput) (Endorsement, error) {
	if err := in.check(); err != nil {
		return Endorsement{}, err
	}
	var e Endorsement
	err := c.tx(ctx, func(tx *sql.Tx) error {
		aid, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM inventory_endorsements WHERE status='proposed'`).Scan(&open); err != nil {
			return err
		}
		if open >= 200 {
			return fmt.Errorf("%w: 200 proposals are waiting for the owner", ErrConflict)
		}
		var cur string
		switch err := tx.QueryRowContext(ctx, `SELECT value FROM inventory_endorsements WHERE subject=? AND key=? AND status='accepted'`,
			in.Subject, in.Key).Scan(&cur); {
		case err == nil && cur == in.Value:
			return fmt.Errorf("%w: the owner already accepted %s=%s for %s", ErrConflict, in.Key, in.Value, in.Subject)
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		}
		now := c.Now().UnixNano()
		// The newest proposal for a subject and key replaces a pending one.
		if _, err := tx.ExecContext(ctx, `UPDATE inventory_endorsements SET status='superseded', updated_ns=? WHERE subject=? AND key=? AND status='proposed'`,
			now, in.Subject, in.Key); err != nil {
			return err
		}
		e = Endorsement{ID: endorsementID(), Subject: in.Subject, Key: in.Key, Value: in.Value, Rationale: in.Rationale, Status: "proposed",
			Source: fmt.Sprintf("execution:%d", fence), Assignment: aid, Created: time.Unix(0, now).UTC().Format(time.RFC3339)}
		_, err = tx.ExecContext(ctx, `INSERT INTO inventory_endorsements(`+endorseCols+`,updated_ns) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			e.ID, e.Subject, e.Key, e.Value, e.Rationale, e.Status, e.Source, aid, "", now, now)
		return err
	})
	return e, err
}

// acceptTx makes id the accepted fact for its subject and key.
func (c *Controller) acceptTx(ctx context.Context, tx *sql.Tx, id, subject, key, owner string, now int64) error {
	// The accepted fact before it, and any other pending value for the key.
	if _, err := tx.ExecContext(ctx, `UPDATE inventory_endorsements SET status='superseded', updated_ns=? WHERE subject=? AND key=? AND status IN ('accepted','proposed') AND id<>?`,
		now, subject, key, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE inventory_endorsements SET status='accepted', decided_by=?, updated_ns=? WHERE id=?`, owner, now, id)
	return err
}

// OwnerEndorse records the owner's fact directly (accepted).
func (c *Controller) OwnerEndorse(ctx context.Context, owner string, in EndorsementInput) (Endorsement, error) {
	if err := in.check(); err != nil {
		return Endorsement{}, err
	}
	now := c.Now().UnixNano()
	e := Endorsement{ID: endorsementID(), Subject: in.Subject, Key: in.Key, Value: in.Value, Rationale: in.Rationale, Status: "accepted",
		Source: "owner:" + owner, DecidedBy: owner, Created: time.Unix(0, now).UTC().Format(time.RFC3339)}
	err := c.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO inventory_endorsements(`+endorseCols+`,updated_ns) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			e.ID, e.Subject, e.Key, e.Value, e.Rationale, "proposed", e.Source, "", "", now, now); err != nil {
			return err
		}
		return c.acceptTx(ctx, tx, e.ID, e.Subject, e.Key, owner, now)
	})
	return e, err
}

// DecideEndorsement: the owner accepts or rejects a proposal (one way).
func (c *Controller) DecideEndorsement(ctx context.Context, id, owner string, accept bool) (Endorsement, error) {
	var e Endorsement
	err := c.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+endorseCols+` FROM inventory_endorsements WHERE id=?`, id)
		if err != nil {
			return err
		}
		es, err := scanEndorsements(rows)
		if err != nil {
			return err
		}
		if len(es) == 0 {
			return ErrNotFound
		}
		e = es[0]
		if e.Status != "proposed" {
			return fmt.Errorf("%w: already %s", ErrConflict, e.Status)
		}
		now := c.Now().UnixNano()
		if accept {
			e.Status, e.DecidedBy = "accepted", owner
			return c.acceptTx(ctx, tx, id, e.Subject, e.Key, owner, now)
		}
		e.Status, e.DecidedBy = "rejected", owner
		_, err = tx.ExecContext(ctx, `UPDATE inventory_endorsements SET status='rejected', decided_by=?, updated_ns=? WHERE id=?`, owner, now, id)
		return err
	})
	return e, err
}

// Endorsements lists by status ("" = all), newest first.
func (c *Controller) Endorsements(ctx context.Context, status string, limit int) ([]Endorsement, error) {
	q, args := `SELECT `+endorseCols+` FROM inventory_endorsements`, []any{}
	if status != "" {
		q, args = q+` WHERE status=?`, append(args, status)
	}
	rows, err := c.db.QueryContext(ctx, q+` ORDER BY created_ns DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	return scanEndorsements(rows)
}

// Curated is the accepted facts, for resolving a subject's value.
type Curated map[string]string // subject + "\x00" + key -> value

func (c *Controller) Curated(ctx context.Context) (Curated, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT subject, key, value FROM inventory_endorsements WHERE status='accepted'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := Curated{}
	for rows.Next() {
		var s, k, v string
		if err := rows.Scan(&s, &k, &v); err != nil {
			return nil, err
		}
		out[s+"\x00"+k] = v
	}
	return out, rows.Err()
}

// Value resolves key for an entity: its own accepted fact, else its
// namespace's, else "" (unendorsed).
func (cu Curated) Value(entity, key string) string {
	if v, ok := cu[entity+"\x00"+key]; ok {
		return v
	}
	_, rest, _ := strings.Cut(entity, "/")
	ns, _, _ := strings.Cut(rest, "/")
	if ns != "" {
		return cu["namespace/"+ns+"\x00"+key]
	}
	return ""
}

// Drift compares the owner's curated facts with what the inventory saw.
type Drift struct {
	// Endorsed subjects the inventory has never seen, or saw and lost
	// (stale): the fact may be outdated.
	Missing []Endorsement `json:"endorsed_but_missing"`
	Stale   []Endorsement `json:"endorsed_but_stale"`
	// Namespaces with no accepted criticality or management fact (on the
	// namespace itself): what to classify next.
	Unclassified []string `json:"unclassified_namespaces"`
}

func (c *Controller) Drift(ctx context.Context) (Drift, error) {
	d := Drift{Missing: []Endorsement{}, Stale: []Endorsement{}, Unclassified: []string{}}
	acc, err := c.Endorsements(ctx, "accepted", 5000)
	if err != nil {
		return d, err
	}
	ents, err := c.Inventory(ctx, "", "", "", 100000)
	if err != nil {
		return d, err
	}
	seen := map[string]InventoryEntity{}
	for _, e := range ents {
		seen[e.ID] = e
	}
	for _, e := range acc {
		switch x, ok := seen[e.Subject]; {
		case !ok:
			d.Missing = append(d.Missing, e)
		case x.Stale:
			d.Stale = append(d.Stale, e)
		}
	}
	cu, err := c.Curated(ctx)
	if err != nil {
		return d, err
	}
	for _, e := range ents {
		if e.Kind == "namespace" && !e.Stale && cu[e.ID+"\x00criticality"] == "" && cu[e.ID+"\x00management"] == "" {
			d.Unclassified = append(d.Unclassified, e.Name)
		}
	}
	return d, nil
}
