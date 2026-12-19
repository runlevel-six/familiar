// SPDX-License-Identifier: Apache-2.0

package controller

// The living inventory (M2.2, design §9.2, T-13): what trusted collectors
// observed, with provenance and freshness. Rules:
//
//   - Collections only add and refresh: an entity is never deleted because a
//     collection missed it. It is "stale" when a later collection read every
//     list that produces it (its lists) and didn't see it.
//   - A collection that didn't read those lists claims nothing about it (a
//     read-only identity may not see Argo CD, for example).
//   - Inventory is observation, not permission: nothing here reaches policy,
//     and an entity's existence makes nothing a managed project (S-20).
//   - Owner-curated facts (M2.3: criticality, management scope) will live in
//     their own table; a collection never writes them.
//   - The inventory is internal-private (it names hosts, repos and storage).

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/runlevel-six/familiar/controlplane/internal/inventory"
)

// InventorySchema is migration 8.
const InventorySchema = `
CREATE TABLE IF NOT EXISTS inventory_collections(
  id TEXT PRIMARY KEY,
  source TEXT NOT NULL,                -- who collected it: owner:<user> | collector:<name>
  kinds TEXT NOT NULL,                 -- JSON list of the kinds read
  complete INTEGER NOT NULL,           -- 1 when every kind was read
  started_ns INTEGER NOT NULL,
  entities INTEGER NOT NULL,
  relations INTEGER NOT NULL,
  unknown TEXT NOT NULL);              -- JSON list: what couldn't be attributed
CREATE TABLE IF NOT EXISTS inventory_entities(
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  namespace TEXT NOT NULL,
  name TEXT NOT NULL,
  attrs TEXT NOT NULL,                 -- JSON, the projection only
  status TEXT NOT NULL,                -- observed | inferred
  evidence TEXT NOT NULL,
  lists TEXT NOT NULL,                 -- JSON: the kinds whose reading produces it (staleness)
  first_seen_ns INTEGER NOT NULL,
  last_seen_ns INTEGER NOT NULL,
  collection_id TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS inv_kind ON inventory_entities(kind, namespace);
CREATE TABLE IF NOT EXISTS inventory_relations(
  from_id TEXT NOT NULL,
  rel TEXT NOT NULL,
  to_id TEXT NOT NULL,
  status TEXT NOT NULL,
  evidence TEXT NOT NULL,
  lists TEXT NOT NULL,
  first_seen_ns INTEGER NOT NULL,
  last_seen_ns INTEGER NOT NULL,
  collection_id TEXT NOT NULL,
  PRIMARY KEY(from_id, rel, to_id));
CREATE INDEX IF NOT EXISTS inv_rel_to ON inventory_relations(to_id);
`

// Collection is one recorded collection.
type Collection struct {
	ID        string   `json:"id"`
	Source    string   `json:"source"`
	Kinds     []string `json:"kinds"`
	Complete  bool     `json:"complete"`
	Started   string   `json:"started"`
	Entities  int      `json:"entities"`
	Relations int      `json:"relations"`
	Unknown   []string `json:"unknown"`
}

