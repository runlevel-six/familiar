# E-05 spike: durable storage

Temporary code for v3 experiment E-05 (`docs/v3/design.md` §12). Results:
`docs/v3/evaluation/e05-storage.md`; decision: `docs/v3/decisions/0004-durable-storage.md`.
Not production code, not in `go.work` (run with `GOWORK=off`).

- `store/`: the storage contract (the control plane's transactions).
- `sqlitestore/`: SQLite through `database/sql`, driver ncruces or modernc (both pure Go).
- `filestore/`: dependency-free WAL + snapshot store, built for comparison.
- `storetest/`: the shared suite, including a SIGKILL crash test in a child process.
- `cmd/e05bench/`: `-mode commit|memory|inventory` on a given volume.
- `cluster/bench.yaml`: the OD-7 benchmark Job template (placeholders for node and path).

The file store is comparison evidence only; it is not a production backend (ADR-0004).
Linux-only test: `TestDiskFullENOSPC` needs `E05_ENOSPC_DIR` on a small tmpfs (see the evaluation).

```sh
cd spikes/e05-storage && GOWORK=off go test -count=1 -race ./...
GOWORK=off CGO_ENABLED=0 go build -o /tmp/e05bench ./cmd/e05bench
/tmp/e05bench -impl ncruces -dir /path/on/volume/empty -preload 100000 -n 300
```
