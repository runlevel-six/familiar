# E-05 results: durable storage

- Date: 2026-12-12. Code: `spikes/e05-storage/` (own module, `GOWORK=off`). Laptop (darwin/arm64),
  a Linux container (Podman, linux/arm64), and one bounded benchmark Job on the cluster (OD-7).
  Synthetic data only. Site specifics: private record `e05-cluster-bench-2026-12-12.md`.
- Question (design §12 E-05): SQLite on owner-provisioned NVMe vs existing PostgreSQL; filesystem vs
  existing S3. Outcome: **SQLite via ncruces/go-sqlite3 in the control plane only, on local NVMe**
  (ADR-0004, accepted by the owner with ten requirements).

## Candidates

| | What | Dependencies |
|---|---|---|
| SQLite, ncruces | `github.com/ncruces/go-sqlite3` v0.39.0 (SQLite 3.55.0 compiled to Wasm, translated to Go; pure Go) | 4 modules |
| SQLite, modernc | `modernc.org/sqlite` v1.64.0 (SQLite 3.54.1 transpiled C; pure Go) | 10 modules |
| SQLite, mattn | `github.com/mattn/go-sqlite3` v1.14.54 (cgo): breaks the images' `CGO_ENABLED=0` cross-compiled, distroless-static, two-architecture build. Size only (3.8 MB) | 1 module + C toolchain |
| File store | Built for comparison: in-memory state, CRC'd JSON-lines WAL fsynced per transaction, atomic snapshots | 0 |
| PostgreSQL | Not built: Familiar would need a new instance of its own, i.e. a new service | n/a |
| Object store | Not built: nothing assumes one is installed | n/a |

## Run 1: contract and shared suite (all backends)

`store.Store` holds the control plane's transactions (design §6): compare-and-set assignment
transitions, list by state, approvals consumed exactly once, leases with increasing fencing tokens, an
outbox idempotent by id and completed only under the current live fence, append-only paged audit, and
a consistent backup while writing. `storetest` runs the same cases on every backend: CAS under 20
concurrent racers, 50 concurrent consumers of one approval, lease takeover and stale/expired fences,
idempotent operations, gapless audit paging, reopen, backup during writes then restore, **SIGKILL of a
child process after 300 acknowledged iterations** (every acknowledged transaction recovered), and
interrupted migration. All pass for ncruces, modernc and the file store; the file store also passes
torn-tail and snapshot/truncate-ordering cases.

Laptop, like for like (macOS `F_FULLFSYNC`), 100k history rows, 1,500 durable transactions:

| | p50 / p99 commit | tx/s | peak RSS | reopen |
|---|---|---|---|---|
| ncruces | 4.0 / 5.0 ms | 247 | 21 MiB | 1 ms |
| modernc | 4.0 / 4.9 ms | 263 | 25 MiB | 1 ms |
| file store | 4.0 / 4.9 ms | 248 | **126 MiB** (whole state in memory, linear growth) | 52 ms |

Commit cost is the device flush for all three. The file store loses on memory, full-state snapshots,
reopen time, and the lack of indexes and relational queries that the M2 inventory needs; it was not
retained as a backend (owner, OD-6).

## Run 2: hardening for the owner's requirements (SQLite, both drivers)

Settings under test (`sqlitestore.dsn`): `auto_vacuum=incremental` (first), WAL, `synchronous=FULL`,
`busy_timeout=5000`, `foreign_keys=ON`, `temp_store=MEMORY`, `wal_autocheckpoint=1000`,
`journal_size_limit=4 MiB`; one write connection with `BEGIN IMMEDIATE`; a read-only pool of 2
(`query_only`). Files owner-only (0700 directory, 0600 files incl. `-wal`, `-shm`, backups).

| Test | Shows | Result |
|---|---|---|
| `TestRestoreDoesNotResurrect` | After restoring an older copy: approvals consumed or revoked after the backup can't be used; the operation completed after the backup becomes *uncertain* and can't be blindly completed, only resolved under a new fence after inspection; fences exceed all pre-restore fences; active assignments suspended; journal sequence never reused; recovery runs once | pass (both) |
| `TestForeignKeysOnEveryConnection` | FK refuse orphans and RESTRICT deletes; `foreign_keys`, `query_only`, `temp_store` set on every pooled connection; `synchronous=FULL`, WAL, incremental auto-vacuum; readers can't write | pass (both) |
| `TestDatabaseFull` | `SQLITE_FULL` at a page cap: failed transaction leaves nothing, data intact, writes resume with room | pass (both) |
| `TestDiskFullENOSPC` (Linux tmpfs) | Real ENOSPC: committed data intact and readable; the same handle recovers once enough space is freed | pass (both) |
| `TestFileModes` | 0600/0700 under a permissive umask | pass (both, after fix 3) |
| `TestRetentionReclaimsSpace` | Batched prune of 20k old rows + incremental vacuum: 12.3 MB → 0.18 MB; sequence numbers never reused | pass (both, after fix 2) |
| Run 1 suite + crash + migration | as above, on Linux too | pass |

