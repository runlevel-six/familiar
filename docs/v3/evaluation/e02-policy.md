# E-02 results: application policy backend

- Date: 2026-12-12. Code: `spikes/e02-policy/` (laptop, darwin/arm64, go 1.27.3). Synthetic fixtures only.
- Candidates: (a) embedded CEL, `cel.dev/cel-go` v0.32.0; (b) plain Go predicates behind the same
  contract. (c) OPA / Kyverno Authz were not built: both add a policy language and a larger dependency
  tree or a service, and nothing in the cases needed more than (a) or (b). Kyverno is not installed.

## What was tested (both backends, same policy and cases)

The trusted Go engine owns everything except the rule condition:

| Case group | Cases | Result (cel / go) |
|---|---|---|
| Scoped allow; out-of-scope ⇒ no match ⇒ deny; unknown action ⇒ deny | 3 | pass / pass |
| Deny precedence (Secret kind; `protected` resource with a matching allow) | 2 | pass / pass |
| Missing/invalid facts: unauthenticated, no project, no canonical resource id | 3 | pass / pass |
| Missing attribute inside a deny rule's condition ⇒ condition error ⇒ deny | 1 | pass / pass |
| Private PR allowed; public PR not covered (needs a release) | 2 | pass / pass |
| Approval: none, bound, changed digest, expired, revoked, other policy version, other project's identical effect | 7 | pass / pass |
| Failed verification ⇒ no match ⇒ deny | 1 | pass / pass |
| Heavy action deferred on pressure and on missing admission state; allowed when normal | 3 | pass / pass |
| Reload with invalid document (syntax/unknown predicate, unknown effect, no version, unknown field, duplicate id) under fail-closed and keep-last-valid | 20 | pass / pass |
| CEL only: non-bool, undeclared variable, type error, syntax error refused at load | 4 | pass |
| CEL only: quadratic comprehension over 1000 items stopped by cost limit ⇒ deny | 1 | pass |

## Measurements

| | CEL | Go predicates |
|---|---|---|
| Third-party modules in the binary | 8: cel-go, cel.dev/expr, antlr4-go, protobuf, genproto api + rpc (2024 pseudo-versions), golang.org/x/exp (pseudo-version), yaml v3 | 0 |
| Minimal static binary (`-trimpath -s -w`) | 10.3 MB | 2.7 MB |
| Evaluate: approved merge (fingerprint + 2 conditions) | 2.5 µs, 75 allocs | 0.6 µs, 13 allocs |
| Evaluate: scoped read (2 conditions) | 2.1 µs, 78 allocs | 0.04 µs, 0 allocs |

Latency is irrelevant at Familiar's request rates either way. Resident memory was not measured
separately; the binary size difference is the main footprint signal.

## Findings

1. The design's split holds: matching, precedence, approval validation, versioning and fail-closed
   behaviour are ~200 lines of Go, identical for both backends. The backend only answers "does this
   condition hold". Swapping backends later is cheap; the parity tests prove equivalence.
2. CEL gives owner-editable, type-checked, cost-bounded conditions without an image rebuild.
   Go predicates give the same decisions with no dependencies, but a new condition is code + image.
3. In the test policy every condition was a generic pattern over data that grants and assignments
   already carry (membership, equality, digest match). Parameterized Go predicates cover these.
4. cel-go's module path moved to `cel.dev/cel-go`; its dependency set includes protobuf and pinned
   pseudo-versions of genproto and x/exp, which conflicts with v2's minimal-dependency rule for
   credential-holding brokers (v2 threat T8).
5. Reload semantics: keep-last-valid can leave an older, *more permissive* policy active when the owner
   was tightening it. Fail-closed turns a bad edit into a safe outage (deny everything, alert). The
   implementer's default is fail-closed on both startup and reload (ADR-0002).
6. Approval consumption (single use, replay) cannot live in a pure evaluator; it belongs to the
   approval store, reserved atomically with the effect (design §6.2). E-03 must cover it.
