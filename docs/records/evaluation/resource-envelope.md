# M0.4: resource envelope (T-02 input)

Generic figures; site numbers in the private `baseline-2026-12-12.md` and `e07/report-2026-12-12.md`.
Memory is the binding resource: on the target cluster, requests constrain scheduling well before physical use
does (figures in the private record).

## Measured footprints

| Component | Measured | Source |
|---|---|---|
| SQLite store + pool (1 writer, 2 readers) | ~11 MiB RSS; +0.34–0.63 MiB per extra read connection | E-05 (laptop container and cluster) |
| Controller + store after 2,000 lifecycles | ~16 MiB RSS | E-03 |
| Policy engine (pred) | in-process library; ~1–2 µs per decision; 2.8 MB binary | E-02 |
| model-gate (v2, kept) | ~9 MiB RSS, 32 Mi request | baseline |
| Sanctum (v2, evolving) | ~8 MiB RSS, 48 Mi request | baseline |
| Brokers (v2, kept) | 5–20 MiB RSS each, 32–48 Mi requests | baseline |
| A Kata worker/sandbox pod | request + 320 Mi runtime overhead; v2 session pod limit 512 Mi | baseline |
| Temporal / Restate (not adopted) | 116–123 / ~210 MiB idle | E-03 |

## Envelope for M1 (approved by the owner, OD-10, 2026-12-12)

| Item | Request / limit | Note |
|---|---|---|
| v3 control plane (API, policy, controller, store, owner UI; one process, separate owner and worker listeners) | 64 Mi / 256 Mi, CPU 50m request | Replaces sanctum's session service (48 Mi) when v3 takes over |
| Reasoning worker (E-01 decides the runtime) | ≤ 512 Mi + Kata overhead, only while running | Takes the v2 session pod's slot (same quota); one heavy execution at a time (ADR-0005) |
| Builder Jobs | unchanged (prefetch 512 Mi, build/verify 1 Gi + overhead) | Serialized with the worker by admission: never both heavy at once |
| model-gate, brokers, log-keeper | unchanged | Reused |
| SQLite volume | owner-created local-NVMe PV, ~1 Gi | ADR-0004 |
| Net new resident requests at M1 | **≈ +64 Mi** while v2 sanctum still runs; ≈ +16 Mi after it retires | Fits the current request headroom (private record) |
| Peak (worker running) | ≈ +0.8 GiB, in place of a v2 session pod, never alongside a build | Admission-enforced |

## Risks the envelope doesn't remove

- **Physical memory is tighter than requests suggest.** E-07 found more undersized than oversized requests
  (correcting them would add requests, not free them) and the agent's own VM using more than it reserves. Right-sizing is
  not a source of capacity for Familiar (T-23); recovering real headroom (e.g. storage daemon memory targets)
  is an owner decision outside Familiar.
- **Kata overhead** (320 Mi per pod) dominates any small worker; warm pools stay off (design §7.2).
- **Low priority isn't a guarantee** (design §9.1): v3's dynamic admission defers heavy work under pressure.

## Owner conditions (OD-10, condensed) — validation owed before and during M1

1. Control plane 64Mi/256Mi is provisional: measure idle, active and peak (SQLite connections, concurrent API,
   inventory processing, startup, recovery).
2. Worker ≤ 512Mi plus measured Kata overhead; E-01 must show the chosen runtime does representative work
   within it; request, limit and RuntimeClass overhead stated separately.
3. Validate scheduling capacity and physical availability separately; +64Mi resident is a hypothesis to verify.
4. Account for every coexisting v2/v3 component; the v3 worker must replace the v2 session slot, never add to it.
5. One heavy execution at a time, exclusive with builds, as configurable owner policy (controller
   `MaxHeavyRunning` is configuration already).
6. Light control-plane work allowed where safe; approval waits hold no worker (ADR-0005).
7. Preserve build headroom; no double-counted reservations; health and pressure preconditions; never modify
   unrelated workloads or relax admission to get capacity.
8. Control plane and enforcement preferred over disposable workers; interactive over background, without
   disrupting running work.
9. Worker OOM/eviction recovers or defers safely (ADR-0005 lease loss/backoff); control plane exhaustion never
   weakens authorization, loses durable state or replays effects.
10. Record measured utilization, RSS, peaks and overlap costs in the ledger; revisit after M2's assessment.
    A materially larger need comes back to the owner.

## Measured in cluster

v3 control plane (`familiar-control`, deny-all policy, idle): working set **5 Mi** (`kubectl top`), CPU 1m, against the
provisional 64 Mi request / 256 Mi limit. Linux container RSS before deployment: 14.6 MB. Re-measure under real load
(M1.2 workers, model calls).

v3 reasoning worker under Kata (stand-in model): peak RSS in the guest 73.3 MiB for a 400-turn
(~400k-character) context plus a 4 MiB tool result; host-side pod working set (cAdvisor) 524 MiB, i.e. about the
guest's 512 Mi: the VM's memory is what the scheduler counts. Plan workers at the scheduler figure, 832 MiB each
(512 Mi + 320 Mi Kata overhead).