// ApplyInventory records a normalized collection. kinds are the lists that
// were read (complete when they are all of inventory.Kinds).
func (c *Controller) ApplyInventory(ctx context.Context, source string, kinds []string, r inventory.Result, started time.Time) (Collection, error) {
	var b [6]byte
	_, _ = rand.Read(b[:])
	col := Collection{ID: "inv-" + hex.EncodeToString(b[:]), Source: source, Kinds: slices.Sorted(slices.Values(kinds)),
		Started: started.UTC().Format(time.RFC3339), Entities: len(r.Entities), Relations: len(r.Relations), Unknown: r.Unknown}
	if col.Unknown == nil {
		col.Unknown = []string{}
	}
	col.Complete = true
	for _, k := range inventory.Kinds {
		if !slices.Contains(kinds, k) {
			col.Complete = false
		}
	}
	at := started.UnixNano()
	err := c.tx(ctx, func(tx *sql.Tx) error {
		kj, _ := json.Marshal(col.Kinds)
		uj, _ := json.Marshal(col.Unknown)
		if _, err := tx.ExecContext(ctx, `INSERT INTO inventory_collections(id,source,kinds,complete,started_ns,entities,relations,unknown) VALUES(?,?,?,?,?,?,?,?)`,
			col.ID, source, string(kj), col.Complete, at, col.Entities, col.Relations, string(uj)); err != nil {
			return err
		}
		for _, e := range r.Entities {
			attrs, _ := json.Marshal(e.Attrs)
			ls, _ := json.Marshal(e.Lists)
			if _, err := tx.ExecContext(ctx, `INSERT INTO inventory_entities(id,kind,namespace,name,attrs,status,evidence,lists,first_seen_ns,last_seen_ns,collection_id)
				VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET attrs=excluded.attrs, status=excluded.status, evidence=excluded.evidence,
				lists=excluded.lists, last_seen_ns=excluded.last_seen_ns, collection_id=excluded.collection_id`,
				e.ID, e.Kind, e.Namespace, e.Name, string(attrs), e.Status, e.Evidence, string(ls), at, at, col.ID); err != nil {
				return err
			}
		}
		for _, x := range r.Relations {
			ls, _ := json.Marshal(x.Lists)
			if _, err := tx.ExecContext(ctx, `INSERT INTO inventory_relations(from_id,rel,to_id,status,evidence,lists,first_seen_ns,last_seen_ns,collection_id)
				VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(from_id,rel,to_id) DO UPDATE SET status=excluded.status, evidence=excluded.evidence,
				lists=excluded.lists, last_seen_ns=excluded.last_seen_ns, collection_id=excluded.collection_id`,
				x.From, x.Rel, x.To, x.Status, x.Evidence, string(ls), at, at, col.ID); err != nil {
				return err
			}
		}
		return nil
	})
	return col, err
}

// InventoryEntity is an entity as stored, with its freshness.
type InventoryEntity struct {
	inventory.Entity
	FirstSeen string `json:"first_seen"`
	LastSeen  string `json:"last_seen"`
	// Stale: a later collection read its lists and didn't see it.
	Stale bool `json:"stale"`
}

// InventoryRelation is a stored relation with its freshness.
type InventoryRelation struct {
	inventory.Relation
	LastSeen string `json:"last_seen"`
	Stale    bool   `json:"stale"`
}

// readAt maps each list to when a collection last read it.
type readAt map[string]int64

