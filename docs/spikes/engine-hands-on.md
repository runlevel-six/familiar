# Engine spike, hands-on (S4, 2026-12-06)

> Hands-on test of Goose and OpenCode 2 behind ACP on the cluster, as planned
> in DESIGN §10 S4. Follows [engine-desk-research.md](engine-desk-research.md).
> Harness: `spikes/s4/` (supervisor, test client, images, manifests). Evening 1
> covered questions 1–6 and 8; question 7 (the builder run) is still to do.
> **Torn down 2026-12-06 23:27 UTC:** namespace `familiar-spike` deleted and
> model-gate reverted to its pre-spike config (checked identical). Evening 2
> recreates both from `spikes/s4/`. Spend: about $0.14.

## Setup

- **Engines:** Goose 1.61.1 (`goose-x86_64-unknown-linux-musl.tar.gz`) and
  OpenCode 2.4.5 (`opencode-linux-x64.tar.gz`). Goose 1.62.0 was still
  half-published (5 of 47 assets), so it wasn't used. Both tarballs passed
  `gh attestation verify`. Each went into a Debian trixie-slim image with git
  and ripgrep, pinned by digest, at `ghcr.io/runlevel-six/familiar-spike`.
- **Supervisor:** `acp-supervisor` runs the engine's stdio ACP agent
  (`goose acp`, `opencode acp`). It exposes the stream on TCP, logs every
  message to the volume, answers a repeated `initialize` from cache, holds
  permission requests while no client is attached (re-raised on attach), and
  answers `cancelled` after a timeout.
- **Pod:** `familiar-spike` namespace, Kata, uid 10000, read-only root, no
  ServiceAccount token, restricted PSS. The data volume is a 2 GiB ceph-block
  PVC. `HOME`, `TMPDIR` and the XDG directories (or `GOOSE_PATH_ROOT`) are on
  it.
- **Network:** default-deny. Egress is model-gate's `spike` port (8085) plus
  DNS for any name, so Hubble records every lookup and every refused
  connection.
- **Model:** model-gate role `spike`: Sonnet and Haiku, the builder key (no new
  key), `max_tokens` clamped at 32000, $1.50/h and $3/day.

## Results

