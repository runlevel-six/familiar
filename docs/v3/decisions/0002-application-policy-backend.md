# ADR-0002: Application policy evaluator and its condition backend

- Status: proposed (contract and fail-closed reload: implementer-accepted; backend choice: owner decision OD-2)
- Date: 2026-12-12
- Settles / affects: D-11, E-02, M1.1, S-01, S-02, S-05, S-06

## Context

Design §5.2 wants a typed, versioned decision contract with trusted Go owning matching, precedence,
approval validation and fail-closed behaviour; CEL is the leading expression language (D-11, provisional).
v2 has no policy engine: each broker hard-codes rules in Go tables, and the `tools` module has no
third-party dependencies by design (v2 threat T8). Evidence: [../evaluation/e02-policy.md](../evaluation/e02-policy.md).

## Decision

1. **Contract (accepted by implementer):** the spike's `policy` package shape becomes M1.1's evaluator:
   outcomes allow / require_approval / deny / defer; broker-built request with authenticated principal,
   assignment, canonical resource id, artifact/verification, admission state and a broker-looked-up
   approval; validation failure ⇒ deny; any applicable rule erroring ⇒ deny; deny > require_approval >
   allow; no match ⇒ deny; heavy actions defer unless admission is `normal`; approvals bound to a
   fingerprint of action, canonical resource, artifact digest, project and policy version, plus approver,
   expiry and revocation. Approval consumption is the approval store's job, not the evaluator's.
2. **Reload (accepted by implementer):** fail-closed. An invalid document leaves no active policy and
   every request is denied until a valid one loads; the load error is audited and alerted on.
   Keep-last-valid is rejected because it can keep an older, more permissive policy after a tightening edit.
3. **Condition backend (owner, OD-2):** one of
   - **A. Embedded CEL** in a dedicated policy module, linked by the control plane and by brokers.
     Owner-editable, type-checked, cost-bounded conditions; +8 third-party modules and ~7.5 MB per binary
     in the credential-holding processes.
   - **B. Go predicates** behind the same contract; the policy document selects and parameterizes them.
     Zero dependencies; a new kind of condition is a reviewed code change and a new image.
   - **C. CEL in the control plane only.** Brokers stay dependency-free and enforce the control plane's
     decision (signed, short-lived, bound to the request fingerprint) plus their own fixed checks.
     Adds a decision hop; brokers fail closed if the control plane is down.

   **Implementer's recommendation: B now**, keeping the backend interface and parity tests so A or C can be
   adopted when the owner wants to write conditions without a release. Reasons: every condition needed so
   far is a generic pattern over grant/assignment data; Familiar's policy changes are owner-reviewed git
   changes either way; and B keeps the trusted computing base smallest.

## Alternatives considered

- OPA embedded or Kyverno Authz Server: a second policy language and a larger dependency tree or an extra
  service, with nothing in the cases that needed it. Not built.
- Keep v2's per-broker tables: no shared contract, no require_approval/defer outcomes, no versioning.

## Evidence

Spike `spikes/e02-policy/`: 64 subtests pass on both backends; CEL type and cost cases; benchmarks and
binary sizes in the evaluation record.

## Trade-offs and security / operational impact

Workload admission is separate and unchanged: native ValidatingAdmissionPolicy stays (already used for
session pods); Kyverno is not introduced unless a requirement needs mutation or generation.

## Rollback / migration

The backend sits behind an interface. Moving between A, B and C changes rule sources and the linked
module, not the contract or the brokers' request construction.
