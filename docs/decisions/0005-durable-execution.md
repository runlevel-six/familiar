# ADR-0005: Durable execution with a narrow persisted controller

- Status: accepted (implementer, 2026-12-12; no new dependency, service or privilege). State-diagram
  amendments and retry of proven-not-applied effects **accepted by the owner (OD-8, 2026-12-12)** under
  requirements L1–L14 below; design amended (§6.1/§6.2, A1/A2).
- Date: 2026-12-12
- Settles / affects: D-12 (durable execution half), E-03, M1.1, M2.1, R-06, R-09, S-04, S-05, S-11, S-12, S-17, T-11, T-25, T-27

## Context

Design §6 and E-03 ask for durable assignments with leases, fencing, timers, approval waits without live
workers, cancellation, outbox dispatch with reconciliation, trigger dedupe and child budgets; candidates
Temporal, Restate, or a narrow persisted controller; "choose simplest meeting durability; do not develop a
generalized workflow language". Evidence: [../evaluation/e03-durable-execution.md](../records/evaluation/e03-durable-execution.md).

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

## Owner decision (OD-8), recorded

> Approve all six proposed lifecycle transition changes. Also approve automatic retries of eligible
> non-idempotent effects when trusted reconciliation conclusively establishes that the effect did not occur
> and the previous attempt cannot subsequently commit. The governing principle is that Familiar should
> recover autonomously from ordinary transient failures without unnecessary human intervention, while never
> weakening authorization, duplicating consequential effects or exceeding resource budgets. The objective is
> reliable autonomous recovery with bounded risk, not automatic failure whenever an operation encounters a
> recoverable infrastructure problem.

Requirements (condensed) and where the spike meets them (`spikes/e03-exec/ctrl`):

| Req | Requirement | Implementation | Test |
|---|---|---|---|
| L1 | Deadlines and cancellation from every non-terminal state; fence, revoke, release, reconcile; no presumed undo | Transition table; `Cancel`, `Tick` deadline; terminal cleanup in `move` (approvals end, unsent effects cancelled, in-flight left to `Reconcile`) | `TestCancelAndDeadlineFromEveryState` (8 states × 2), `TestTransitionTable` |
| L2 | Lost workers and failed starts requeue with bounded backoff; fence, reconcile, clean up | Lease expiry → Queued with `not_before`; `StartFailed` with `MaxStartFailures`; kill list | `TestWorkerLossRetriesWithBackoffThenFails`, `TestSandboxStartFailure` |
| L3 | Blocked resumes only after blocker resolved and authorization, admission, deadline, budget revalidated | `Resume` requires Blocked/Suspended, no unresolved effects, deadline, budget, a trusted `check`; admission on next `Tick` | `TestResumeRevalidates` |
| L4 | Failed verification requeues for bounded corrections; reverify; changed-artifact approvals void | `Verified(false)` invalidates unused approvals; corrections capped | `TestFailedVerificationRequeuesAndVoidsApprovals` |
| L5 | No reset of deadline/budget, no expanded authority or resurrected grants | Deadline fixed at submit; spend never reset; grants live in policy (ADR-0002) | `TestResumeRevalidates` (spend, deadline) |
| L6 | Terminal is final; new work = new assignment; reconciliation may continue | No exits from terminal states; `Reconcile` ignores assignment state | `TestCancelAndDeadlineFromEveryState` (resume refused; in-flight effect reconciled after termination) |
| L7 | Logical operation ≠ attempt; retry continues the same operation and inputs | `operations` + `op_attempts`; re-record with different inputs refused | `TestTransientFailureRetriesSameOperation`, `TestRequeueKeepsCompletedEffects`, `TestRetryContinuesAfterWorkerReplaced` |
| L8 | Applied / proven not applied / indeterminate (bounded, then owner) / conflict (no retry) | `settle` | `TestAmbiguousReplyReconciledApplied`, `TestIndeterminateIsBoundedThenOwner`, `TestConflictIsNotRetried` |
| L9 | "Not applied" needs proof (no attempt can still commit, or idempotency/atomic precondition) | `Verdict.Proof`; not-applied without proof treated as indeterminate | `TestDelayedEffectIsNotRetried` |
| L10 | Retry eligibility deterministic per kind; destructive not retried by default | `Config.Effects` (trusted); unknown kinds refused | `TestDestructiveNeverRetriedAutomatically`, `TestEffectPolicyIsTrustedConfig`, `TestRetryBudgetExhausted` |
| L11 | Revalidate policy, revocation, approval, identity, digest, preconditions, admission, budget before retry | `Revalidate` hook before every attempt; approval re-checked | `TestRevocationBetweenAttempts` (grant revoked) |
| L12 | Atomic approval consumption; retry continues the consumed approval, never reuses it; changes need fresh authorization | First attempt consumes; retries require `consumed_by` = op, unexpired, unrevoked | `TestRevocationBetweenAttempts` (approval revoked, expired), `TestApprovalWaitHoldsNoWorker` |
| L13 | Reconciliation outcomes from trusted operation-specific logic only | Outcomes only from `Broker.Execute`/`Inspect` (trusted brokers) or authenticated `OwnerResolve`; no worker API sets them | structural; `TestIndeterminateIsBoundedThenOwner` |
| L14 | Persist and independently audit identity, attempts, evidence, decisions, outcomes; requeue keeps completed effects | `op_attempts.evidence`; `Audit` hook on every attempt and outcome | `TestTransientFailureRetriesSameOperation` (audit), `TestRequeueKeepsCompletedEffects` |

Concurrency: dispatch claims each attempt with compare-and-set (`TestConcurrentDispatchersAttemptOnce`:
10 dispatchers, 20 operations, each performed once). Crash: `TestCrashRecovery` (6 runs) — no duplicates,
30/30 completed in every run, 2–12 operations per run recovered by retry.

Remaining for M1/M3: the production `Revalidate` is the ADR-0002 policy engine plus admission and budget;
each broker's `Inspect` and proof are operation-specific trusted code (e.g. merge with expected head =
atomic precondition; PR creation found by branch + operation-id marker); `Audit` goes to the independent sink.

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
