# E-07 results: capacity and right-sizing method

- Date: 2026-12-12. Code: `spikes/e07-rightsizing/` (own module, no dependencies): `rightsize` (method),
  `fetch.py` (bounded read-only Prometheus queries), `cmd/e07report` (workloads + report). Site results:
  private `e07/report-2026-12-12.md`. Read-only; nothing proposed was applied; no PRs.
- Question (design §12 E-07, §9.2): measure footprint; test metric coverage and aggregation on actual
  authorized data; compare with VPA recommendation mode if feasible; establish safe reserve and thresholds
  for owner endorsement. No assumption that recoverable request capacity equals physical capacity.

## Method (deterministic; the agent only interprets)

- Memory usage per 5-minute step is `max_over_time` of the working set, so downsampling can't hide spikes.
- A workload's history is the union of its pods' series (rollouts, replicas), joined by ownership records
  (pod → ReplicaSet → Deployment, StatefulSet, DaemonSet; bare/static pods are their own workload).
- Percentiles over the pooled raw samples, never averages of per-pod percentiles; coverage = fraction of
  steps with data; missing data is never zero.
- Policy is data (owner-endorsed; values below are illustrative): margin over P99, at least the observed
  max plus a margin, floor, maximum step down per change, minimum worthwhile change, minimum history and
  coverage, criticality classes that are proposal-only or excluded, rounding.
- Restarts block decreases; OOM kills mean usage was capped, so need is raised; Guaranteed-QoS workloads
  flag the QoS change a lowered request causes; proposals above the limit flag a limit review.
- VM-isolated (Kata) pods have no per-container usage series; their usage is the pod cgroup (the VM,
  including runtime overhead) compared with request + overhead.
- Aggregate: scheduling requests freed vs added, sum of individual peaks vs the simultaneous peak of the
  changed workloads (correlated peaks), and whether that peak exceeds the summed new requests.

## Fixture tests (T-19)

`cd spikes/e07-rightsizing && GOWORK=off go test ./...` → 11 pass: steady overallocation (margin, step
limit), undersized increase, nightly spike below P99 still covered by the max rule, restarts and OOM
kills, short history / gaps / no data defer (never zero), pods replaced in a rollout joined, pooled vs
averaged percentiles, Guaranteed QoS and criticality classes, Kata pod-level with overhead, correlated
peaks above summed requests flagged, CPU counter resets and gaps.

## Real data (read-only, 14 days — the site keeps 15)

91 sequential queries, ~37 s, 41 namespaces. 103 workload-containers analysed under an illustrative,
**not endorsed** policy (20% over P99, ≥ max + 10%, step ≤ 30%, change ≥ 15%, ≥ 7 days, ≥ 90% coverage).

| Result | Value (rounded) |
|---|---|
| Actions | 28 decrease, 29 increase, 10 keep, 16 defer, 20 excluded (Familiar's own) |
| Requests freed by decreases | ~3.9 GiB, ~3.6 of it from the storage system's daemons (proposal-only) |
| Requests added by increases | ~4.8 GiB |
| Net | **about −0.9 GiB**: right-sizing corrects undersized requests more than it frees capacity |
| Changed workloads: sum of individual peaks vs simultaneous peak | 20.4 GiB vs 15.1 GiB (peaks not simultaneous; the joint peak fell just after the nightly backup window) |

## Findings about the data and the method

1. **Per-container usage is missing for VM-isolated pods.** The kubelet's cAdvisor reports only the pod
   cgroup and the pause container for Kata pods. The method uses pod-level usage there, identified
   positively by `kube_pod_runtimeclass_name_info` (not by the absence of container series).
2. **Short-lived pods are invisible to ownership metrics.** 1,313 pod-level series belonged to batch pods
   (e.g. image scans, backups) that ended before their containers or owners were recorded; they are
   skipped as batch, not misread as workloads.
3. **Working set overstates cache-heavy apps.** For a file-sync app and a media server the working set was
   ~2× RSS (file cache the kernel can reclaim); for others the two agree. The production collector must
   fetch RSS too: requests should cover RSS plus a cache allowance, while eviction order still follows
   the working set. (M2.4)
4. **The storage daemons need context the statistics lack:** they grow caches to a configured memory
   target, so a request cut must go with a target change. This is why the agent interprets and the owner
   approves exact diffs.
5. **The agent's own VM uses more than it reserves** (P99 ~1.25 GiB vs 832 Mi request + overhead). Familiar's
   own workloads are excluded from its optimizer (T-23); the owner sees the number.
6. **History length:** retention is 15 days, so 30/90-day windows are not available (OD-3, ADR-0006).
7. **VPA recommendation mode** is not installed; no comparison was run (installing it is a cluster change
   for the owner, and the method's fixtures already cover its main heuristics).
8. **Footprint:** the method is a library; the fetch is ~37 s of sequential queries per run.
