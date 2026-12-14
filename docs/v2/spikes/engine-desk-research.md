# Engine desk research (2026-12-06)

> Desk research by a research agent, before the hands-on spike (S4 in DESIGN.md §10). No engine was run. Claims cite their sources; verify before relying on them.

# Engine spike: the agent loop for familiar's session service

Date: 2026-12-06. Read-only research. No cluster access and no binaries run.

Evidence labels:
- **[V]**: verified from a cited URL or a GitHub API call. The `gh api` calls were run on 2026-12-06.
- **[L]**: read in a local repository, with the path given.
- **[I]**: inferred. A hands-on test has to confirm it.

## 1. Summary

- **Protocol.** Make the Agent Client Protocol (ACP) the contract between the session service and the engine. Put a small supervisor of our own, written in Go, inside each session pod. It starts the engine as an ACP subprocess over stdio, owns the network side (auth, a WebSocket or HTTP endpoint for the session service), and writes an append-only event log on the data volume. Reattaching clients replay from that log. This keeps the engine swappable. OpenCode, Goose, Hermes, Claude Code (through an adapter) and Codex (through an adapter) all speak ACP over stdio. ACP's network transport is still only a draft RFD (Streamable HTTP plus WebSocket, Draft since 2026-04-22), so for now the network leg should belong to us.
- **Engine.** Run a hands-on bake-off between **Goose** and **OpenCode 2**, both driven through ACP. Goose is the provisional favourite, for supply chain and egress:
  - one Rust binary;
  - GitHub build-provenance attestations;
  - Apache-2.0, governed by the Linux Foundation's AAIF;
  - telemetry is opt-in;
  - the only unconditional outbound call is a models.dev catalog fetch, which fails harmlessly.

  OpenCode 2 has the richer native server, and the owner already knows it. Against it: a Bun/npm dependency tree, a history of uncontrolled runtime downloads in v1 (npm plugin installs, ripgrep, tree-sitter parsers), a major rewrite only 8 weeks old, and several releases a week.
- **Hermes** stays for the Matrix agents (GIDEON, JETHRO, CALEB). It is not the session engine: Python with a large footprint, daily canary builds, quirks found locally, and its API sessions are a separate surface with LRU-capped stored responses.
- **Out:**
  - OpenHands: its SDK depends on LiteLLM.
  - Codex: custom providers must speak the Responses API, and it has no Anthropic Messages support.
  - Crush: FSL licence, metrics on by default, and an experimental server with no authentication.
  - Claude Code: Anthropic-only. It stays as today's builder until the new engine passes the builder test.
  - Pi: a strong runner-up. It has excellent one-shot and RPC modes and a `PI_OFFLINE` switch, but no ACP, no server mode, and no built-in approval gates.

## 2. Comparison table

Status labels in the table:
- **Y**: yes.
- **P**: partial, or needs work.
- **N**: no.
- **?**: unknown until tested.

