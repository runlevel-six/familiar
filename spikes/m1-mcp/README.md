# M1 step 1: Goose with HTTP MCP

Laptop harness for [docs/spikes/goose-mcp.md](../../docs/v2/spikes/goose-mcp.md).

- `stubmcp/`: a stand-in work-repo broker on `tools/internal/mcp` (bearer token
  required; logs headers, never the token). Not in go.work: build with
  `GOWORK=off go build`.
- The client is `spikes/s4/acpc` with `-mcp '[{"type":"http",...}]'`; the
  supervisor is `spikes/s4/supervisor`, unchanged.
- Goose 1.61.1 for macOS, `GOOSE_PATH_ROOT` per run, `GOOSE_MODE=approve`.
