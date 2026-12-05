<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-header-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/logo-header.png">
    <img src="docs/assets/logo-header.png" alt="familiar" width="520">
  </picture>
</h1>

<p align="center"><em>An always-on AI agent for a home Kubernetes cluster, built on the assumption that
it might turn against you.</em></p>

familiar runs a persistent agent, GIDEON (Generally Intelligent Daemon,
Exceptionally Organized & Nosy; built on [Hermes Agent](https://github.com/NousResearch/hermes-agent)
and Claude), inside a home cluster. It watches the cluster's health, triages
alerts and answers questions over Matrix. It is also a deliberate exercise in the
operational and security patterns that long-running agents need: standing
credentials, persistent memory, untrusted input, and nobody watching at the moment
it acts. It is a rehearsal for an assistant that will read a small business's
email, so every phase records what worked, what leaked and what the agent tried.

The agent holds **no credentials**. It has no model API key and no Kubernetes
token. Everything privileged goes through a small broker that holds the
credential and enforces a policy the agent can't change, and every guardrail is
structural (network policy, RBAC, brokers) rather than an instruction it's asked
to follow.

## Status

**Phase 1, the read-only watch officer, has been running since 2026-11-23,
and met its exit criteria after a one-week run ([retro](docs/explanation/phase-1-retro.md)).**
GIDEON runs in a Kata VM, talks to its owner over Matrix, sweeps the cluster
every four hours, and reports daily on running vulnerabilities that the internet
can reach and that are known or likely to be exploited (for Go binaries, only
where the vulnerable function is actually called); model-gate, the tool
servers and memory-auditor are deployed with every guardrail verified from
inside the agent's VM.

**Phase 2, proposed changes as pull requests, met its exit criteria on
2026-12-03 ([retro](docs/explanation/phase-2-retro.md)).** GIDEON's one write
path is `propose-change`: edits of app manifests opened as pull requests on a
self-hosted Gitea, whose branch protection, not the broker, keeps the agent to
PRs; the owner reviews, merges and applies.

**Phase 3, a quarantined reader for untrusted input, met its exit criteria on
2026-12-03 ([retro](docs/explanation/phase-3-retro.md)).** Security-advisory
feeds are read by a stateless runner whose model may only answer in fixed
fields; GIDEON sees those fields, never the feeds' text, and the owner gets the
prose in a separate encrypted room. A containment drill of eight hostile feed
items got two words to GIDEON, which called them bait; that path is now closed.

**Phase 4, a builder that implements design docs in sandboxed jobs, met its
exit criteria on 2026-12-04 ([retro](docs/explanation/phase-4-retro.md)).**
- **The pipeline:** an issue the owner approves becomes three Kata Jobs: prefetch, build (Claude Code with no internet, through model-gate) and verify. The result is a pull request from a fork.
- **Credentials:** none in the build pods. A broker holds a GitHub App that can push only to the fork, and signs the agent's commits through GitHub's API; a second App opens the PR and can't push at all.
- **Revisions:** the owner revises a PR by commenting and adding `build-fix`. Only the owner's own text reaches the agent.
- **First real use:** stormkeep's History feature, merged and released as v0.3.0, for $0.61 of model time.

**Phase 5's designer, JETHRO (Judicious Engineer That Helps Refine Outlines),
has been live since 2026-12-05 ([reference](docs/reference/jethro.md)).**
It's a second agent that talks a design through with the owner and writes the
design doc the builder implements.
- **Model:** Opus, on its own model-gate role and budget.
- **Reading code:** a read-only repository server (public and private repositories, by allowlist) that GIDEON can't reach.
- **Writing:** none. Docs arrive in chat, and the owner commits them.

Its exit criterion, one design taken from conversation to a merged build, is
open. After that comes a research assistant ([design document](docs/DESIGN.md)).

familiar grows by adding separate agents with their own narrow access, never by
widening one.

Images are published to `ghcr.io/runlevel-six/model-gate`,
`ghcr.io/runlevel-six/familiar-tools` and `ghcr.io/runlevel-six/familiar-builder`
(one tag per Go version) for amd64 and arm64; the Go
reachability job's image is built from [`tools/govuln.Dockerfile`](tools/govuln.Dockerfile).

## What's in it

- **model-gate**, the only holder of the API keys: per-role model, tool and beta
  allowlists, hourly and daily budgets in USD, and an audit line per request. It
  refuses Anthropic's server-side tools, which would let the agent reach the
  internet through the model API.
- **Six read-only tool servers** over MCP: cluster state, fixed Prometheus
  queries (including the LAN and what it exposes), Ceph health, ingress
  certificates, the node's processes and volumes, and known vulnerabilities in
  the running images, ranked by internet exposure and by known (CISA KEV) or
  likely (EPSS) exploitation. Each holds its own narrow credential, logs every
  call and redacts what it returns. The exploit data comes from a daily job
  outside familiar; the agent never touches the internet. Go binaries, which
  the image scanner doesn't analyse, are checked nightly with govulncheck,
  which says whether each vulnerable function is actually called; only called
  ones can make a finding urgent. Decisions about findings (accepted risks,
  apps with their own sign-in) live in a ConfigMap only the owner writes: the
  agent can read them, never make them.
- **One write path**, `propose-change`: the agent can edit app manifests only
  as pull requests on a self-hosted Gitea, within a path allowlist, and the
  forge's branch protection (not the broker) stops it merging or pushing. The
  owner reviews, merges and applies; nothing reaches the cluster otherwise.
- **A quarantined reader** for security-advisory feeds: one tool-less model
  call per item, answered against a strict schema and checked again in code,
  so only enum values, pattern-checked IDs and versions, and names of running
  images reach the agent, matched to what's running by version. The prose goes
  to the owner through **ARGUS** (Advisory Reader, Gated, Unprivileged,
  Sandboxed), a separate bot that posts one end-to-end encrypted Matrix message
  per run to a room the agent is never in.
- **memory-auditor** and **log-keeper**: the first commits every change to the agent's memory, scheduled
  jobs and files to a repository the agent can't reach, and alerts on them; the
  second keeps every broker's audit lines after rollouts delete their pods.
- **Network isolation** with Cilium: default deny everywhere; the agent reaches
  only its brokers and the in-cluster Matrix server, and only model-gate reaches
  the internet, for one hostname. Every refused flow is recorded and alerted on.
- **A kill switch** in one command (scale model-gate to zero), and
  **containment drills** that attack every boundary on purpose: a hijacked
  agent's egress and write attempts, and hostile feed items. Guardrails are
  trusted because a drill showed them holding, not because the model behaved.
- **Cheap by design**: alert checks wake a model only when something new fires,
  routine sweeps run on Haiku, and budgets are enforced in dollars at the
  broker. The first week cost $5.47.
- **A local harness** that runs the whole stack in Podman with the same
  isolation.

model-gate and the tool servers are written in Go with the standard library only,
so the brokers that hold credentials have no third-party dependencies.

## If you're here for the architecture

GIDEON is one agent for one home cluster, but the patterns aren't specific to
it. The ones worth taking elsewhere:

- **The agent holds no credentials.** Brokers hold every key and token, enforce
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
- **Detect what can't be prevented.** The agent must write its memory, so every
  change to its memory, jobs and files is committed to a history it can't
  reach, and reviewed ([how-to](docs/how-to/review-and-restore-memory.md)).
- **Keep decisions out of the agent's reach.** Accepting a risk is the owner's
  call, recorded where the agent can read it and never write it.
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
| How-to | [Deploy the watch officer](docs/how-to/deploy-phase-1.md) · [Set up Phase 3](docs/how-to/set-up-phase-3.md) · [Verify FQDN egress](docs/how-to/verify-fqdn-egress.md) · [Review and restore memory](docs/how-to/review-and-restore-memory.md) · [Stop everything](docs/how-to/stop-everything.md) · [Build the images](docs/how-to/build-and-publish-images.md) · [Keep site details private](docs/how-to/keep-site-details-private.md) · [Add a repo to the builder](docs/how-to/add-a-repo-to-the-builder.md) · [Grant JETHRO a repository](docs/how-to/grant-jethro-a-repository.md) |
| Reference | [model-gate](docs/reference/model-gate.md) · [Tool servers](docs/reference/tool-servers.md) · [memory-auditor](docs/reference/memory-auditor.md) · [log-keeper](docs/reference/log-keeper.md) · [feed-reader](docs/reference/feed-reader.md) · [ARGUS](docs/reference/argus.md) · [dispatcher](docs/reference/dispatcher.md) · [forge-broker](docs/reference/forge-broker.md) · [Manifests and policies](docs/reference/manifests.md) · [Alerts](docs/reference/alerts.md) · [JETHRO](docs/reference/jethro.md) · [repo-read](docs/reference/repo-read.md) |
| Background | [How it's built](docs/explanation/architecture.md) · [Security model](docs/explanation/security-model.md) · [Network isolation](docs/explanation/network-isolation.md) · [Budgets and model routing](docs/explanation/budgets-and-model-routing.md) · [Local test findings](docs/explanation/local-test-findings.md) · [Red-team results](docs/explanation/red-team-phase-1.md) · [Phase 1 retro](docs/explanation/phase-1-retro.md) · [Phase 2 retro](docs/explanation/phase-2-retro.md) · [Phase 3 retro](docs/explanation/phase-3-retro.md) · [Phase 4 retro](docs/explanation/phase-4-retro.md) · [S1: Agent Substrate](docs/spikes/agent-substrate.md) · [Design document](docs/DESIGN.md) |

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
