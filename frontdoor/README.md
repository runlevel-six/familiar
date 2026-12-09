# frontdoor

The front door's own programs (DESIGN §9.6): what runs in a session pod, and
later the session service and its web client.

| Path | What |
|---|---|
| `cmd/supervisor` | Runs Goose as an ACP agent and stands between it and the session service: client auth (`_supervisor/hello`), the event log and replay, approvals ("always" removed, deny on timeout), the work-repo broker as the session's only MCP server, crash recovery, the profile check after every turn, a turn watchdog. Package comment has the details |
| `cmd/sessionctl` | A command-line client of the supervisor, for tests and debugging through `kubectl exec` |
| `profiles/plan` | Goose's `config.yaml` and `permission.yaml` for the plan profile, baked into the image |
| `Dockerfile` | `familiar-session`: both programs and Goose 1.61.1 on distroless |
| `gate4/` | Milestone 1, Gate 4: a session pod by hand |

## Develop

```sh
go vet ./... && go test -race ./...
```

The supervisor's tests run it against a fake engine that behaves like Goose
where it matters: it resumes a cut-off turn after `session/load` and asks for
approval with "always" options.
