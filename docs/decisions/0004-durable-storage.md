# ADR-0004: Durable storage for the control plane

- Status: accepted (owner, 2026-12-12, OD-6: SQLite via ncruces/go-sqlite3, under requirements S1–S10)
- Date: 2026-12-12
- Settles / affects: D-14, E-05, E-03 (next), M1.1, R-09, S-07, S-12, S-13, S-14, S-17, S-19, T-11, T-22, T-25

## Context

The v3 control plane needs durable assignments, approvals consumed exactly once, fenced leases, an
idempotent outbox, operational history, and (M2) a relational inventory (design §6, §8). v2 keeps state
in JSON files on PVCs. D-14 prefers SQLite on owner-provisioned NVMe or existing PostgreSQL, and no new
storage service without need. Evidence: [../evaluation/e05-storage.md](../records/evaluation/e05-storage.md).

## Owner decision (OD-6), recorded as given

> Familiar is intended to become a long-lived engineering assistant with persistent conversations,
> assignments, environmental inventory, learned knowledge, operational history and skill governance.
> These requirements naturally benefit from a mature relational database rather than increasingly
> sophisticated custom file-store functionality. Avoiding third-party dependencies is an important
> security objective for credential-holding brokers, but it is not a blanket requirement for the
> control plane. The intent is to minimize operational and maintenance complexity while preserving the
> hard security boundaries established in v2. Do not retain the custom file store as a production
> backend merely to preserve a zero-dependency alternative.