| Criterion | OpenCode 2 (2.4.5, 2026-12-04) | Goose (1.61.1, 2026-11-26; 1.62.0 2026-12-04 partially published) | Hermes Agent (v0.23.3 in use; v0.23.6 latest, 2026-12-02) | Pi (earendil-works/pi 1.8.0, 2026-12-03) |
|---|---|---|---|---|
| Headless API/server | **Y.** `opencode serve` with an HTTP API (OpenAPI at `/docs/openapi.json`): sessions CRUD, prompt (queues), interrupt, a durable per-session event log with `follow=true`, a volatile `/api/event` stream, and a built-in web UI. [V] | **Y.** `goose serve` serves ACP over HTTP at `/acp` (SSE), with `/status`, a shared secret `GOOSE_SERVER__SECRET_KEY` and optional TLS. Also `goose acp` (stdio, inferred from the `goose-acp` binaries). [V] | **Y.** API server on :8642 (`API_SERVER_ENABLED`): OpenAI Chat Completions and Responses, `/v1/runs` with SSE events, stop, approval and clarify, plus `/api/sessions` CRUD and chat/stream. Bearer `API_SERVER_KEY`. [V] | **P.** No server. `pi --mode rpc` speaks JSONL over stdio, and there is a TypeScript SDK. [V] |
| Session resume after pod restart | **Y [I].** SQLite at `~/.local/share/opencode/opencode.db` (`OPENCODE_DB` overrides). Put XDG_DATA_HOME on the volume. The Docker docs warn sessions are "lost with the container otherwise". [V] What happens to a turn cut off mid-way is unknown. | **Y [I].** SQLite session store under the data dir. ACP `load_session`/`list_sessions` exist in `crates/goose/src/acp/server/dispatch.rs`. [V] | **Y.** state.db and sessions on the PVC are already proven. [L] But: "Max 100 stored responses (LRU)" on the API, and API sessions can't bind to sessions owned by the CLI or messaging surfaces. [V] | **Y [I].** JSONL session files (`--session-dir`). |
| Attachable clients / protocol | Own HTTP API, plus TUI/web via `opencode --server <url>` (Basic auth, user `opencode`, `OPENCODE_PASSWORD`). **ACP over stdio** (`opencode acp`): session/load replays, resume and fork, permissions, client-supplied HTTP MCP servers. One prompt at a time per session. [V] | **ACP natively**, over HTTP and stdio. Desktop attaches to a remote `goose serve` as an "External Backend". [V] | Own API. **ACP over stdio** (`hermes acp`, needs the `acp` extra): list, load, resume, fork after restart. Its CLI and TUI attach to the gateway over a local WebSocket, and disconnects don't cancel turns. [V] | Own RPC (stdio JSONL). No ACP upstream [I]. |
| Custom base URL: Anthropic format | **Y [V/I].** `@opencode/ai/providers/anthropic-compatible` package with `settings.baseURL`. The docs give no full example. | **Y [V].** `GOOSE_PROVIDER__TYPE=anthropic`, `GOOSE_PROVIDER__HOST=...`. Declarative custom providers also exist. | **Y [L].** `transport: anthropic_messages`, proven through model-gate. Needs `api_mode` too, and named auxiliary providers. | **Y [V].** `"anthropic": {"baseUrl": ...}` in models.json. |
| Custom base URL: OpenAI format | **Y [V].** `openai-compatible` provider, `settings.baseURL`, `env` key. v1 was used this way in agent-sandboxes. [L] | **Y [V].** openai provider with host, and declarative OpenAI-compatible providers. | **Y [V/I].** Custom provider, chat completions. | **Y [V].** `api: "openai-completions"`, `baseUrl`. |
| Dummy or no key | Y [I]. v1 used a placeholder env key. [L] | Y [I]. Set any value for `GOOSE_PROVIDER__API_KEY`. | **Y [L].** A keyless provider sends no key, and the gate adds it. | Y [I]. |
| Local models (vLLM/Ollama) | Y. Built-in vLLM/Ollama discovery and config providers. [V] | Y. Ollama and local inference built in (`local-inference` feature). [V] | Y [I]. | Y. llama.cpp/Ollama docs. [V] |
| MCP over streamable HTTP | Y. Remote MCP servers, plus HTTP MCP passed through ACP. v2.4.5 reconnects dropped servers. [V] | Y. `server.json` import, ACP `mcpServers` (headers treated as secret, 1.61.0). [V] | **Y [L].** In production today, with `include` lists. | Y. `pi mcp add --url`. [V] |
| Approval hooks | **Y.** Ordered rules `action/resource/effect` (allow/ask/deny), including per-MCP-tool rules (`<server>_<tool>`). "ask" waits for a client reply through the API (`/api/session/{id}/permission/{req}/reply`) or ACP. `policies` can hard-deny. [V] | **Y.** `GOOSE_MODE=approve\|smart_approve\|auto`, per-tool permissions, ACP `request_permission` (1.61.0 "tool approval optional for execution"). [V] | **P–Y.** `/v1/runs/{id}/approval`, and ACP for "dangerous terminal commands" and MCP trust-gate consent. Per-MCP-tool approval is unconfirmed. [V] | **N** built-in ("does not ask for approval"). An extension can intercept tool calls. [V/I] |
| One-shot builder mode | **Y.** `opencode run "<prompt>"`. `--standalone` gives a private server. [V] Non-interactive permission behaviour needs testing. | **Y.** `goose run -t / --recipe`, headless (`GOOSE_DISABLE_SESSION_NAMING`, `GOOSE_MAX_TURNS`). [V] | **P.** `hermes chat -q` now always goes through a gateway it starts (`hermes gateway ensure`). That is awkward in a Job. [V] | **Y.** Print/JSON mode (`-p`). [V] |
| Outbound calls (see §4) | Many in v1. v2 is undocumented. | Few. One is unconditional (models.dev). | Several; most are switched off in our config. [L] | `pi.dev` version and catalog checks, stopped by `PI_OFFLINE`. [V] |
| Runtime / dependencies | Bun-compiled TypeScript, about 129 MB binary (v1). [L S2] Large npm tree. Also a GHCR image (runs as root by default). | Rust. One static musl binary available. Many crates (Electron UI separate). | Python 3.14. Exact-pinned direct dependencies plus uv.lock, plus a Node TUI. Image starts as root with s6. [V/L] | TypeScript/Node. The installer pins via a lockfile; npm install does not. [V] |
| Release integrity | SHA256SUMS **and** GitHub build-provenance attestations (4 found for `opencode-linux-x64.tar.gz` v2.4.5). [V gh api] The v1 install script checks nothing. [L S2] | GitHub attestations (found for `goose-x86_64-unknown-linux-musl.tar.gz` v1.61.1). No checksum file. `goose update` verifies with sigstore. [V] | No release assets. Docker image only, pinned by digest. [V/L] | SHA256SUMS. No attestation found. [V] |
| Cadence | About 2–4 releases a week. v2.0 was a breaking rewrite on 2026-10-12. [V] | About weekly. [V] | Stable about weekly, canary daily. [V] | About weekly. [V] |
| Licence / maintenance | MIT. Anomaly (company). Very active. [V] | Apache-2.0. AAIF (Linux Foundation) since the move from Block. Active. [V] | MIT. Nous Research. Very active. [V] | MIT. Earendil. Active. [V] |
| LiteLLM | None [I: TS ecosystem]. | No dependency. It has a *client* provider for a LiteLLM proxy (`providers/litellm.rs`), which is harmless. [V] | Not in core dependencies (pyproject grep). [V] | None [I]. |

