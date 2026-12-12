# E-06 results: model gateway

- Date: 2026-12-12. Code: `model-gate/` on branch `v3` (reserve.go, budget.go, proxy.go, config.go,
  reserve_test.go). Laptop only; **not deployed** (the v2 model-gate is live; deploying needs the owner).
- Question (design §12 E-06): keep the existing model-gate, or put an adapter backed by LiteLLM or
  similar behind it? Pass evidence: allowed providers/interfaces, no direct egress, data classification,
  hosted tools disabled, no unauthorized fallback, budget reservation and concurrency, telemetry/retention.

## Baseline (v2, code-verified at M0.1)

| Requirement | v2 model-gate |
|---|---|
| Provider keys never in workers | Keys read from files, injected upstream; client auth headers stripped |
| Allowed interfaces | `/v1/messages`, `count_tokens` only; https upstream; proxy env ignored |
| Hosted tools / provider-side fetches | `web_search`, `web_fetch`, code execution, MCP toolset, `mcp_servers`, `container`, URL/file sources refused |
| No unauthorized fallback | Single upstream; fallbacks only within the role's model list; `default` opt-in per role |
| Telemetry | None outbound; per-request audit line, Prometheus metrics |
| Budget reservation and concurrency | **Gap:** check-then-add; N concurrent requests all pass the "already spent?" check |
| Destination / data class | **Gap:** no class input; one approved provider |

## Change made (E-06 run 1)

Spend reservation and a per-role concurrency limit, as specified in `docs/reference/model-gate.md`
§Spend reservations:

- Reserve before forwarding: per attempt (model + listed fallbacks, or every role model for
  `default`), estimated prompt tokens × highest input-side rate (long-context tier when applicable) +
  `max_tokens` × output rate. Prompt estimate = body bytes without base64 image data ÷
  `bytes_per_token_estimate` (default 2.5) + 5,000 per image.
- Admit only if spend + all in-flight reservations + this one fits both windows; a reservation larger
  than a window is refused outright (`request_exceeds_budget`).
- `max_concurrent_requests` per role (default 4).
- Settle to priced usage; error responses without usage and never-connected requests charge 0;
  uncertain outcomes (cut stream, missing usage, transport error after sending) charge the reservation
  or the priced usage if larger; pending reservations are persisted and charged at the next start.

## Verification

`cd model-gate && go vet ./... && go test -count=1 -race ./...` → ok. New tests (`reserve_test.go`):

| Test | Shows |
|---|---|
| `TestConcurrentRequestsCannotOverspend` | 10 concurrent requests against a $0.10 window: exactly 4 admitted, 6 refused, spend ≤ window, no reservations left |
| `TestConcurrencyLimit`, `TestDefaultConcurrencyLimit` | Third in-flight request refused with `concurrency_limit`; admitted again after release; default 4 |
| `TestSettleChargesActualCost` | Reservation replaced by priced usage |
| `TestUncertainOutcomesChargeTheReservation` | Cut stream and 200-without-usage charge the reservation |
| `TestDialFailureReleasesReservation` | Never-connected request charges nothing |
| `TestLeftoverReservationsAreChargedAtStartup` | Crash mid-request: charged once at restart, not twice |
| `TestRequestLargerThanTheBudget` | Refused without reaching the upstream |
| `TestImagesAreEstimatedByBlockNotBytes` | A 1 MiB image counts ~5,000 tokens, not 1.4 M; non-image base64 counts as bytes |
| `TestFallbacksMultiplyTheReservation`, `TestLongContextReservationUsesHigherTier` | Attempts and tiers priced |
| `TestReservationConfigValidation` | Bounds and defaults |

Changed existing test: `TestBudgetExhaustionReturns429` now expects the second request to be refused
(it previously documented a one-request overshoot that this change removes).

## Impact on current roles (computed from the generic base config's prices and caps)

Worst-case reservation for a 200 KB prompt at the role's `max_tokens` cap, against its hourly budget:
Opus design role $1.94 of $5; Sonnet roles $0.65 of $1–$2; builder Sonnet $0.97 of $5; Haiku ≤ $0.05.
All fit; none is locked out. The cost: near a window's end, a request whose reservation exceeds the
remaining budget is refused instead of overshooting, so up to one reservation's worth of each window
goes unused by large requests. Lower `max_tokens` caps shrink reservations most (output dominates).

## Findings and decision input

1. Keep model-gate (ADR-0003). LiteLLM or another gateway would add a large dependency to the process
   holding the provider key (v2 §4.1 records two 2026 supply-chain compromises of LiteLLM) and would not
   remove any work: reservation, allowlists and hosted-tool refusal had to be ours either way.
2. The destination/data-class check now exists in the E-02 policy engine (built-in transfer check).
   model-gate becomes one enforcement point of it in M1: each role is a destination with a class
   ceiling, and the context's class must arrive from the trusted context service, not the worker. With
   one provider today this is an M1 integration item, not an E-06 blocker.
3. `count_tokens` remains unbudgeted (free upstream, rate-limited by the provider) and outside the
   concurrency limit. Acceptable; revisit if it is ever billed.
4. The estimate can be outrun by dense prompts; the excess is metered
   (`model_gate_reservation_exceeded_total`) and bounded by concurrency × per-request ceiling.

Unverified: behaviour against the real provider (no spend authorized for this run), resident memory
(unchanged structures; not measured), deploy to the cluster.
