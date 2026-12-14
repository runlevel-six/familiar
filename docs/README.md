# familiar documentation

familiar runs GIDEON, an AI engineering colleague for a home Kubernetes cluster. It holds no standing credentials: a
control plane decides every action from the owner's policy. Start with the [README](../README.md) for what it does and
how it stays safe.

These docs follow [Diátaxis](https://diataxis.fr/): four kinds of page for four needs.

| | |
|---|---|
| **[Tutorials](#tutorials)**: learn by doing | **[How-to guides](#how-to-guides)**: get a task done |
| **[Explanation](#explanation)**: understand why | **[Reference](#reference)**: look something up |

## Tutorials

- [Try familiar on your laptop](tutorials/try-the-demo.md): run the real control plane with made-up data and use
  the front door as an owner does.

## How-to guides

- [Enable builds on a repository](how-to/enable-builds-on-a-repository.md)
- [Make an app deployable](how-to/make-an-app-deployable.md): exact-effect approval, health watching, rollback

## Explanation

- [Architecture](explanation/architecture.md): the pieces, one decision, information classes, builds and
  deployments, with diagrams.
- [Design](v3/design.md): the normative baseline (goals, security model, domain model, milestones).
- [Decisions (ADRs)](v3/decisions/): each settled question, with its alternatives and the owner's decision.
- [Threat model](v3/threat-model.md): the threats, and the tests (T-nn) that check each control.

## Reference

- [Control plane](reference/control-plane.md): APIs, flags, admission, builds, deployments, skills.
- [Model gateway](reference/model-gate.md)
- [Screenshots](v3/screenshots/) of the front door (from the demo, made-up data).

## Records

- [Progress ledger](v3/progress.md): the append-only record of work, owner decisions (OD-n) and evidence.
- Verification records: [M1.2](v3/m1.2-verification.md), [M1](v3/m1-verification.md), [M2](v3/m2-verification.md),
  [M4.5](v3/m4.5-verification.md).
- Exit records: [M0](v3/m0-exit.md), [M1](v3/m1-exit.md).
- [Migration plan](v3/migration-plan.md): how this version replaced the first two.

## Earlier versions

The first two designs were a crew of separate agents on Hermes, Claude Code and Matrix, decommissioned on
2026-12-13. Their docs are kept in [v2/](v2/README.md) as history: what they taught is why familiar looks the way it
does.
