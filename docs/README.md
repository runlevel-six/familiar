# familiar documentation (v3)

familiar runs GIDEON, an AI engineering colleague for a home Kubernetes cluster that holds no standing
credentials: a control plane decides every action from the owner's policy. Start with the
[README](../README.md) for what it does and how it stays safe; the pages below go deeper.

## The design and its decisions

- [Design](v3/design.md): the normative baseline: goals, security model, domain model, milestones (§13).
- [Decisions (ADRs)](v3/decisions/): each settled question, with its alternatives and the owner's decision.
  Highlights:
  - [0002](v3/decisions/0002-application-policy-backend.md) the policy engine;
  - [0005](v3/decisions/0005-durable-execution.md) durable assignments;
  - [0009](v3/decisions/0009-reasoning-runtime.md) the reasoning runtime;
  - [0010](v3/decisions/0010-context-release.md) releasing private work to public research;
  - [0014](v3/decisions/0014-delegated-engineering.md) builds, including the comparison with Goose;
  - [0016](v3/decisions/0016-deployment-effects.md) controlled deployments;
  - [0017](v3/decisions/0017-skills-and-earned-autonomy.md) skills and earned autonomy.
- [Threat model](v3/threat-model.md): the threats and the tests (T-nn) that check each control.
- [Migration plan](v3/migration-plan.md): how v3 replaced v1/v2.

## What's been built and verified

- [Progress ledger](v3/progress.md): the append-only record of work, owner decisions (OD-n) and evidence.
- Verification records:
  - [M1.2](v3/m1.2-verification.md) and [M1](v3/m1-verification.md): isolation, injection, egress, audit,
    budgets, restart;
  - [M2](v3/m2-verification.md).
- Exit records: [M0](v3/m0-exit.md), [M1](v3/m1-exit.md).
- [Screenshots](v3/screenshots/) of the front door (from the demo stack, made-up data).

## Reference

- [Control plane](reference/control-plane.md): its APIs, flags, metrics and alerts.
- [Model gateway](reference/model-gate.md).

## Earlier versions

v1 and v2, a crew of separate agents on Hermes, Claude Code and Matrix, were decommissioned on 2026-12-13. Their
design, retrospectives, how-tos and reference are kept in [v2/](v2/README.md) as history: what they taught is why v3
looks the way it does.
