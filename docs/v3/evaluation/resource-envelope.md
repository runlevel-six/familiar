# M0.4: resource envelope (T-02 input)

Generic figures; site numbers in the private `baseline-2026-12-12.md` and `e07/report-2026-12-12.md`.
Memory is the binding resource: the node is ~93% reserved by requests while ~57% used.

## Measured footprints (2026-12-12)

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

## Proposed envelope for M1 (owner approval: OD-10)

| Item | Request / limit | Note |
|---|---|---|
| v3 control plane (API, policy, controller, store, owner UI; one process, separate owner and worker listeners) | 64 Mi / 256 Mi, CPU 50m request | Replaces sanctum's session service (48 Mi) when v3 takes over |
| Reasoning worker (E-01 decides the runtime) | ≤ 512 Mi + Kata overhead, only while running | Takes the v2 session pod's slot (same quota); one heavy execution at a time (ADR-0005) |
| Builder Jobs | unchanged (prefetch 512 Mi, build/verify 1 Gi + overhead) | Serialized with the worker by admission: never both heavy at once |
| model-gate, brokers, log-keeper | unchanged | Reused |
| SQLite volume | owner-created local-NVMe PV, ~1 Gi | ADR-0004 |
| Net new resident requests at M1 | **≈ +64 Mi** while v2 sanctum still runs; ≈ +16 Mi after it retires | Fits the node's current request headroom (~2 GiB) |
| Peak (worker running) | ≈ +0.8 GiB, in place of a v2 session pod, never alongside a build | Admission-enforced |

## Risks the envelope doesn't remove

- **Physical memory is tighter than requests suggest.** E-07 found undersized requests across the site
  (net ≈ +0.9 GiB if corrected) and the agent's own VM using ~0.4 GiB more than it reserves. Right-sizing is
  not a source of capacity for Familiar (T-23); recovering real headroom (e.g. storage daemon memory targets)
  is an owner decision outside Familiar.
- **Kata overhead** (320 Mi per pod) dominates any small worker; warm pools stay off (design §7.2).
- **Low priority isn't a guarantee** (design §9.1): v3's dynamic admission defers heavy work under pressure.
