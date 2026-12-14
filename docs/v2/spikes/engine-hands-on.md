# Engine spike, hands-on (S4, 2026-12-06)

> Hands-on test of Goose and OpenCode 2 behind ACP on the cluster, as planned
> in DESIGN §10 S4. Follows [engine-desk-research.md](engine-desk-research.md).
> Harness: `spikes/s4/` (supervisor, test client, images, manifests). Evening 1
> covered questions 1–6 and 8; evening 2 the builder run, question 7.
> **Torn down** after each: namespace `familiar-spike` deleted, model-gate
> reverted to its pre-spike config (checked identical).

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
  ServiceAccount token, restricted PSS. The data volume is a 2 GiB network block
  PVC. `HOME`, `TMPDIR` and the XDG directories (or `GOOSE_PATH_ROOT`) are on
  it.
- **Network:** default-deny. Egress is model-gate's `spike` port (8085) plus
  DNS for any name, so Hubble records every lookup and every refused
  connection.
- **Model:** model-gate role `spike`: Sonnet and Haiku, the builder key (no new
  key, the owner's choice), `max_tokens` clamped at 32000, $1.50/h and $3/day. For
  the builder run: clamped at 64000, $5/h and $10/day, as the builder role.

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

## Question 7: the builder run

The same job familiar-build had given Claude Code in an earlier production
build: implement a design doc in one of the owner's Go web apps (~680 lines: an
astronomy package with cross-checks against meeus, an API endpoint, config, a
page tile and section, docs) from a pinned commit, with the dispatcher's exact prompt, Sonnet,
`GOPROXY=off` and a prefetched module cache, a 400-turn cap, all tools allowed
except web access. Each engine ran one-shot (`goose run`, `opencode run
--standalone --auto`) in a Kata pod built on the exact `familiar-builder` image
of that build, with egress to model-gate only. The repository's verify command
then ran in the same pod. Hubble saw no connection to anything but model-gate.

| | Claude Code (production build) | Goose 1.61.1 | OpenCode 2.4.5 |
|---|---|---|---|
| Exit / blocked | 0 / no | 0 / no | 0 / no |
| Commits, diff | 2; 16 files, +1563 −8 | 4; 18 files, +1818 −11 | 4; 16 files, +1712 −9 |
| Verify (make check, golangci-lint, node --check, misspell) | pass | pass¹ | pass |
| Cost (model-gate, relative) | baseline | about 1.27× (47 calls, all Sonnet) | about 1.23× (39 Sonnet + 1 Haiku title) |
| Wall time | 8 min 49 s | 22 min 35 s² | 14 min 52 s |
| Peak pod memory | — | 2.45 GB | 2.32 GB (mostly the Go toolchain in both) |
| Blind review rank | 2nd= | **1st** | 2nd= |

¹ The first verify run failed on an existing web test that timed out after
10 minutes, because the spike put `TMPDIR` on the network block volume and the tests
build a SQLite file with hundreds of single-row commits. With `TMPDIR=/tmp`
(local, as in the real verify pod) it passed, with the same 88 s for
`internal/web` as the production build's verify. ² The same slow `TMPDIR` cost Goose two
5-minute shell-tool timeouts (`go test ./...`); Goose diagnosed it and moved
its own tests to `/dev/shm`. OpenCode ran with `TMPDIR=/tmp`.

**Blind review** (a separate agent given the spec and the three diffs as A, B
and C): all three are mergeable with minor comments, with no functional gaps
and no correctness bugs found; the astronomy code is functionally the same.
Goose's tests followed the spec's procedures most closely (the direct meeus
input, the merge rule, a minimum comparison count, exact boundary equalities,
DST day length) and its docs were the fullest; one documented deviation
(`dayLength` null when set comes before rise). Claude Code's cross-check was
slightly weaker. OpenCode left a stray duplicate `fetchNow()` call in existing
page code and a cross-check that could pass without comparing anything. All
three "fixed" `aria-labelledby` to `aria-labeledby` in the spec's text to
satisfy misspell, which a reviewer would revert.

So on the builder job, quality is a tie with Goose slightly ahead, and both
engines cost about 25% more than Claude Code. Neither blocked, hung, or asked
for anything in non-interactive mode.

## Not tested

- Client-supplied HTTP MCP servers and per-MCP-tool approval rules (needs a
  tool server reachable from the spike namespace).
- Goose's native `goose serve` (ACP over HTTP/WebSocket).

## Verdict

**Recommendation: Goose**, behind our supervisor, for both session pods and
the builder, with the supervisor doing three things the spike showed it must:

1. **Crash recovery:** don't let Goose resume a turn that was in flight. After
   a restart, load the session only once our own log shows the last turn
   ended, or start a new turn that tells the model what was cut off. Until
   then, builder Jobs keep their current shape (one run per pod, no resume).
2. **Approvals:** a timeout that denies, and `allow_always` stripped from
   every request; standing grants live in our config only.
3. **Hygiene:** Goose's request logs on the volume are pruned or switched off.

Why Goose over OpenCode, when OpenCode's crash recovery is safer:

- The builder test is a tie on quality (Goose slightly ahead), so the choice
  comes down to running it, where Goose leads: a quarter of the memory (which
  matters on a small, heavily reserved cluster), one static binary with
  attestations tied to its release tag, no outbound calls at all, and nothing
  executable unpacked onto the volume.
- OpenCode needs four undocumented switches to stay quiet, unpacks and runs
  binaries from its cache, and is two months into a rewrite releasing several
  times a week. Its attestation is signed from the `dev` branch, not the tag.
- Goose's weaknesses are both things the supervisor owns anyway (recovery,
  approvals). OpenCode's are in its runtime.

OpenCode remains the fallback, and the supervisor contract means switching is
a config change, not a rewrite. Claude Code stays the builder until the
supervisor exists; after that, the Goose builder costs about 25% more per
build than Claude Code in exchange for being
provider-neutral.

### Evening 1 notes, kept for the detail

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
