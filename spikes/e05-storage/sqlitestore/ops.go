// SPDX-License-Identifier: Apache-2.0

package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

func umask(m int) int { return syscall.Umask(m) }

// --- restore safety (ADR-0004 requirement 5) ---

// HighWater is the last journal sequence ever issued by this database.
func (s *Store) HighWater(ctx context.Context) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name='journal'`).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

func (s *Store) Epoch(ctx context.Context) (int64, error) {
	var e int64
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='epoch'`).Scan(&e)
	return e, err
}

type RecoveryReport struct {
	Restored             bool
	HighWater, Witness   int64
	Epoch                int64
	ApprovalsInvalidated int64
	OperationsUncertain  int64
	LeasesCleared        int64
	AssignmentsSuspended int64
}

// RecoverIfRestored compares the database's journal high-water with the
// witness: the highest (seq, epoch) the independent audit sink has received
// from the control plane. A lower high-water means this database is an
// older copy (a restore). Then, in one transaction, before any
// consequential operation resumes:
//
//   - pending approvals are invalidated: any of them may have been consumed
//     or revoked after the backup, so none may be used again;
//   - requested operations become uncertain: a broker must inspect the
//     external state (ResolveUncertain) instead of repeating them;
//   - leases are cleared and the fencing epoch rises above every epoch seen,
//     so fences issued after the backup can't match anything;
//   - active assignments are suspended for owner or reconciler attention;
//   - the journal continues above the witness, so sequence numbers are
//     never reused.
//
// Grants and revocations are not in this database (they are the owner's
// policy document), so a restore cannot resurrect a revoked grant. If the
// witness is unavailable the caller must not resume consequential work.
func (s *Store) RecoverIfRestored(ctx context.Context, witnessSeq, witnessEpoch int64) (RecoveryReport, error) {
	r := RecoveryReport{Witness: witnessSeq}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='journal'),0)`).Scan(&r.HighWater); err != nil {
			return err
		}
		var epoch int64
		if err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='epoch'`).Scan(&epoch); err != nil {
			return err
		}
		r.Epoch = epoch
		if r.HighWater >= witnessSeq && epoch >= witnessEpoch {
			return nil
		}
		r.Restored = true
		r.Epoch = max(epoch, witnessEpoch) + 1
		exec := func(q string, args ...any) (int64, error) {
			res, err := tx.ExecContext(ctx, q, args...)
			if err != nil {
				return 0, err
			}
			return res.RowsAffected()
		}
		var err error
		if _, err = exec(`UPDATE meta SET value=? WHERE key='epoch'`, r.Epoch); err != nil {
			return err
		}
		if r.ApprovalsInvalidated, err = exec(`UPDATE approvals SET status='invalidated' WHERE status='pending'`); err != nil {
			return err
		}
		if r.OperationsUncertain, err = exec(`UPDATE operations SET status='uncertain' WHERE status='requested'`); err != nil {
			return err
		}
		if r.LeasesCleared, err = exec(`DELETE FROM leases`); err != nil {
			return err
		}
		if r.AssignmentsSuspended, err = exec(`UPDATE assignments SET state='suspended', version=version+1
			WHERE state IN ('admitted','running','verifying','awaiting_approval')`); err != nil {
			return err
		}
		// sqlite_sequence has no unique key: update the row, insert only if absent.
		n, err := exec(`UPDATE sqlite_sequence SET seq=? WHERE name='journal'`, max(witnessSeq, r.HighWater))
		if err != nil {
			return err
		}
		if n == 0 {
			if _, err = exec(`INSERT INTO sqlite_sequence(name,seq) VALUES('journal',?)`, max(witnessSeq, r.HighWater)); err != nil {
				return err
			}
		}
		return journal(ctx, tx, "restore.recovery", fmt.Sprintf("highwater=%d witness=%d epoch=%d", r.HighWater, witnessSeq, r.Epoch))
	})
	return r, err
}

// --- bounded growth (requirement 8) ---