Defects found and fixed during run 2:
1. Restore recovery wrote `sqlite_sequence` with `INSERT OR REPLACE`; the table has no unique key, so it
   added a row and journal sequence numbers could be reused. Now an `UPDATE` (insert only if absent).
2. With ncruces, `auto_vacuum` set after `journal_mode=WAL` was ignored (the pragma only works before
   the file is initialised), so pruning reclaimed nothing. `auto_vacuum` is now first.
3. ncruces creates `-wal`/`-shm` with the process umask instead of the database file's mode (SQLite's
   own VFS copies the mode). The store chmods them at open; the control plane must run with umask 077.

Finding: recovering from a full disk in WAL mode needs free space at least the WAL's size, because the
first write after space returns checkpoints the WAL into the database file (seen with 1 MiB freed:
the checkpoint consumed it and the disk filled again). `journal_size_limit` keeps the WAL at ≤ 4 MiB
after checkpoints; the free-space alert threshold must stay well above that.

## Run 3: resource use (Linux container, then the cluster)

Memory (linux; RSS): process 5.6 MiB before opening; writer open 10.8–12.4 MiB. Per read connection:
ncruces 0.34–0.63 MiB, modernc 0.12–0.25 MiB (1 to 16 connections held). The control plane's pool is
1 writer + 2 readers, so connections cost ~1 MiB. SQLite's per-connection page cache (default 2 MiB)
grows with use; a bounded `cache_size` per connection is set at M1.

Inventory (synthetic: N applications × 5 workloads × 2 images, shared images; ncruces / modernc similar):

| Applications (workloads) | load | on disk | RSS | workloads+images of an app p99 | apps using an image p99 | memory by namespace p50 | stale high-criticality p99 |
|---|---|---|---|---|---|---|---|
| 100 (500) | 3 ms | 0.5 MiB | 9 MiB | 20 µs | 17 µs | 70 µs | 91 µs |
| 1,000 (5,000) | 40 ms | 3.2 MiB | 16 MiB | 81 µs | 47 µs | 0.6 ms | 153 µs |
| 10,000 (50,000) | 425 ms | 61 MiB | 17 MiB | 60 µs | 37 µs | 7 ms (full scan + group) | 175 µs |

## Run 4: cluster (OD-7, one restricted Job, all removed and verified)

A restricted pod (runc, non-root, read-only root, no token, deny-all network), scratch volumes only: a local-disk
volume and a replicated network block volume. 100k history rows, then 1,500 durable transactions per run, for
both drivers. The measurements and the cluster's conditions are in the private record.

Outcome: on local NVMe, commits were around a millisecond with a low single-digit-millisecond worst case;
ncruces had about half modernc's commit latency. The network block volume's commit tail was about two orders of
magnitude worse, with much slower checkpoints, backups and reopens. The store's own memory matched run 3 (about
11 MiB with its pool).

## Findings

1. **Local NVMe, not network block storage.** Local commits are around a millisecond; the network block
   volume's tail was two orders of magnitude worse, with far slower checkpoints. It may do better on other
   storage, but it is the wrong place for a commit-per-decision store.
2. **ncruces over modernc:** half the commit latency on local disk, fewer modules,
   current SQLite; modernc uses less memory per connection. Both pass every test; modernc remains the
   tested fallback.
3. **Resource cost is small and bounded:** ~11 MiB RSS for the store with its pool; inventory queries
   at 50k workloads are sub-millisecond except a full aggregation (7 ms).
4. **Restore safety needs a witness outside the database** (the independent audit sink receives the
   journal high-water and epoch); if the witness is unavailable at start, consequential work must not
   resume. Grants and revocations are not in this database, so a restore can't resurrect them.
5. **PostgreSQL** would be a separate service with its own memory reservation, plus a credentialled
   endpoint, for nothing Familiar needs now. **No object store**: artifacts are content-addressed files beside the
   database, referenced by digest.

## Not verified

Power loss (only process kill and ENOSPC); backup/restore of real v3 application state (none exists
until M1); the site's backup of this database (an M1 deployment task);
behaviour under a long-running read transaction blocking checkpoints (WAL growth) — M1 adds a WAL-size
metric and alert.
