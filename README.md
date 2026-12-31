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
- it writes code changes in a sandbox, with a review and an independent check before anything becomes a pull request;
- it carries a change from idea to release, one approved step at a time, and watches the rollout;
- for an app you make deployable, it deploys approved changes itself, rolling them back if they fail.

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

## Quick start: try it on your laptop

The demo runs the real control plane and front door against a made-up site, with fakes in place of the cluster and
the model. It needs Go (the version in `controlplane/go.mod`) and a browser, and takes about ten minutes.

```sh
git clone https://github.com/runlevel-six/familiar && cd familiar/e2e
FAMILIAR_DEMO=1 FAMILIAR_DEMO_HOLD=30m go test -run TestDemo -timeout 40m -v .
```

Open the address it prints (`http://127.0.0.1:8899/app/`). You're the owner: read a conversation, decide what
GIDEON is waiting on, review a build and approve a deployment. The [tutorial](docs/tutorials/try-the-demo.md) walks
through it. Nothing reaches a cluster or a model provider.

Running familiar on a real cluster is a bigger job: see [Deploying it yourself](#deploying-it-yourself).

## What it's like to use

One front door: a web page behind the site's single sign-on, which also installs as an app on a phone. Navigation
and projects are on the left (it folds away), the work in the middle, and the work's context on the right: its
status, environment, evidence, budget, guardrails and the tools it may use. The right-hand column can be hidden on
any page.

**Home: what needs you, then what's working, what's waiting and whose turn it is.** Everything waiting for a decision is under
**Needs you**, one card each, written for someone who didn't build the system. Nothing waits silently, and nothing
happens until you decide. Turn on notifications and your phone tells you when something needs you, your work
finishes, or scheduled work stops or fails. Set a monthly budget and Home shows what is left of it.

![Home](docs/screenshots/home.png)

**Talk a design through.** GIDEON answers as an engineering partner and keeps project notes between conversations.
When the conversation turns into a code change, GIDEON proposes a build. A conversation keeps its builds together:
the context column lists **This conversation's work** and where each change is (building, pull request open,
merged, released), and GIDEON proposes the next step there, such as a follow-up change to an open pull request or a
release tag. You approve each one.

![A conversation with its build and a proposed next step](docs/screenshots/conversation.png)