func (c *Controller) listsRead(ctx context.Context) (readAt, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT kinds, started_ns FROM inventory_collections`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := readAt{}
	for rows.Next() {
		var kinds string
		var at int64
		if err := rows.Scan(&kinds, &at); err != nil {
			return nil, err
		}
		var ks []string
		_ = json.Unmarshal([]byte(kinds), &ks)
		for _, k := range ks {
			out[k] = max(out[k], at)
		}
	}
	return out, rows.Err()
}

// stale: every list that produces it was read after it was last seen. (Per
// list, not per collection: lists read by different later collections
// count, since each would have shown it.)
func (r readAt) stale(lists string, lastSeen int64) bool {
	var ls []string
	if json.Unmarshal([]byte(lists), &ls) != nil || len(ls) == 0 {
		return false
	}
	for _, l := range ls {
		if r[l] <= lastSeen {
			return false
		}
	}
	return true
}

func nsTime(ns int64) string { return time.Unix(0, ns).UTC().Format(time.RFC3339) }

// Inventory lists entities, optionally by kind and namespace and a text
// match on the id; at most limit.
func (c *Controller) Inventory(ctx context.Context, kind, namespace, q string, limit int) ([]InventoryEntity, error) {
	read, err := c.listsRead(ctx)
	if err != nil {
		return nil, err
	}
	where, args := []string{"1=1"}, []any{}
	if kind != "" {
		where, args = append(where, "kind=?"), append(args, kind)
	}
	if namespace != "" {
		where, args = append(where, "namespace=?"), append(args, namespace)
	}
	if q != "" {
		where, args = append(where, "instr(id, ?) > 0"), append(args, q)
	}
	args = append(args, limit)
	rows, err := c.db.QueryContext(ctx, `SELECT id,kind,namespace,name,attrs,status,evidence,lists,first_seen_ns,last_seen_ns FROM inventory_entities
		WHERE `+strings.Join(where, " AND ")+` ORDER BY id LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InventoryEntity{}
	for rows.Next() {
		var e InventoryEntity
		var attrs, lists string
		var first, last int64
		if err := rows.Scan(&e.ID, &e.Kind, &e.Namespace, &e.Name, &attrs, &e.Status, &e.Evidence, &lists, &first, &last); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(attrs), &e.Attrs); err != nil {
			return nil, fmt.Errorf("entity %s attrs: %w", e.ID, err)
		}
		_ = json.Unmarshal([]byte(lists), &e.Lists)
		e.FirstSeen, e.LastSeen, e.Stale = nsTime(first), nsTime(last), read.stale(lists, last)
		out = append(out, e)
	}
	return out, rows.Err()
}

// InventoryRelations lists the relations from or to an entity.
func (c *Controller) InventoryRelations(ctx context.Context, id string) ([]InventoryRelation, error) {
	read, err := c.listsRead(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.db.QueryContext(ctx, `SELECT from_id,rel,to_id,status,evidence,lists,last_seen_ns FROM inventory_relations
		WHERE from_id=? OR to_id=? ORDER BY from_id, rel, to_id`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InventoryRelation{}
	for rows.Next() {
		var x InventoryRelation
		var last int64
		var lists string
		if err := rows.Scan(&x.From, &x.Rel, &x.To, &x.Status, &x.Evidence, &lists, &last); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(lists), &x.Lists)
		x.LastSeen, x.Stale = nsTime(last), read.stale(lists, last)
		out = append(out, x)
	}
	return out, rows.Err()
}

// Collections lists the newest collections.
func (c *Controller) Collections(ctx context.Context, limit int) ([]Collection, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id,source,kinds,complete,started_ns,entities,relations,unknown FROM inventory_collections
		ORDER BY started_ns DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Collection{}
	for rows.Next() {
		var col Collection
		var kinds, unknown string
		var at int64
		if err := rows.Scan(&col.ID, &col.Source, &kinds, &col.Complete, &at, &col.Entities, &col.Relations, &unknown); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(kinds), &col.Kinds)
		_ = json.Unmarshal([]byte(unknown), &col.Unknown)
		col.Started = nsTime(at)
		out = append(out, col)
	}
	return out, rows.Err()
}

// CurrentInventoryRelations lists every relation the latest collections
// still show (stale ones left out), for the site map (ADR-0024 §3).
func (c *Controller) CurrentInventoryRelations(ctx context.Context) ([]InventoryRelation, error) {
	read, err := c.listsRead(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.db.QueryContext(ctx, `SELECT from_id,rel,to_id,status,evidence,lists,last_seen_ns FROM inventory_relations ORDER BY from_id, rel, to_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InventoryRelation{}
	for rows.Next() {
		var x InventoryRelation
		var last int64
		var lists string
		if err := rows.Scan(&x.From, &x.Rel, &x.To, &x.Status, &x.Evidence, &lists, &last); err != nil {
			return nil, err
		}
		if read.stale(lists, last) {
			continue
		}
		_ = json.Unmarshal([]byte(lists), &x.Lists)
		x.LastSeen = nsTime(last)
		out = append(out, x)
	}
	return out, rows.Err()
}
