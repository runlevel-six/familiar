# How familiar is built

familiar runs a small crew of AI agents inside a home Kubernetes cluster
without trusting any of them. Each member has one job and only the access that
job needs. None holds a model API key, a forge credential or a Kubernetes
token: everything privileged goes through a broker that holds the credential
and enforces a policy the agent can't change. And the members are walled off
from each other, so widening what one can do never widens another
([D33](../DESIGN.md)).

This page covers all five phases as they run today. Each phase's retro says
what it found along the way.

## The crew

| Member | Phase | Job | Model (model-gate role) | Reaches | Writes |
|---|---|---|---|---|---|
| **GIDEON**, the watch officer | 1–2 | Watches the cluster, triages alerts, reports the vulnerabilities that matter, answers questions | Sonnet, Haiku for routine work (`watch-officer`, :8081) | Read-only tool servers; Matrix | PRs on the app manifests in Gitea (`propose-change`), never merged by it |
| **the reader** | 3 | Reads security-advisory feeds in quarantine, one tool-less model call per item, answering only in fixed fields | Haiku (`reader`, :8082) | Nothing: its model has no tools | Two ConfigMaps: the validated fields (for GIDEON) and a digest (for ARGUS) |
| **ARGUS** | 3 | Delivers the reader's digest to the owner, encrypted | None | The digest ConfigMap; Matrix | One Matrix room GIDEON is never in |
| **the builder** | 4 | Implements a design doc the owner approved, in three sandboxed Jobs | Sonnet, in Claude Code (`builder`, :8083) | Its own build branch, through forge-broker; no internet | A PR from a fork, opened by the dispatcher |
| **design sessions** (the front door) | M6.2 | Talk a change through with the owner and write the design doc. Replaced JETHRO (phase 5) on 2026-12-10, D71 | Opus, Haiku for side tasks (`design`, :8087) | The owner's repositories, read-only, by allowlist; the item's work repo through the broker; the site profile | Drafts, which the owner reviews and publishes; the item's design/ through its gate |
| **research sessions** (the front door) | M6.3 | Answer the item's shareable question (brief.md) from the web, with cited sources | Sonnet, Haiku for side tasks (`research`, :8085) | brief.md and research/ through the broker; web-search; sites the owner approved, through web-read. Nothing private | The item's research/ through its gate; untrusted until the owner promotes an excerpt |

