# ADR-0006: Right-sizing method, initial policy and history

- Status: accepted — policy values endorsed by the owner for M2's first assessment (OD-9, 2026-12-12,
  qualifications Q1–Q11 below); history strategy decided separately (OD-3 → ADR-0008)
- Date: 2026-12-12
- Settles / affects: E-07, R-12, R-13, M2.4, T-19, T-20, T-23, T-24

## Context

Design §9.2 asks for a deterministic collector and a method with owner-approved policy (floor, margin,
step, observation period, exclusions), no universal percent-of-P95 rule, increases considered, and
scheduling headroom kept separate from physical risk. Evidence:
[../evaluation/e07-rightsizing.md](../records/evaluation/e07-rightsizing.md).

## Decision (method; implementer)

The `rightsize` spike becomes M2.4's collector logic: peak-preserving steps, pooled percentiles, coverage
and history gates, restart/OOM rules, Guaranteed-QoS and limit flags, pod-level usage for VM pods
identified by runtime class, correlated-peak aggregate. M2.4 adds RSS next to the working set and
CPU (rate with reset handling, throttling).

## Policy values (owner-endorsed, OD-9; configurable, revisited after the first cycle)

| Parameter | Proposed | Why |
|---|---|---|
| Margin over P99 | 20% | Room for growth between observation periods |
| Never below observed max + | 10% | Short spikes (backups, rollouts) fall below P99 |
| Floor | 32 Mi | Below this a container is barely running |
| Max step down per change | 30% | Cuts happen in stages, each observed |
| Minimum worthwhile change | 15% (and ≥ 16 Mi) | A rollout has a cost |
| Minimum history / coverage | 7 days / 90% | A week covers the weekly cycle; gaps defer |
| Observation period after a change | 7 days, no restarts/OOM, before a further cut | Design §9.2 phased changes |
| Proposal-only classes | high criticality, storage, control plane, anything not yet endorsed in the inventory | Owner reviews each exact diff |
| Excluded | Familiar's own namespaces and the security/enforcement plane | T-23 |

## Owner qualifications (OD-9, condensed) and status

> The objective is to maximize usable scheduling capacity while preserving application and cluster
> reliability, not simply minimize resource requests. Human approval is required for consequential
> changes, not for the engineering work leading up to them.

| Q | Qualification | Status in the spike |
|---|---|---|
| Q1 | Thresholds are owner-controlled configuration, changeable without rebuilding | `rightsize.Policy` is data; production loads it from the policy document (ADR-0002) |
| Q2 | The formula, floor, 30% step and 15% threshold apply to memory-request reductions only; not to CPU or limits | `RecommendFromStats` sizes memory requests only |
| Q3 | Limits preserved unless independently justified; flag QoS changes, app sizing behaviour, HPA interactions | Limits never changed; QoS and limit-review flags; HPA and app-specific behaviour are agent interpretation at M2 |
| Q4 | 7 days / 90% coverage are minimums; account for periodicity, startup, recent deployments, missing peaks, OOMs | Minimums enforced; extra margin under two cycles; revisions kept apart (ADR-0008); OOM raises need |
| Q5 | Use mergeable distributions; account for histogram approximation | ADR-0008: merged histograms; upper-edge quantiles (≤10% high) |
| Q6 | Increases never suppressed by reduction thresholds | `TestIncreaseNotSuppressedByReductionThreshold` |
| Q7 | Aggregate risk: correlated peaks, rollout capacity, system reservations, Kata overhead, Familiar's budget | Correlated peaks and Kata overhead in the spike; rollout surge, reservations and the Familiar budget at M2.4 |
| Q8 | Post-change health and coverage before another reduction; detect regressions, recommend rollback | `TestPostChangeObservationAndRollback` |
| Q9 | Criticality restrictions; exclude Familiar and the enforcement plane; proposal-only in M2 | Policy classes; excluded/proposal-only |
| Q10 | Initial report contents: current requests and limits, evidence, coverage, target, next step, reclaimed capacity, risks, exclusion rationale | Target vs next step added; report format finalized at M2.4 |
| Q11 | Record outcomes; recommend ADR-0006 adjustments after the first cycle | `rightsizing_outcomes` table (ADR-0008) |

## History strategy (decided: ADR-0008)

The site's Prometheus retention is shorter than the 30/90-day windows. Options: (a) work with 14-day
windows; (b) raise retention to ~35 days (TSDB and
PVC growth, more Prometheus memory); (c) **the collector stores daily per-workload aggregates (P50/P95/P99/
max of working set and RSS, restarts, OOMs) in the control plane database** — a few hundred rows a day,
no Prometheus change, and 30/90-day windows become available going forward. Recommendation: **(c)**, with
(a) until enough history accumulates.

## Trade-offs and security / operational impact

Read-only queries are bounded (sequential, per namespace, 5-minute steps). Recommendations never apply
themselves (D-07); reclaimed scheduling headroom is not granted to Familiar (T-23).
