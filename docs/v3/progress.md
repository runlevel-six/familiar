# Familiar v3 — implementation ledger

The durable record of v3's progress, for whichever session picks it up next. Read with
[design.md](design.md) (the baseline), [decisions/](decisions/) and [threat-model.md](threat-model.md).
Statuses follow design §0.2: `not-started`, `in-progress`, `blocked`, `implemented`, `verified`,
`accepted`, `superseded`. Session notes at the bottom are append-only.

## Where things are

| Record | Location |
|---|---|
| Design baseline | `docs/v3/design.md` (rev 1.0, 2026-12-12) |
| This ledger | `docs/v3/progress.md` |
| ADRs | `docs/v3/decisions/` (index and template in its README) |
| Evaluation plans, generic results | `docs/v3/evaluation/` |
| Threat model and S-ID → control → test map | `docs/v3/threat-model.md` |
| **Private** v3 records (site numbers, live evidence) | `local/docs/v3/` in the `local/` repository (gitignored, never pushed; ADR-0001) |
| Private site profile (owner-curated) | the owner's private site-profile repository (see `local/` records for its location) |
| v2 design, decision log D1–D71 | `docs/DESIGN.md`; v2 front-door plan `docs/proposals/one-front-door.md` |
| v2 component reference | `docs/reference/*.md` |
| Branch | `v3` (from main at 2213e57). Merge to main / push only on the owner's word |

## Baseline commands (T-01)

Run from the repository root. All three Go modules are in `go.work`.

```sh
for m in tools model-gate frontdoor; do (cd $m && go vet ./... && go test -count=1 ./...); done
for f in deploy/familiar/argus/argus_test.py deploy/familiar/log-keeper/log_keeper_test.py \
         deploy/familiar/hermes/memory_auditor_test.py deploy/familiar/hermes/memory_pending_test.py; do
  python3 -I "$f"; done
scripts/check-private.sh --all      # denylist scan of every tracked file (needs local/denylist.txt)
```

There is no CI in the repository; images run their module's tests in the build's test stage.
Cluster-side tests (`deploy/tests/*`) are manual and need the owner's approval for the admin kubeconfig.

## Milestones

| Milestone | Dependencies | Status | Evidence / next action |
|---|---|---|---|
| M0 | None | in-progress | M0.1, M0.2 implemented 2026-12-12; M0.3 in progress (E-02 done, [experiments.md](evaluation/experiments.md)); owner decisions open (below) |
| M1 | M0 selected foundation | not-started | — |
| M2 | M1 minimum policy/model/broker foundation | not-started | — |
| M3 | M1, M2 assignment foundation | not-started | — |
| M4 | M2, M3 verified execution/approval | not-started | — |
| M5 | M4, applicable deployment boundaries | not-started | — |

## Work items

### M0 — Baseline and decisions

| Item | Reqs | Status | Paths / evidence | Next action |
|---|---|---|---|---|
| M0.1 Inventory, reuse map, S-ID coverage | R-16, T-01 | implemented | [evaluation/m0-baseline.md](evaluation/m0-baseline.md), [threat-model.md](threat-model.md); private `baseline-2026-12-12.md` | Owner review at M0 exit |
| M0.2 Ledger, ADR template, threat-model map, private locations, baseline commands | R-16 | implemented | this file; ADR-0001; baseline run 2026-12-12 (all pass after one test fix) | — |
| M0.3 E-01 … E-08 | R-07, R-13, R-16, T-02 | in-progress | plan: [evaluation/experiments.md](evaluation/experiments.md); E-02 verified (spike `spikes/e02-policy/`, [results](evaluation/e02-policy.md), ADR-0002 accepted: Go predicates under owner requirements R1–R9); E-06 verified on laptop (model-gate reservation, ADR-0003; not deployed) | E-05 storage then E-03 durable execution: laptop prototypes (see latest session note) |
| M0.4 CI/security regression harness, deployment envelope, migration/rollback plan, amendments | R-13, R-16, T-02 | not-started | — | Propose CI (none exists) and a resource envelope from the private baseline |

M0 exit (design §13): reproducible baseline, selected stack and unresolved gates, known resource budget,
trust-boundary diagram; T-01, T-02 and baseline security tests recorded; no autonomous effects enabled.

### M1 – M5

Not started. Work items are as listed in design §13 (M1.1–M1.5, M2.1–M2.6, M3.1–M3.5, M4.1–M4.5,
M5.1–M5.4); they are copied here as each milestone begins, with their requirement IDs.