## 3. Per-candidate notes

### 3.1 OpenCode (anomalyco/opencode, formerly sst)

**What agent-sandboxes already learned [L]:**
- In `lib/credentials.sh`, `go/internal/host/app/opencode.go` and `docker/Dockerfile.opencode`, OpenCode v1 runs with `OPENCODE_CONFIG_CONTENT`: `enabled_providers: ["openai-compat"]`, one provider with `npm: "@ai-sdk/openai-compatible"`, `options.baseURL`, `apiKey: "{env:OPENAI_API_KEY}"`, and a models map built from `GET <base>/models`.
- The model list is fetched on the host because the pod can't fetch it.
- The Dockerfile pulls `latest` from GitHub with no checksum, unless a version is pinned.
- S2 (`docs/design/spikes/S2.md`):
  - v1.0.180's installer verifies nothing.
  - Its updater switch is `OPENCODE_DISABLE_AUTOUPDATE` or config `autoupdate`. The current docs call it `update: "disable"`, and it is read from global config only.
  - It writes one binary in place.
  - It is a dynamic glibc ELF of about 129 MB.
- `docs/how-to/resuming-sessions.md`: OpenCode sessions couldn't be recreated in agent-sandboxes, but only because the key came from the host shell. This is not an OpenCode limitation.
- `v3-trial.md`: OpenCode through the broker had "not yet run against a real endpoint".

**Upstream now (v2):**
- **Version 2.0, 2026-10-12** [V ai-tldr]. It turned OpenCode into a background service that the TUI, web and desktop all talk to.
  - A new plugin API; v1 plugins no longer work.
  - Clients use `@opencode/client`.
  - Only AGENTS.md is read (no CLAUDE.md).
  - LSP is not run.
  - The config shape changed (`permissions`, `shell`, `subagent`, `policies`), although v1 files are normalized.
