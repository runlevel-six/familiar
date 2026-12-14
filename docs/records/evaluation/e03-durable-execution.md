# E-03 results: durable execution

- Date: 2026-12-12. Code: `spikes/e03-exec/` (own module, `GOWORK=off`): a narrow persisted controller on
  SQLite with ADR-0004's settings and driver. Laptop, plus a Linux container for measurements. Synthetic
  workloads; no cluster use.
- Question (design §12 E-03): Temporal, Restate, or a narrow persisted controller. Cases: crash/restart,
  waiting approval, cancellation, event dedupe, ambiguous side effect, lease fencing, child budget,
  history data policy; resident overhead. "Choose simplest meeting durability; do not develop a
  generalized workflow language."
- Outcome: **narrow persisted controller** (ADR-0005).

## The controller (≈1,000 lines incl. schema)

- **Assignment lifecycle** = design §6.1's state diagram as an explicit transition table; every change is a
  compare-and-set transaction with an event row (states and reasons only). Edges the spike needed beyond the
  diagram are proposed as amendments (ADR-0005).
- **Executions** are attempts; an execution's never-reused row id is its **fencing token**. A fence is live
  only while its execution is open, its lease unexpired, and its assignment running/verifying and not
  cancelled. Workers renew leases by heartbeat.
- **Scheduler `Tick`** (each step its own transaction): lost leases → retry or fail (bounded attempts);
  deadlines → failed; deferred timers → queued; expired approvals → blocked; admission by priority with
  backpressure (one heavy assignment at a time by default, light work continues) through an injected
  admission function (the independent resource admission of design §9.1).
- **Approvals as durable waits:** requesting one ends the execution (the sandbox can go) and frees the heavy
  slot; a decision re-queues the assignment for a new attempt with a new fence, resuming from the checkpoint
  reference. An approval binds to an effect fingerprint and is consumed atomically with reserving that
  effect.
- **Outbox:** an effect is recorded (structured fields only) before it is attempted; dispatch checks the
  requesting fence is still live, consumes the approval, marks it dispatched, calls the broker, records the
  outcome. Ambiguous outcomes and crashes leave it dispatched/uncertain; **reconciliation inspects external
  state and never re-executes**: done if it happened; if it definitely didn't, re-requested only when
  retry-safe; unknown → owner, assignment blocked.
- **Cancellation** fences at once (open executions closed, undispatched effects cancelled, approvals
  cancelled) and returns the sandboxes to terminate; committed effects stay recorded, not presumed undone.
- **Triggers:** one live assignment per fingerprint (duplicates counted), a cooldown after it ends, and a
  per-origin rate limit against self-triggered loops.
- **Child budgets:** reserved from the parent in the same transaction; a parent's own spend competes with its
  children's reservations; unspent child budget returns at the child's end.
- **History data policy:** effect fields must be ids, kinds, canonical targets and artifact digests;
  checkpoints are digests; no free text, prompts or context in durable history.

## Verification

`cd spikes/e03-exec && GOWORK=off go test -count=1 -race ./...` → ok.

| Test | E-03 case | Shows |
|---|---|---|
| `TestHappyPathWithIndependentVerification` | — | Full lifecycle; the worker's fence is dead once it finishes, so verification comes from outside |
| `TestIllegalTransitionsRefused` | — | Edges not in the table refused; terminal states have no exits |
| `TestApprovalWaitHoldsNoWorker` | waiting approval | Parked execution fenced; heavy slot reused meanwhile; resume gets a new, higher fence, the same checkpoint; approval bound to its fingerprint and consumed once |
| `TestApprovalExpiryAndRejectionBlock` | waiting approval | Expiry and rejection → blocked; late approval refused; owner can resume a blocked assignment |
| `TestCancellationFencesEffects` | cancellation | Worker fenced, pending effect cancelled and never performed, committed effect recorded as done, sandbox listed for termination |
| `TestLeaseLossRetriesThenFails` | lease fencing | Hung worker's lease expires: its unsent effect abandoned (not sent under a dead fence), retry with a new fence, attempts bounded |
| `TestDeadline` | — | Deadline fails the assignment and fences the worker |
| `TestTriggerDedupeCooldownRateLimit` | event dedupe | 100 duplicate alerts → 1 assignment; suppressed during cooldown; new after; per-origin rate limit |
| `TestAdmissionBackpressureAndDefer` | — | One heavy at a time, light work admitted; pressure defers with a timer, no idle polling of the model |
| `TestChildBudgetBounded` | child budget | Child above parent refused; 20 concurrent children at 1 with parent 10 → exactly 10; parent spend competes; unspent returned |
| `TestAmbiguousEffectsReconciledNotRepeated` | ambiguous side effect | Lost reply → uncertain → inspected → done, performed once; definite refusal not retried; unknown → owner, assignment blocked |
| `TestHistoryDataPolicy` | history data policy | Free text, content as artifact, oversize ids, raw checkpoints refused; op id reuse for another effect refused |
| **`TestCrashRecovery`** | crash/restart | A child process drives 30 assignments × 2 effects (one retry-safe push, one non-retry-safe merge) and is **SIGKILLed** at the dangerous points (after marking dispatched, after the broker performed the effect but before it was recorded) and at random times, then restarted until done |

