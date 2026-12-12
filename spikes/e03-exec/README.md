# E-03 spike: durable execution

Temporary code for v3 experiment E-03 (`docs/v3/design.md` §12). Results:
`docs/v3/evaluation/e03-durable-execution.md`; decision: `docs/v3/decisions/0005-durable-execution.md`.
Not production code, not in `go.work` (run with `GOWORK=off`).

- `ctrl/schema.go`: tables and the assignment transition table (design §6.1 + proposed amendments).
- `ctrl/ctrl.go`: submit, triggers, budgets, scheduler `Tick`, executions and fencing, approvals,
  cancellation, suspension.
- `ctrl/outbox.go`: effects recorded before they are attempted, dispatch, reconciliation.
- `ctrl/*_test.go`: one test per E-03 case; `TestCrashRecovery` SIGKILLs a child worker repeatedly.
- `cmd/e03bench`: lifecycle rate and RSS.

```sh
cd spikes/e03-exec && GOWORK=off go test -count=1 -race ./...
```
