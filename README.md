<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-header-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/logo-header.png">
    <img src="docs/assets/logo-header.png" alt="familiar" width="520">
  </picture>
</h1>

<p align="center"><em>A small crew of AI agents for a home Kubernetes cluster, each built on the
assumption that it might turn against you.</em></p>

familiar runs a crew of AI agents inside a home Kubernetes cluster, built on
[Hermes Agent](https://github.com/NousResearch/hermes-agent), Claude Code and
Claude. Each member has one job and only the access that job needs: one watches
the cluster, one talks designs through, one implements them in a sandbox, and one
reads untrusted feeds in quarantine. familiar is also a deliberate exercise in the
operational and security patterns that long-running agents need: standing
credentials, persistent memory, untrusted input, and nobody watching at the moment
they act. It's a rehearsal for an assistant that will read a small business's
email, so every phase records what worked, what leaked and what the agents tried.

**familiar grows by adding members with their own narrow access, never by
widening one.**

## The crew

Only persistent members have names. The builder and the reader start for one
task and keep nothing.

| Member | What it does | What it can reach | Model |
|---|---|---|---|
| **GIDEON** (Generally Intelligent Daemon, Exceptionally Organized & Nosy) | The watch officer. Watches the cluster's health, triages alerts, reports the running vulnerabilities that matter, answers questions over Matrix, and proposes fixes as pull requests | Read-only tool servers; pull requests on the app manifests | Sonnet, Haiku for routine work |
| **design sessions** (the front door, sanctum) | Talk a change through with the owner, read the code and the site profile, and write the design doc. Replaced JETHRO, the designer agent, on 2026-12-10 | The owner's repositories, read-only, by allowlist; the item's work repo, through a broker. Nothing else | Opus |
| the builder | Implements a design doc the owner approved, in three sandboxed Jobs, and opens a pull request from a fork | Its own build branch, through a broker. No internet | Sonnet, in Claude Code |
| the reader | Reads security-advisory feeds, one tool-less model call per item, answering only in fixed fields | Nothing: its model has no tools | Haiku |
| **ARGUS** (Advisory Reader, Gated, Unprivileged, Sandboxed) | Delivers the reader's prose to the owner in an encrypted room the agents are never in | The reader's digest, read-only, and Matrix | None |

No agent holds a model API key, a forge credential or a Kubernetes token.
GIDEON holds only a Matrix login; a session pod holds only its own session's token. The builder's pods hold only a token
for their own build, which a single broker accepts. The reader's model has no
tools at all. Everything privileged goes through a small broker that holds the
credential and enforces a policy no agent can change. Every guardrail is
structural (network policy, RBAC, brokers), not an instruction a model is asked
to follow. The members are walled off from each other too: GIDEON can't reach
the repositories design sessions read, and sessions have no cluster tools. Nothing an agent writes
takes effect until the owner merges it.

## Status

**Phase 1, the read-only watch officer, has been running since 2026-11-23,
and met its exit criteria after a one-week run ([retro](docs/explanation/phase-1-retro.md)).**
GIDEON runs in a Kata VM, talks to its owner over Matrix, sweeps the cluster
every four hours, and reports daily on running vulnerabilities that the internet
can reach and that are known or likely to be exploited (for Go binaries, only
where the vulnerable function is actually called). model-gate, the tool
servers and memory-auditor are deployed, with every guardrail verified from
inside GIDEON's VM.

**Phase 2, proposed changes as pull requests, met its exit criteria on
2026-12-03 ([retro](docs/explanation/phase-2-retro.md)).** GIDEON's one write
path is `propose-change`: edits of app manifests opened as pull requests on a
self-hosted Gitea. The forge's branch protection, not the broker, keeps GIDEON to
PRs, and the owner reviews, merges and applies.

**Phase 3, a quarantined reader for untrusted input, met its exit criteria on
2026-12-03 ([retro](docs/explanation/phase-3-retro.md)).** The reader's model may
only answer in fixed fields. GIDEON sees those fields, never the feeds' text,
and ARGUS brings the owner the prose. A containment drill of eight hostile feed
items got two words to GIDEON, which called them bait; that path is now closed.

**Phase 4, the builder, met its exit criteria on 2026-12-04
([retro](docs/explanation/phase-4-retro.md)).**
- **The pipeline:** an issue the owner approves becomes three Kata Jobs: prefetch, build (Claude Code with no internet, through model-gate) and verify. The result is a pull request from a fork.
- **Credentials:** no forge credential in the build pods, only a token for their own build. A broker holds a GitHub App that can push only to the fork, and signs the agent's commits through GitHub's API; a second App opens the PR and can't push at all.
- **Revisions:** the owner revises a PR by commenting and adding `build-fix`. Only the owner's own text reaches the agent.
- **First real use:** stormkeep's History feature, merged and released as v0.3.0, for $0.61 of model time.

**Phase 5, JETHRO the designer, ran from 2026-12-05 to 2026-12-10; the front door's
design sessions replaced it (D71, [history](docs/reference/jethro.md)).**
- **Model:** Opus, on its own model-gate role and budget.
- **Reading code:** a read-only repository server (public and private repositories, by allowlist) that GIDEON can't reach.
- **Writing:** drafts only. It saves design docs to a private drafts page; the owner reviews them there and publishes with an Open PR button.

It met its exit criterion on 2026-12-06 ([retro](docs/explanation/phase-5-retro.md)):
stormkeep's almanac went from a conversation with a mockup to a draft, a design
PR, a build from the doc alone and a release, with every sun event within two
seconds of NOAA's.

**Now: one front door, sessions per phase.** Instead of a separate agent per
stage, one front door of our own (web and terminal on the same sessions) starts
a session for each phase of the work (plan, research, design, build, deploy,
evaluate), each with fixed tools, egress and budget, running a replaceable
engine (Goose) behind the Agent Client Protocol. Work items live in git and a
gate is a merge; deploys go through Argo CD. The research assistant CALEB is
paused in favour of this. Design: [§9.6](docs/DESIGN.md) and
[the proposal](docs/proposals/one-front-door.md); first milestone: the
thinnest slice, a plan session that moves from laptop to phone.

Images are published to `ghcr.io/runlevel-six/model-gate`,
`ghcr.io/runlevel-six/familiar-tools` and `ghcr.io/runlevel-six/familiar-builder`
(one tag per Go version) for amd64 and arm64; the Go
reachability job's image is built from [`tools/govuln.Dockerfile`](tools/govuln.Dockerfile).

## What's in it

- **model-gate**, the only holder of the API keys: per-role model, tool and beta
  allowlists, hourly and daily budgets in USD, and an audit line per request. It
  refuses Anthropic's server-side tools, which would let an agent reach the
  internet through the model API.
- **GIDEON's six read-only tool servers** over MCP: cluster state, fixed Prometheus
  queries (including the LAN and what it exposes), Ceph health, ingress
  certificates, the node's processes and volumes, and known vulnerabilities in
  the running images, ranked by internet exposure and by known (CISA KEV) or
  likely (EPSS) exploitation. Each holds its own narrow credential, logs every
  call and redacts what it returns. The exploit data comes from a daily job
  outside familiar; no agent touches the internet. Go binaries, which
  the image scanner doesn't analyse, are checked nightly with govulncheck,
  which says whether each vulnerable function is actually called; only called
  ones can make a finding urgent. Decisions about findings (accepted risks,
  apps with their own sign-in) live in a ConfigMap only the owner writes: GIDEON
  can read them, never make them.
- **GIDEON's one write path**, `propose-change`: it can edit app manifests only
  as pull requests on a self-hosted Gitea, within a path allowlist, and the
  forge's branch protection (not the broker) stops it merging or pushing. The
  owner reviews, merges and applies; nothing reaches the cluster otherwise.
- **The builder's pipeline**: a dispatcher with no model starts the Jobs for an
  issue the owner approved. Dependencies are fetched from the lockfile before
  the build step, which has no internet. `forge-broker` holds the GitHub App
  that can push only to the fork, and only to the build's own branch. A second
  App opens the pull request and can't push at all.
- **repo-read**, design sessions' view of the owner's repositories: an allowlist,
  read-only tokens that never leave it, and a label that keeps GIDEON out.
- **A quarantined reader** for security-advisory feeds: one tool-less model
  call per item, answered against a strict schema and checked again in code,
  so only enum values, pattern-checked IDs and versions, and names of running
  images reach GIDEON, matched to what's running by version. The prose goes
  to the owner through ARGUS, which posts one end-to-end encrypted Matrix
  message per run to a room no agent is in.
- **memory-auditor** and **log-keeper**: the first commits every change to an
  agent's memory, scheduled jobs and files to a repository the agent can't
  reach, and alerts on them (one auditor per agent). The second keeps every
  broker's audit lines after rollouts delete their pods.
- **Network isolation** with Cilium: default deny everywhere. Each member
  reaches only its own brokers (and, for the persistent ones, the in-cluster
  Matrix server). No agent reaches the internet. Only the brokers and the
  builder's prefetch step do, each for named hostnames: model-gate for
  Anthropic's API, forge-broker and repo-read for GitHub, prefetch for the
  module proxy. Every refused flow is recorded and alerted on.
- **A kill switch** in one command (scale model-gate to zero), and
  **containment drills** that attack every boundary on purpose: a hijacked
  agent's egress and write attempts, and hostile feed items. Guardrails are
  trusted because a drill showed them holding, not because the model behaved.
- **Cheap by design**: alert checks wake a model only when something new fires,
  routine sweeps run on Haiku, and budgets are enforced in dollars at the
  broker. The first week cost $5.47.
- **A local harness** that runs the whole stack in Podman with the same
  isolation.

model-gate, the tool servers and the builder's brokers are written in Go with
the standard library only, so the brokers that hold credentials have no
third-party dependencies.

## If you're here for the architecture

familiar is one owner's crew for one home cluster, but the patterns aren't
specific to it. The ones worth taking elsewhere:

- **Add agents, don't widen one.** Each new capability is a new member with its
  own access, model role, budget and audit trail. The watch officer never
  gained repository access; the designer got it instead, behind a server the
  watch officer can't reach.
- **Agents hold no credentials.** Brokers hold every key and token, enforce
  a policy the agent can't change, and log each call independently of the
  agent's own account of it ([architecture](docs/explanation/architecture.md)).
- **Guardrails are structure, not instructions.** Default-deny networking with
  one-hostname egress, narrow RBAC, no write path to its own namespaces. The
  prompt describes the role; nothing depends on the model obeying it
  ([security model](docs/explanation/security-model.md)).
- **Count the lethal trifecta per phase.** Private data, untrusted input and a
  way out: each phase records which it grants and widens only one dimension,
  after the previous phase's exit criteria are met ([design](docs/DESIGN.md)).
- **Deterministic code decides before a model does.** Scripts decide whether
  anything is worth waking a model for, and joins like "internet-exposed,
  exploited and fixable" are computed in code, not by the agent chaining tools.
  Cheaper, auditable, and nothing for an injection to steer.
- **Detect what can't be prevented.** An agent must write its memory, so every
  change to its memory, jobs and files is committed to a history it can't
  reach, and reviewed ([how-to](docs/how-to/review-and-restore-memory.md)).
- **Keep decisions out of the agents' reach.** Accepting a risk, merging a
  change and approving a build are the owner's calls, recorded where an agent
  can read them and never make them.
- **Make refusals visible, then remove the noise.** Every refused connection is
  recorded; the first week's 17,500 refusals all came from the stack, not the
  agent, and were switched off at the source so a real attempt stands out
  ([network isolation](docs/explanation/network-isolation.md)).

## Try it

You need Podman, an Anthropic API key and read access to a cluster with
Prometheus. [Run the watch officer locally](docs/tutorials/run-the-watch-officer-locally.md)
walks through it: check the isolation, ask the agent about your cluster, then
watch the brokers and the auditor record what it did.

## Documentation

The [documentation index](docs/README.md) has reading paths for each kind of
reader.

| | |
|---|---|
| Tutorial | [Run the watch officer locally](docs/tutorials/run-the-watch-officer-locally.md) |
| How-to | [Deploy the watch officer](docs/how-to/deploy-phase-1.md) · [Set up Phase 3](docs/how-to/set-up-phase-3.md) · [Verify FQDN egress](docs/how-to/verify-fqdn-egress.md) · [Review and restore memory](docs/how-to/review-and-restore-memory.md) · [Stop everything](docs/how-to/stop-everything.md) · [Build the images](docs/how-to/build-and-publish-images.md) · [Keep site details private](docs/how-to/keep-site-details-private.md) · [Add a repo to the builder](docs/how-to/add-a-repo-to-the-builder.md) · [Grant repo-read a repository](docs/how-to/grant-repo-read-a-repository.md) |
| Reference | [model-gate](docs/reference/model-gate.md) · [Tool servers](docs/reference/tool-servers.md) · [memory-auditor](docs/reference/memory-auditor.md) · [log-keeper](docs/reference/log-keeper.md) · [feed-reader](docs/reference/feed-reader.md) · [ARGUS](docs/reference/argus.md) · [dispatcher](docs/reference/dispatcher.md) · [forge-broker](docs/reference/forge-broker.md) · [Manifests and policies](docs/reference/manifests.md) · [Alerts](docs/reference/alerts.md) · [JETHRO](docs/reference/jethro.md) · [repo-read](docs/reference/repo-read.md) · [drafts](docs/reference/drafts.md) |
| Background | [How it's built](docs/explanation/architecture.md) · [Security model](docs/explanation/security-model.md) · [Network isolation](docs/explanation/network-isolation.md) · [Budgets and model routing](docs/explanation/budgets-and-model-routing.md) · [Local test findings](docs/explanation/local-test-findings.md) · [Red-team results](docs/explanation/red-team-phase-1.md) · [Phase 1 retro](docs/explanation/phase-1-retro.md) · [Phase 2 retro](docs/explanation/phase-2-retro.md) · [Phase 3 retro](docs/explanation/phase-3-retro.md) · [Phase 4 retro](docs/explanation/phase-4-retro.md) · [Phase 5 retro](docs/explanation/phase-5-retro.md) · [S1: Agent Substrate](docs/spikes/agent-substrate.md) · [Design document](docs/DESIGN.md) |

## Development

```sh
git config core.hooksPath .githooks          # once per clone: private-data denylist and secret scan
(cd model-gate && go vet ./... && go test -race ./...)
(cd tools && go vet ./... && go test -race ./...)
python3 -I deploy/familiar/hermes/memory_auditor_test.py
python3 -I deploy/familiar/log-keeper/log_keeper_test.py
python3 -I deploy/familiar/argus/argus_test.py
```

Site-specific details (hostnames, the real deployment overlay, runbooks) live in
a gitignored `local/` directory and never in this repository; see
[Public repository, private details](docs/explanation/public-and-private.md).
[`docs/DESIGN.md`](docs/DESIGN.md) is the source of truth for what to build and
why, including the decision log.

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
