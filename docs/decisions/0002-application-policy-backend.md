# ADR-0002: Application policy evaluator and its condition backend

- Status: accepted (owner, 2026-12-12, OD-2: Go predicates, under requirements R1–R9 below)
- Date: 2026-12-12
- Settles / affects: D-11, E-02, M1.1, S-01, S-02, S-04, S-05, S-06, S-07, S-11, S-16, S-20

## Context

Design §5.2 wants a typed, versioned decision contract with trusted Go owning matching, precedence,
approval validation and fail-closed behaviour; CEL was the leading expression language (D-11,
provisional). v2 has no policy engine: each broker hard-codes rules in Go tables, and the `tools`
module has no third-party dependencies by design (v2 threat T8). The first E-02 run showed both
backends pass the same cases, with CEL adding 8 third-party modules and ~7.5 MB per binary.
Evidence: [../evaluation/e02-policy.md](../records/evaluation/e02-policy.md).

## Decision

### Owner decision (OD-2), recorded as given

Go predicates, subject to these requirements (owner's words condensed only where marked):

> The original preference for CEL was driven by the need for flexible, declarative, externally
> enforced authorization, not by a requirement to use CEL specifically. A primary goal of v3 is to move
> from an extremely untrusted assistant with high operational friction to a constrained engineering
> employee with meaningful standing and task-scoped authority. We must not sacrifice that goal to
> preserve implementation simplicity.

- **R1** The policy document stays declarative, owner-controlled, versioned and deployable independently
  of executable code. Ordinary policy changes must not require rebuilding or redeploying broker images.
- **R2** Predicates are generic, typed, parameterized and composable; no narrowly hardcoded predicates
  for specific applications, repositories, responsibilities or policies where reusable primitives suffice.
- **R3** Adding projects, assigning responsibilities, changing resource scopes, adjusting thresholds and
  budgets, modifying destination policies, changing approval requirements, and promoting or reducing
  operational authority are configuration changes, not code changes.
- **R4** A fundamentally new condition primitive or privileged capability may need a trusted code change.
- **R5** Keep the backend-independent decision contract and parity tests; the condition backend stays
  separate from authorization semantics (deny precedence, default denial, scope intersection, approval
  validation, policy versioning, effect preconditions).
- **R6** Keep independent broker enforcement, authenticated authoritative inputs, fail-closed behaviour,
  revocation and current-state validation. Avoid policy interpretation drift between brokers.
- **R7** Validate documents and predicate parameters before activation. Unknown predicates, malformed
  conditions, stale or unavailable authoritative state and evaluation failures never produce allow.
- **R8** Exercise representative future v3 policies (autonomous dependency maintenance, right-sizing,
  progressive delegation, destination-specific information handling, skill execution, dynamic resource
  admission) and show that ordinary changes to them need no executable changes.
- **R9** Document the predicate approach's limits and explicit criteria for reconsidering CEL; if new
  responsibilities or ordinary policy changes keep needing predicate development, reconsider the backend
  instead of accumulating specialized predicates.
- No centralized authorization service and no extra dependencies merely to keep CEL possible. Keep the
  clean abstraction and the parity evidence.

### Implementation decided (spike `spikes/e02-policy/`, to become M1.1's evaluator)

1. **Policy document (owner config, JSON, in git):** declared resource-attribute types and grant-parameter
   types; `data` (thresholds, lists, budgets; types inferred and checked); registries of **grants**
   (project, responsibility, action and resource scope patterns, authority A0–A3, typed params, expiry,
   suspension), **destinations** (kind, highest data class, enabled), **skills** (id + sha256 digest,
   capabilities, revoked), **execution templates** (allowed actions); **named conditions**; **rules**
   (actions, effect allow / require_approval / defer / deny, condition).
2. **Engine semantics (trusted Go, backend-independent):** request validation; heavy actions defer unless
   admission state is `normal`; scope intersection template ∩ skill ∩ assignment ∩ grant (each layer only
   narrows; a missing layer denies); grants resolved from the document by the authenticated project and
   assignment's responsibility, never from the caller; built-in information-flow check for any transfer
   (enabled destination, context class ≤ destination ceiling, unlabelled context = restricted, restricted
   never leaves); rules per matching grant with deny > defer > require_approval > allow, an error in any
   reached condition denies, no match denies; approvals bound to a fingerprint of action, canonical
   resource, artifact digest, project, destination and policy version, plus approver, expiry, revocation;
   undeclared or mistyped resource attributes refused.
3. **Condition backend `pred`:** twelve generic node kinds over typed fact paths — `true`, `all`, `any`,
   `not`, `ref`, `exists`, `eq`, `in`, `subset`, `all_match` (globs), `cmp` (with a scalar multiplier),
   `class_at_most`. `all`/`any` short-circuit left to right so `exists` can guard. Every path, operand
   type, parameter key, glob, class value and named-condition reference is checked before activation;
   conditions are capped at 64 nodes (evaluation is linear, so no runtime cost meter).
4. **Versioning and reload:** decisions carry `version@sha256-prefix` of the document's bytes, so two brokers
   with different content can't report the same version, and every approval is invalidated by any policy
   change. Invalid document ⇒ **fail-closed** (no active policy, deny everything, error audited).
   Keep-last-valid is rejected because it can keep an older, more permissive policy after a tightening edit.
5. **CEL** stays as a test-only backend behind the same interface, run by the parity suite; it is not
   linked into any deployed binary.

### Requirement traceability

| Req | Evidence |
|---|---|
| R1 | Scenario tests edit only `testdata/policy.json` and reload it into the same compiled engine. Delivery (owner-only writable source, hot reload, version in audit) is an M1.1 work item |
| R2 | `pred` has no project/repository/responsibility knowledge; the old application-specific `gocond` was deleted |
| R3 | `scenarios_test.go`: new project grant, responsibility scoping, scope patterns, step-limit params, admission thresholds, protected-namespace list, destination ceilings/enable/new provider, approval-authority list, A0→A3 promotion, suspension, expiry, skill approval/revocation — all document edits |
| R4 | New fact sources (e.g. a new environment metric) and new registry kinds are trusted-code changes (`policy/facts.go`, `document.go`) |
| R5 | `parity_test.go`: 39 cases × 2 backends + reload cases; semantics live in `policy/`, not in a backend |
| R6 | Shared library + content-bound version (`TestVersionIsContentBound`); grants/approvals/skills revocable in config; admission state and metric age are current-state facts. Broker-side enforcement, authenticated inputs and effect preconditions remain in each broker (M1) |
| R7 | `TestInvalidDocumentsNeverActivate` (27 invalid documents), reload tests, error-denies and missing-metrics-defers cases |
| R8 | `TestDependencyMaintenance`, `TestRightSizing`, `TestProgressiveDelegation`, `TestDestinations`, `TestSkills`, `TestAdmission` |
| R9 | Limits and criteria below |

## Limits of the predicate approach (R9)

- Expressions are deliberately small: no arithmetic across facts beyond a scalar multiplier, no counts or
  lengths, no string functions beyond equality, membership and path globs, no time arithmetic (brokers
  supply ages as numbers), no iteration over lists of objects, no dynamic map lookup by a fact's value.
- Concepts that need lookups (grants, destinations, skills, templates) are engine semantics; a new kind of
  registry is a trusted-code change.
- Every fact the request can carry is declared in trusted code (`baseSchema`); resource attributes, grant
  parameters and data are declared in the document.
- CEL in the test suite has a weaker load-time check than `pred` (fact objects are untyped maps), so it
  is not a drop-in improvement on validation; swapping it in would need typed fact declarations.

## Criteria for reconsidering CEL (R9)

Re-run E-02 against the then-current policy when any of these holds:

1. Two ordinary policy changes (new responsibility, scope, threshold, approval requirement) within one
   milestone needed a new primitive or a primitive extension.
2. A proposed primitive is specific to one application, repository or responsibility.
3. The primitive set exceeds 15, or a real rule needs more than 64 nodes.
4. The owner needs expression features listed under limits (cross-fact arithmetic, counts, string
   functions, comprehensions) for an ordinary policy.

Every primitive added after this ADR is logged here with the policy change that required it.

### Primitive log

| Date | Primitive / change | Required by |
|---|---|---|
| 2026-12-12 | initial set (12 node kinds incl. `ref`) | E-02 representative policies |

## Alternatives considered

- Embedded CEL everywhere (the design's leading candidate): rejected by the owner for now (dependencies
  in credential-holding processes); remains swappable via the backend interface.
- CEL in the control plane only, with brokers enforcing its decisions: adds a decision hop and a central
  service; the owner ruled out a centralized authorization service for this purpose.
- OPA embedded or Kyverno Authz Server: second policy language and dependency tree or service; not built.
- Keep v2's per-broker tables: no shared contract, no require_approval/defer, no versioning.

## Trade-offs and security / operational impact

Workload admission is separate and unchanged: native ValidatingAdmissionPolicy (already used for session
pods); Kyverno is not introduced unless a requirement needs mutation or generation.

## Rollback / migration

The backend sits behind `policy.Backend`. Moving to CEL changes rule sources and the linked module, not
the contract, the engine semantics or the brokers' request construction.