- **Latest:** v2.4.5 on 2026-12-04 [V changelog, gh].
- **Server:** `opencode serve` (foreground; the docs recommend it for Docker and systemd). Password from `OPENCODE_PASSWORD`, Basic auth with user `opencode`. Data under `~/.local/share/opencode`.

  API [V https://opencode.ai/docs/server/]:

  | Purpose | Endpoint |
  |---|---|
  | Sessions | `POST/GET /api/session`, `.../{id}` |
  | Prompt (returns once queued) | `POST .../{id}/prompt` |
  | Interrupt | `POST .../interrupt` |
  | Wait | `POST /api/experimental/session/{id}/wait` |
  | Durable event log (`follow=true`) | `GET /api/experimental/session/{id}/log` |
  | Volatile global events | `GET /api/event` |
  | Permission requests and replies | `/api/session/{id}/permission/...` |
  | Pairing | `/api/pair` |

  The durable log is marked *experimental*.
- **ACP** [V https://opencode.ai/docs/acp/]:
  - `opencode acp` over stdio.
  - `session/load` replays, and `session/resume` and `session/fork` exist.
  - Permission requests offer allow once, always, or reject.
  - The client can supply HTTP MCP servers (headers pass through).
  - One prompt per session at a time.
  - Auth goes through `opencode auth login`. The `authenticate` request does not collect credentials, so config-based providers are needed.
- **Permissions** [V https://opencode.ai/docs/permissions/]:
  - Ordered rules; the last match wins; no match means `ask`.
  - MCP tools are named `<server>_<tool>`.
  - `always` writes project-scoped allow rules into its state. Watch this: approvals persist on the volume.
  - `policies` hard-deny and can be managed globally.
  - The base policy **allows everything** except `.env` reads, so we must ship a deny-first rule set.
- **Providers** [V https://opencode.ai/docs/providers/]:
  - Custom provider: `package: "@opencode/ai/providers/openai-compatible"`, `settings.baseURL`.
  - `anthropic-compatible` is listed as a native package.
  - `package` may be an npm name or a `file://` URL. Whether a non-bundled package is fetched from npm at runtime is not stated. In v1, non-bundled `npm` values were installed at runtime [V particula].
- **Telemetry:** none by default. OTLP only if `OTEL_EXPORTER_OTLP_ENDPOINT` is set [V troubleshooting; particula].
- **Supply chain:**
  - Release assets carry SHA256SUMS and GitHub artifact attestations. `gh api repos/anomalyco/opencode/attestations/<digest>` returned 4 for `opencode-linux-x64.tar.gz` v2.4.5 [V].
  - The darwin zip had none.
  - The runtime is Bun with a large npm tree. That ecosystem had worm incidents in 2026 (Hermes' pyproject cites "Mini Shai-Hulud" hitting PyPI, 2026-05-12) [I about OpenCode's exposure].
- **Risks:**
  - Churn: v2 is 8 weeks old, and "experimental" endpoints are the ones we'd need.
  - Uncontrolled runtime downloads (§4).

### 3.2 Hermes Agent (Nous Research)

**What familiar already learned [L]:**
- From `docs/explanation/local-test-findings.md` and `deploy/familiar/hermes/config.yaml`:
  - All model calls, auxiliary ones included, go through model-gate once the auxiliary providers are named explicitly. With `provider: main`, side tasks went to `/chat/completions`.
  - `max_tokens` is pinned at the model maximum (128k), so the gate has to clamp it.
  - Unlimited turns by default.
  - The image starts as root with s6; it runs fine as uid 10000 with a read-only root plus writable `/run` and `/tmp`.
  - Its own outbound calls: a model catalog fetch (hermes-agent.nousresearch.com and raw.githubusercontent.com, every 20 min) and GitHub. Fixed with `model_catalog.enabled: false`.
  - Discovery probes (`/api/tags`, `/props`, `/version`) stopped with `discover_models: false`.
  - A long plugin denylist was needed, and it must be re-checked on every upgrade.
  - "Hermes starts a local API server on 127.0.0.1:8642 even when told not to; its own CLI talks to the gateway through it."
- DESIGN S3 (2026-12-06): Hermes doesn't replay Matrix messages that arrive while it is down.

**The :8642 API** [V https://hermes-agent.nousresearch.com/docs/user-guide/features/api-server]. It is much more than OpenAI-compatible chat:
- `/v1/chat/completions` and `/v1/responses`, with sessions via `X-Hermes-Session-Id` or `previous_response_id`.
- `/v1/runs` with SSE events, `stop`, `approval` (identity-checked, with `execution_generation`), `clarify` and `steer`.
- `/api/sessions` CRUD, messages, fork, chat and chat/stream.
- `/api/jobs` (cron).
- Bearer key "required for every deployment"; multi-profile routes at `/p/<profile>/`.

So an external service *can* drive sessions and approvals.

**Limits:**
- "Max 100 stored responses (LRU eviction)".
- API sessions can't bind to sessions owned by the CLI, TUI or messaging surfaces (HTTP 409).
- The approval surface centres on dangerous terminal commands and MCP trust consent. Per-tool approval of our MCP tools is unconfirmed.

**ACP:** `hermes acp` over stdio (needs the `acp` extra). Sessions persist in its database and can be loaded, resumed and forked after a restart, but the editor must resend `mcpServers`. Approvals offer allow once, session, always, or deny, with a 300 s timeout that denies. [V https://hermes-agent.nousresearch.com/docs/user-guide/features/acp]

**As a builder:** `hermes chat -q` exists, but chat now "discovers or starts the profile's gateway … and attaches over the gateway's local WebSocket", and in-process options such as `--worktree` and `--run-budget` are refused. A one-shot Job would run a gateway plus a client. [V website/docs/user-guide/cli.md via gh]

**Supply chain** [V pyproject.toml via gh]:
- MIT, Python 3.14.
- Direct dependencies exact-pinned plus uv.lock, a deliberate policy since 2026-05-12.
- No LiteLLM in core dependencies.
- No signed release artifacts; we pin the Docker image by digest [L].
- Daily canary tags.

**Verdict:** keep it for the Matrix agents. It is a general assistant runtime with a large surface (dozens of plugins and platforms to deny-list), not a coding harness.

### 3.3 Goose (now aaif-goose/goose; Block donated it to the Agentic AI Foundation)

- **Repo** [V gh]: `block/goose` redirects to `aaif-goose/goose`. Apache-2.0, Rust, last push 2026-12-04.
- **Releases:**
  - v1.61.1 (2026-11-26) has 47 assets, including static `goose-x86_64-unknown-linux-musl.tar.gz`. A GitHub attestation exists for it [V gh api].
  - v1.62.0 (2026-12-04) had only 5 `goose-acp-*` assets when checked, so it is probably mid-publish [I].
- **Server** [V `documentation/docs/guides/remote-goose-server.md` via gh]:
  - `goose serve --host --port [--tls]` with `GOOSE_SERVER__SECRET_KEY` (header `X-Secret-Key`).
  - Serves ACP at `/acp` (SSE; returns 406 without SSE headers) and `/status`.
  - Goose Desktop is itself an ACP client of `goose serve`. This is the closest match to "engine behind a protocol" of any candidate.
  - `--dangerously-unauthenticated` exists; don't use it.
- **ACP methods:** `dispatch.rs` handles new and load session, list sessions, set config option (provider, mode, model, thinking_effort), and permission round trips (`permission_confirmation` in `acp/server.rs`) [V gh code search].
  - 1.61.0 notes: "Treat all headers as secret in mcpServers configs over ACP", "Make tool approval optional for execution", `@agentclientprotocol/sdk` 2.6.0 [V release notes].
  - 1.56.0: `session/prompt` fails when a turn ends on an error [V releasebot].
- **Providers** [V `environment-variables.md`]:
  - `GOOSE_PROVIDER`, `GOOSE_PROVIDER__TYPE`, `GOOSE_PROVIDER__HOST`, `GOOSE_PROVIDER__API_KEY`.
  - Anthropic and OpenAI types take a host; declarative custom providers; Ollama and local inference.
  - `GOOSE_CONTEXT_LIMIT` for proxies.
- **Approvals:** `GOOSE_MODE` is `auto` (the default), `approve` or `smart_approve`. `smart_approve` asks a model, which is a model-gate cost [I]. Per-tool permissions exist; over ACP the client answers.
- **Headless:**
  - `goose run` with recipes (YAML: prompt, extensions, settings including `max_turns` and provider/model).
  - `GOOSE_MAX_TURNS` defaults to **1000**; set it low.
  - `GOOSE_DISABLE_SESSION_NAMING` avoids a side model call.
  - Headless runs use a 5-minute Anthropic cache TTL.
- **Telemetry** [V `crates/goose/src/posthog.rs`]:
  - PostHog (`us.i.posthog.com`) fires only on explicit opt-in. No choice means off.
  - `GOOSE_TELEMETRY_OFF=1` forces it off.
  - Only "onboarding_" events from the desktop UI bypass the check (`emit_event`); the CLI and server don't use that path [I].
  - OTLP only if configured.
- **Model catalog** [V `crates/goose/src/model_catalog.rs`, `crates/goose-cli/Cargo.toml`]:
  - `initialize()` spawns a fetch of `https://models.dev/api.json` at startup, gated only by the **compile-time** feature `online-model-meta`, which is on in `default`.
  - No runtime switch was found (a code search for a disable variable found nothing).
  - Failure is logged and ignored.
  - So either a Cilium deny (noise in flow logs, as with Hermes) or our own build with `--no-default-features` and a chosen feature list (`portable-default` already omits it, along with `update` and `local-inference`).
- **Updates:** `goose update` is explicit for the CLI and sigstore-verified. Building without it is possible via `disable-update`, and `portable-default` omits `update`.
- **Other features to switch off** [I]:
  - `bundled-mcp` (the built-in "developer" extension with shell and file tools; needed for the builder, not for CALEB-like sessions).
  - `GOOSE_RECIPE_GITHUB_REPO` (recipe fetch from GitHub; leave unset).
  - Keyring: `GOOSE_DISABLE_KEYRING`, so secrets fall back to a file. None will exist.
  - OAuth callback server, only for Databricks and similar providers.
- **LiteLLM:** `providers/litellm.rs` is an HTTP client for a LiteLLM *proxy*, not a dependency [V code search; I on the absence of a Python dependency, since this is Rust].

### 3.4 Others scanned

- **Pi** (earendil-works/pi, formerly badlogic/pi-mono; MIT; v1.8.0, 2026-12-03) [V gh, docs/*.md via gh]:
  - Print and JSON one-shot modes; `--mode rpc` (stdio JSONL) with a TypeScript `RpcClient`; an SDK.
  - Its own small MCP client (stdio and Streamable HTTP; no official SDK dependency).
  - `baseUrl` overrides for built-in Anthropic and openai-completions providers.
  - `PI_OFFLINE` stops startup calls to `pi.dev` (version check and catalog refresh).
  - The telemetry package is contracts only, with no exporter.
  - **No approval prompts by design** ("does not ask for approval before every tool call"); gating needs an extension.
  - No ACP and no server.
  - Excellent as a builder candidate; weak as an interactive session engine without our own wrapper. Runner-up.
- **Crush** (Charm; Go):
  - **FSL-1.1-MIT** licence (source-available; becomes MIT after 2 years).
  - Metrics on by default; `CRUSH_DISABLE_METRICS` or `DO_NOT_TRACK` turn them off.
  - The provider catalog is auto-updated from Catwalk.
  - Client/server mode is `experimental`, has **no authentication**, and uses a Unix socket.
  - Its release signing is the best in the field: sigstore-signed checksums and per-artifact SBOMs [V gh].
  - **Out** on licence, default telemetry, and server immaturity.
- **Codex CLI** (Apache-2.0, Rust):
  - Best release signing: `.sigstore` per binary [V gh].
  - `codex app-server` is a good JSON-RPC protocol, and `codex-acp` exists [I].
  - But custom providers now need `wire_api = "responses"`; chat was dropped in 2026 [V secondary: dev.to, codex.danielvaughan.com]. It does not speak Anthropic Messages.
  - Model-agnostic would mean model-gate translating Responses to every backend.
  - Also, the S2 log [L] shows it calls chatgpt.com endpoints when logged in with ChatGPT. That would be avoided with an API key provider [I].
  - **Out.**
- **OpenHands:** `openhands-sdk/pyproject.toml` requires `litellm>=1.108.3,<1.109` [V gh]. **Out** (LiteLLM).
- **Claude Code:** Anthropic-only, so it is not a model-agnostic engine. It stays the builder until the bake-off winner passes the builder test. It can still sit behind the same ACP supervisor through an adapter.

## 4. Outbound calls inventory (what must be disabled or blocked)

| Engine | Call | Disable |
|---|---|---|
| OpenCode v1 (1.18.x) [V particula, Oct 2026] | Model catalog `models.opencode.ai` (since 1.18.10; formerly models.dev) at start and hourly | `OPENCODE_DISABLE_MODELS_FETCH=1` (undocumented; reportedly checked only after the cache and bundled snapshot fail [V voodisss, v1.3.0]); `OPENCODE_MODELS_PATH` for a local file |
| | Update check (opencode.ai, GitHub, registries) | `OPENCODE_DISABLE_AUTOUPDATE=1` or `autoupdate: false`; v2 uses `update: "disable"` in global config. 1.19.0 stopped auto-installing updates [V] |
| | Share (`opncd.ai`) | `share: "disabled"`, `OPENCODE_DISABLE_SHARE=1` |
| | Zen hosted provider (free models with no key) | `enabled_providers` / `disabled_providers: ["opencode"]` (v2: `policies` with `provider.use`) |
| | **Config-dir plugin install from npm** (`@opencode-ai/plugin`), in the background | **No setting.** A pre-staged `node_modules` or a read-only directory; `OPENCODE_PURE` doesn't stop it |
| | Plugins listed in config | `OPENCODE_PURE=1` / `--pure` |
| | Non-bundled provider packages from npm | Use bundled providers only |
| | LSP servers and formatters (GitHub, go, gem, npm) | Leave `lsp`/`formatter` unset; `OPENCODE_DISABLE_LSP_DOWNLOAD` is partial. v2 doesn't run LSP [V] |
| | **ripgrep download** from GitHub if `rg` is missing | Ship `rg` in the image |
| | **Tree-sitter parsers** (github.com, raw.githubusercontent.com) on demand | No setting; blocked by egress (highlighting only) |
| | Web search (Exa, Parallel) and webfetch | `permissions` deny `websearch`/`webfetch`; avoid `OPENCODE_EXPERIMENTAL` / `OPENCODE_ENABLE_EXA` |
| | Web UI assets from `app.opencode.ai` (v1.3) | v2 serves its UI from the server [V docs/cli/web]; unverified for v2 [I] |
| | OpenTunnel (`opencode pair --remote`) | Never run it |
| | `api.opencode.ai` (`opencode github`) | Never run it |
| OpenCode v2 | **Undocumented.** v2 renamed settings [V particula update 2026-11-05] | Hands-on test with Hubble |
| Goose [V source] | `models.dev/api.json` at start | Compile out (`online-model-meta`) or egress deny; failure is ignored |
| | PostHog | Opt-in; `GOOSE_TELEMETRY_OFF=1` as belt and braces |
| | `goose update` (GitHub; sigstore) | Explicit command only; compile out with `disable-update` |
| | Recipe repository on GitHub | Leave `GOOSE_RECIPE_GITHUB_REPO` unset |
| | Provider model-list refresh (`providers/inventory/refresh`) | Goes to the configured provider host, i.e. model-gate [I]; model-gate must answer or refuse `/v1/models` |
| | OAuth callback listener, extension allowlist URL (`GOOSE_ALLOWLIST`) | Unused |
| Hermes [L] | Model catalog (hermes-agent.nousresearch.com, raw.githubusercontent.com) every 20 min | `model_catalog.enabled: false` |
| | GitHub at start | Blocked; harmless |
| | Discovery probes to the provider | `discover_models: false` |
| | Plugin discovery and platforms | `plugins.disabled` list |
| Pi [V] | `pi.dev` version check and catalog refresh | `PI_OFFLINE=1` |

Everything above is in addition to model-driven egress (shell, webfetch), which deny-by-default Cilium already covers.

## 5. Protocol between the session service and the engine

- **ACP** (agentclientprotocol.com) is the only cross-engine standard all front-runners implement:
  - OpenCode (stdio), Goose (stdio and HTTP), Hermes (stdio, with extra installed).
  - Claude Code and Codex via adapters [I].
  - Session methods (new, load, resume, list, fork, close), `session/request_permission`, client-supplied MCP servers (HTTP plus headers), config options (model, mode). [V OpenCode ACP doc; Goose dispatch.rs]
- **Remote transport:** the Streamable HTTP + WebSocket RFD has been Draft since 2026-04-22. The v2 transports page still defines only stdio. [V https://agentclientprotocol.com/rfds/streamable-http-websocket-transport, https://agentclientprotocol.com/protocol/v2/transports]
- **Suggested shape [I]:** a Go supervisor as PID 1 in the session pod, with no credentials. It:
  - spawns the engine with ACP on stdio;
  - exposes one authenticated endpoint (WebSocket) to the session service only, enforced by Cilium ingress;
  - persists every ACP notification to an append-only log on the data volume, so the terminal and web clients can reattach and replay;
  - re-issues `session/load` after a pod restart;
  - turns `session/request_permission` into our gate (human in the UI, or an automated policy), with a timeout that denies.
- **What we give up with ACP vs native APIs:**
  - OpenCode's durable event log and multi-client sharing.
  - Hermes' runs and jobs API.
  - These are features the supervisor would rebuild minimally.
- **Gaps in ACP to accept:**
  - One prompt at a time per session (OpenCode).
  - MCP servers must be resent on load (Hermes).
  - The `authenticate` flow doesn't fit dummy keys, so provider config must come from files and environment.
  - Usage reporting is a draft RFD.

## 6. Open questions for the hands-on test

Same pod template for every engine: Kata, non-root, read-only root, data PVC, no ServiceAccount token, Cilium default-deny with flow logging.

1. **Egress census.** Start each engine (OpenCode 2.4.x, Goose 1.61.x) with only model-gate and one MCP server allowed. Run 30 minutes idle and then a session. List every refused DNS name and connection from Hubble (OpenCode v2 most of all: npm plugin install, catalog, ripgrep, tree-sitter). Does anything break when refused, or hang at startup (the v1 report of a hang on `@opencode-ai/plugin` install)?
2. **Read-only root.** Which paths does each engine write? Can XDG_DATA_HOME, XDG_CONFIG_HOME, XDG_CACHE_HOME and XDG_STATE_HOME all live on the data volume? Does OpenCode's GHCR image (root by default) run as non-root?
3. **model-gate, Anthropic format.**
   - Do the main calls *and* side calls (titles, compaction, summary agents, `smart_approve`) all go to the configured provider?
   - `max_tokens` behaviour: is a clamp needed, as with Hermes?
   - Does a dummy or absent key work?
   - Which discovery endpoints get probed (`/v1/models`, etc.)?
   - Does OpenCode's `anthropic-compatible` package honour `baseURL` for every request?
4. **Restart mid-turn.** Kill the pod during a tool call. After restart and `session/load`:
   - Is the transcript intact?
   - Is the interrupted turn marked, or does it re-run a tool? Idempotence matters for the builder's push.
   - Is a pending permission request re-raised or lost?
5. **Approvals.**
   - Can a per-MCP-tool rule force `ask` through ACP `request_permission` in both engines?
   - What happens when the client is disconnected? A timeout that denies, or an indefinite wait?
   - Does "always" persist state on the volume that we'd need to audit (OpenCode writes allow rules)?
6. **ACP fidelity.**
   - Streaming granularity (text deltas, tool start and end).
   - Cancellation (`session/cancel`).
   - Model switch via config options.
   - Do client-supplied HTTP MCP servers with headers work?
   - Goose's native ACP over HTTP vs a stdio ACP behind our supervisor: is the native one worth using?
7. **Builder run.** Fixed prompt plus design doc, Go repo, modules prefetched, no internet, `git push` through the broker.
   - `goose run --recipe` vs `opencode run`: exit codes, a turn cap, non-interactive permission defaults (must not block on `ask`), cost through model-gate.
   - Compare with today's `claude -p` on the same design doc.
8. **Local model.** One turn with tool calls against vLLM or Ollama, through the OpenAI-compatible path of model-gate once it exists (OpenCode marks discovered vLLM models tools-disabled).
9. **Release verification.** `gh attestation verify` on the exact artifact. Build our image from the verified tarball and pin it by digest. For Goose, decide whether to build from source with `portable-default` minus `online-model-meta` (a Rust toolchain in the builder pipeline) or block egress.
10. **Footprint.** Idle RSS of each engine plus the supervisor under Kata. Hermes idles at about 480 MiB plus about 320 MiB of Kata overhead [L DESIGN S3]; the `familiar-agents` quota is tight.

## 7. Recommendation and reasoning

1. **Adopt ACP as the contract**, behind our own per-pod Go supervisor that owns transport, auth, the replay log and the approval gate. This is what keeps the engine replaceable, and it lets Claude Code stay usable for the builder through an adapter during migration.
2. **Bake-off between Goose and OpenCode 2**, using the tests in §6. Provisional pick: **Goose**, because on the criteria that weigh most for familiar it leads:
   - **T8 supply chain:** one Rust binary, attestations, Apache-2.0, foundation governance; it can be rebuilt with features compiled out. OpenCode has a large npm/Bun tree and an 8-week-old v2 with "experimental" endpoints.
   - **Outbound:** telemetry is opt-in, and there is one harmless catalog fetch. OpenCode v1 had several *non-disableable* downloads, and the v2 state is undocumented.
   - **Protocol:** ACP is Goose's primary interface (even its desktop app is an ACP client), so it is the least likely to lag.
   - **OpenCode wins if the test shows** clean v2 egress and noticeably better coding results on the builder test. Its native server (durable log, web UI, permission API) is the most complete, and the owner knows it.
3. **Keep Hermes** for the Matrix agents. Don't build the session platform on it.
4. **Pi** is the fallback for the builder alone if both front-runners disappoint in one-shot mode: clean `PI_OFFLINE`, small MCP client, good print mode. But it has no gates and no ACP.

## Sources

- OpenCode:
  - Server API: https://opencode.ai/docs/server/
  - Config: https://opencode.ai/docs/config/
  - Providers: https://opencode.ai/docs/providers/
  - ACP: https://opencode.ai/docs/acp/
  - Permissions: https://opencode.ai/docs/permissions/
  - Web and serve: https://opencode.ai/docs/cli/web
  - Troubleshooting: https://opencode.ai/docs/troubleshooting/
  - Changelog: https://opencode.ai/changelog
- OpenCode 2.0 release: https://ai-tldr.dev/releases/anomalyco-opencode-2-0/index.md ; https://thenewstack.io/opencode-2-shared-service/
- OpenCode egress (v1):
  - https://particula.tech/blog/opencode-offline-mode-air-gapped (2026-10-02, v1.18.34)
  - https://voodisss.github.io/opencode-privacy-fix/ (v1.3.0)
  - https://github.com/anomalyco/opencode/issues/18492
- Goose:
  - https://github.com/aaif-goose/goose: `documentation/docs/guides/remote-goose-server.md`, `environment-variables.md`, `usage-data.md`, `crates/goose/src/posthog.rs`, `crates/goose/src/model_catalog.rs`, `crates/goose-cli/Cargo.toml`, `crates/goose/src/acp/server/dispatch.rs`, release notes v1.61.0
  - https://releasebot.io/updates/aaif-goose/goose
- Hermes:
  - https://hermes-agent.nousresearch.com/docs/user-guide/features/api-server
  - https://hermes-agent.nousresearch.com/docs/user-guide/features/acp
  - https://github.com/NousResearch/hermes-agent: `pyproject.toml`, `website/docs/user-guide/cli.md`
- ACP:
  - https://agentclientprotocol.com/rfds/streamable-http-websocket-transport
  - https://agentclientprotocol.com/protocol/v2/transports
- Crush:
  - https://crush.charm.land/server/index
  - https://crush.charm.land/advanced/metrics
  - https://github.com/charmbracelet/crush `LICENSE.md`
- Pi: https://github.com/earendil-works/pi `packages/coding-agent/docs/{rpc,models,mcp,security,environment-variables}.md`, `packages/telemetry`, `packages/mcp`
- Codex: https://dev.to/creeta/codex-cli-dropped-chat-wire-opencodex-picks-up-the-routing-2emb ; https://codex.danielvaughan.com/2026/04/23/codex-cli-custom-model-providers-configuration-guide/
- OpenHands: https://github.com/OpenHands/software-agent-sdk `openhands-sdk/pyproject.toml`
- Release metadata and attestations: `gh api repos/<repo>/releases`, `repos/<repo>/attestations/<digest>` (2026-12-06)
- Local:
  - agent-sandboxes: `docs/design/spikes/S2.md`, `docs/design/spikes/S8.md` (around line 2726), `docs/design/v3-trial.md`, `docs/how-to/resuming-sessions.md`, `docs/design/v3-architecture.md` (around line 2847), `lib/credentials.sh`, `docker/Dockerfile.opencode`, `config/agents/opencode.yaml`, `go/internal/host/app/opencode.go`
  - familiar: `docs/explanation/local-test-findings.md`, `docs/reference/jethro.md`, `deploy/familiar/hermes/config.yaml`, `deploy/familiar/hermes/deployment.yaml`, `docs/DESIGN.md` (D4, S3, D51)
