# ADR-0009: Reasoning worker runtime

- Status: **proposed** — owner decision OD-11 (it supersedes v2 D52's choice of Goose for v3's reasoning worker)
- Date: 2026-12-12
- Settles / affects: D-13, E-01, M1.2, R-01, R-09, S-03, S-14, T-11

## Context

E-01 ran both candidates on identical tasks behind identical controls. Evidence:
[../evaluation/e01-runtime.md](../evaluation/e01-runtime.md).

## Proposed decision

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
