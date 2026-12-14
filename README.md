<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-header-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/logo-header.png">
    <img src="docs/assets/logo-header.png" alt="familiar" width="520">
  </picture>
</h1>

<p align="center"><em>An AI engineering colleague for a home Kubernetes cluster, built on the
assumption that it might turn against you.</em></p>

familiar runs **GIDEON** (*Generally Intelligent Daemon, Exceptionally Organized & Nosy*), an AI agent that works on a home Kubernetes cluster the way a careful new engineer would:
- it talks designs through with its owner and remembers what was decided;
- it researches without leaking private details;
- it learns the site and watches it;
- it investigates alerts and vulnerabilities;
- it writes code changes in a sandbox, with an independent check before anything becomes a pull request;
- on a test app, it deploys approved changes, rolling them back if they fail.

It does all of this with **no standing credentials**. Every action it takes is decided, one call at a time, by
a control plane that holds the owner's policy. Anything consequential needs the owner's approval of the exact
effect, or a narrow standing grant the owner gave in writing.

familiar is also a deliberate exercise in the patterns long-running agents need:
- authorization that doesn't depend on the model behaving;
- information that can't flow from private to public by accident;
- effects that are exact, verified, reversible and audited;
- trust earned per action, from evidence.

It's a rehearsal for an assistant that will one day handle a small business's real work.

familiar's first two designs (a crew of separate agents on Hermes, Claude Code and Matrix) taught what this one is
built on. They were decommissioned on 2026-12-13; their design and retrospectives are in [docs/v2](docs/v2/).

## What it's like to use

One front door: a web page behind the site's single sign-on. Navigation and projects are on the left, the work in
the middle, and the work's context on the right: its status, environment, evidence, budget, guardrails and the
tools it may use.

**Home: what needs you, and what's running.** Everything waiting for a decision is counted in one place. Nothing
waits silently, and nothing happens until you decide.

![Home](docs/screenshots/home.png)

**Talk a design through.** GIDEON answers as an engineering partner and keeps project notes between conversations.
When the conversation turns into a code change, GIDEON proposes a build. The context column shows that proposal's
success criteria as a checklist, and **Review proposed build** takes you to approve it.

![A design conversation with a proposed build](docs/screenshots/conversation.png)

**Review a build.** A builder works alone in a sandbox, and a separate verifier with no credentials runs your checks
on exactly the commit it offers. Only a passing commit becomes a pull request. The build panel shows:
- what changed;
- which checks ran;
- the verifier's verdict and its output;
- the pull request.

![Build review: overview](docs/screenshots/build-review.png)

![Build review: the changes](docs/screenshots/build-changes.png)

**Approve a deployment by its exact effect.** For an app you made deployable, a verified change becomes a deployment
you approve. Your approval covers exactly this pull request, at this commit, onto this base. The panel shows:
- the steps: verified, approved, merged, synced, healthy, deployed;
- the health window;
- the rollback plan;
- the exact change.

If the app doesn't stay healthy, Familiar rolls back on its own and pauses that app until you resume it.

![A deployment waiting for approval](docs/screenshots/deployment-approval.png)

![A deployment being watched after the sync](docs/screenshots/deployment-watching.png)

**Everything that needs you, in one list, written for someone who didn't build the system:**
- deployments and builds to approve;
- skills (reusable procedures, approved one exact version at a time);
- research briefs to release (private work can't search the web, so GIDEON writes down exactly what it wants to
  know);
- notes to confirm.

![Waiting for you](docs/screenshots/waiting.png)

![Starting a conversation](docs/screenshots/new-conversation.png)

*(Screenshots are from the demo, with made-up data: [try it yourself](docs/tutorials/try-the-demo.md).)*

## How it stays safe

The controls are structural. None of them is an instruction the model is asked to follow.

- **One decision point.**
  - Workers hold only short-lived tokens bound to one execution.
  - Every model call, read, search, push, merge or sync goes through a broker, which asks the control plane.
  - The control plane decides from the owner's policy (grants, the assignment's scope, its template, data
    classes, budgets and resource pressure), and nothing a model writes can change that policy.
- **Sandboxes with nothing worth stealing.**
  - Workers run in Kata VMs: one pod per execution, a pinned image, no Kubernetes token, and egress only to
    their brokers.
  - An admission policy the control plane can't change fixes the only allowed pod shapes.
- **Credentials live only in brokers:** the model gateway, research, cluster and metrics reads, the forge and the
  deployment broker. Each holds one credential and enforces its own narrow rules: a push may only update the
  build's own branch; a merge happens only at the exact approved commit; a sync never prunes.
- **Information classes.** Each conversation has a data class that only ever rises. Private context can't reach a
  public destination. Public research from private work goes through a brief the owner reads and releases.
