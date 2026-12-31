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
| `us_inference_multiplier` | 1.1 | What a call the provider reports as US-only costs over `prices`. 1–3 |
| `bytes_per_token_estimate` | 2.5 | Request bytes per estimated input token, for [spend reservations](#spend-reservations). 1–8; lower is more conservative |
| `max_response_bytes` | 64 MiB | Largest buffered non-streaming response |
| `prices` | | Rates per model ID; see [Prices](#prices). Every model a role allows needs one |
| `roles` | | One or more [roles](#roles) |
| `control_plane` | | v3: `{decide_url, broker_key_file, destination, timeout_ms (3000), live_check_seconds (15)}`, required by roles with `execution_tokens`; see [Execution tokens](#execution-tokens-v3) |
| `cancel_output_slack_tokens` | | No longer used (cancelled streams keep their reservation); accepted so existing configs load |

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
| `no_tools` | | Refuse any request that declares tools, custom or not: 403 `tools_not_allowed`. For roles that must only answer, such as a summarising step |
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

**Warm prompts (ADR-0027).** For 4.5 minutes after an execution's call, the part of its next prompt that repeats the
last one (compared by hash, message by message) is reserved at the cache-read price. The one-hour cache-write price
counts only if the request asks for that cache. `"max_tokens": 0`, not streamed, is allowed: the provider answers
nothing and keeps its prompt cache warm.

**Where a request runs (ADR-0028).** With `"inference_geo": "by_class"` on the role, the gate sets the request's
`inference_geo`, over anything the client sent: `global` if every decision said `"public": true`, else `us`. The audit
line records where the provider says it ran. Allow both in the provider's workspace, with `us` as its default.

**Revocation.** While a request runs, the gate asks the control plane every `live_check_seconds` (default 15)
whether the execution is still live (`/b/live`); when it isn't (cancel, park, lease loss), **or when the answer
can't be had** (unreachable, error, timeout: fail closed), the gate cuts the upstream (`error: execution_revoked`,
`detail` says which) and the request keeps its reservation. Revocation takes effect within `live_check_seconds`
plus the control plane timeout (`timeout_ms`, default 3 s), so at most ~18 s with the defaults.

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
| Endpoint is `POST /v1/messages` or `POST /v1/messages/count_tokens` | 403 `path_not_allowed`, or 405 for the wrong method. Model-discovery probes some agent frameworks send to a custom provider (`GET` of exactly `/v1/models`, `/v1/models/{id}`, `/models`, `/api/v1/models`, `/api/tags`, `/props`, `/v1/props` or `/version`) get 404 `discovery_probe` instead, answered locally, so they don't count as endpoint rejections |
| Hourly and daily budget not yet spent (`count_tokens` and `models` are free) | 429 `hourly_budget_exhausted` / `daily_budget_exhausted` |
| Body within `max_request_bytes` | 413 `request_too_large` |
| Body is JSON | 400 `invalid_json` |
| Body is unambiguous: valid UTF-8, no duplicate keys at any depth, no key that differs only in case from a field the gate checks (top level, tools, fallbacks, and each message's `role` and `content`) | 400 `ambiguous_json` |
| Every image and document block in `system` and `messages` (including inside `tool_result` content and content documents) has an inline source: `base64`, `text` or `content`. A `url` source makes the API fetch the URL from Anthropic's network; `file` reads the Files API. Other types are refused until allowed. `tool_use` input isn't inspected | 403 `source_not_allowed` |
| `model` is in `models` (also for `count_tokens`) | 403 `model_not_allowed` |
| `max_tokens` between 1 and the cap (after clamping, if on), or written out as 0 and not streamed (a cache keep-alive) | 400 `max_tokens_over_cap` |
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
  `stream_incomplete` and charged its [reservation](#spend-reservations), or the priced usage if larger.
- **Cost:** uncached input, output, cache reads and cache writes (split by
  lifetime when the response says), each at its rate.
- **US-only inference:** a call the provider reports as run only in the US costs `us_inference_multiplier` times that.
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
estimated prompt tokens × the model's highest input-side rate (input or 5-minute cache write; the 1-hour cache's only
if the request asks for it; long-context tier when the estimate is over its threshold) + `max_tokens` × the output
rate. With execution tokens, the part of a prompt that repeats the execution's last one is reserved at the cache-read
rate ([below](#execution-tokens-v3)), and with `inference_geo` set the whole is reserved at the US-only price. Prompt tokens are the body's bytes (without base64 image data) divided by
`bytes_per_token_estimate`, plus 5,000 per image.

On completion the reservation is replaced by the priced usage. Error responses
without usage are charged nothing, and so is a request whose connection to the API
was never made. When the provider's final usage doesn't arrive (a client cancel, a stream the gate cut because its execution ended,
an upstream cut, a response without usage, a transport error after sending) the reservation is charged,
or the priced usage if larger: what was relayed is not what the provider bills, so it is recorded
(`estimated_output_tokens`) but never charged instead. Reservations still pending when model-gate stops are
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
where the provider says it ran (`inference_geo`),
and for an unreachable upstream the transport error (`detail`: URL and cause, never headers),
the hour and day totals, latency. Never prompt or response bodies.
[log-keeper](../../deploy/base/log-keeper/log-keeper.yaml) keeps the lines after the pod is gone.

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
| `model_gate_control_plane_settle_failures_total` | (none) |

The alert rules (`FamiliarModelGateDown`, `FamiliarModelGateUnpricedModel`,
`FamiliarModelGateSettleFailures`) are in
[`deploy/base/control-plane/40-monitoring.yaml`](../../deploy/base/control-plane/40-monitoring.yaml).

## The v3-reasoning role

The one role in the base manifest,
[`deploy/base/model-gate/10-model-gate.yaml`](../../deploy/base/model-gate/10-model-gate.yaml),
in the `familiar-v3-gate` namespace:

- **Port:** 8080. The network policy admits only pods labelled
  `familiar/v3-role: worker` in `familiar-v3-workers`, plus Prometheus on the
  metrics port 9090. The gate's egress is the provider's API and the control
  plane's broker port.
- **Callers:** [execution tokens](#execution-tokens-v3). The control plane decides
  every model call for destination `frontier-api` and holds each request's
  reservation against the assignment's budget.
- **Models:** Opus 5.5 and 5.6 (`claude-opus-5-5`, `claude-opus-5-6`). The price list also carries Sonnet 5.5.
- **`max_tokens`:** 32,000, without clamping.
- **Betas:** none (`allowed_betas: []`).
- **Where requests run:** `inference_geo` isn't set, so the provider's workspace decides.
- **Tools:** custom only (no `allowed_tool_types`).
- **Concurrency:** 4 requests at a time.
- **Budget:** `hourly_usd` and `daily_usd` are a backstop behind the
  assignment budgets; the provider workspace limit is the last one. The values
  in the base file are examples: set your own in the site overlay.
- **Secrets** (sealed, in the site overlay): `model-gate-v3-anthropic` (key
  `api-key`, the API key) and `model-gate-v3-broker` (key `key`, the gate's
  key to the control plane).

The v1/v2 roles and their history are in [docs/v2](../v2/README.md).
