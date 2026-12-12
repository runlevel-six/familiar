# ADR-0006: Right-sizing method, initial policy and history

- Status: proposed — method accepted by the implementer; **policy values and history strategy need the
  owner** (OD-3, OD-9)
- Date: 2026-12-12
- Settles / affects: E-07, R-12, R-13, M2.4, T-19, T-20, T-23, T-24

## Context

Design §9.2 asks for a deterministic collector and a method with owner-approved policy (floor, margin,
step, observation period, exclusions), no universal percent-of-P95 rule, increases considered, and
scheduling headroom kept separate from physical risk. Evidence:
[../evaluation/e07-rightsizing.md](../evaluation/e07-rightsizing.md).

## Decision (method; implementer)

The `rightsize` spike becomes M2.4's collector logic: peak-preserving steps, pooled percentiles, coverage
and history gates, restart/OOM rules, Guaranteed-QoS and limit flags, pod-level usage for VM pods
identified by runtime class, correlated-peak aggregate. M2.4 adds RSS next to the working set and
CPU (rate with reset handling, throttling).

## Proposed policy values (owner, OD-9)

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

## History strategy (owner, OD-3)

Prometheus keeps 15 days. Options: (a) work with 14-day windows; (b) raise retention to ~35 days (TSDB and
PVC growth, more Prometheus memory); (c) **the collector stores daily per-workload aggregates (P50/P95/P99/
max of working set and RSS, restarts, OOMs) in the control plane database** — a few hundred rows a day,
no Prometheus change, and 30/90-day windows become available going forward. Recommendation: **(c)**, with
(a) until enough history accumulates.

## Trade-offs and security / operational impact

Read-only queries are bounded (sequential, per namespace, 5-minute steps). Recommendations never apply
themselves (D-07); reclaimed scheduling headroom is not granted to Familiar (T-23).
