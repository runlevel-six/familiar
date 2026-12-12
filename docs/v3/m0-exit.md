# M0 exit summary (for owner review)

Status: **accepted by the owner 2026-12-12** (OD-11 decided; design rev 1.1 and ADRs 0001–0009 are the implementation baseline).
Design §13 M0 exit: reproducible baseline, explicit selected stack and unresolved gates, known resource
budget and trust-boundary diagram; T-01, T-02 and baseline security tests recorded; no autonomous effects.

| Exit item | State | Where |
|---|---|---|
| Reproducible baseline (T-01) | done: `scripts/v3-check.sh` runs all fixture suites (~16 s, all pass) | progress.md, evaluation/m0-baseline.md |
| Selected stack | policy: Go predicates (ADR-0002); gateway: model-gate + reservation (ADR-0003); store: SQLite/ncruces on local NVMe (ADR-0004); execution: narrow controller (ADR-0005); right-sizing method (ADR-0006, values pending); UI: evolve sanctum (ADR-0007); sandbox: Kata Jobs/pods (E-04 deferred to M3) | decisions/ |
| Runtime (E-01) | reasoning path evaluated; **ADR-0009 proposed: Pydantic AI, control plane owns state** (OD-11); coding path at M3 | evaluation/e01-runtime.md |
| Resource budget (T-02) | measured footprints and a proposed M1 envelope; needs owner approval (OD-10) | evaluation/resource-envelope.md |
| Trust-boundary diagram | v2 as built and v3 target | threat-model.md |
| Security coverage | S-ID → control → test map; v2 gaps listed; v3 spikes cover evaluator, gateway, store and controller halves of T-03, T-05, T-06, T-10, T-11, T-12, T-19, T-22, T-25, T-27, T-37, T-38 | threat-model.md, evaluations |
| CI | harness script done; GitHub workflow drafted (pinned actions, read-only, no secrets); enabling = OD-5 | scripts/v3-check.sh, .github/workflows/v3-check.yml |
| Migration and rollback | plan written | migration-plan.md |
| Design amendments | A1–A3 approved (rev 1.1) | design.md §17 |
| No autonomous effects | none enabled; v2 unchanged in the cluster; v3 code only on branch `v3` | — |

M1 deploy prerequisites for the owner are listed in migration-plan.md ("Order and gates", step 1).