GIDEON is a [Hermes Agent](https://github.com/NousResearch/hermes-agent)
instance with its own `config.yaml`, SOUL, memory and memory-auditor, in a
Kata VM. Front-door sessions run Goose behind our supervisor, one Kata pod per
session (§9.6). The reader and the builder start for one task and keep nothing.

## The brokers and guards

| Component | Holds | Does |
|---|---|---|
| **model-gate** (`familiar-system`) | One Anthropic key per role | Checks every request (models, tools, betas, size) against its role, injects the key, meters cost in USD, enforces hourly and daily budgets, writes an audit line. A role's port is its identity. [Reference](../../reference/model-gate.md) |
| **GIDEON's tool servers** (`familiar-tools`, `familiar-host`) | Their own narrow, read-only credentials | Fixed questions over MCP, redacted answers. [Reference](../reference/tool-servers.md) |
| **propose-change** (`familiar-tools`) | A Gitea bot token, Write on the app repository only | GIDEON's one write path: app-manifest PRs. Gitea's branch protection, not the broker, keeps it to PRs |
| **feed-reader runner** (`familiar-agents`, Kata CronJob) | The feed archiver's key; patch on two named ConfigMaps | Runs the reader's model calls and validates every answer in code before writing it. [Reference](../reference/feed-reader.md) |
| **dispatcher** (`familiar-system`) | The PR App's key; RBAC for Jobs and Secrets in `familiar-build` only | Starts builds for approved issues, opens their PRs, reports CI. No model. [Reference](../reference/dispatcher.md) |
| **forge-broker** (`familiar-system`) | The push App's key (forks org only) | The build Jobs' only path to the forges, one token per build step; also commits released design docs for drafts. [Reference](../reference/forge-broker.md) |
| **repo-read** (`familiar-tools`) | Read-only fine-grained tokens | Design sessions' view of the owner's repositories, public and private, by allowlist. GIDEON can't reach it. [Reference](../reference/repo-read.md) |
| **drafts** (`familiar-system`) | The PR App's key; the design-token key | Design sessions save drafts on one port; the owner reviews them on the other, behind Authelia, and only the owner's Open PR click publishes. [Reference](../reference/drafts.md) |
| **memory-auditor** ×2 (`familiar-agents`) | Read-only access to one agent's volume | Commits every change to that agent's memory, jobs and config to a repository the agent can't reach, and alerts. [Reference](../reference/memory-auditor.md) |
| **log-keeper** (`familiar-system`) | Read-only pod logs | Keeps the brokers' audit lines and the build logs after their pods are gone. [Reference](../reference/log-keeper.md) |
| **vuln-intel**, **govuln**, **vuln-policy** (outside familiar) | Two internet hostnames; registries; nothing | The daily exploit intelligence, nightly Go reachability, and the owner's decisions about findings, each read by vuln-read and never written by an agent |
| **Prometheus and Alertmanager** | | The primary way problems are found; agents add triage, never replace alerting |

```
                       outside: api.anthropic.com · GitHub · Go module proxy
                                     ▲            ▲               ▲
  familiar-system   model-gate ──────┘  forge-broker, drafts,    │
                    (one port per role)  repo-read, dispatcher ───┘ prefetch Job
                       ▲    ▲    ▲    ▲
                       │    │    │    │
  familiar-agents  GIDEON  reader          familiar-build: prefetch → build → verify
                     │       │      │      (Kata Jobs; build has no internet)
                     │       │      ├── repo-read (read)
                     │       │      └── drafts (save) ── owner's click ──► PR
                     │       ├── the site's feed archiver (in the cluster)
                     │       └── ConfigMaps ──► vuln-read (fields), ARGUS (digest)
                     ├── tool servers (read-only), propose-change (Gitea PRs)
                     └── Matrix (E2EE) ◄── ARGUS
```

## How work flows

**Watch.** A cron job in GIDEON fires. A small script first asks whether
anything new is firing (or, for the daily report, whether there are priority
findings) and wakes the model only if so. GIDEON sends its request, keyless,
to its model-gate port; calls tool servers, each of which checks, redacts and
logs independently; and posts a finding to Matrix, or `[SILENT]`.

**Read untrusted feeds.** Hourly, the reader's runner fetches new items and
asks Haiku, with no tools, to classify each into fixed fields. Code validates
the answer against a schema and the running images; only enum values,
checked IDs and versions reach GIDEON. The prose goes to the owner through
ARGUS, never to GIDEON.

**Design, then build.** The owner talks a change through with a design session
in the front door, which reads the code through repo-read and saves the design doc as a draft. The
owner reviews it on the drafts page and clicks Open PR; forge-broker commits it
to the fork and drafts opens the PR. After merging it, the owner opens an issue
naming the doc and adds `build-approved`. The dispatcher starts three Kata
Jobs: prefetch downloads exactly the modules in `go.sum`; build runs Claude
Code with no internet, pushes one branch through forge-broker (which recreates
the commits so GitHub signs them); verify re-runs the repository's checks on a
fresh clone and scans for secrets. The dispatcher opens the PR. CI runs once
the owner adds `ci-approved`; revisions come from the owner's own comments and
`build-fix`.

## Where the guardrails live

Every boundary that matters is outside the agents' processes and their
control:

- **Network:** default-deny Cilium policies in every familiar namespace, with
  DNS limited to named hosts. No agent reaches the internet. The brokers do,
  each for named hosts: model-gate for Anthropic's API, forge-broker,
  repo-read, the dispatcher and drafts for GitHub, the prefetch step for the Go
  module proxy. The reader's runner reaches only the site's feed archiver,
  inside the cluster, which does the fetching itself. See
  [Network isolation](network-isolation.md).
- **Credentials:** no agent pod mounts a ServiceAccount token or holds an API
  key. Each broker holds only its own, and a build pod holds only a token for
  its own step.
- **Separation between agents:** each agent's model-gate port, tool servers
  and data are reachable by that agent alone (for example, repo-read admits
  only the designer, and holds private code GIDEON must never see).
- **Policy:** model-gate's allowlists and budgets, each broker's rules, and
  every allowlist are configuration in this repository and the owner's site
  overlay, applied by the owner. Nothing familiar runs can modify the
  `familiar-*` namespaces, RBAC or network policies.
- **The owner decides:** merging a GIDEON PR, approving a build
  (`build-approved`), running CI on a builder PR (`ci-approved`), publishing a
  design (Open PR), accepting a vulnerability risk. No agent can do any of
  these.
- **Detection:** every model call and tool call is logged by its broker, not
  by the agent, and kept by log-keeper; memory changes are committed out of the
  agent's reach; every refused network flow is recorded; Prometheus alerts on
  budgets, policy rejections, memory and config changes, refused egress, and
  each component being down. Alerts about familiar's own guardrails are hidden
  from GIDEON.

[Security model](security-model.md) goes through the threats these answer.

## Runtime

Everything runs under the restricted Pod Security Standard (host-read, in
`familiar-host`, shares only the node's process namespace): non-root,
read-only root filesystems, all capabilities dropped. Both Hermes agents, the
reader and every build step run under Kata Containers, so an escape lands in a
VM, not on the node. familiar's services run at a priority below every app
(`familiar-low`) and never preempt anything. Build Jobs use `familiar-build`:
they still never preempt, but an ordinary pod can't evict a running build
either.

The kill switch is one command; see [Stop everything](../how-to/stop-everything.md).
