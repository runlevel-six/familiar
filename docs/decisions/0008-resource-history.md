# ADR-0008: Resource history in the control plane database

- Status: accepted (owner, 2026-12-12, OD-3, requirements H1–H11)
- Date: 2026-12-12
- Settles / affects: E-07, R-11, R-12, R-13, M2.4, T-19, T-20, T-24

## Context

Right-sizing wants 30/90-day evidence (design §9.2); the site's Prometheus retention is shorter. The owner chose
a narrow, purpose-built history in Familiar's own SQLite database (ADR-0004) — "persistent engineering
knowledge for GIDEON, not a replacement for Prometheus or a new time-series database".

## Owner requirements (OD-3, condensed)

H1 backfill what the retention window still holds at first deployment, accumulate early ·
H2 mergeable fixed-bucket histograms with versioned bounds and counts; maxima kept separately; no new
dependency · H3 per-container working set, RSS, CPU, requests/limits, restarts, OOMs, throttling/eviction
where available; unavailable ≠ zero · H4 provenance: windows, resolution, counts, expected coverage,
timestamps, queries; incomplete/stale periods lower confidence · H5 stable workload/container identity,
revisions kept apart · H6 15-minute cluster aggregates (max + representative) · H7 configurable bounded
retention: 1 year daily, 180 days cluster · H8 deterministic, read-only, bounded (timeouts, concurrency,
sample limits), admission-aware, incremental backfill · H9 idempotent, restart-safe, missed intervals
backfilled, irrecoverable gaps recorded · H10 14-day recommendations allowed with stated uncertainty, more
conservative before cycles are observed · H11 evidence, never authorization.

## Statistical rationale

Percentiles don't compose: the P99 of a month is not any function of daily P99s (averaging them can miss a
busy day entirely; the fixture `TestDailyPercentilesAreNotAveraged` shows six quiet days and one busy day
giving a merged P99 of ~400 Mi against an averaged 143 Mi). Histograms with fixed, shared bucket bounds
*are* mergeable: summing bucket counts gives exactly the histogram of all samples
(`TestHistogramAccuracyMergeAndMax`). With geometric buckets of ratio 1.1, a reported quantile is the
bucket's upper edge, between the true value and 10% above it — a conservative error for sizing, so no
extra margin is added for it. The exact maximum is stored separately. Bounds carry a version
(`mem-v1`, `cpu-v1`); histograms of different versions are never merged.

## Decision (implemented in `spikes/e07-rightsizing/history`, to become M2.4's collector)

| Req | Implementation | Test |
|---|---|---|
| H1, H9 | `RunOnce`: from first deployment, days still in the source are collected oldest first; older days get a `gap` record; re-runs skip complete days; a missed period is caught up | `TestBackfillRecordsGapsAndIsIdempotent`, `TestMissedCollectionRecovered` |
| H2 | `Hist` (126 geometric buckets, R = 1.1, sparse counts, exact max/min, versioned) | `TestHistogramAccuracyMergeAndMax`, `TestDailyPercentilesAreNotAveraged` |
| H3 | Daily histograms for `mem_ws`, `mem_rss`, `cpu` (server-side rate); facts for request, limit, restarts (counter increase with resets), OOM days, throttled ratio; NULL when the source has nothing | `TestRestartCounterResetsAndUnavailableFacts` |
| H4 | Per row: 5-minute step bitmap (union across revisions = coverage), sample count, step size, collection time, query text; per day: queries and samples spent; windows report gap and uncollected days | `TestMissingSamplesAreNotZero` |
| H5 | Rows keyed by stable workload + container + revision (resolver from ownership records); `CurrentRevision`, windows per revision | `TestRevisionsAreKeptApart` |
| H6 | `cluster_15m`: node available memory, aggregate working set, aggregate requests, CPU, memory pressure (max and avg per 15 min) | `TestBackfillRecordsGapsAndIsIdempotent` |
| H7 | `Prune(now, workloadDays, clusterDays)` + incremental vacuum; defaults 365/180 | `TestRetention` |
| H8 | Budgeted queries (per-run query and sample caps, per-query timeout, max series per query), a few days per run, admission callback | `TestIncrementalBackfillIsBounded`, `TestAdmissionAndQueryLimits` |
| H10 | Method accepts 7-day minimum; extra margin while fewer than two cycles observed; coverage and gaps in every recommendation | rightsize `TestShortHistoryGetsExtraMargin`, history `TestMissingSamplesAreNotZero` |
| H11 | No path from history to policy, admission or grants; outcomes table records owner decisions only | structural; `TestOutcomes` |

Storage estimate: ~3 metrics × ~1–2 KB per histogram row ≈ 3–6 KB per workload-container a day, about
1–2 MB per container a year before vacuum; cluster aggregates ~5 metrics × 96 points/day, negligible. To be
measured at M2 against the control plane volume (ADR-0004), with retention adjusted if needed.

## Alternatives considered

Raising Prometheus retention (rejected by the owner: no metrics infrastructure change); storing daily
percentiles only (statistically invalid for longer windows); a TSDB or a histogram library (unneeded).
