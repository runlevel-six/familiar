# E-02 spike: application policy evaluator

Temporary code for v3 experiment E-02 (`docs/v3/design.md` §12). Results:
`docs/v3/evaluation/e02-policy.md`; decision: `docs/v3/decisions/0002-application-policy-backend.md`.
Not production code, not in `go.work` (run with `GOWORK=off`).

- `policy/`: the typed decision contract (allow / require_approval / defer / deny), the policy document
  (grants, destinations, skills, templates, data, named conditions, rules) and its validation, and the
  trusted engine: input validation, scope intersection, grant resolution, information-flow check,
  precedence, approval checks, content-bound versioning, fail-closed reload.
- `pred/`: the chosen backend (ADR-0002): generic typed primitives composed in the document, checked
  before activation. No dependencies.
- `celcond/`: conditions as CEL (cel.dev/cel-go), kept test-only behind the same interface.
- `parity/`: the same cases against both backends, reload cases, CEL type/cost cases, benchmarks.
- `scenarios/`: representative v3 policies (`testdata/v3-policy.json`); every change is a document edit.
- `cmd/size-*`: minimal binaries to measure size and dependencies.

```sh
cd spikes/e02-policy && GOWORK=off go test -count=1 ./... && GOWORK=off go test -run x -bench . ./parity
```
