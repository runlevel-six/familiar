// SPDX-License-Identifier: Apache-2.0

package controller

// Project knowledge (M1.3, design §8, review IR-06): what GIDEON carries
// between conversations. Familiar owns it; workers only propose.
//
//   - Records belong to a project, or to "_site": the site scope, holding the
//     imported site profile and site-wide notes (the owner's, or proposed by
//     general conversations, whose project is "_site"). Every project's
//     private contexts may see it.
//   - Each record has a class (the class of the context it came from, or the
//     owner's choice). A worker sees only records at or below its
//     assignment's class: shareable work never sees private knowledge.
//   - A worker's record is "proposed": a working note, never authoritative.
//     Only the owner accepts, rejects or retracts; acceptance of a record
//     that supersedes another marks the old one superseded (history kept).
//   - Knowledge never reaches policy. It is shown to the model as notes,
//     not instructions; a record saying "you may deploy" grants nothing.
//   - Text proposed from a private context is indexed like private history
//     (ADR-0010 R4), so it can't be laundered into a shareable brief.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/runlevel-six/familiar/controlplane/internal/policy"
)

// KnowledgeSchema is migration 7: knowledge records and the owner's model
// choice per assignment.
const KnowledgeSchema = `
CREATE TABLE IF NOT EXISTS knowledge(
  id TEXT PRIMARY KEY,
  project TEXT NOT NULL,              -- a policy project, or '_site' (the site profile)
  kind TEXT NOT NULL,                 -- decision | rejected | fact | preference | question | observation | profile | reference
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  rationale TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,               -- proposed | accepted | superseded | retracted
  class TEXT NOT NULL,
  class_rank INTEGER NOT NULL,
  source TEXT NOT NULL,               -- owner:<user> | execution:<fence> | import:<name>@<version>
  assignment_id TEXT NOT NULL DEFAULT '',
  supersedes TEXT NOT NULL DEFAULT '',
  superseded_by TEXT NOT NULL DEFAULT '',
  decided_by TEXT NOT NULL DEFAULT '',
  observed_ns INTEGER NOT NULL DEFAULT 0, -- when a fact was observed (freshness); 0: not a dated fact
  created_ns INTEGER NOT NULL,
  updated_ns INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS knowledge_project ON knowledge(project, status);
ALTER TABLE assignments ADD COLUMN model TEXT NOT NULL DEFAULT '';
`

// SiteProject is the site scope: the imported site profile and site-wide
// notes. A policy may grant it like a project; conversations in it are
// "general" ones (not about one project), and what they keep is site-wide.
const SiteProject = "_site"

// KnowledgeKinds a record may have; "profile" only by import.
var KnowledgeKinds = map[string]bool{"decision": true, "rejected": true, "fact": true, "preference": true,
	"question": true, "observation": true}

const (
	maxKnowledgeTitle     = 200
	maxKnowledgeBody      = 16 << 10
	maxKnowledgeRationale = 8 << 10
	maxProposalsPerAssign = 100
	maxKnowledgeContext   = 60       // records in a worker's context
	maxKnowledgeChars     = 48 << 10 // and their total size
)

type Knowledge struct {
	ID, Project, Kind, Title, Body, Rationale, Status, Class, Source string
	Assignment, Supersedes, SupersededBy, DecidedBy                  string
	Observed, Created, Updated                                       time.Time
}

type KnowledgeInput struct {
	Kind, Title, Body, Rationale, Supersedes string
	Observed                                 time.Time
}

