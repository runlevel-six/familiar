# model-gate reference

model-gate is the only familiar component that holds Anthropic API keys. Agents
send unauthenticated Messages API requests to their role's port; the gate checks
each request, swaps in the role's key, forwards it to the API, meters the cost and
writes one audit line. Source: [`model-gate/`](../../model-gate). Go standard
library only.

## Command line

| Flag | Default | |
|---|---|---|
| `-config` | `/etc/model-gate/config.json` | The JSON configuration file |
| `-check` | off | Validate the configuration and read the key files, then exit |

## Configuration

A JSON file; unknown fields are errors. Example:
[`model-gate/config.example.json`](../../model-gate/config.example.json).

### Top level

| Field | Default | |
|---|---|---|
| `upstream` | `https://api.anthropic.com` | The API base URL. Must be `https` |
| `metrics_listen` | | Address for `/metrics` and `/healthz`. Keep agents away from it with network policy |
| `state_file` | | Where spend is persisted, so a restart doesn't reset the budget windows. Optional, recommended |
| `max_request_bytes` | 32 MiB | Largest accepted request body |
| `bytes_per_token_estimate` | 2.5 | Request bytes per estimated input token, for [spend reservations](#spend-reservations). 1–8; lower is more conservative |
| `max_response_bytes` | 64 MiB | Largest buffered non-streaming response |
| `prices` | | Rates per model ID; see [Prices](#prices). Every model a role allows needs one |
| `roles` | | One or more [roles](#roles) |
| `control_plane` | | v3: `{decide_url, broker_key_file, destination, timeout_ms (3000)}`, required by roles with `execution_tokens`; see [Execution tokens](#execution-tokens-v3) |
| `cancel_output_slack_tokens` | 1024 | Output tokens charged beyond the last seen usage when a client cancels a stream; see [Spend reservations](#spend-reservations) |

### Roles

Each role is one caller identity with its own listening port. The network policy
decides which pods can reach which port, so a caller can't claim another role.

| Field | Required | |
|---|---|---|
| `name` | yes | Unique role name, used in logs and metrics |
| `listen` | yes | Address the role listens on, e.g. `:8081`. Unique, and not `metrics_listen` |
| `key_file` | yes | File holding the role's API key (a mounted Secret). Keys never come from environment variables |
| `models` | yes | Exact model IDs the role may request; also applies to fallback models |
| `max_tokens_per_request` | yes | Highest `max_tokens` allowed |
| `clamp_max_tokens` | | Lower an over-cap `max_tokens` to the cap instead of rejecting the request. The original value is logged as `max_tokens_requested` |
| `hourly_usd`, `daily_usd` | | Budgets per fixed UTC hour and day. `0` disables a window |
| `max_concurrent_requests` | 4 | In-flight `/v1/messages` requests allowed for the role; more get 429 `concurrency_limit` |
| `allowed_betas` | yes | Exact `anthropic-beta` values passed through; anything else is rejected. `[]` allows none |
| `allowed_tool_types` | | Tool `type` prefixes allowed besides custom tools, e.g. `"bash_"`. Empty means custom tools only |
| `no_tools` | | Refuse any request that declares tools, custom or not: 403 `tools_not_allowed`. For roles that must only answer, like the Phase 3 `reader` |
| `allow_default_fallbacks` | | Allow `fallbacks: "default"`, where the API picks the fallback model, possibly outside `models` |
| `debug_capture_dir` | | Write request and response bodies here. Off by default: bodies are prompts and may contain cluster data |
| `execution_tokens` | | v3: callers authenticate each request with a worker execution token, checked by the control plane per model. Can't be combined with `allow_default_fallbacks` |

### Execution tokens (v3)

For a role with `execution_tokens`, the listener alone is not the identity. Each request carries the worker's
execution token in `x-api-key` (or `Authorization: Bearer`), and before the request is sent the gate asks the
[control plane](control-plane.md#broker-decision-api--broker-listen) about every model it names (the primary and each
fallback): action `model.invoke`, resource `model:<id>`, `destination_id` from `control_plane.destination`. The gate
authenticates with its own broker key. The control plane verifies the token, identifies the execution and
compares the assignment's data class with the destination's ceiling under the owner's policy. The gate keeps no
destination or class rule of its own.

| Control plane says | Client gets |
|---|---|
| `allow` (for every model) | The request proceeds under the role's other checks and budgets |
| `deny`, or anything unrecognised | 403 `policy_deny` (the client gets no policy reason; it is in the audit line's `detail`) |
| `require_approval` | 403 `policy_require_approval` (the control plane has parked the execution for the owner) |
| `defer` | 503 `policy_defer` |
| No answer, an error status or a timeout | 503 `control_plane_unavailable`: fail closed |
| (no token) | 401 `execution_token_required` |

The token is never forwarded upstream. The audit line adds `assignment`, `execution` and `policy_version`.

**Assignment budgets (OD-15).** The request's reservation travels with the primary model's decision
(`reserve_usd`): the control plane holds it against the assignment's budget in the same step and denies the call
if it doesn't fit. Afterwards the gate settles what it charged (`/b/settle`, operation `<request id>:<model>`);
if it can't, the reservation stays charged there. The gate's own role budgets still apply.

**Revocation.** While a request runs, the gate asks the control plane every `live_check_seconds` (default 15)
whether the execution is still live (`/b/live`); when it isn't (cancel, park, lease loss), the gate cuts the
upstream and charges the request like a client cancel (`error: execution_revoked`). An unreachable control
plane is not taken as revocation; the next request fails closed.

### Prices

USD per million tokens. Check them against
[Anthropic's pricing page](https://platform.claude.com/docs/en/about-claude/pricing)
before deploying; they were last checked on 2026-11-23.

| Field | |
|---|---|
| `input`, `output` | Uncached input and output |
| `cache_read` | Cache hits |
| `cache_write_5m`, `cache_write_1h` | Cache writes with a 5-minute or 1-hour lifetime |
| `long_context` | Optional second rate card: `over_prompt_tokens` plus the same five rates. A request whose prompt is over the threshold is charged entirely at these rates |

## What it checks

In order. Rejections use the API's own error format (`{"type":"error","error":{…}}`)
and carry an `X-Model-Gate: rejected` header.

| Check | On failure |
|---|---|
| Endpoint is `POST /v1/messages` or `POST /v1/messages/count_tokens` | 403 `path_not_allowed`, or 405 for the wrong method. Hermes' model-discovery probes (`GET` of exactly `/v1/models`, `/v1/models/{id}`, `/models`, `/api/v1/models`, `/api/tags`, `/props`, `/v1/props` or `/version`) get 404 `discovery_probe` instead, answered locally, so they don't count as endpoint rejections |
| Hourly and daily budget not yet spent (`count_tokens` and `models` are free) | 429 `hourly_budget_exhausted` / `daily_budget_exhausted` |
| Body within `max_request_bytes` | 413 `request_too_large` |
| Body is JSON | 400 `invalid_json` |
| Body is unambiguous: valid UTF-8, no duplicate keys at any depth, no key that differs only in case from a field the gate checks (top level, tools, fallbacks, and each message's `role` and `content`) | 400 `ambiguous_json` |
| Every image and document block in `system` and `messages` (including inside `tool_result` content and content documents) has an inline source: `base64`, `text` or `content`. A `url` source makes the API fetch the URL from Anthropic's network; `file` reads the Files API. Other types are refused until allowed. `tool_use` input isn't inspected | 403 `source_not_allowed` |
| `model` is in `models` (also for `count_tokens`) | 403 `model_not_allowed` |
| `max_tokens` between 1 and the cap (after clamping, if on) | 400 `max_tokens_over_cap` |
| (`/v1/messages`, after the other body checks) Under `max_concurrent_requests`, and the request's [reservation](#spend-reservations) fits in both windows beside spend and other reservations | 429 `concurrency_limit`, `request_exceeds_budget` (the reservation alone is over a window), `hourly_budget_exhausted` / `daily_budget_exhausted` |
| Tools are custom, or their `type` matches `allowed_tool_types` | 403 `server_tool_not_allowed` for tools that reach the network from Anthropic's side (`web_search*`, `web_fetch*`, `code_execution*`, `mcp_toolset`), otherwise `tool_type_not_allowed` |
| No tools at all, for a role with `no_tools` | 403 `tools_not_allowed` |
| No `mcp_servers` | 403 `mcp_servers_not_allowed` |
| No `container` | 403 `container_not_allowed` |
| `fallbacks` name only allowed models; `"default"` only with `allow_default_fallbacks` | 403 `fallback_model_not_allowed` / `fallbacks_not_allowed`, 400 `fallbacks_invalid` |
| Every `anthropic-beta` value is in `allowed_betas` | 403 `beta_not_allowed` |

## Headers

- **Removed before forwarding:** `x-api-key`, `authorization`, cookies, proxy and
  `x-forwarded-*` headers, hop-by-hop headers, `accept-encoding`.
- **Passed through:** `anthropic-version`, allowed `anthropic-beta` values,
  `content-type`, other `anthropic-*` headers.
- **Set:** `x-api-key`, from the role's key file.
- **Removed from responses:** `set-cookie`.

The gate ignores `HTTP(S)_PROXY` and doesn't follow redirects.

## Metering

- **Non-streaming responses:** the `usage` object in the body.
- **Streaming responses:** parsed as the bytes pass through, unbuffered. Usage
  comes from `message_start` and `message_delta`, taking the largest value of each
  counter. A stream that ends without `message_stop` is logged as
  `stream_incomplete` and charged for what it reported.
- **Cost:** uncached input, output, cache reads and cache writes (split by
  lifetime when the response says), each at its rate.
- **Long-context tier:** the prompt length is input plus cache reads plus cache
  writes. Each request picks its tier on its own.
- **Server-side fallbacks:** when `usage.iterations` is present, each attempt is
  charged at its own model's rates and tier.
- **Unknown models** are charged at the highest configured rate in each category
  and counted in `model_gate_unpriced_total`.
- **Error responses** aren't charged.

### Spend reservations

Before forwarding a `/v1/messages` request, model-gate reserves an estimate of its
cost and admits the request only if the hour and day windows can hold it on top of
what is spent and every reservation still in flight. The estimate, per attempt (the
model, each listed fallback, or every role model for `fallbacks: "default"`):
estimated prompt tokens × the model's highest input-side rate (input or cache write,
long-context tier when the estimate is over its threshold) + `max_tokens` × the output
rate. Prompt tokens are the body's bytes (without base64 image data) divided by
`bytes_per_token_estimate`, plus 5,000 per image.

On completion the reservation is replaced by the priced usage. Error responses
without usage are charged nothing, and so is a request whose connection to the API
was never made. When the client cancels a stream after `message_start` reported the input usage, the
gate closes the upstream at once and charges the input plus an output estimate: the larger of
any reported output count and the generated content relayed so far (text, tool input and
thinking bytes ÷ `bytes_per_token_estimate`; the API reports output usage only at the end of a
stream), plus `cancel_output_slack_tokens` for what the API may have generated before it
noticed, never beyond `max_tokens`. The audit line records `estimated_output_tokens` and
`charged_slack_output_tokens`. When the outcome is uncertain (a client cancel before any usage,
an upstream cut, a response without usage, a transport error after sending, or a cancel during
server-side fallbacks) the reservation is charged,
or the priced usage if larger; reservations still pending when model-gate stops are
persisted in `state_file` and charged at the next start (logged as
`charged leftover reservations`).

The estimate is not a strict bound: a prompt that tokenizes more densely than the
estimate assumes can cost more than reserved (counted in
`model_gate_reservation_exceeded_total`). `max_concurrent_requests` bounds how many
such requests can be outstanding at once.

## Audit log

One JSON line per request on stdout: request ID, role, method, path, model,
response model, stream, `max_tokens` (and `max_tokens_requested` if clamped),
status, rejection reason or error, the upstream request ID, token counts, the
reservation (`reserved_usd`), cost (`charged_reservation` when the reservation was charged),
and for an unreachable upstream the transport error (`detail`: URL and cause, never headers),
the hour and day totals, latency. Never prompt or response bodies.
[log-keeper](log-keeper.md) keeps the lines after the pod is gone.

## Metrics

On `metrics_listen`:

| Metric | Labels |
|---|---|
| `model_gate_requests_total` | `role`, `outcome`, `status` |
| `model_gate_rejections_total` | `role`, `reason` |
| `model_gate_tokens_total` | `role`, `model`, `kind` |
| `model_gate_cost_usd_total` | `role` |
| `model_gate_unpriced_total` | `role`, `model` |
| `model_gate_reservation_charged_total` | `role` |
| `model_gate_reservation_exceeded_total` | `role` |
| `model_gate_budget_spent_usd` | `role`, `window` |
| `model_gate_budget_limit_usd` | `role`, `window` |

The alert rules are listed in [Alerts](alerts.md).

## The watch-officer role

As configured in [`deploy/familiar/10-model-gate.yaml`](../../deploy/familiar/10-model-gate.yaml):
Sonnet 5.5 and Haiku 5.5 (no Opus), `max_tokens` 32,000 with clamping, $1 an hour
and $3 a day, and the two betas Hermes v0.23.3 sends
(`interleaved-thinking-2025-05-14`, `fine-grained-tool-streaming-2025-05-14`). A
Hermes upgrade that sends a new beta shows up as `beta_not_allowed` rejections and
the `ModelGatePolicyRejections` alert.

## The reader role

Phase 3's [feed-reader](feed-reader.md) on port 8082, which only its Job pods
may reach: Haiku 5.5 only, `max_tokens` 4,000 without clamping, no betas,
`no_tools`, $0.25 an hour and $1 a day, with its own API key (`reader` in
`model-gate-keys`) so it can be capped and revoked apart from the watch
officer. A first run of 40 items cost about $0.02.

## The builder role

Phase 4's build step (DESIGN §9.1a) on port 8083. Only pods labelled
`familiar/role: builder` in `familiar-build` may reach it. It allows:

- **Models:** Sonnet 5.5 and Haiku 5.5. Claude Code may use Haiku for small calls.
- **`max_tokens`:** 64,000, with clamping. Claude Code asks for 128,000.
- **Tools:** custom only. Claude Code's tools are all custom.
- **Budget:** $5 an hour and $10 a day. One build at a time, with a 1-hour
  deadline, so that's about $5 per build.
- **Key:** its own API key, `builder` in `model-gate-keys`.

The betas are the nine Claude Code 2.1.336 sends with the build Job's own flags
(`claude -p … --output-format stream-json --verbose`), recorded on 2026-12-04
against a fake upstream:

- `claude-code-20250219`
- `interleaved-thinking-2025-05-14`
- `context-management-2025-06-27`
- `per-turn-control-2026-07-01`
- `mid-conversation-tool-changes-2026-07-01`
- `thinking-token-count-2026-05-13`
- `advanced-tool-use-2025-11-20`
- `effort-2025-11-24`
- `thinking-display-updates-2026-08-18`: sent only with `stream-json`. A capture
  with `--output-format json` missed it, and the first in-cluster build was
  refused for it.

A Claude Code upgrade that adds a beta shows up as `beta_not_allowed`.
Recheck the list whenever the builder image's Claude Code version or the build
script's `claude` flags change, recording with exactly those flags.

## The designer role (retired)

JETHRO's role on port 8084 (D48), removed when JETHRO retired on 2026-12-10
(D71). Its key lives on as the `design` role's.

## The plan role

Front-door plan sessions (DESIGN §9.6, D60: one role per profile, not per
agent) on port 8086. Only pods labelled `familiar/profile: plan` in
`familiar-agents` may reach it.

- **Models:** Sonnet 5.5, and Haiku 5.5 for side tasks.
- **`max_tokens`:** 32,000, with clamping: Goose asks for 128,000 (S4).
- **Betas:** the watch officer's two, plus `thinking-binding-controls-2026-08-01`,
  which Goose sends and which S4 saw refused (Goose reported it as
  "Authentication required").
- **Budget:** $2 an hour and $6 a day.
- **Key:** `plan` in `model-gate-keys`. Add it before applying the role.

## The design role

Front-door design sessions (M6 milestone 2) on port 8087. Only pods labelled
`familiar/profile: design` in `familiar-sessions` may reach it.

- **Models:** Opus 5.5, and Haiku 5.5 for side tasks.
- **`max_tokens`:** 64,000, with clamping, as the designer role (long design docs).
- **Betas:** the watch officer's two, plus `thinking-binding-controls-2026-08-01` for Goose.
- **Budget:** $5 an hour and $15 a day.
- **Key:** the `designer` key in `model-gate-keys`, JETHRO's until it retired
  (D71); the `designer` role went with it.

## The research role

Front-door research sessions (M6 milestone 3, D50) on port 8085. Only pods
labelled `familiar/profile: research` in `familiar-sessions` may reach it.

- **Models:** Sonnet 5.5, and Haiku 5.5 for side tasks.
- **`max_tokens`:** 32,000, with clamping, as the plan role.
- **Betas:** the plan role's three.
- **Budget:** $2 an hour and $6 a day (D50).
- **Key:** `research` in `model-gate-keys`, its own, so it can be capped and
  revoked apart from the others. Add it before applying the role: a missing
  key file stops model-gate for every role.
