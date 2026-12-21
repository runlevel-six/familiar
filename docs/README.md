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

- [Deploy familiar on your cluster](how-to/deploy-familiar.md): the private overlay, Secrets, a first policy, then
  workers, brokers and features one at a time (draft)
- [Write your first policy](how-to/write-a-policy.md): the starter policy, what each part does, checking it
- [Enable builds on a repository](how-to/enable-builds-on-a-repository.md)
- [Write an app's profile](how-to/write-an-app-profile.md): how an app releases, migrates and deploys, in its deploy
  repository
- [Make an app deployable](how-to/make-an-app-deployable.md): exact-effect approval, health watching, rollback

## Explanation

- [Architecture](explanation/architecture.md): the pieces, one decision, information classes, builds and
  deployments, with diagrams.
- [Design](design.md): the normative baseline (goals, security model, domain model, milestones).
- [Decisions (ADRs)](decisions/): each settled question, with its alternatives and the owner's decision.
- [Threat model](threat-model.md): the threats, and the tests (T-nn) that check each control.

## Reference

- [Control plane](reference/control-plane.md): APIs, flags, admission, builds, deployments, skills.
- [Model gateway](reference/model-gate.md)
- [Screenshots](screenshots/) of the front door (from the demo, made-up data).

## Records

- [Progress ledger](records/progress.md): the append-only record of work, owner decisions (OD-n) and evidence.
- Verification records: [M1.2](records/m1.2-verification.md), [M1](records/m1-verification.md), [M2](records/m2-verification.md),
  [M4.5](records/m4.5-verification.md).
- Exit records: [M0](records/m0-exit.md), [M1](records/m1-exit.md).
- [Red-team plan](records/redteam-plan.md), [first results](records/redteam-2026-12-14.md) and [second](records/redteam-2026-12-20.md): v3's guardrails tested with the model assumed hostile.
- [T-29 record](records/t29-dependency-bump.md): a vulnerability bump, from found to a verified pull request.
- [Acceptance record](records/acceptance-2026-12-20.md): the design's acceptance cases T-01 to T-38, case by case, before 1.0.
- History rewrites: [2026-12-13](records/history-rewrite-2026-12-13.md), [2026-12-20](records/history-rewrite-2026-12-20.md): what changed and why (the old-to-new hash mapping is kept privately).
- [Migration plan](records/migration-plan.md): how this design replaced the first two.
- [Dropping "v3" from the name](records/rename.md): the rename's record. The cluster namespaces (`familiar-v3*`) keep
  their names in 1.0.

## Earlier versions

The first two designs were a crew of separate agents on Hermes, Claude Code and Matrix, decommissioned on
2026-12-13. Their docs are kept in [v2/](v2/README.md) as history: what they taught is why familiar looks the way it
does.