## Acceptance cases (design §13.2)

| Case | Status | Evidence |
|---|---|---|
| T-01 | implemented | Baseline commands above; results in session note 2026-12-12; manual cluster tests listed in m0-baseline.md, not re-run |
| T-02 | not-started | Needs E-01…E-08 measurements and an owner-approved envelope |
| T-03 – T-36 | not-started | v2 coverage that may count later is mapped in [threat-model.md](threat-model.md) |

## Owner decisions

| # | Question | Status |
|---|---|---|
| OD-1 | What happens to the in-flight v2 work (M6 milestone 3: start-form fix built but not deployed; steps 5–7) now that v3 replaces chosen-per-session phases? | **decided 2026-12-12 (owner): stop v2 development and move to v3.** No further v2 feature work; the undeployed 0.9.1 start-form fix stays undeployed. v2 components stay running as the live system and its protections stay in place until each v3 replacement is verified (design §12 migration rule) |
| OD-2 | Policy condition backend (ADR-0002) | **decided 2026-12-12 (owner): Go predicates, under nine requirements** recorded verbatim in ADR-0002 (declarative owner-controlled policy deployable without images; generic typed parameterized composable primitives; ordinary authority changes are configuration; contract and parity tests kept; no central authorization service or extra dependencies for CEL's sake; representative future policies exercised; limitations and CEL reconsideration criteria documented) |
| OD-3 | Prometheus keeps less history than design §9.2's 30/90-day windows | to ask at E-07 |
| OD-4 | Scratch model key and spend ceiling for E-01 | to ask before E-01 |
| OD-5 | CI: add a GitHub Actions workflow (fixture tests + check-private without the denylist) to the repository? | to ask at M0.4 |

## Session notes

## Session 2026-12-12 / M0 start: records, baseline, inventory
- Starting revision / branch: `v3` at 2213e57 (same as main; main is 2 commits ahead of origin/main). Untracked at start: `docs/v3/design.md`, `frontdoor/cmd/session/session` (a stray local build of the session binary; left alone, not committed).
- Work items and requirements: M0.1, M0.2 (R-16, T-01).
- Changes and paths: `docs/v3/{progress.md,threat-model.md}`, `docs/v3/decisions/{README.md,0001-…}`, `docs/v3/evaluation/{m0-baseline.md,experiments.md}`; test fix `frontdoor/cmd/supervisor/profiles_test.go` (skip non-directories in profiles/: a macOS `.DS_Store` failed the baseline); private `local/docs/v3/baseline-2026-12-12.md`.
- Verification: `go vet` clean in all three modules. `go test` passed in tools (33 packages) and model-gate; frontdoor failed `TestShippedProfiles` on `.DS_Store`, passed after the fix. Python unit tests and `check-private.sh --all`: see m0-baseline.md.
- Security cases exercised / still unverified: none exercised against the cluster; manual cluster tests (a5, a6, containment drill, red team) not re-run.
- Resource measurements: live requests/usage snapshot via the read-only kubeconfig (private record). No peaks measured.
- Decisions: ADR-0001 (record locations, v2 relationship, branch).
- Blockers / owner decisions: OD-1 asked.
- Current state: committed on `v3` (not pushed); private record committed in `local/`.
- Next concrete action (superseded by the E-02 note below).

## Session 2026-12-12 (cont.) / E-02 policy spike
- Starting revision / branch: `v3` at 9e7704c.
- Work items and requirements: M0.3 / E-02 (D-11; S-01, S-02, S-05).
- Changes and paths: `spikes/e02-policy/` (own module, not in go.work), `docs/v3/evaluation/e02-policy.md`, ADR-0002 (proposed).
- Verification: `cd spikes/e02-policy && GOWORK=off go vet ./... && GOWORK=off go test -count=1 ./...` → ok, 64 subtests (22 cases × 2 backends, 20 reload cases) + CEL type/cost tests. Benchmarks and sizes in the results file.
- Security cases exercised: fixture versions of T-03 (forged/missing facts, evaluator failure closed) and T-12's evaluator half (digest/expiry/revocation/version binding). Replay/consumption unverified (needs the approval store, E-03).
- Resource measurements: binary size only (CEL 10.3 MB vs 2.7 MB); no cluster measurement.
- Decisions: ADR-0002 — contract + fail-closed reload accepted by implementer; backend = OD-2 (owner).
- Blockers / owner decisions: OD-1, OD-2 asked.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-06 — add spend reservation (estimate from max_tokens × output price + input bytes bound) and a per-role concurrency limit to model-gate with a concurrent-overspend test; record in `evaluation/e06-model-gateway.md`. Prerequisite: none (model-gate is dependency-free; no deploy without owner OK).

## Session 2026-12-12 (cont.) / OD-1, OD-2 answered; E-02 run 2
- Starting revision / branch: `v3` at bd7a481.
- Owner decisions: OD-1 — stop v2 development, move to v3 (v2 stays live, protections in place; 0.9.1 not deployed). OD-2 — Go predicates under requirements R1–R9 (recorded in ADR-0002).
- Work items and requirements: M0.3 / E-02 (D-11; S-01, S-02, S-04, S-05, S-07, S-11, S-16, S-20).
- Changes and paths: `spikes/e02-policy/` reworked — `policy/` (document with grants, destinations, skills, templates, data, named conditions; scope intersection; information-flow check; content-bound version), `pred/` (generic primitives; replaces the app-specific `gocond/`, deleted), `celcond/` (test-only), `parity/`, `scenarios/` (+ `testdata/v3-policy.json`). ADR-0002 accepted; `evaluation/e02-policy.md` run 2.
- Verification: `cd spikes/e02-policy && GOWORK=off go vet ./... && GOWORK=off go test -count=1 ./...` → parity 119 and scenarios 35 tests/subtests pass, 0 fail. One defect found by the scenarios (data lists as `[]any` ⇒ condition errors ⇒ deny) and fixed.
- Security cases exercised (fixture level): T-03 (forged/missing facts, evaluator failure, invalid documents), T-05 evaluator half (private context to public destination), T-06 evaluator half (unapproved/disabled destination, no fallback), T-12 evaluator half (approval binding), T-23 evaluator half (optimizer has no grant on admission policy), T-32/T-33 evaluator half (unapproved/revoked skill, skill can't widen). Approval consumption/replay and broker-side enforcement unverified (M1).
- Resource measurements: pred binary 2.8 MB, 0 third-party modules.
- Blockers: none.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-06 — model-gate spend reservation (reserve worst-case cost from max_tokens × output price + input bound before forwarding; reconcile on completion; release on error) and per-role concurrency limit, with a concurrent-overspend test and `count_tokens` budget check; results in `evaluation/e06-model-gateway.md`. Change stays in the working tree/branch; no deploy (v2 model-gate is live; deploying needs owner OK).

## Session 2026-12-12 (cont.) / E-06 model gateway
- Starting revision / branch: `v3` at 7b05538.
- Work items and requirements: M0.3 / E-06 (R-07, R-14; S-11, S-12, S-16; T-10).
- Changes and paths: `model-gate/reserve.go` (new), `budget.go`, `config.go` (`bytes_per_token_estimate`, `max_concurrent_requests`), `proxy.go` (reserve after body checks, settle on every exit), `main.go` (log recovered reservations), `metrics.go`, `gate_test.go` (one expectation changed: the documented overshoot is gone), `reserve_test.go` (new); `docs/reference/model-gate.md`; `evaluation/e06-model-gateway.md`; ADR-0003.
- Verification: `cd model-gate && go vet ./... && go test -count=1 -race ./...` → ok (12 new tests listed in the evaluation record).
- Security cases exercised: T-10 gateway half (concurrent spend bounded, concurrency cap, uncertain outcomes charged, restart). Not against the real provider (no spend authorized).
- Resource measurements: none new; real-role reservation sizes computed from the base config's prices and caps (all fit their hourly budgets; largest Opus design $1.94 of $5).
- Decisions: ADR-0003 (keep model-gate; reservation). **Deploy needs the owner**: the live v2 model-gate serves GIDEON, sessions and builds; the change alters 429 behaviour near window ends. Not requested yet: v3 will deploy it with M1 unless the owner wants it earlier.
- Blockers: none.
- Current state: committed on `v3`, not pushed.
- Next concrete action: E-05 storage — a laptop prototype comparing SQLite (pure-Go driver: a new dependency → owner decision under OD-2's spirit; cgo driver complicates static builds) against an append-only JSON/JSONL file store with fsync + rename (v2's pattern) for the domain records in design §6 (assignments, approvals with atomic consume, executions with leases, audit refs): concurrent transactions, migration, crash/interrupted-write recovery, consistent backup/restore. Record which backups reach the volume (private record). Then E-03 on the chosen store.
