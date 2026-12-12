# E-02 spike: application policy evaluator

Temporary code for v3 experiment E-02 (`docs/v3/design.md` §12). Results:
`docs/v3/evaluation/e02-policy.md`; decision: `docs/v3/decisions/0002-application-policy-backend.md`.
Not production code, not in `go.work` (run with `GOWORK=off`).

- `policy/`: the typed decision contract (allow / require_approval / deny / defer), approval
  fingerprints, and the trusted engine: input validation, defer for heavy actions unless admission is
  normal, deny precedence, require_approval over allow, error in any applicable rule ⇒ deny, no match ⇒
  deny, approval checks (fingerprint, policy version, approver, expiry, revocation), versioned load with
  fail-closed or keep-last-valid reload.
- `celcond/`: conditions as CEL (cel.dev/cel-go), type-checked to bool at load, runtime cost limit.
- `gocond/`: conditions as named Go predicates (no dependencies).
- `parity/`: the same cases against both backends, reload cases, CEL type/cost cases, benchmarks.
- `cmd/size-*`: minimal binaries to measure size and dependencies.

```sh
cd spikes/e02-policy && GOWORK=off go test -count=1 ./... && GOWORK=off go test -run x -bench . ./parity
```