// PruneAudit deletes operational audit rows older than before, in batches
// (short write transactions), then returns freed pages to the filesystem.
// The security audit is independent and keeps its own retention.
func (s *Store) PruneAudit(ctx context.Context, before time.Time, batch int) (int64, error) {
	var total int64
	for {
		res, err := s.db.ExecContext(ctx, `DELETE FROM audit WHERE seq IN (SELECT seq FROM audit WHERE at_ns<? ORDER BY seq LIMIT ?)`, before.UnixNano(), batch)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < int64(batch) {
			break
		}
	}
	_, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum`)
	return total, err
}

type Stats struct {
	PageSize, Pages, FreePages int64
	DBBytes, WALBytes          int64
	AutoVacuum                 int64 // 2 = incremental
}

// Stats is what the control plane exports as storage metrics.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	for q, dst := range map[string]*int64{
		`PRAGMA page_size`: &st.PageSize, `PRAGMA page_count`: &st.Pages,
		`PRAGMA freelist_count`: &st.FreePages, `PRAGMA auto_vacuum`: &st.AutoVacuum,
	} {
		if err := s.db.QueryRowContext(ctx, q).Scan(dst); err != nil {
			return st, err
		}
	}
	if fi, err := os.Stat(s.path); err == nil {
		st.DBBytes = fi.Size()
	}
	if fi, err := os.Stat(s.path + "-wal"); err == nil {
		st.WALBytes = fi.Size()
	}
	return st, nil
}

// Checkpoint folds the WAL into the database and truncates it.
func (s *Store) Checkpoint(ctx context.Context) (busy, logPages, checkpointed int64, err error) {
	err = s.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logPages, &checkpointed)
	return
}

// --- inventory (design §8; representative relational queries) ---

// LoadInventory bulk-loads a synthetic inventory in one transaction.
func (s *Store) LoadInventory(ctx context.Context, apps, workloadsPerApp, imagesPerWorkload int, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		insApp, _ := tx.PrepareContext(ctx, `INSERT INTO inv_applications(id,name,criticality,class) VALUES(?,?,?,?)`)
		insW, _ := tx.PrepareContext(ctx, `INSERT INTO inv_workloads(id,application_id,namespace,kind,name,mem_request_bytes,observed_ns) VALUES(?,?,?,?,?,?,?)`)
		insI, _ := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO inv_images(digest,repository) VALUES(?,?)`)
		insWI, _ := tx.PrepareContext(ctx, `INSERT INTO inv_workload_images(workload_id,digest) VALUES(?,?)`)
		for a := range apps {
			aid := fmt.Sprintf("app-%05d", a)
			crit := []string{"low", "medium", "high"}[a%3]
			if _, err := insApp.ExecContext(ctx, aid, aid, crit, "internal-private"); err != nil {
				return err
			}
			for w := range workloadsPerApp {
				wid := fmt.Sprintf("%s/w%d", aid, w)
				obs := now.Add(-time.Duration(w*a%100) * time.Hour).UnixNano()
				if _, err := insW.ExecContext(ctx, wid, aid, fmt.Sprintf("ns-%d", a%50), "Deployment", fmt.Sprint("w", w), int64(64+w*32)<<20, obs); err != nil {
					return err
				}
				for i := range imagesPerWorkload {
					dg := fmt.Sprintf("sha256:%064d", (a*7+w*3+i)%(apps*2+1)) // shared images across apps
					if _, err := insI.ExecContext(ctx, dg, fmt.Sprint("registry/img", i)); err != nil {
						return err
					}
					if _, err := insWI.ExecContext(ctx, wid, dg); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// InventoryQueries are representative read queries, run on the read pool.
var InventoryQueries = map[string]string{
	"app_workloads_images": `SELECT w.id, w.namespace, i.digest, i.repository FROM inv_workloads w
		JOIN inv_workload_images wi ON wi.workload_id=w.id JOIN inv_images i ON i.digest=wi.digest
		WHERE w.application_id=?`,
	"apps_using_image": `SELECT DISTINCT a.id, a.criticality FROM inv_workload_images wi
		JOIN inv_workloads w ON w.id=wi.workload_id JOIN inv_applications a ON a.id=w.application_id
		WHERE wi.digest=?`,
	"namespace_mem_requests": `SELECT namespace, COUNT(*), SUM(mem_request_bytes) FROM inv_workloads GROUP BY namespace ORDER BY 3 DESC LIMIT 20`,
	"stale_high_criticality": `SELECT w.id FROM inv_workloads w JOIN inv_applications a ON a.id=w.application_id
		WHERE a.criticality='high' AND w.observed_ns<? ORDER BY w.observed_ns LIMIT 100`,
}

// RunInventoryQuery runs a named query and returns the row count.
func (s *Store) RunInventoryQuery(ctx context.Context, name string, arg any) (int, error) {
	q, ok := InventoryQueries[name]
	if !ok {
		return 0, fmt.Errorf("unknown query %q", name)
	}
	var args []any
	if arg != nil {
		args = append(args, arg)
	}
	rows, err := s.ro.QueryContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}

// DeleteApplication exercises foreign-key enforcement (RESTRICT).
func (s *Store) DeleteApplication(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM inv_applications WHERE id=?`, id)
	return err
}

// Exec is for tests and the benchmark only.
func (s *Store) Exec(ctx context.Context, q string, args ...any) error {
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

// HoldReadConns checks out n read connections at once (each runs a query),
// for measuring per-connection memory. release returns them to the pool.
func (s *Store) HoldReadConns(ctx context.Context, n int) (release func(), err error) {
	var conns []*sql.Conn
	release = func() {
		for _, c := range conns {
			c.Close()
		}
	}
	for range n {
		c, err := s.ro.Conn(ctx)
		if err != nil {
			release()
			return nil, err
		}
		conns = append(conns, c)
		var v int
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&v); err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

// PreloadAudit inserts n history rows in one statement (benchmark setup).
func (s *Store) PreloadAudit(ctx context.Context, n int, body string) error {
	return s.Exec(ctx, `WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i<?)
		INSERT INTO audit(at_ns,body) SELECT ?, ? FROM c`, n, time.Now().UnixNano(), body)
}
