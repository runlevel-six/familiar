# E-01 spike: reasoning runtime comparison

Temporary harness for v3 experiment E-01 (`docs/v3/design.md` §12). Results:
`docs/v3/evaluation/e01-runtime.md`; decision: `docs/v3/decisions/0009-reasoning-runtime.md`.

- `toolsrv/`: the shared MCP tool server (synthetic fixtures, hard denial, slow step tool, independent call log).
- `egresscheck/`: network probe run inside each runtime's image.
- `pyworker/`: Pydantic AI image, `worker.py` (history saved per step, SIGTERM cancel, resume) and
  `approve.py` (two-phase durable approval).
- `goose/`: Goose config (the v2 plan profile's extension list) and permissions for the E-01 tools.
- `tasks/`: the six prompts, identical for both runtimes.
- `run.sh`: `up | probe | goose TASK [cancel|restart] | py TASK [cancel|restart] | down`. Needs a scratch key
  in the keychain (service "familiar e01 scratch", account anthropic); never prints it; `down` removes the copy.

Builds: `GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build` for toolsrv and egresscheck (this module),
the S4 supervisor and acpc, and model-gate, into `$W/bin`.
