# ADR-0009: Reasoning worker runtime

- Status: **accepted** (owner, OD-11, 2026-12-12, requirements P1–P12 below); supersedes v2 D52 for v3's
  reasoning worker only
- Date: 2026-12-12
- Settles / affects: D-13, E-01, M1.2, R-01, R-09, S-03, S-14, T-11

## Context

E-01 ran both candidates on identical tasks behind identical controls. Evidence:
[../evaluation/e01-runtime.md](../records/evaluation/e01-runtime.md).

## Owner decision (OD-11), recorded

> The decisive advantages are Familiar's ownership of persistent state and the ability to release execution
> resources during durable approval waits, rather than any demonstrated superiority in model reasoning
> quality. If subsequent M1 validation demonstrates a material incompatibility with the approved resource
> envelope, security boundaries or required user experience, reopen the decision with evidence.

| Req | Requirement (condensed) | Where it is met / validated |
|---|---|---|
| P1 | Control plane is the authoritative owner of conversations, assignments, checkpoints, knowledge, pending operations, approvals; no separate session DB | Worker persists nothing locally (E-01 read-only root); history stored via control plane API (M1.2) |
| P2 | Disposable workers; persist state before release, incl. approval waits; release heavy reservation while waiting | ADR-0005 (approval ends the execution); E-01 two-phase approval |
| P3 | Deferred tools/approvals are execution primitives, not authorization; worker-supplied approvals, ids, history establish nothing | Approvals are control-plane records bound to effect fingerprints (ADR-0002/0005); brokers enforce |
| P4 | OD-8 operation/attempt identity, fencing, approval consumption, reconciliation, bounded retries; replaying history never duplicates effects | Effects only through the outbox (ADR-0005); tool calls map to logical operation ids |
| P5 | Workers get only authorized history/tools/skills/artifacts; persisted history keeps its classification | Context service (M1.1/M1.2): history rows carry class labels; destination check at model-gate |
| P6 | OD-10 envelope validated under Kata, long conversations, large tool responses, recovery; bound context, tool concurrency, memory | M1.2 measurements; context and tool-output caps in the worker adapter |
| P7 | Pinned, scanned worker image; telemetry and unused integrations off; no direct provider access; none of it in the Go control plane or brokers | Lock file; site image scanning; harness dependency-boundary check |
| P8 | Model requests only through model-gate; roles, destination policy, budgets, no fallback | Worker's only egress is model-gate and brokers |
| P9 | Prompt caching where supported and beneficial, within provider data handling; never a correctness dependency; no weakening of isolation | M1.2: enable per role; cache scope per project/context |
| P10 | Narrow execution adapter; Familiar owns canonical metadata, versioned engine-specific checkpoint payloads; recovery tested across worker upgrades; no general agent framework, no forced ACP | Runtime adapter (design §7.1), versioned checkpoint payloads |
| P11 | M1 experiential acceptance: sustained architectural discussion with a strong model, critique, iteration, research synthesis, context retention, scope output | M1.5 owner acceptance |
| P12 | Supersedes D52 for v3 reasoning only; Goose kept for v2 until retired; M3 implementation runtime evaluated separately | Migration plan; E-01 coding half at M3 |

## Decision

1. **Pydantic AI as the reasoning worker's runtime** (library inside a Python worker in a Kata sandbox),
   pinned by version and lock file, with prompt caching enabled.
2. **The control plane owns all state:** message history, pending tool calls and approvals are stored by the
   control plane (ADR-0004/0005); the worker is stateless between steps and keeps nothing of its own.
3. **Approvals use deferred tools:** a tool needing approval ends the run with the exact pending call; the
   control plane creates the approval object; after the decision a new worker resumes with the result. No
   live worker waits (ADR-0005).
4. **Worker protocol:** the control plane starts a worker with the assignment's context package and history
   reference; the worker streams step events back and persists history through the control plane API (not
   to its own disk). Defined at M1.2; ACP is not needed for this path.
5. **Goose stays** as v2's engine until v2 is retired (migration plan); it is not carried into v3's
   reasoning path. The coding/implementation path is chosen at M3 (existing builder vs OpenHands, E-01 part 2).

## Alternatives considered

- **Goose behind the ACP supervisor (v2):** equal task quality, lower memory, prompt caching; but
  engine-owned session state and logs, live-turn approvals, and a supervisor whose job is mostly containing
  the engine's own persistence and resume behaviour.
- **Writing our own tool loop in Go:** no third-party runtime in the worker at all, but re-implements what a
  maintained library does (tool calling, retries, streaming, provider adapters) for little security gain —
  the worker is untrusted either way.

## Trade-offs and security / operational impact

~165 MB worker RSS vs ~60 MB; 55 packages in the worker image (scan with the site's existing image
scanning; pin and review updates). The worker remains untrusted: no credentials, no direct egress, all
effects through brokers, so a runtime compromise is contained as before (S-03, S-09).

## Rollback / migration

The worker sits behind the runtime adapter (design §7.1); swapping runtimes changes the worker image and
adapter, not the control plane's state model.
