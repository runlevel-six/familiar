# frontdoor

The front door's own programs (DESIGN §9.6): what runs in a session pod, and
the session service with its web client, sanctum.

| Path | What |
|---|---|
| `cmd/supervisor` | Runs Goose as an ACP agent and stands between it and the session service: client auth (`_supervisor/hello`), the event log and replay, approvals ("always" removed, deny on timeout), the profile's MCP servers (its `mcp.json`: the work-repo broker with the work token, the web brokers with the web token), crash recovery, the profile check after every turn, a turn watchdog. Package comment has the details |
| `cmd/session` | The session service and sanctum, its web client: starts one Kata pod per session in `familiar-sessions` (one running at a time, idle ones stopped), connects to each supervisor, keeps transcripts (90 days, not in git or backups), and serves the owner's pages behind the site's single sign-on: sessions, the live transcript, images attached to messages (D70: cleaned of metadata), approval buttons, site-request cards for research sessions (answered through web-read's owner API) and Continue, the gate's whole diff and Merge, Promote (an excerpt of a research report becomes `promoted/<name>.md` on main) and a research question typed in the start form (it becomes the item's `brief.md`). Both write to main the only way its bot can: a `sanctum/` branch, a pull request, and a merge at that commit. Package comment has the details |
| `cmd/sessionctl` | A command-line client of the supervisor, for tests and debugging through `kubectl exec` |
| `profiles/` | One directory per profile (plan, design, research): Goose's `config.yaml` and `permission.yaml`, and `mcp.json`, the profile's MCP servers; baked into the image. A supervisor test checks every tool has a rule and every server the right token |
| `Dockerfile` | `familiar-session`: the three programs and Goose 1.61.1 on distroless (session pods run the supervisor; the service runs `session`) |
| `gate4/` | Milestone 1, Gate 4: a session pod by hand |

## Develop

```sh
go vet ./... && go test -race ./...
```

The supervisor's tests run it against a fake engine that behaves like Goose
where it matters: it resumes a cut-off turn after `session/load` and asks for
approval with "always" options.