Requirements (condensed from the owner's text):

- **S1 Dependency isolation:** SQLite in the control plane only; brokers stay dependency-free; workers
  and agent engines never get the database or its volume.
- **S2 Site integration:** existing local NVMe storage and the SQLite-aware host backup; an owner-created
  PV and a host-backup entry for the database are explicit M1 prerequisites; no new database or backup
  services.
- **S3 Resource efficiency:** measure idle RSS, per-connection memory, representative inventory queries,
  growth; small explicitly bounded pool; modernc kept as tested fallback.
- **S4 Durability:** explicit, tested transaction and durability settings (WAL + `synchronous=FULL`
  initially); validate foreign keys, crash recovery, concurrency, disk exhaustion, migrations.
- **S5 Recovery:** validate backup/restore with actual Familiar state; reconcile policy, revocations,
  approvals and external side effects before resuming consequential operations; an older restored
  database must not resurrect revoked permissions, reuse consumed approvals or repeat completed
  external operations.
- **S6 Authority separation:** SQLite is operational state, not authority; owner policy and approved
  skill governance stay separate; agent-writable memory, observations and inventory never grant.
- **S7 Audit separation:** the independently protected security audit stays; SQLite history may
  supplement it, never replace it or be the sole record.
- **S8 Bounded growth:** indexes, pagination, retention, storage monitoring; no unbounded memory or disk
  growth; security audit retention governed separately.
- **S9 Data protection:** classification and project scoping through the control plane's APIs; database,
  WAL, temp and backup files are sensitive; never exposed through general agent tools.
- **S10 Portability:** database specifics contained in one persistence layer; no multi-database
  framework, one production backend; a later PostgreSQL migration feasible, not required.

## Decision

1. SQLite through `database/sql` with `github.com/ncruces/go-sqlite3` (pure Go), linked into the control
   plane binary only. modernc is the tested fallback (same suite, same SQL).
2. Settings, all tested: `auto_vacuum=incremental` (set first), `journal_mode=WAL`, `synchronous=FULL`,
   `busy_timeout=5000`, `foreign_keys=ON`, `temp_store=MEMORY`, `wal_autocheckpoint=1000`,
   `journal_size_limit=4 MiB`; one write connection with `BEGIN IMMEDIATE`; read-only pool of 2
   (`query_only`). Per-connection `cache_size` bounded at M1.
3. Volume: an owner-created local NVMe PV (Retain); commits on local NVMe measured far faster, with no
   long tail, than on network block storage (figures in the private record). Files owner-only: directory 0700, database/WAL/SHM/backups 0600, process umask 077.
4. Migrations: numbered SQL, each in one transaction with `PRAGMA user_version`; a newer schema than the
   binary is refused; a `VACUUM INTO` copy is taken before migrating.
5. Backups: the host backup's online `.backup` + `integrity_check` (an existing, restore-tested pattern),
   plus the service's own `VACUUM INTO` copy before the backup window.
6. Restore safety: every consequential transaction appends to a store journal; the control plane sends
   the journal high-water and fencing epoch to the independent audit sink. At start, a database whose
   high-water is below the sink's is treated as restored: pending approvals invalidated, requested
   operations marked uncertain (resolved only by a broker that inspected the external state, under a new
   fence), leases cleared and the epoch raised, active assignments suspended, journal continued above the
   witness. If the witness can't be read, consequential work does not resume.
7. Artifacts: content-addressed files on the same volume, referenced by digest. No object store.
8. Not used: PostgreSQL (no shared instance; ≥256 MiB per instance), the custom file store.

## Requirement status

| Req | Met by (evidence) | Remaining (M1 unless noted) |
|---|---|---|
| S1 | Store package only; brokers untouched | Control plane pod is the only mount; admission policy pins it |
| S2 | Site pattern confirmed (private runbook) | **Owner:** create the PV and add the DB to the host backup before the first deploy |
| S3 | Runs 3–4: ~11 MiB RSS; +0.34–0.63 MiB/read conn (ncruces); inventory to 50k workloads | Bound `cache_size`; re-measure with real state |
| S4 | Runs 1–2: settings asserted per connection; FK, crash (SIGKILL), concurrency, `SQLITE_FULL`, real ENOSPC, migrations | Power loss untestable here; free-space alert above WAL limit |
| S5 | `TestRestoreDoesNotResurrect` (store half) | Witness exchange with the audit sink; broker reconciliation per operation type; **restore drill with real v3 state** (T-22) |
| S6 | Grants/policy in the owner's document (ADR-0002); store journal is not authority | Skill registry and memory tables carry no grant semantics (M5/M1 schema review) |
| S7 | Security audit stays in enforcement-point logs + log-keeper | Control plane emits its audit there too; SQLite audit table is operational only |
| S8 | Indexed queries, paged audit, batched prune + incremental vacuum (12.3 → 0.18 MB), WAL cap | Retention values (owner settings); size/WAL/free-space metrics and alerts |
| S9 | File modes tested (incl. ncruces WAL/SHM fix); temp in memory | API-level project/class scoping is M1.1 code; no agent tool reaches the files |
| S10 | One `store` interface, SQL contained in one package | Keep it that way; no second production backend |

## Criteria for reconsidering the driver (S3, S10)

Switch to modernc (tested fallback) if any holds: ncruces has no release for 6 months while SQLite ships
a security fix; a ncruces upgrade fails the suite and can't be fixed promptly; per-connection memory or
latency regresses past modernc's on the deployment; its `database/sql` driver changes incompatibly. Consider
cgo (mattn) only if the image build gains a C toolchain for both architectures.

Reconsider PostgreSQL only if Familiar needs more than one writing process, HA beyond restart recovery,
or data beyond what one local volume and the host backup handle comfortably.

## Rollback / migration

Records export through the store interface; moving engines is an export/import, which design §6
requires to be possible anyway.

## Amendment P1 (2026-12-12, M1.1-S6): artifacts as database rows — **accepted (owner, 2026-12-12, OD-13)**

Decision item 7 says artifacts are content-addressed files on the same volume. M1.1-S6 stores them as
rows (BLOBs, ≤ 8 MiB each, ≤ 64 MiB and 1000 per assignment) in the control plane database instead:

- **Backup:** the host backup covers the database file only; files beside it would need a
  second backup path, or be lost on restore while the database still references them.
- **Consistency:** an artifact, its label (class, producer) and the checkpoint naming it commit in one
  transaction, so no orphans or dangling digests after a crash, and no separate cleanup.
- **Scope checks:** every read is a keyed lookup by (assignment, digest) in the same store that holds the
  assignment, so the API can't serve another assignment's file through a path mistake.
- **Cost:** the database grows with artifacts (bounded by the quotas and `-artifact-retention`, 30 days after
  the assignment finishes, then incremental vacuum); backups grow by the same amount. At the quotas, a
  dozen live assignments stay under 1 GiB.

Reconsider (move to files, keeping the same API) if artifacts larger than 8 MiB are needed (build outputs,
images), if the database passes ~2 GiB, or if backup duration becomes a problem. If the owner declines P1,
S6 switches to files under the same directory with a separate backup entry; the API doesn't change.
