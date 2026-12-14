# ADR-0003: Keep model-gate as the model gateway, with spend reservation

- Status: accepted (implementer, 2026-12-12; no new dependency or privilege. Deploying the change to the
  live gateway needs the owner)
- Date: 2026-12-12
- Settles / affects: E-06, R-07, R-14, S-03, S-11, S-16, T-06, T-10

## Context

Design §4.1/§4.3 and E-06 ask whether to keep the existing gateway or add an adapter (LiteLLM or
equivalent), and require spend reservation before concurrent requests, token/request limits,
reconciliation and bounded overrun, with no unauthorized fallback. The v2 model-gate meets every item
except reservation/concurrency and a destination/data-class input. Evidence:
[../evaluation/e06-model-gateway.md](../records/evaluation/e06-model-gateway.md).

## Decision

1. Keep model-gate (Go, standard library only) as the only path to model providers.
2. Add spend reservation with settlement and a per-role concurrency limit (done on branch `v3`,
   documented in `docs/reference/model-gate.md`). Uncertain outcomes charge the reservation; pending
   reservations survive restarts and are charged once.
3. In M1, model-gate enforces the policy engine's destination decision (ADR-0002): a role maps to a
   destination with a class ceiling; the request's context class comes from the trusted context service.
4. A second provider or a local model is added as another upstream per role, not as a fallback chain
   across providers; no request silently moves to another destination (S-16).

## Alternatives considered

- LiteLLM (or similar) adapter: broad provider support, but a large, twice-compromised dependency in the
  key-holding process; its budget features would not replace the reservation semantics here.
- Envoy with credential injection: budget enforcement is the hard part and would still be custom.

## Trade-offs and security / operational impact

Large requests are refused near a window's end instead of overshooting (impact table in the evaluation).
Two disk writes per request (reserve, settle) on the state file. Default concurrency 4 per role.

## Rollback / migration

Reverting the commit restores check-then-add. The state file gains an optional `pending` map, which the
old binary ignores on read (it does not reject unknown fields in the state file) and drops on its next
write, so a downgrade loses only in-flight reservations.

## Amendment (owner, 2026-12-12, OD-15): a separate v3 instance

- v3 gets its **own model-gate instance** (same codebase), its own Anthropic API credential, preferably a
  dedicated provider workspace and spend limit. v2's gateway, its roles and billing behaviour stay unchanged
  through the migration; redundant instances retire with v2.
- Anthropic API processing approved up to `internal-private`. `confidential` needs a separately authorized
  provider/category or a future local model. `restricted` material (credentials) is never supplied to any
  general-purpose model, local ones included.
- Prompt caching approved, initially standard retention where practical, within the provider's approved data
  handling.
- Internal assignment budgets, pre-request reservations, concurrency accounting, cancellation and conservative
  reconciliation of incomplete usage stay mandatory; provider-side spend limits are a backstop only.
- Provider-hosted tools, alternate endpoints and unauthorized fallback stay denied.
- The instance's footprint counts in resource admission like any other allocation.
- This approves the architecture, not a spending limit or a deployment (both come back to the owner).

## Clarifications (owner, 2026-12-13, with S4)

- **Cancellation accounting.** Streamed content is not authoritative billed usage. When the provider's final usage
  is unavailable (client cancel, revocation, cut, error), the request keeps its reservation (or the priced usage if
  larger). This supersedes the E-01 follow-up that charged observed content plus slack; the relayed content is
  recorded for audit only.
- **Reservations bound cost conservatively, not strictly:** input tokens estimated at 2.5 bytes/token (+5,000 per
  image) at the highest input-side rate (input, 5-minute or 1-hour cache write; long-context tier from the
  estimate), plus `max_tokens` at the output rate (extended thinking is billed as output within `max_tokens`), summed
  over every fallback. Cache reads cost less than any of these. A prompt that tokenizes denser than the estimate can
  exceed it; that is charged at the real cost and counted (`model_gate_reservation_exceeded_total`).
- **Liveness during streams fails closed:** a failed or unanswered check cuts the stream; the revocation delay is
  bounded by `live_check_seconds` + the control plane timeout (~18 s by default).
