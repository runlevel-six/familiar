# E-07 spike: right-sizing method

Temporary code for v3 experiment E-07 (`docs/v3/design.md` §9.2, §12). Results:
`docs/v3/evaluation/e07-rightsizing.md`; decision: `docs/v3/decisions/0006-rightsizing-method.md`.
Not production code, not in `go.work`. No dependencies.

- `rightsize/`: the deterministic method and its T-19 fixture tests.
- `fetch.py`: bounded, read-only Prometheus queries (writes site data: private record only).
- `cmd/e07report/`: builds workloads from the fetch and prints a Markdown report.

```sh
cd spikes/e07-rightsizing && GOWORK=off go test ./...
python3 -I fetch.py <readonly-kubeconfig> /api/v1/namespaces/<ns>/services/<prometheus>:9090/proxy <private>/fetch.json 14
GOWORK=off go run ./cmd/e07report -data <private>/fetch.json -overhead <private>/overhead.json > <private>/report.md
```