Crash runs (6 runs, 17–40 restarts each, ~160 restarts in all, 3–8 kills after-mark and 2–8 after-execute
per run): **no effect ever performed twice** (the fake broker is deliberately not idempotent, so a repeat
would show); every assignment ended completed or failed; no operation left dispatched, uncertain or
requested. Merges killed after marking but before being performed were found not performed and failed
safely instead of being retried (0–2 per run); pushes in the same position were re-requested and done.

## Footprint

| | Resident | Added to the control plane binary | Operability |
|---|---|---|---|
| **Narrow controller** (SQLite, ncruces) | ~16 MiB RSS after 2,000 lifecycles (whole process) | nothing beyond ADR-0004's driver | In-process; state in the same database; backups already covered |
| Temporal (server 1.32.3, `start-dev` all-in-one with SQLite) | 116–123 MiB idle | Go SDK v1.53.0: 25 modules, 21.4 MB minimal binary | `start-dev` is documented as development-only; production is frontend/history/matching/worker services plus PostgreSQL or Cassandra, i.e. several pods and a database (desk; not deployed) |
| Restate 1.8.1 (single binary) | ~210 MiB idle, 57 threads | Go SDK v1.2.1: 14 modules, 15 MB | One service with its own RocksDB state; needs its own backup and upgrade path; journals handler inputs/outputs |

Throughput (Linux container on tmpfs, so CPU-bound): 2,405 lifecycles/s, 0.42 ms each. A lifecycle is
about 15 commits, so even at ~1 ms per durable commit roughly 15 ms: far beyond Familiar's needs.

## Findings

1. **The narrow controller meets every E-03 case** with no new dependency or service, ~16 MiB, and its state
   in the store ADR-0004 already protects and backs up. Temporal or Restate would add 115–210 MiB idle (more in
   a production layout), a second state store with its own backup, and a large SDK in the control plane,
   on a small cluster where memory is the scarce resource.
2. **What an engine would add and the controller lacks:** a generic workflow language, versioned workflow
   code replay, visibility UI, timers at scale. Familiar doesn't need these at v3's scale; the design
   forbids building a generalized workflow language. Engine histories also store activity inputs/outputs,
   which conflicts with design §6.2 unless every payload is a reference (the controller enforces that).
3. **Design gaps the spike surfaced** (proposed in ADR-0005): the §6.1 diagram lacks edges for deadlines
   from non-running states, lease loss (running → queued for retry), start failure (admitted → queued),
   cancellation of admitted/verifying/blocked work, owner resume of blocked work, and verification
   corrections that need a new execution (verifying → queued). (Approved by the owner as OD-8; see run 2.)
4. **Restore safety carries over:** fences are `executions` row ids; on restore recovery (ADR-0004) the
   `executions` sequence must be raised above the witness like the journal, so pre-restore fences can't
   match. M1 work.

## Not verified

Behaviour with a real sandbox provisioner and real brokers (M1/M3); many concurrent controllers (by design,
one process, one writer); clock skew (one process, one clock); large queues (thousands of live assignments).

## Run 2 (after OD-8): reconciliation, retry and recovery requirements

The owner approved the lifecycle amendments and automatic retry of eligible effects proven not applied,
under fourteen requirements (ADR-0005 L1–L14). Changes: per-kind effect policy in trusted configuration
(retry never / if proven not applied / idempotent; attempt limit), unknown kinds refused; logical
operations with per-attempt rows and evidence; verdicts applied / not applied (with proof: fenced or
atomic precondition) / indeterminate / conflict, where not-applied without proof counts as indeterminate;
bounded inspection with backoff, then the owner; a revalidation hook before every attempt; retries
continue the consumed approval and stop if it is revoked or expired; compare-and-set claims; backoff for
lost workers and failed starts; `StartFailed`; `Resume` that requires a resolved blocker, live deadline,
remaining budget and a trusted check; approvals voided by a failed verification; terminal cleanup with
reconciliation continuing after the end; an audit hook.

`cd spikes/e03-exec && GOWORK=off go test -count=1 -race ./...` → 45 tests/subtests pass, including
`TestCancelAndDeadlineFromEveryState` (16 cases), `TestDelayedEffectIsNotRetried`,
`TestConcurrentDispatchersAttemptOnce`, `TestRevocationBetweenAttempts` (approval revoked, approval
expired, grant revoked), `TestRetryBudgetExhausted`, `TestDestructiveNeverRetriedAutomatically`.

Defects caught while writing the new tests: the dispatcher's claim was not compare-and-set (two
dispatchers could send one effect); the dispatcher could starve due operations behind one waiting for a
live execution; the first inspection after an ambiguous reply waited a full backoff; `Resume` on a
terminal assignment reported the wrong error. All fixed.

Crash test, 6 runs (10–31 restarts each): **30/30 completed in every run** (run 1: 28–30, because
merges proven not applied failed instead of retrying), 2–12 operations per run completed by retry, **no
effect performed twice**, nothing left unsettled.
