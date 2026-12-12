# ADR-0005: Durable execution with a narrow persisted controller

- Status: accepted (implementer, 2026-12-12; no new dependency, service or privilege). The state-diagram
  amendments in §"Proposed design amendments" are **proposed** and need the owner (design §0: requirements
  change only with approved amendments).
- Date: 2026-12-12
- Settles / affects: D-12 (durable execution half), E-03, M1.1, M2.1, R-06, R-09, S-04, S-05, S-11, S-12, S-17, T-11, T-25, T-27

## Context

Design §6 and E-03 ask for durable assignments with leases, fencing, timers, approval waits without live
workers, cancellation, outbox dispatch with reconciliation, trigger dedupe and child budgets; candidates
Temporal, Restate, or a narrow persisted controller; "choose simplest meeting durability; do not develop a
generalized workflow language". Evidence: [../evaluation/e03-durable-execution.md](../evaluation/e03-durable-execution.md).

## Decision

1. The control plane owns a **narrow, deterministic controller**: explicit transition table, one process, one
   writer, state in the ADR-0004 SQLite store, every change a transaction with an event row.
2. **Fencing:** an execution (attempt) row id is the fence; only an open, unexpired execution of a
   running/verifying, non-cancelled assignment is live. Brokers receive the fence with each request and the
   control plane validates it (M1).
3. **Approvals** are durable waits: the execution ends while waiting; a decision re-queues for a new attempt
   that resumes from a checkpoint artifact and revalidates; an approval is consumed atomically with
   reserving its exact effect.
4. **Effects** go through an outbox; reconciliation inspects external state and never re-executes; retries
   only for retry-safe effects proven not performed; unknown outcomes go to the owner.
5. **Triggers** dedupe by fingerprint with cooldown and per-origin rate limits; **child budgets** reserve
   from the parent transactionally.
6. Durable history holds ids, kinds, canonical targets and digests only.
7. Temporal and Restate are not adopted now. Reconsider if Familiar needs many concurrent controllers, long
   multi-step workflows authored as code with versioned replay, or more than a few thousand live
   assignments — and if a right-sized node then has room for them.

## Proposed design amendments (owner)

Add to the §6.1 state diagram (all tested in the spike):

| Edge | Why |
|---|---|
| any non-terminal → Failed (deadline) | Deadlines apply in every state, not only while running |
| Running → Queued | Lease lost (worker crash/hang): retry with a new fence while attempts remain |
| Admitted → Queued | Sandbox start failed before running |
| Admitted, Verifying, Blocked, Deferred → Cancelled | Cancellation allowed wherever work is pending |
| Blocked → Queued | Owner resolves the blocker (blocked is explicitly not terminal) |
| Verifying → Queued | A verification correction needs a new execution (the old one ended) |

And one policy question for M3/M4: may a non-retry-safe effect that reconciliation *proved* was not performed
be retried automatically (it can't duplicate), or must it always go back to the worker/owner (current spike
behaviour: the assignment fails)?

## Alternatives considered

- Temporal: 116–123 MiB idle for the development all-in-one; production needs several services and
  PostgreSQL/Cassandra; Go SDK adds 25 modules. Its workflow-history model stores payloads.
- Restate: ~210 MiB idle; a second state store with its own backup and upgrades; Go SDK adds 14 modules.
- v2's pattern (issue labels + Jobs, one build at a time): no general assignment state, approvals bound to
  labels, no outbox; kept as inspiration for the poll/tick shape.

## Trade-offs and security / operational impact

Single controller process: a crash pauses scheduling until restart (state is durable; leases expire; the
outbox reconciles). Fits S-19's restart-recovery promise; no HA. Restore recovery must also advance the
`executions` sequence above the witness (ADR-0004 mechanism).

## Rollback / migration

The controller's tables live in the control plane database; moving to an engine later means exporting live
assignments and re-creating them as workflows, with the outbox settled first.
