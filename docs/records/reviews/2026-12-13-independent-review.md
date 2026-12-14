# Independent implementation review of c0b3211: dispositions

An independent reviewer read the published `v3` branch at `c0b3211` against the design, the ADRs and
the owner's decisions. Overall verdict: aligned, no redesign. They raised eight findings (IR-01…IR-08)
and asked for one disposition each. Tests named here are in `controlplane/internal/api/review_test.go`
and `e2e/scenarios_test.go`. Each new guard was mutation-checked: with the guard removed, its test fails.

| ID | Finding | Disposition |
|---|---|---|
| IR-01 | Release revocation vs. research cancellation | **Confirmed gap, fixed** |
| IR-02 | Release policy version | **Partially satisfied, fixed** |
| IR-03 | Fingerprinting limits | **Already satisfied**; tests added, documentation clarified |
| IR-04 | Cancellation and incomplete usage | **Already satisfied** (owner's S4 clarification); tests added |
| IR-05 | Reservation replay | **Partially satisfied, hardened** |
| IR-06 | Continuity and project knowledge | **Deferred to M1.3**; recorded as a design input |
| IR-07 | Public repository classification | **Confirmed**: current files sanitized; history is the owner's decision |
| IR-08 | ARGUS and feed-reader in migration | **Deferred to the v2-retirement gate** |

## IR-01 — revocation (confirmed gap, fixed)

`RevokeRelease` committed `revoked` and then cancelled the research assignment in a second transaction.
A crash in between left the research assignment live; its tokens still worked, because nothing on the
broker path consulted the release. Fixes:

1. Revocation and cancellation are now one transaction (`cancelTx`). Cancelling fences the executions, and
   live-token checks reject a fenced execution, so the research's tokens die when the transaction commits.
2. An independent check: every broker decision for a released research assignment (origin `release:<id>`)
   requires the release to still be `used` (`ReleaseInForce`). Otherwise the decision is "release no
   longer in force".
3. Revoking a revoked release is a no-op. Revoking after the research ended leaves it as it was.
   Disclosures already made stay in the audit and are not represented as undone. A restore can't
   reactivate a revoked release: the release row and the fence are both in the database, and the restore
   witness (ADR-0004 §6) fences the epoch.

Test: `TestRevocationFencesResearch` covers the simulated crash window, revocation proper and idempotence.

## IR-02 — policy version (partially satisfied, fixed)

Already true: every research call is decided under the active policy (destination enabled, class
ceiling, project, scope), so a destination the current policy disables is refused even under an earlier
release. What was missing was the consent itself: approving a release did not compare the policy it was
requested under. Now an approval under a different policy marks the release `expired` (with the reason)
and the worker has to ask again. The policy version includes a content hash (`<version>@<sha256 prefix>`),
so any change counts, even one that keeps the same version name. Expired, revoked and used releases were
already unreplayable (status checks in `DecideRelease`). Pending releases keep the conservative rule:
re-ask, with no compatibility engine.

Test: `TestReleasesFollowThePolicy`.

## IR-03 — fingerprinting (already satisfied; clarified)

The boundary is authority and context, not the fingerprint. A worker cannot create assignments (the owner
API requires the authenticated owner and rejects execution tokens), cannot write owner-kind history
entries, and cannot pick a release's class (it is always internal-shareable, set by the control plane).
Classes come from the assignment, never from worker labels. Children inherit the class, and private text
reaches shareable work only through the exact brief the owner approves (hash compared). The private-text
index (R4) is defense in depth against verbatim copying only. An unmatched fingerprint proves nothing,
and ADR-0010 R4 now says so.

Test: `TestPrivateWorkerHasNoPathToShareableWork`. A paraphrase that the fingerprint misses is refused
on every path by authority.

## IR-04 — cancellation and incomplete usage (already satisfied; tests added)

Implemented since the owner's S4 clarification (`f669a85`); the review read an earlier report. Accounting:

- A call that completes, or is cancelled, with final provider usage settles at the priced usage.
- A call that is cancelled, revoked or cut without final usage settles at the full reservation. Streamed
  deltas are never used to lower a charge.
- If the gateway crashes, the reservation persists and is charged (cross-binary test "gate restart
  mid-stream").
- If the control plane is unreachable, live checks fail closed: running streams are cut within one check
  interval (15 s by default) and new calls are refused. The cross-binary test, extended now, also cuts a
  running stream.

The reservation is (estimated prompt tokens × the worst input-side rate, including cache writes and long
prompt tiers) + max_tokens × the output rate, per attempt and summed over fallbacks. Reasoning tokens are
output, bounded by max_tokens. Concurrent calls reserve atomically against the assignment, and parent and
child budgets share one check (`children_reserved_usd`). If priced usage exceeds the reservation (the
prompt estimate is low), the full charge is still recorded, `model_gate_reservation_exceeded_total`
counts it, and the overspent assignment can't reserve again. Cutting a stream closes the upstream
connection. That stops Familiar's access to the response, but it is not proof that the provider stopped
billing, so the reservation is kept. A late settlement is recorded against the operation's original
assignment (the operation id is bound at reservation), never against a replacement execution.

Tests: e2e "cancelling the assignment cuts a running stream" now also asserts the full reservation is
charged; "control plane down" covers cutting a running stream; "incomplete usage is charged
conservatively" and "gate restart mid-stream" already existed.

## IR-05 — reservation replay (partially satisfied, hardened)

Already true: the gateway generates the operation id per upstream attempt (`<random request id>:<model>`),
so workers cannot choose or replay one, and every request is a new operation with its own reservation.
Settlement is single-shot (`already settled`), checks the broker that reserved, and records late
settlements against the right assignment. Gap: `ReserveOp` reused an existing reservation for a repeated
operation id from the same assignment. Only a broker key holder could send one, but one reservation could
then have covered two calls. Now operation ids are single-use, whatever the earlier reservation's state.

Test: `TestReservationsAreSingleUse` covers replay while reserved, replay after settlement, 10 concurrent
duplicates (exactly one allowed) and another assignment.

## IR-06 — continuity and knowledge (deferred, M1.3)

Accepted as the M1.3 product requirement: structured knowledge records in SQLite with provenance,
freshness and supersession, next to artifacts. No vector store. Multi-session architectural work with
GIDEON (on Familiar itself) is part of M1 acceptance.

## IR-07 — public repository (confirmed)

The ledger and the M1.2 plan had published site capacity figures, storage-cluster health and tuning
details, a disk self-test, the provider's monthly spend limit and dashboard and network details. These
are now in private records only. M0 evaluation figures reviewed under OD-5 stay. Earlier commits on the
public branch still contain the removed text. Rewriting published history is the owner's decision.
New entries keep site figures private, and the denylist scan remains defense in depth, not proof.

## IR-08 — ARGUS and feed-reader (deferred, migration gate)

Added to `migration-plan.md`: v3.0 keeps ARGUS and the feed-reader as they are (send-only, separate from
GIDEON, tool-less validated model runs). Before retiring v2, check their model-gate role, credentials,
state, Matrix, network policies and scheduling, so that retiring Hermes or v2 doesn't disable them.
Integration is v3.1 at the earliest.
