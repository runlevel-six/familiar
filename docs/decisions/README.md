# familiar — architecture decision records

ADRs record the material v3 decisions: experiment outcomes (E-01–E-08), deviations from
[design.md](../design.md), and owner decisions. The design's own decision table (D-01–D-15) stays
in the design; an ADR that settles or changes one names it.

## Numbering and naming

- Files are `NNNN-short-title.md`, numbered in order and never renumbered.
- v3 IDs keep the design's hyphenated form (`D-01`, `S-05`, `E-02`, `T-12`, `M0.3`).
- v2's decision log (`docs/DESIGN.md` §11, `D1`–`D71`) stays where it is. Refer to it as "v2 D57" so
  it can't be confused with v3's `D-57`-style IDs.
- Status is one of `proposed`, `accepted`, `superseded` (by ADR-NNNN). `accepted` needs the owner when
  the decision is one the design reserves for the owner (new dependency, new privilege, security
  boundary, resource envelope); otherwise the implementer may accept it and record why.
- Site-specific evidence (real hostnames, sizes, logs) stays in the private record (see
  [progress.md](../records/progress.md#where-things-are)) and is referenced by an opaque name.

## Index

| ADR | Title | Status | Settles |
|---|---|---|---|
| [0001](0001-records-and-v2-relationship.md) | Where v3's records live, and how they relate to v2's | accepted | §0.1, M0.2 |
| [0002](0002-application-policy-backend.md) | Application policy evaluator and its condition backend | accepted (owner, OD-2) | D-11, E-02 |
| [0003](0003-model-gateway.md) | Keep model-gate as the model gateway, with spend reservation | accepted (implementer; deploy needs owner) | E-06 |
| [0004](0004-durable-storage.md) | Durable storage for the control plane (SQLite, ncruces, local NVMe) | accepted (owner, OD-6, requirements S1–S10); amendment P1 (artifacts as rows) accepted, OD-13 | D-14, E-05 |
| [0009](0009-reasoning-runtime.md) | Reasoning worker runtime (Pydantic AI; control plane owns state) | accepted (owner, OD-11, P1–P12) | D-13, E-01 |
| [0010](0010-context-release.md) | Releasing private context to public research | accepted (owner, OD-14, R1–R7) | R-02, S-07, S-08, T-05 |
| [0008](0008-resource-history.md) | Resource history in the control plane database | accepted (owner, OD-3, H1–H11) | E-07, M2.4 |
| [0007](0007-owner-ui.md) | Evolve sanctum as v3's owner UI | accepted (implementer; usability = owner at M1); amendment 1 (served by the control plane) proposed | E-08, M1.4 |
| [0011](0011-project-knowledge.md) | Project knowledge (what GIDEON carries between conversations) | proposed (implementer, for owner review at M1 exit) | §8, M1.3, IR-06 |
| [0012](0012-site-operations-data.md) | Site operations data (responsibilities, inventory, resource history, endorsement) | proposed (implementer, for owner review) | §5, §6.3, §9.2, M2.1–M2.5 |
| [0013](0013-alert-intake.md) | Alert intake (Alertmanager to alert-triggered responsibilities) | accepted (owner, 2026-12-13) | §6.1, M4.1, T-27 |
| [0014](0014-delegated-engineering.md) | Delegated software engineering (builder, forge, verification) | accepted (owner, 2026-12-13); Familiar's builder selected after the comparison | §7.2–7.4, M3 |
| [0015](0015-sandbox-lifecycle.md) | Sandbox lifecycle: provisioner-made Kata pods, not Agent Sandbox (closes E-04) | accepted | §7.2, E-04, M3.2 |
| [0016](0016-deployment-effects.md) | Controlled deployment effects: exact-effect approval, merge and sync, health, rollback | accepted | §7.4, M3.4, M4.3, M4.5 |
| [0017](0017-skills-and-earned-autonomy.md) | Skills, integrations and earned autonomy (the M5 framework) | accepted | §5.3, §10, M5 |
| [0018](0018-private-github-repositories.md) | Builds on private GitHub repositories | accepted | §4.1, §7.3, X-3 |
| [0019](0019-node-and-python-toolchains.md) | Node.js and Python toolchains for builds | accepted | §7.3, X-1, X-2 |
| [0020](0020-repository-reads-in-conversations.md) | Repository reads in conversations | accepted | §9.4a, X-4 |
| [0021](0021-change-threads.md) | Change threads: from a request to production in one conversation | accepted (owner) | R-06, S-04; ADR-0014, 0016, 0017 |
| [0022](0022-park-dont-fail.md) | Park, don't fail: work that waits keeps its place | accepted (owner) | §6.1; ADR-0005, 0014, 0015, 0021 |
| [0023](0023-front-door-what-needs-you.md) | A front door built around what needs you | accepted (owner) | ADR-0007, 0021, 0022 |
| [0024](0024-site-map.md) | The site map: what depends on what | accepted (owner) | ADR-0012, 0016, 0021, 0023 |
| [0025](0025-cross-project-access.md) | Asking to see another project | accepted (owner) | ADR-0011, 0020, 0021; §4.1 |
| [0026](0026-model-classes.md) | Model classes, with versions the owner switches | accepted (owner) | which model does the work |
| [0027](0027-review-before-merge.md) | A review of each change, and what work costs | accepted (owner) | who reads a change before the owner; the month's budget; closer holds |
| [0028](0028-where-and-how-hard-models-run.md) | Where models run, how hard they work, and which one summarizes | accepted (owner) | US-only except public work; build effort; summary model |
| [0006](0006-rightsizing-method.md) | Right-sizing method, initial policy and history | accepted (owner, OD-9, Q1–Q11) | E-07 |
| [0005](0005-durable-execution.md) | Durable execution with a narrow persisted controller | accepted (implementer; amendments by owner, OD-8, L1–L14) | D-12, E-03 |

## Template

```markdown
# ADR-NNNN: <title>

- Status: proposed | accepted (by <who>, YYYY-MM-DD) | superseded by ADR-NNNN
- Date: YYYY-MM-DD
- Settles / affects: <D-xx, E-xx, R-xx, S-xx, M-items>

## Context
What forces the decision; what the design says; what exists today (v2 component, evidence).

## Decision
The choice, stated so a later session can apply it without this chat.

## Alternatives considered
Each with why it lost. Include "keep v2 as is" where it applies.

## Evidence
Versions, dates, commands, measurements from fixtures or harnesses (idle/request/peak CPU and memory
incl. Kata overhead, startup, recovery), links to official docs, and evaluation records in ../evaluation/.
Live-site measurements and verification output stay in the private ledger; state the software outcome
here ("verified on a live deployment") and refer to private results by opaque reference only.

## Trade-offs and security / operational impact
Invariants (S-xx) affected; new dependencies, credentials or privileges; resource cost; operator burden.

## Rollback / migration
How to undo it, and what a migration to or from it involves.
```