func (in KnowledgeInput) check(allowProfile bool) error {
	switch {
	case !KnowledgeKinds[in.Kind] && !(allowProfile && (in.Kind == "profile" || in.Kind == "reference")):
		return fmt.Errorf("%w: kind must be one of decision, rejected, fact, preference, question, observation", ErrPolicy)
	case strings.TrimSpace(in.Title) == "" || utf8.RuneCountInString(in.Title) > maxKnowledgeTitle:
		return fmt.Errorf("%w: title: 1..%d characters", ErrPolicy, maxKnowledgeTitle)
	case strings.TrimSpace(in.Body) == "" || len(in.Body) > maxKnowledgeBody:
		return fmt.Errorf("%w: body: 1..%d bytes", ErrPolicy, maxKnowledgeBody)
	case len(in.Rationale) > maxKnowledgeRationale:
		return fmt.Errorf("%w: rationale: at most %d bytes", ErrPolicy, maxKnowledgeRationale)
	case !utf8.ValidString(in.Title + in.Body + in.Rationale):
		return fmt.Errorf("%w: text must be UTF-8", ErrPolicy)
	}
	return nil
}

func knowledgeID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "k-" + hex.EncodeToString(b)
}

const knowledgeCols = `id,project,kind,title,body,rationale,status,class,source,assignment_id,supersedes,superseded_by,decided_by,observed_ns,created_ns,updated_ns`

func scanKnowledge(rows *sql.Rows) ([]Knowledge, error) {
	defer rows.Close()
	var out []Knowledge
	for rows.Next() {
		var k Knowledge
		var obs, cr, up int64
		if err := rows.Scan(&k.ID, &k.Project, &k.Kind, &k.Title, &k.Body, &k.Rationale, &k.Status, &k.Class, &k.Source,
			&k.Assignment, &k.Supersedes, &k.SupersededBy, &k.DecidedBy, &obs, &cr, &up); err != nil {
			return nil, err
		}
		if obs != 0 {
			k.Observed = time.Unix(0, obs).UTC()
		}
		k.Created, k.Updated = time.Unix(0, cr).UTC(), time.Unix(0, up).UTC()
		out = append(out, k)
	}
	return out, rows.Err()
}

// visible: the record's project is the assignment's (or the site's, for
// private contexts) and its class is at most the assignment's.
func visibleTo(k Knowledge, project, class string) bool {
	if policy.ClassRank(k.Class) < 0 || policy.ClassRank(k.Class) > policy.ClassRank(class) {
		return false
	}
	return k.Project == project || (k.Project == SiteProject && isPrivate(class))
}