**Review a build.** Before you approve one, its card shows what finished builds like it have cost. A builder works
alone in a sandbox. A second reader, who hasn't seen the builder's conversation, looks for bugs and security
problems in the change, and serious ones go back to the builder once. Then a separate verifier with no credentials
runs your checks on exactly the commit offered. Only a passing commit becomes a pull request. The build panel shows:
- what the review found (it advises: a clean review isn't proof, so read the change);
- what changed;
- which checks ran;
- the verifier's verdict and its output;
- the pull request and its status.

A build's work time counts only while it runs. If Familiar itself fails (a restart, a full node), the build waits
and picks up where it stopped instead of failing your work.

![Build review: overview](docs/screenshots/build-review.png)

![Build review: the changes](docs/screenshots/build-changes.png)

**Approve a deployment by its exact effect.** For an app you made deployable, a verified change becomes a deployment
you approve. Your approval covers exactly this pull request, at this commit, onto this base. The card says what
deploying touches: what runs in the app's namespace, who else may reach it (so may depend on it), and what it may
reach. The panel shows:
- the steps: verified, approved, merged, synced, healthy, deployed;
- the health window;
- the rollback plan;
- the exact change.

If the app doesn't stay healthy, Familiar rolls back on its own and pauses that app until you resume it.

![A deployment waiting for approval](docs/screenshots/deployment-approval.png)

![A deployment being watched after the sync](docs/screenshots/deployment-watching.png)

**Decide what GIDEON may see.** Each conversation reads only its own project. When you refer to another project's
work, GIDEON asks to see it; the card lists exactly what approving would let that one conversation read, and what it
still couldn't.

![A request to see another project, and a proposed follow-up change](docs/screenshots/access-request.png)

**See what runs on the site and what depends on what.** The Site page draws a map from the cluster's inventory: one
box per namespace, and an arrow wherever a network policy lets one reach another. Each namespace has its own map,
from its Argo CD app through ingresses, services and workloads to storage and what it may reach outside. Every
thing has a page that links back to the Familiar project and builds behind it.

![The site map](docs/screenshots/site-map.png)

![One namespace's map](docs/screenshots/site-namespace.png)

![A workload's page](docs/screenshots/site-entity.png)

**On a phone,** navigation moves to a bar along the bottom.

<img src="docs/screenshots/phone-home.png" alt="Home on a phone" width="300">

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
  public destination. Public research from private work goes through a brief the owner reads and releases. If you
  choose, only public work may be processed outside the US by the model provider.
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
| `worker/` | The worker (Python, Pydantic AI): reasoning conversations, and the builder profile with Pydantic AI Harness's file and shell tools and the review of each change |
| `model-gate/` | The model gateway: provider key, per-call decisions, spend reservation |
| `tools/` | The brokers (forge, deploy, research, cluster/metrics/vulnerability/Ceph reads, Go module proxy, inventory collector) and the canary app |
| `deploy/base/` | Generic Kubernetes bases; each site's overlay pins images and holds its secrets |
| `e2e/` | End-to-end tests of the real binaries against fake clusters and models (and the screenshot demo) |
| `docs/` | Design, decisions (ADRs), threat model, guides, reference, and records (ledger, verifications) |

Older directories (`builder/`, `frontdoor/`, `deploy/v2/`, `spikes/`) are code from the first two designs, kept for
reference. `tools/` also still carries v2 binaries that 1.0 doesn't deploy (see [tools/README.md](tools/README.md)),
and `worker/Dockerfile.builder-go-goose` was only for the ADR-0014 engine comparison.

## Status

1.0.0 is the first release; [CHANGELOG.md](CHANGELOG.md) says what it contains and its known limitations. It is the
design's M5 exit. M5.2 (integrations Familiar proposes) is deferred to the first feature release after 1.0. The
milestone-by-milestone history is in the ledger, [docs/records/progress.md](docs/records/progress.md).

## Deploying it yourself

familiar is built for one owner on a single-node Kubernetes cluster. It isn't a turnkey install: `deploy/base/` is
generic, and a site writes its own private overlay with its images, policy and secrets. The
[deployment guide](docs/how-to/deploy-familiar.md) walks through it. Check that your cluster has, or can have:

- [ ] **Kubernetes** with ValidatingAdmissionPolicy, which pins every worker, builder and verifier pod's shape.
- [ ] **Kata Containers** as a `kata` RuntimeClass: every worker runs in its own VM ([values](deploy/kata/values.yaml)).
- [ ] **Cilium**, with FQDN egress rules: every namespace is default deny, and the policies are CiliumNetworkPolicies.
- [ ] **A single sign-on reverse proxy** in front of the owner's ingress that sets `Remote-User` for the owner alone
  (the base uses a Traefik ingress with an Authelia middleware).
- [ ] **Prometheus** (prometheus-operator CRDs) with kube-state-metrics, node-exporter and the kubelet's metrics:
  admission decides from them whether heavy work may start.
- [ ] **Storage**: two local PersistentVolumes for the control plane (its database and its restore witness, on
  separate directories) and a block storage class for the model gateway and log-keeper.
- [ ] **A way to supply Secrets** from the overlay, such as sealed-secrets.
- [ ] **An Anthropic API key**, for the model gateway.

For the features that use them:

- [ ] **GitHub Apps** (read, push, pull requests) and a fork organization, for builds on repositories.
- [ ] **Argo CD** and a Git server for deploy repositories, for deployments (any way to apply a kustomize overlay
  works for familiar itself).
- [ ] **SearXNG**, for web search; **the Trivy Operator**, for the vulnerability broker; **Ceph's metrics**, for the
  Ceph health broker.

Support is best effort from one maintainer. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Versions and images

familiar follows [semantic versioning](https://semver.org/) from 1.0.0. Its images are public on
`ghcr.io/runlevel-six/*`, built for linux/amd64 and linux/arm64 and tagged `x-<commit>`; each release also tags its
images `vX.Y.Z`. A site overlay pins images by digest.

## Upgrading

The control plane migrates its SQLite schema forward when it starts, each migration in one transaction, and refuses
to start on a schema newer than its binary ([reference](docs/reference/control-plane.md#database)). Back up the
database before upgrading. 1.0.0 is the first release, so there are no upgrade steps yet.

## Documentation

The [documentation](docs/README.md) follows [Diátaxis](https://diataxis.fr/):
- **[Tutorial](docs/tutorials/try-the-demo.md)**: try familiar on your laptop with made-up data.
- **How-to guides**: [deploy familiar](docs/how-to/deploy-familiar.md), [write your first policy](docs/how-to/write-a-policy.md), [enable builds on a repository](docs/how-to/enable-builds-on-a-repository.md),
  [write an app's profile](docs/how-to/write-an-app-profile.md), and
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