| Question | Goose 1.61.1 | OpenCode 2.4.5 |
|---|---|---|
| 1. Outbound calls | **None** seen beyond model-gate across three pod starts and ~40 min. No `models.dev` lookup: the release binary doesn't even contain the URL, so this build seems to lack `online-model-meta`. The PostHog URL and key are compiled in; nothing was sent (telemetry is off by default; `GOOSE_TELEMETRY_OFF=1` set too). | **`models.opencode.ai`** at start and then **every ~5 min** while idle, refused by Cilium each time (14 SYNs to each of 2 IPs); nothing broke. **`OPENCODE_DISABLE_MODELS_FETCH=1` stops it** (no lookup in the next 6 min). Other switches found in the binary and set: `OPENCODE_DISABLE_AUTOUPDATE`, `…_FREE_MODELS`, `…_CLAUDE_CODE`, `…_FILEWATCHER` (the last removed the watchers on `/` and `/etc`). None of them is in the docs. |
| 2. Side calls via model-gate | All calls went to model-gate. Titles: one extra call on each of the first two turns, on **Sonnet** (the main model). `GET /v1/models` on each `session/load` (refused as a discovery probe). Asks for `max_tokens` 128000: **clamp needed**. | All calls went to model-gate. Titles on **Haiku**. Also asks for 128000: **clamp needed**. Believes Sonnet's context is **1,000,000** tokens; `providers.anthropic.models.claude-sonnet-5-5.limit.context: 200000` in the managed config fixes it (checked in `usage_update`). |
| Beta headers | Sent `thinking-binding-controls-2026-08-01` and was refused (403), which Goose reported as "Authentication required" (misleading). `context-1m-2025-08-07` exists in code for big contexts; still refused. | None refused. |
| 3. ACP: attach, detach, replay | Works. `session/load` replays the whole transcript, tool calls included. Detaching mid-turn is harmless: the turn finishes and the supervisor logs it. `session/cancel` stops the turn in 0.3 s and kills the running shell command. | Works the same way. Its ACP permission ids are small integers counted per process (0, 1, 2…); ours must not assume they're unique across restarts. |
| 4. Pod dies mid-tool-call | **Unsafe.** After `session/load`, Goose marks the cut-off call failed, then **resumes the interrupted turn by itself**, and the model **re-issued the same non-idempotent command**. Only approve mode stopped it (a new permission request). In `auto` mode it would have run twice. | **Safe.** The replay shows the cut-off call as `in_progress` for good (stale status), but nothing resumes. The model's context records "Tool execution interrupted"; the next prompt works, and the model said it didn't know how far the command got. Nothing re-ran. |
| 5. Approvals | Per-tool rule (`permission.yaml`, `ask_before: developer__shell`, mode `approve`) raises `session/request_permission` with the exact command. Options allow always/once and reject once/always. A `cancelled` answer → the tool fails with "The user has declined…", and the model carries on. **With no client: waits for ever** (still waiting after 12 min); the supervisor's re-raise on attach worked and a deny took effect at once. | `permissions` rules (`shell: ask`) raise the same request, with cwd and locations. A `cancelled` answer **ends the whole turn** (`stopReason: cancelled`). **With no client: also waits for ever** (still waiting after 10 min); re-raise and deny worked. |
| "Always allow" | **Whole tool, every session:** `allow_always` on `echo one` added `shell` to `always_allow` in `permission.yaml`, and an `rm` in a *new* session then ran without asking. It overrides the `ask_before` rule. | **A command pattern for the project:** `allow_always` on `echo one` saved `echo *` (project-scoped, in `opencode.db`); `echo four` in a new session ran without asking, `rm` still asked. |
| 6. Non-root, read-only root, state on the volume | Yes. Everything under `GOOSE_PATH_ROOT`; `/tmp` untouched. Writes **full model request logs** (`state/logs/llm_request.0-9.jsonl`) to the volume. | Yes, with XDG on the volume. But: Bun unpacks native `.so`/`.node` files into `TMPDIR` and **runs a PTY daemon binary it unpacks into the cache** (`xdg/cache/opencode/bin/opencode-pty`), so the volume can't be `noexec`. It also puts file watchers on `/`, `/etc` and `/data`. |
| 8. Memory under Kata | ~96 MiB RSS for `goose acp`, 4 MiB supervisor; cgroup 121 MiB idle, 128 MiB peak. | Three processes: the ACP front end (~100 MiB), a private `opencode serve` (~240 MiB) and the PTY daemon; cgroup 353 MiB, 395 MiB peak. |

Both engines: a minimal turn costs about 7k (Goose) or 7–14k (OpenCode)
system-prompt tokens, cached after the first turn; ACP `usage_update` carries
a cost figure in USD.

## Platform findings (not about either engine)

- **`kubectl port-forward` doesn't work into a Kata pod.** containerd dials the
  port in the sandbox's host-side network namespace, while the process listens
  in the guest. The session service must reach session pods over the pod
  network (Service or pod IP, with a Cilium ingress rule), not via the API
  server. The spike runs its client inside the pod with `kubectl exec`.
- A TCP readiness probe on the ACP port counts as a client and kicked the real
  one every 10 s. The real supervisor needs a separate health port.
- The supervisor's own timeout is required: neither engine ever times out a
  pending approval on its own.
- In both engines, "always allow" grants more than the request shows (the
  whole tool in Goose, a wildcard pattern in OpenCode) and the ACP request
  doesn't say what will be saved. The supervisor should drop `allow_always`
  options before a client sees them; standing grants belong in our config.

## Not tested yet

- Question 7, the builder run (evening 2).
- Client-supplied HTTP MCP servers and per-MCP-tool approval rules (needs a
  tool server reachable from the spike namespace).
- Goose's native `goose serve` (ACP over HTTP/WebSocket).

## Where it stands after evening 1

No verdict until the builder run (question 7). So far:

- **Goose** is lighter (a quarter of OpenCode's memory, one static binary, no
  outbound calls at all in this build). Its crash recovery is the main worry:
  it resumes a cut-off turn on its own and the model re-ran a non-idempotent
  command. The supervisor would have to stop that, for example by never
  sending `session/load` for a turn that was in flight and starting a new turn
  with a note instead, or by running the builder only with approvals on.
- **OpenCode** recovers more safely (marks the call interrupted, re-runs
  nothing) and its config is more expressive (managed config in
  `/etc/opencode`, policies, per-command permissions, context caps). Against it:
  ~3× the memory, a catalog fetch every 5 minutes unless an undocumented
  switch is set, and executables unpacked onto the writable volume.
- **Both** work behind the same supervisor with no engine-specific code, which
  is the main thing ACP was meant to prove.
