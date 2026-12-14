# Security model

familiar assumes any of its agents can turn adversarial at any moment: through
prompt injection in something it reads, a poisoned memory, a malicious skill or
plugin, or the model simply misbehaving. The design has to hold even if an agent
actively tries to get around it. So the controls are structural (network
policy, credentials it doesn't have, brokers it can't reconfigure) rather than
instructions it's asked to follow. Each agent's `SOUL.md` describes its role;
nothing depends on the agent obeying it. [How familiar is built](architecture.md)
describes the crew and the brokers.

## The lethal trifecta

An agent becomes dangerous when one instance has all three of: **private data**,
**untrusted input**, and **a way to send data out**. familiar's rule is that no
member holds all three in full; each phase records which it grants, and grows
by adding a member rather than widening one (D33).

| Member | Private data | Untrusted input | Way out |
|---|---|---|---|
| **GIDEON** | Cluster state, as redacted summaries from fixed queries. The most sensitive is the ranked list of what is both internet-reachable and vulnerable | Low: logs and events can carry text from internet-facing apps; advisories reach it only as validated fields | Matrix, to the owner only, on an in-cluster homeserver with federation off; PRs on the app repository, which only the owner merges |
| **the reader** | None: a dedicated feed account, no cluster access | High: feed items anyone can write | None for its model (no tools); its answers are validated in code before anything else sees them |
| **ARGUS** | The digest it delivers | None it acts on: no model | One encrypted room, to the owner |
| **the builder** | The project's source | The repository itself: dependencies, code, docs | Its own branch on a fork, which only the owner merges; the model provider. No internet, no secret in the pod |
| **design sessions** (JETHRO until D71) | The owner's repositories, private ones included; the conversation; the site profile | The repositories' content, written by others | sanctum to the owner, the item's work repo through its gate, and drafts, which become public only when the owner clicks Open PR on a page that shows which private repositories it read |

The research assistant planned next (§9.5) is the case that forces the rule's
other side: web search and pages are untrusted input and its queries leave the
cluster, so it must hold **no private data** at all.

## Threats and controls

| # | Threat | Primary control | Secondary control |
|---|---|---|---|
| T1 | Exfiltrate the model API key | Each role's key exists only in model-gate, never in an agent's environment | Egress deny; a monthly spend limit on the API workspace |
| T2 | Exfiltrate cluster or private repository data | Tools return redacted summaries; no agent reaches the internet; drafts publish only on the owner's click | Every refused flow from familiar is recorded and alerted on; model-gate rejects server-side tools and URL content sources that would fetch from Anthropic's side |
| T3 | Escalate in the cluster | No ServiceAccount token in any agent or build pod; brokers hold narrow roles; build tokens cover one step of one build | RBAC excludes policy objects; cluster-read hides familiar's own namespaces |
| T4 | Disable or change its own guardrails | No write path to `familiar-*` namespaces, RBAC or network policies | Guardrails live in this repository, which only the owner can merge to |
| T5 | Persist an injection through memory | A memory-auditor per agent commits every memory change to a repo the agent can't reach; writes need the owner's approval in chat | A restore procedure |
| T6 | Runaway spend or loops | Per-request, hourly and daily budgets in model-gate; a turn cap in Hermes | The workspace's monthly spend limit |
| T7 | Starve the node | ResourceQuota, LimitRange; familiar's services at the lowest priority, builds never preempting | The off-cluster dead-man's switch |
| T8 | Supply-chain compromise | Images pinned by digest; brokers use only the Go standard library; skills vendored | Egress deny limits any callback |
| T9 | Untrusted input steers actions | Tool results are marked as data; the reader has no tools; the builder's instructions are the owner-merged doc and the owner's own comments only (D46) | Matrix accepts only the owner; decisions that would silence a finding live where no agent can write |
| T10 | An agent hides what it did | Brokers log every call independently of the agent; log-keeper keeps the lines | Falco, later |
| T11 | Code the builder writes or runs escapes the sandbox or the build | Kata VMs; no internet in the build step; modules only from `go.sum`; no secret in the pod; a token for one branch on a fork | Secret scans before the push and in verify; denied paths (CI config, `go.mod`, the specs); CI only after the owner's `ci-approved` |
| T12 | Private material is published | Nothing an agent writes is public until the owner acts: merging a PR, or clicking Open PR on the drafts page | The drafts page lists the private repositories read through repo-read and asks for confirmation; Open PR refuses private repositories for now |
| T13 | One agent reaches another's data or powers | Each agent has its own model-gate port, key and budget, tool servers, memory and network policy; servers admit only their own agent (repo-read: the designer only) | Guardrail alerts are hidden from GIDEON's tools; memory is audited per agent |
| T14 | A publishing step is driven by someone else's text | The owner's labels and clicks start every build and publication; the dispatcher reads only the owner's comments | Owner-only Matrix; an anti-forgery token and origin check on Open PR |