- **Exact effects.**
  - Consequential actions are approved by their fingerprint: the PR, base and head commits, the rendered diff,
    the target and the health plan.
  - Anything that moves since approval voids it.
  - Deployments are watched for health, rolled back through GitOps if they fail, and then suspended until the
    owner resumes them.
- **Earned autonomy.** Standing authority (A3) is granted per repository and action, in the owner's policy, from
  evidence Familiar's own records provide. Any failure takes it back to per-effect approval.
- **Everything is audited**, to a sink the agent can't write.

The design and its decisions are in [the design](docs/design.md) and
[decision records](docs/decisions/). The threat model is in [docs/threat-model.md](docs/threat-model.md).

## How it's built

```mermaid
flowchart LR
    owner([Owner]) -- SSO --> cp
    alerts[Alertmanager] --> cp
    cp[Control plane<br/>policy · assignments · audit]
    subgraph sandboxes [Sandboxes: Kata VMs, no credentials]
        worker[Reasoning worker]
        builder[Builder]
        verifier[Verifier]
    end
    subgraph brokers [Brokers: one credential each]
        gate[Model gateway]
        research[Research]
        reads[Cluster and metrics reads]
        forge[Forge]
        deploy[Deploy]
    end
    cp -- starts and reaps --> sandboxes
    sandboxes -- execution tokens --> brokers
    brokers -- "may this execution do X to Y?" --> cp
    gate --> llm[(Model provider)]
    research --> web[(Public web)]
    reads --> k8s[(Cluster)]
    forge --> git[(GitHub, Gitea)]
    deploy --> argo[(Argo CD)]
```

The [architecture explanation](docs/explanation/architecture.md) walks through a single decision, information
classes, a build and a deployment, each with a diagram.

| Directory | What |
|---|---|
| `controlplane/` | The control plane (Go, SQLite): owner and worker APIs, policy engine, assignments, admission, builds, deployments, skills, the front door |
| `worker/` | The worker (Python, Pydantic AI): reasoning conversations, and the builder profile with Pydantic AI Harness's file and shell tools |
| `model-gate/` | The model gateway: provider key, per-call decisions, spend reservation |
| `tools/` | The brokers (forge, deploy, research, cluster/metrics/vulnerability/Ceph reads, Go module proxy, inventory collector) and the canary app |
| `deploy/base/` | Generic Kubernetes bases; each site's overlay pins images and holds its secrets |
| `e2e/` | End-to-end tests of the real binaries against fake clusters and models (and the screenshot demo) |
| `docs/` | Design, decisions (ADRs), threat model, guides, reference, and records (ledger, verifications) |

Older directories (`builder/`, `frontdoor/`, `deploy/v2/`, `spikes/`) are code from the first two designs, kept for reference.

## Status

| Milestone | State |
|---|---|
| M0 Baseline and decisions | done |
| M1 Trusted foundation and engineering partner | done (M1.5 verification: [m1-verification.md](docs/records/m1-verification.md)) |
| M2 Onboarding, assignments, capacity | done; M2.6's measurement runs in the first weekly review |
| M3 Delegated software engineering | done: builds from scope or conversation, verified PRs on GitHub and Gitea |
| M4 Proactive investigation and supervised maintenance | alerts, vulnerability and Ceph investigation, right-sizing reviews live; controlled deployments live on a canary app, with exact-effect approval and automatic rollback ([M4.5 verification](docs/records/m4.5-verification.md)) |
| M5 Skills and earned autonomy | the skill registry and promotion evidence live ([ADR-0017](docs/decisions/0017-skills-and-earned-autonomy.md)); standing authority only by owner decision |

The day-by-day record is the ledger, [docs/records/progress.md](docs/records/progress.md).

## Documentation

The [documentation](docs/README.md) follows [Diátaxis](https://diataxis.fr/):
- **[Tutorial](docs/tutorials/try-the-demo.md)**: try familiar on your laptop with made-up data.
- **How-to guides**: [enable builds on a repository](docs/how-to/enable-builds-on-a-repository.md), and
  [make an app deployable](docs/how-to/make-an-app-deployable.md).
- **Explanation**: the [architecture](docs/explanation/architecture.md), the [design](docs/design.md), the
  [decisions](docs/decisions/) and the [threat model](docs/threat-model.md).
- **Reference**: the [control plane](docs/reference/control-plane.md) and the [model gateway](docs/reference/model-gate.md).

## Development

```sh
git config core.hooksPath .githooks   # once per clone: private-data denylist and secret scan
scripts/check.sh -race             # everything CI runs: vet, tests (race detector), boundary checks
```

Site-specific details (hostnames, the real deployment overlay, runbooks) live in a gitignored `local/` directory
and never in this repository.

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
