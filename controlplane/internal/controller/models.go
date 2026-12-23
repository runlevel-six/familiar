// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"database/sql"
	"fmt"
)

// ModelChoiceSchema: which version of each model class new work uses, by the
// owner's choice (ADR-0026). considered is the newest version they had been
// offered when they chose, so each new version is offered once.
var ModelChoiceSchema = `
CREATE TABLE IF NOT EXISTS model_choice(
  class TEXT PRIMARY KEY,
  version TEXT NOT NULL,
  considered TEXT NOT NULL,
  decided_by TEXT NOT NULL,
  decided_ns INTEGER NOT NULL);
`

// ModelChoice is the owner's choice for one class.
type ModelChoice struct{ Class, Version, Considered, DecidedBy string }

// ModelChoices returns the owner's choices by class.
func (c *Controller) ModelChoices(ctx context.Context) (map[string]ModelChoice, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT class,version,considered,decided_by FROM model_choice`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ModelChoice{}
	for rows.Next() {
		var m ModelChoice
		if err := rows.Scan(&m.Class, &m.Version, &m.Considered, &m.DecidedBy); err != nil {
			return nil, err
		}
		out[m.Class] = m
	}
	return out, rows.Err()
}

// ChooseModel records the owner's choice. The caller checks the versions
// against the policy.
func (c *Controller) ChooseModel(ctx context.Context, m ModelChoice) error {
	if m.Class == "" || m.Version == "" || m.Considered == "" || !modelRe.MatchString(m.Version) || !modelRe.MatchString(m.Considered) {
		return fmt.Errorf("%w: model choice", ErrPolicy)
	}
	return c.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO model_choice(class,version,considered,decided_by,decided_ns) VALUES(?,?,?,?,?)
ON CONFLICT(class) DO UPDATE SET version=excluded.version, considered=excluded.considered, decided_by=excluded.decided_by, decided_ns=excluded.decided_ns`,
			m.Class, m.Version, m.Considered, m.DecidedBy, c.Now().UnixNano())
		return err
	})
}