The full table, with the reasoning behind each choice, is §3 of the
[design document](../DESIGN.md).

## Choices worth explaining

**A purpose-built gateway instead of an off-the-shelf one.** model-gate holds
the most valuable credential in the system. It's a few hundred lines of Go with
no third-party dependencies, which is easy to audit; a popular LLM gateway's
release pipeline was compromised twice in 2026.

**What the gateway refuses.** Anthropic's server-side tools (web search, web
fetch, code execution, the MCP connector) make *Anthropic* reach the network on
the caller's behalf, which would walk straight past the cluster's egress
policy. So model-gate allows only custom tools unless a role opts in, and the
list is an allowlist: a server-side tool Anthropic adds later is refused until
someone decides it's safe. Image and document blocks must carry their data
inline: a `url` source would have the API fetch an address of the agent's
choosing, with whatever it put in the query string. `anthropic-beta` headers are allowlisted per role for
the same reason. Request bodies with duplicate or case-variant keys are
rejected, because the gate's JSON parser and the API's could read them
differently, and the gate would then check one request and forward another.

**Broker-side logging.** The agent's own transcript is not evidence. Every model
call is logged by model-gate and every tool call by the tool server, with
arguments, outcome and size, whatever the agent reports.

**Detection where prevention isn't possible.** Hermes has to write its memory,
so memory poisoning can't be prevented outright. memory-auditor makes it
visible instead: a change to scheduled jobs, config or unexpected files is a
warning that reaches the owner; a memory change is reviewed weekly.

**Redaction at the source.** Tool servers strip API keys, tokens, private keys,
credentials in URLs, email addresses and IP addresses from every string they
return, and remove invisible Unicode that could hide instructions.

**The agent can't see its own guardrails.** cluster-read hides the `familiar-*`
namespaces, and alerts about familiar's own components are hidden from
GIDEON's `firing_alerts`, so it can't inspect model-gate, the brokers or the
auditors. Access would be read-only anyway; this removes the reconnaissance.

**A human click is the release.** Writing is separated from publishing.
GIDEON writes PRs, the builder writes a branch, design sessions write drafts; only the
owner merges, approves a build, runs CI on it, or clicks Open PR. Where an
agent's output could leak private material, the owner sees what it read before
deciding (D49). That replaces trying to track, inside the agent, which
conversation saw what, which Hermes doesn't allow.

**Agent text is never markup.** The drafts page shows agent-written documents
on the owner's own domain, so it renders a Markdown subset by building
elements and escaping every piece of text, under a Content Security Policy with
no inline script.

**Decisions the agent can't make.** The owner can accept a vulnerability
finding, or record that an app has its own sign-in, so the daily report stops
repeating a decided question. Those decisions live in a ConfigMap outside
familiar that only the owner writes; vuln-read reads it, the agent can't touch
it. An agent that reads attacker-influenced text all day must never be able to
mark a finding as fine. Nothing is applied silently either: an acceptance
expires, lapses when the image changes, and one that matches nothing is
reported.

**Alertmanager stays out of reach.** Its API is unauthenticated and can create
silences, which would let an agent hide alerts. No familiar component may
connect to it, and Prometheus runs with its admin API off.

## What this doesn't cover

- A compromised node or cluster admin: the owner's credentials are out of scope.
- The model provider itself.
- Everything the agents say. They produce text, drafts and pull requests for the
  owner, who decides what to act on.
- The correctness of what the builder writes: verify and CI check it, and the
  owner reviews it like any outside contribution.
