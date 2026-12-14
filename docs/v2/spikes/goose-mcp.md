# Goose with our HTTP MCP servers (M6 milestone 1, step 1, 2026-12-08)

> Hands-on test of Goose with a client-supplied Streamable-HTTP MCP server,
> header auth and per-MCP-tool approval rules: what S4 left untested
> ([engine-hands-on.md](engine-hands-on.md), "Not tested"), and the open
> question in the [front-door proposal](../proposals/one-front-door.md) §6.
> Run on the laptop, with no cluster changes. Spend: about $0.07 on a scratch
> key.

## Setup

- **Engine:** Goose 1.61.1, `goose-aarch64-apple-darwin.tar.gz` from the
  release, with its sha256 checked against the release's asset digest. It ran
  as `goose acp` behind the S4 supervisor (`spikes/s4/supervisor`), unchanged.
  Settings: `GOOSE_MODE=approve`, provider `anthropic`, model
  `claude-sonnet-5-5`, `GOOSE_PATH_ROOT` set to a fresh scratch directory for
  each run.
- **Client:** `spikes/s4/acpc`, with a new `-mcp` flag. `session/new` sends a
  real `mcpServers` entry: type `http`, name `work`, the stub's URL, and an
  `Authorization: Bearer …` header.
- **Stand-in for the work-repo broker:** `spikes/m1-mcp/stubmcp`, built on
  `tools/internal/mcp`.
  - It has four tools over an in-memory file map: `list_files` and
    `read_file` (read), and `write_file` and `delete_file` (marked `Write`).
  - It refuses any `/mcp` request without the bearer token.
  - It logs each request's method, MCP headers and whether the token matched,
    never the token itself.

## Results

| Question | Finding |
|---|---|
| 1. Does a client-supplied HTTP MCP server connect? | **Yes, once our library was fixed** (see below). The `Authorization` header was sent on every request: discover, `tools/list` and each `tools/call`. Goose stores the header as a `${GOOSE_CLIENT_SECRET_…}` placeholder in `sessions.db`, and the value is in none of Goose's files. **But the S4 supervisor's `events.jsonl` has the token in plain text**, because it logs `session/new` verbatim. |
| 2. Which protocol version? | **Modern, 2026-07-28.** Goose opens with `server/discover` and the `Mcp-Method` / `MCP-Protocol-Version` / `Mcp-Name` headers, and it needs no `Mcp-Session-Id`. Our library's discover result was **missing `ttlMs` and `cacheScope`**, which the spec's caching utility makes a MUST for `server/discover` and `tools/list`. Goose's MCP client (rmcp) rejected it with the misleading `expect initialized result` (upstream issue #13386). **Fixed in `tools/internal/mcp`**: both results now carry `ttlMs: 300000` and `cacheScope: "private"`, and there's a test. |
| 3. Per-tool rules | Keys are `<extension>__<tool>`, e.g. `work__write_file`. **In `approve` mode every tool asks**, reads included, unless it's in `always_allow`; Goose ignored `readOnlyHint`. With reads in `always_allow` and `write_file` in `ask_before`, reads ran freely and only the write raised `session/request_permission`. The request carries the full `rawInput` (path and content), so a gate can show exactly what would be written. |
| 4. `never_allow` | Refused **at call time** (`status: failed`, and the model is told it was declined). The tool is **still listed** to the model. |
| 5. `allow_always` on an MCP tool | Same as `developer__shell` in S4: Goose **moves the tool into `always_allow` in `permission.yaml`**, and later sessions in that pod write without asking (checked). **With `permission.yaml` read-only, Goose panics** (`Failed to open permission.yaml lock file: Permission denied`, `permission.rs:209`): the process stays up, the turn hangs forever and the tool never runs. So a read-only file is no defence; stripping `allow_always` in the supervisor is the only one. |
| 6. Is the plan profile "work repo only"? | **Not by leaving extensions out.** An empty `extensions: {}` still enables seven bundled *platform* extensions: developer (shell, edit, tree), Extension Manager (`manage_extensions` can **add extensions mid-session**), analyze, apps, summon (`delegate`, `load`), scheduler and tom. **Listing each one with `enabled: false` in `config.yaml` removes them all.** The only tool left is `load_skill`, and `never_allow: [load_skill]` refuses it. |
| 7. What lands under `GOOSE_PATH_ROOT` | `state/logs/llm_request.N.jsonl` (full requests, as S4 found), `data/sessions/sessions.db`, a CLI log, `data/apps/clock.html`, and `data/model_catalog/models_dev_api.json` (6.8 MB). **The macOS build fetched the models.dev catalogue at start**, which S4's linux-musl build didn't contain. Recheck that at Gate 4 in Kata, where a refused fetch must not slow the start. Goose also calls the provider's `GET /v1/models` at session start, as S4 saw. |
| Fail-open start | If an MCP extension fails to start, **`session/new` still succeeds**. Goose logs a WARN and carries on without it, and nothing in ACP tells the client. |

## What this changes

Nothing in D52 or the front-door design. Goose stays the engine, and header
auth plus per-tool rules work, so step 3's broker design holds: an HMAC session
token in an `Authorization` header, the path checks done in the broker. Each
point below is a requirement for steps 3 and 4.

**Profile config (`config.yaml` and `permission.yaml`, one fixed set per profile):**
- Every platform extension is listed with `enabled: false`. The test checks
  the enabled list in `sessions.db`, not the config, so a new bundled
  extension in a Goose upgrade fails it.
- `always_allow` holds the profile's read tools, `ask_before` its write tools.
- `never_allow` holds `load_skill` and anything listed but not wanted.
- Standing grants live only here (D52).

**Supervisor (step 4):**
- **Strip `allow_always`** (and `reject_always`) from every
  `request_permission`. A client can't be trusted to leave them alone, and
  Goose can't be stopped from writing them.
- **Check the config after each turn.** It compares `permission.yaml` with
  the profile's copy and ends the session if they differ.
- **A turn watchdog.** A turn with no ACP traffic for N minutes is cancelled
  and reported, to catch hangs like the read-only panic.
- **Inject `mcpServers` itself, and keep their headers out of the event log.**
- **Check that the session really got its tools.** It reads the enabled
  extensions from `sessions.db`, or makes a cheap `tools/list` probe, and
  fails the session start if the broker is missing.

**Library:** the caching-hint fix ships to the live tool servers with their
next image build. Hermes uses the legacy handshake, which the fix doesn't
touch.

## Not tested

- The Kata pod path (Cilium, model-gate's beta header, the models.dev fetch
  refused): that's Gate 4.
- `smart_approve` mode. `approve` plus explicit lists does what we need and is
  easier to reason about.
- Goose 1.62.0.
