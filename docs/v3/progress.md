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
| M0.3 E-01 … E-08 | R-07, R-13, R-16, T-02 | in-progress | plan: [evaluation/experiments.md](evaluation/experiments.md); E-02 done (spike `spikes/e02-policy/`, [results](evaluation/e02-policy.md), ADR-0002 proposed) | E-06: model-gate spend reservation + per-role concurrency (fixture tests, no spend); then E-05/E-03 laptop prototypes |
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
| OD-1 | What happens to the in-flight v2 work (M6 milestone 3: start-form fix built but not deployed; steps 5–7) now that v3 replaces chosen-per-session phases? | asked 2026-12-12 |
| OD-2 | Policy condition backend: A embedded CEL everywhere, B Go predicates (zero deps; recommended), C CEL only in the control plane (ADR-0002). Same question shapes the SQLite-driver choice in E-05 | asked 2026-12-12 |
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
