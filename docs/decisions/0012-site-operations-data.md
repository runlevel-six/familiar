# ADR-0012: Site operations data (responsibilities, inventory, resource history, endorsement)

- Status: proposed (implementer, 2026-12-13, during the owner's absence). Implemented and deployed for the
  owner's review. Reversible: tables are additive, and every read by GIDEON waits on a policy grant the owner
  hasn't given yet (a policy pull request).
- Date: 2026-12-13
- Settles / affects: design §5, §6.3, §9.2; M2.1–M2.5; R-11, R-12, R-13; S-20; T-13, T-19, T-23; ADR-0006,
  ADR-0008

## Context

M2 asks for:
- durable triggered work (M2.1);
- inventory and read interfaces (M2.2);
- owner endorsement of what is discovered (M2.3);
- a deterministic utilization collector and right-sizing method (M2.4), leading to a report (M2.5).

ADR-0006 (the method) and ADR-0008 (history in SQLite) were already accepted. The open choices were where
these things live, who may read them, and how they bind to policy. The in-cluster collector's read identity is
still an owner decision (M2.2).

## Decision

1. **Responsibilities are policy data.** Recurring work is declared in the policy document, which already holds
   grants, templates and destinations ("everything that ordinarily changes"), so adding one is an
   owner-reviewed policy PR.
   - The control plane creates one assignment per period. The trigger's fingerprint names the period, so
     restarts can't double a run.
   - It skips a period while the previous run is live; that check runs in the creating transaction.
   - A period missed by more than its catch-up window is skipped, not replayed.
   - A responsibility grants nothing: its actions only narrow the run's scope.
2. **The inventory is normalized by trusted code in the control plane**, from Kubernetes and Argo CD lists:
   - **Projection by type:** no env, commands, annotations, Secret or ConfigMap contents.
   - **Observed vs inferred:** relations are one or the other; a read relation beats an inferred one.
   - **Unknowns** are reported, never attributed.
   - **Staleness per list:** an entity is stale only when a later collection read every list that would show
     it. A read-only identity that can't list Argo CD Applications therefore doesn't make Argo entities
     stale.
   - **Collection:** until the collector's identity is decided, the owner collects with their own read-only
     credentials.
3. **Resource history is collected by the control plane itself**, not by a worker or a responsibility:
   - it is deterministic and bounded, and needs no model;
   - it uses the control plane's existing Prometheus path, so no new permission;
   - ADR-0008 asks it to start early, because Prometheus forgets.
   - Workload identity comes from kube-state-metrics ownership and matches the inventory's ids, so the two
     join.
4. **Site data is internal-private, and only private work reads it**, under an explicit policy grant:
   - actions `inventory.read` on `inventory:site` and `history.read` on `history:site`;
   - each read is decided and audited;
   - familiar's own namespaces, and evidence read in them, are never shown to workers, as v2's cluster-read
     hides them;
   - shareable work is refused whatever the policy says.
5. **Endorsement is curated data, separate from observation:**
   - GIDEON proposes and the owner decides;
   - a fact applies to an entity or a namespace, and the entity's own beats its namespace's;
   - collections never write it.
   - Its first consumer is the right-sizing report's criticality: unmanaged or familiar's are excluded,
     protected and unendorsed are proposal-only.
   - It grants nothing (S-20).
6. **Right-sizing is computed deterministically** by ADR-0006's method over ADR-0008's histograms. The
   endorsed values can be overridden from the policy's `data.rightsizing` (Q1). GIDEON interprets and writes
   the report (a policy pull request proposes a weekly responsibility); nothing applies itself.

## Alternatives considered

- **Responsibilities in their own table, managed through an owner API.** This would give a second place where
  authority-adjacent configuration lives, outside the reviewed policy repository. Rejected.
- **Inventory staleness from complete collections only.** Staleness would never fire when one list is
  forbidden (for example, Argo CD Applications for a read-only identity without that permission), and loosening it would mark unread kinds stale wrongly.
- **History collected by a scheduled worker.** This would mean a model in the loop for arithmetic, Kata
  overhead each hour, and model spend; the design prefers deterministic code for scheduling, aggregation,
  inventory and routine checks.
- **Shareable reads of the inventory with redaction.** Hostnames, repositories and capacity are site details;
  a redacted projection can come later if a need appears (design §9.2: "a sanitized shareable projection
  if needed").

## Evidence

- `scripts/check.sh`.
- e2e: `TestResponsibilitySchedule` and `TestResourceHistoryCollected` against the real binary.
- Mutation checks are listed in the ledger.
- On a live deployment (evidence in the private ledger):
  - a first inventory collection;
  - a denied worker read, audited;
  - history backfill over the retention window, within the query budget;
  - the report endpoint.

## Trade-offs and security / operational impact

- **New tables:** migrations 8–10.
- **Storage:**
  - the history is a few KB per workload-container a day (ADR-0008 estimate), pruned at 365 days;
  - the inventory stays small;
  - collections are owner-run for now.
- **Prometheus load:** about 13 range queries per collected day; the backfill runs every 5 minutes until
  caught up, then hourly.
- **New permissions:** none.
- **New authority:** none until the owner merges the policy pull requests for reads and for the weekly review.

## Rollback / migration

- **Disable history:** `-history-every 0`.
- **Stop GIDEON's reads or the review:** remove the grants or the responsibility from the policy.
- **Remove the data:** the tables can be dropped by a later migration.
- **Endorsements** are plain rows, exportable as JSON from the owner API.
