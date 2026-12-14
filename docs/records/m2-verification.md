# M2 verification (draft, 2026-12-13)

M2 exit (design §13): *the first operational assignment delivers useful real evidence and actionable
recommendations, survives interruption, uses no unapproved effect and does not worsen pressure.* Tests:
T-11, T-13, T-17–T-20, T-23, T-24. Reclaimed capacity is recorded only after approved changes.

Status: **in progress.** M2.1–M2.4 are built and verified on a live deployment (evidence in the private ledger). M2.5 (the report)
and M2.6 (the owner's acceptance) wait on owner decisions.

| Test | What it asks | Evidence so far | Status |
|---|---|---|---|
| T-11 | Survives restarts; durable waits; cancellation fences; bounded retries | M1 record (T-11 in-cluster). Responsibilities: a restart in the same period doesn't double a run (e2e `TestResponsibilitySchedule`, real binary); no run beside a live one (checked in the creating transaction). History backfill is idempotent across restarts: two later deploys each resumed it | pass (harness and cluster) |
| T-13 | Accurate entity relations; unknowns conservative; stale facts marked; no inferred grants | Normalizer tests: observed vs inferred, read beats inferred, unknowns, projection, static pods. Per-list staleness tests (partial collections, shared images). Endorsement grants nothing (`TestEndorsements`, a forge merge refused). In the cluster: the live inventory (its few unknowns were one-off Jobs) checked against the site's lists | pass (harness); the owner's accuracy review of the real inventory: open |
| T-17 | Quotas and reservations prevent excess jobs | M1.1/M1.2 records (admission, one heavy execution at a time); `scripts/cluster-check.sh` 56/56 | **partial** (corrected 2026-12-20: the ResourceQuotas cited were v2's; v3 has none. See [acceptance-2026-12-20.md](acceptance-2026-12-20.md)) |
| T-18 | Pressure, degradation and stale metrics defer heavy work | M1.1 S5 admission tests. The history collector runs only under normal or pressure admission and waits for the first sample; the e2e found and fixed a deferral of a whole hour | pass (harness) |
| T-19 | Right-sizing fixture: aggregation, missing data, restarts, correlated peaks, request vs physical; no recommendation on inadequate data | Ported E-07/ADR-0008 suites (`TestDailyPercentilesAreNotAveraged`, `TestMissingSamplesAreNotZero`, restart counters, revisions). The report defers short or sparse history (`TestRightsizingReport`, and in the cluster while the backfill runs) | pass (harness). The report keeps physical risk apart from scheduling headroom: total requests after the proposals are compared with the observed peak of the aggregate working set, which includes correlated peaks, and a warning is given when they would fall below it (`TestRightsizingPhysicalCheck`) |
| T-20 | A real authorized assessment: private evidence, prioritized diffs, no unapproved change; measured vs estimated | The first deterministic report over real history: a private record, nothing applied. GIDEON's interpreted report and prioritized diffs need two owner policy changes (reads, and the weekly review) | **partly: owner decisions** |
| T-23 | The optimizer can't modify admission, its own budget or protected requests; freed headroom doesn't grow Familiar | No write path exists (proposals only); familiar's own workloads are excluded; protected and unendorsed are proposal-only (`TestEndorsements`, `TestRightsizingReport`); freed requests are reported, never granted | pass (structural and tests) |
| T-24 | Query, time, range and cardinality limits; output projections keep classification | History `Limits` (`TestIncrementalBackfillIsBounded`, `TestAdmissionAndQueryLimits`, `TestPromLimits`: byte cap, 503). Worker reads are private-only and policy-gated, with familiar's namespaces hidden (mutation-checked) | pass (harness) |

## Open before M2 exit

- **Owner decisions:**
  - a policy change: GIDEON reads the inventory and history;
  - a policy change: the weekly right-sizing review;
  - the in-cluster collector's read identity (M2.2), including Argo CD Applications for the read-only
    identity;
  - the pending deploy changes to merge.
- **The first real assessment (T-20):** GIDEON's report from at least 14 days of history; the owner's review
  of proposals and classifications.
- **M2.6:** approved changes applied by the owner (GitOps), with measured headroom recorded after them, not
  before.