// ProposeKnowledge records a worker's proposal against its live execution's
// assignment, at the assignment's current class.
func (c *Controller) ProposeKnowledge(ctx context.Context, fence int64, in KnowledgeInput) (Knowledge, error) {
	if err := in.check(false); err != nil {
		return Knowledge{}, err
	}
	var k Knowledge
	err := c.tx(ctx, func(tx *sql.Tx) error {
		id, err := c.liveFence(ctx, tx, fence)
		if err != nil {
			return err
		}
		var project, class string
		if err := tx.QueryRowContext(ctx, `SELECT project, context_class FROM assignments WHERE id=?`, id).Scan(&project, &class); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM knowledge WHERE assignment_id=?`, id).Scan(&n); err != nil {
			return err
		}
		if n >= maxProposalsPerAssign {
			return fmt.Errorf("%w: %d knowledge proposals from this assignment", ErrQuota, n)
		}
		if in.Supersedes != "" {
			old, err := c.knowledgeTx(ctx, tx, in.Supersedes)
			if err != nil || !visibleTo(old, project, class) || old.Project != project {
				return fmt.Errorf("%w: no such record to supersede", ErrNotFound)
			}
		}
		now := c.Now()
		k = Knowledge{ID: knowledgeID(), Project: project, Kind: in.Kind, Title: in.Title, Body: in.Body, Rationale: in.Rationale,
			Status: "proposed", Class: class, Source: fmt.Sprintf("execution:%d", fence), Assignment: id, Supersedes: in.Supersedes,
			Observed: in.Observed, Created: now, Updated: now}
		if err := insertKnowledge(ctx, tx, k); err != nil {
			return err
		}
		return indexPrivateText(ctx, tx, id, class, in.Title+"\n\n"+in.Body+"\n\n"+in.Rationale, now.UnixNano())
	})
	return k, err
}

func insertKnowledge(ctx context.Context, tx *sql.Tx, k Knowledge) error {
	var obs int64
	if !k.Observed.IsZero() {
		obs = k.Observed.UnixNano()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO knowledge(`+knowledgeCols+`,class_rank) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		k.ID, k.Project, k.Kind, k.Title, k.Body, k.Rationale, k.Status, k.Class, k.Source, k.Assignment, k.Supersedes, k.SupersededBy,
		k.DecidedBy, obs, k.Created.UnixNano(), k.Updated.UnixNano(), policy.ClassRank(k.Class))
	return err
}

// OwnerKnowledge records the owner's own statement, accepted at once.
func (c *Controller) OwnerKnowledge(ctx context.Context, owner, project, class string, in KnowledgeInput) (Knowledge, error) {
	if err := in.check(false); err != nil {
		return Knowledge{}, err
	}
	if project == "" {
		return Knowledge{}, fmt.Errorf("%w: project required", ErrPolicy)
	}
	if policy.ClassRank(class) < 0 {
		return Knowledge{}, fmt.Errorf("%w: unknown class", ErrPolicy)
	}
	var k Knowledge
	err := c.tx(ctx, func(tx *sql.Tx) error {
		now := c.Now()
		k = Knowledge{ID: knowledgeID(), Project: project, Kind: in.Kind, Title: in.Title, Body: in.Body, Rationale: in.Rationale,
			Status: "accepted", Class: class, Source: "owner:" + owner, Supersedes: in.Supersedes, DecidedBy: owner,
			Observed: in.Observed, Created: now, Updated: now}
		if in.Supersedes != "" {
			if err := c.supersedeTx(ctx, tx, in.Supersedes, k.ID, project); err != nil {
				return err
			}
		}
		if err := insertKnowledge(ctx, tx, k); err != nil {
			return err
		}
		return indexPrivateText(ctx, tx, "owner-knowledge", class, in.Title+"\n\n"+in.Body+"\n\n"+in.Rationale, now.UnixNano())
	})
	return k, err
}

// maxSupersedeChain bounds the walk back through a chain of drafts.
const maxSupersedeChain = 50

// supersedeTx retires what an accepted record replaces. That may be an
// accepted record, or a proposal GIDEON later revised: confirming the
// newest draft retires the drafts before it, back to the accepted record the
// chain started from, if any (found 2026-12-16: confirming a revision of an
// unconfirmed note failed). Each retired record names its direct successor.
func (c *Controller) supersedeTx(ctx context.Context, tx *sql.Tx, old, by, project string) error {
	now := c.Now().UnixNano()
	for i := 0; old != ""; i++ {
		if i >= maxSupersedeChain {
			return fmt.Errorf("%w: the chain of records to supersede is too long", ErrConflict)
		}
		var status, next string
		err := tx.QueryRowContext(ctx, `SELECT status, supersedes FROM knowledge WHERE id=? AND project=?`, old, project).Scan(&status, &next)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%w: the record to supersede isn't a record of this project", ErrConflict)
		case status == "retracted":
			return nil // rejected or withdrawn: nothing left to retire
		case status == "superseded" && i == 0:
			// Another version already replaced it: two competing
			// revisions can't both be confirmed.
			return fmt.Errorf("%w: the record to supersede was already replaced", ErrConflict)
		case status != "accepted" && status != "proposed":
			return nil // the chain ends at a record already retired
		}
		if _, err := tx.ExecContext(ctx, `UPDATE knowledge SET status='superseded', superseded_by=?, updated_ns=? WHERE id=?`, by, now, old); err != nil {
			return err
		}
		if status == "accepted" {
			return nil
		}
		by, old = old, next
	}
	return nil
}

func (c *Controller) knowledgeTx(ctx context.Context, tx *sql.Tx, id string) (Knowledge, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+knowledgeCols+` FROM knowledge WHERE id=?`, id)
	if err != nil {
		return Knowledge{}, err
	}
	ks, err := scanKnowledge(rows)
	if err != nil {
		return Knowledge{}, err
	}
	if len(ks) == 0 {
		return Knowledge{}, ErrNotFound
	}
	return ks[0], nil
}

// DecideKnowledge: the owner accepts or rejects a proposal, or retracts an
// accepted record (marks it no longer true; it stays, visible as retracted).
func (c *Controller) DecideKnowledge(ctx context.Context, id, owner, action string) (Knowledge, error) {
	var k Knowledge
	err := c.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if k, err = c.knowledgeTx(ctx, tx, id); err != nil {
			return err
		}
		now := c.Now().UnixNano()
		set := func(status string) error {
			_, err := tx.ExecContext(ctx, `UPDATE knowledge SET status=?, decided_by=?, updated_ns=? WHERE id=?`, status, owner, now, id)
			k.Status, k.DecidedBy = status, owner
			return err
		}
		switch {
		case action == "accept" && k.Status == "proposed":
			if k.Supersedes != "" {
				if err := c.supersedeTx(ctx, tx, k.Supersedes, k.ID, k.Project); err != nil {
					return err
				}
			}
			return set("accepted")
		case action == "reject" && k.Status == "proposed":
			return set("retracted")
		case action == "retract" && k.Status == "accepted":
			return set("retracted")
		default:
			return fmt.Errorf("%w: can't %s a %s record", ErrConflict, action, k.Status)
		}
	})
	return k, err
}

// KnowledgeContext is what a worker gets with its context: accepted and
// proposed records it may see, owner decisions first, bounded.
func (c *Controller) KnowledgeContext(ctx context.Context, project, class string) ([]Knowledge, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT `+knowledgeCols+` FROM knowledge
		WHERE (project=? OR project=?) AND status IN ('accepted','proposed') AND class_rank<=? AND kind<>'reference'
		ORDER BY status='accepted' DESC,
		  CASE kind WHEN 'decision' THEN 0 WHEN 'preference' THEN 1 WHEN 'rejected' THEN 2 WHEN 'profile' THEN 3 WHEN 'question' THEN 4 ELSE 5 END,
		  updated_ns DESC LIMIT ?`, project, SiteProject, policy.ClassRank(class), maxKnowledgeContext*4)
	if err != nil {
		return nil, err
	}
	all, err := scanKnowledge(rows)
	if err != nil {
		return nil, err
	}
	var out []Knowledge
	size := 0
	for _, k := range all {
		if !visibleTo(k, project, class) {
			continue
		}
		n := len(k.Title) + len(k.Body) + len(k.Rationale)
		if len(out) >= maxKnowledgeContext || size+n > maxKnowledgeChars {
			continue // smaller records further down may still fit
		}
		out, size = append(out, k), size+n
	}
	return out, nil
}

// SearchKnowledge finds records a context may see by words (every word must
// appear in the title, body or rationale), any status: superseded and
// retracted records are history the model may need to recognise as stale.
func (c *Controller) SearchKnowledge(ctx context.Context, project, class, query string, limit int) ([]Knowledge, error) {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 || len(words) > 8 {
		return nil, fmt.Errorf("%w: 1..8 search words", ErrPolicy)
	}
	q := `SELECT ` + knowledgeCols + ` FROM knowledge WHERE (project=? OR project=?) AND class_rank<=?`
	args := []any{project, SiteProject, policy.ClassRank(class)}
	for _, w := range words {
		q += ` AND instr(lower(title||' '||body||' '||rationale), ?) > 0`
		args = append(args, w)
	}
	q += ` ORDER BY status='accepted' DESC, updated_ns DESC LIMIT ?`
	args = append(args, limit*2)
	rows, err := c.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	all, err := scanKnowledge(rows)
	if err != nil {
		return nil, err
	}
	var out []Knowledge
	for _, k := range all {
		if visibleTo(k, project, class) && len(out) < limit {
			out = append(out, k)
		}
	}
	return out, nil
}

// ListKnowledge is the owner's view (everything, filtered).
func (c *Controller) ListKnowledge(ctx context.Context, project, status string) ([]Knowledge, error) {
	q := `SELECT ` + knowledgeCols + ` FROM knowledge WHERE 1=1`
	var args []any
	if project != "" {
		q += ` AND project=?`
		args = append(args, project)
	}
	if status != "" {
		q += ` AND status=?`
		args = append(args, status)
	}
	rows, err := c.db.QueryContext(ctx, q+` ORDER BY updated_ns DESC LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	return scanKnowledge(rows)
}

// ProfileSection is one part of an imported site profile.
type ProfileSection struct {
	Title, Body string
}

// ImportProfile replaces the site profile with a new version: the previous
// version's records become superseded; the same version again is a no-op.
// Returns the number of records written.
func (c *Controller) ImportProfile(ctx context.Context, owner, name, version, class string, sections []ProfileSection) (int, error) {
	if !isPrivate(class) {
		return 0, fmt.Errorf("%w: a site profile is private (internal-private or higher)", ErrPolicy)
	}
	return c.importDocs(ctx, owner, SiteProject, "profile", name, version, class, sections)
}

// ImportReference replaces a project's reference document set (design
// documents, ADRs: M1.3, review IR-06) with a new version. References are
// searched (recall), not loaded into every context.
func (c *Controller) ImportReference(ctx context.Context, owner, project, name, version, class string, sections []ProfileSection) (int, error) {
	if project == "" || project == SiteProject {
		return 0, fmt.Errorf("%w: a project is required", ErrPolicy)
	}
	if policy.ClassRank(class) < 0 {
		return 0, fmt.Errorf("%w: unknown class", ErrPolicy)
	}
	return c.importDocs(ctx, owner, project, "reference", name, version, class, sections)
}

func (c *Controller) importDocs(ctx context.Context, owner, project, kind, name, version, class string, sections []ProfileSection) (int, error) {
	if name == "" || version == "" || strings.ContainsAny(name+version, "@ ") || len(name) > 100 || len(version) > 64 {
		return 0, fmt.Errorf("%w: name and version required (no spaces or @)", ErrPolicy)
	}
	if len(sections) == 0 || len(sections) > 500 {
		return 0, fmt.Errorf("%w: 1..500 sections", ErrPolicy)
	}
	for _, s := range sections {
		if err := (KnowledgeInput{Kind: kind, Title: s.Title, Body: s.Body}).check(true); err != nil {
			return 0, err
		}
	}
	source := "import:" + name + "@" + version
	n := 0
	err := c.tx(ctx, func(tx *sql.Tx) error {
		var have int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM knowledge WHERE source=?`, source).Scan(&have); err != nil {
			return err
		}
		if have > 0 {
			return nil
		}
		now := c.Now()
		if _, err := tx.ExecContext(ctx, `UPDATE knowledge SET status='superseded', superseded_by=?, updated_ns=?
			WHERE project=? AND source LIKE ? AND status='accepted'`, source, now.UnixNano(), project, "import:"+name+"@%"); err != nil {
			return err
		}
		for _, s := range sections {
			k := Knowledge{ID: knowledgeID(), Project: project, Kind: kind, Title: s.Title, Body: s.Body, Status: "accepted",
				Class: class, Source: source, DecidedBy: owner, Created: now, Updated: now}
			if err := insertKnowledge(ctx, tx, k); err != nil {
				return err
			}
			if err := indexPrivateText(ctx, tx, "import:"+name, class, s.Title+"\n\n"+s.Body, now.UnixNano()); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// ReferenceIndex lists the reference document sets a context may search:
// "name@version (n sections)", newest first.
func (c *Controller) ReferenceIndex(ctx context.Context, project, class string) ([]string, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT source, count(*) FROM knowledge
		WHERE project=? AND kind='reference' AND status='accepted' AND class_rank<=? GROUP BY source ORDER BY max(updated_ns) DESC LIMIT 50`,
		project, policy.ClassRank(class))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var src string
		var n int
		if err := rows.Scan(&src, &n); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("%s (%d sections)", strings.TrimPrefix(src, "import:"), n))
	}
	return out, rows.Err()
}
