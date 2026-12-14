# Proposal: one front door, sessions per phase

> **Status:** adopted 2026-12-07 as [DESIGN §9.6](../DESIGN.md) and decisions D54–D67 (P1 = D54 … P14 = D67). Brainstormed 2026-12-06 by the owner and Claude Code; updated on adoption with spike S4's results (D52, [report](../spikes/engine-hands-on.md)) and the GitOps decision (D53).
> **Milestone 0 is done:** the engine is Goose, and Argo CD runs every app.

## 1. Why

familiar's agents are well contained, and the containment isn't what slows the work down. Model-gate, the brokers, Kata, deny-by-default egress and keeping credentials out of agent pods cost almost nothing day to day.

The friction is the walls *between* the stages of the work. A problem goes through research, options, design, code, deploy and evaluation, and each step has its own agent, DM and memory, or no agent at all:

| Stage | Today, once CALEB is built | What the owner carries by hand |
|---|---|---|
| Research | CALEB, its own DM | The project's context, cleaned of private details; site approvals |
| Design | JETHRO, its own DM | CALEB's findings (D50 allows no hand-off); cluster facts from GIDEON's DM |
| Build | dispatcher and builder | Merge, issue, `Design:` line, `build-approved`, `ci-approved`, `build-fix` |
| Deploy | nobody | Manifests, auth rules, ingress; applying them as patches (D36) |
| Evaluate | nobody | Checking by hand; GIDEON sees pod health, not whether the feature works |

That's 15–20 manual steps across three DMs, two forges, two web pages and a laptop session. The last two stages end up back on the laptop, which is what G1 set out to replace.

The causes are three early decisions:
- **Walls per agent, drawn by stage (D33).** The trifecta rule only forces a split where private data, untrusted input and an outward channel would meet. Stages don't all have different trust levels.
- **Hand-offs are either a schema or the owner retyping.** There's no step where the owner endorses a document so it becomes trusted input for the next stage.
- **The live cluster is the source of truth.** Merging doesn't deploy anything, so deploy can't be automated.

## 2. What the owner wants (2026-12-06)

1. To work with familiar as with Claude Code or Codex: one chat interface, and a new session for each new phase.
2. Gates: criteria met, automatically or by the owner, before moving from one phase to the next.
3. Iterative loops that can reopen earlier decisions when evaluation or new requirements call for it. Refactors are fine.
4. Automation wherever it's safe.
5. GitOps with ArgoCD. Deployment code stays out of public repositories.
6. Model-agnostic throughout. A local model may come later.

The small-business assistant (G6) waits until a version of this has been validated well by the owner (P14). Its test still shapes the design now: security has to live in the plumbing and in actions the user takes anyway, not in extra clicks.

## 3. The shape

```
clients:          web UI (laptop, phone; Authelia)      terminal client
                        └──────────────────┬──────────────────┘
control plane:                     session service
                    projects · sessions · profiles · gates · transcripts
                    what's shown to the owner vs. what's in a session's context
                                           │ creates pods from fixed templates
runtime:            session pod (Kata, one per session, the profile's network policy)
                      supervisor (ours, Go) ── ACP ── engine (chosen by S4)
                                           │
                    model-gate (role per profile) · tool brokers · work-repo broker
```

### 3.1 Front door (P1)

Our own front door, called F3 in the brainstorm. It's a web UI behind Authelia that works on a phone, and a terminal client with the same abilities. Both are windows onto sessions that live in the cluster, so closing a client never ends a session.

Matrix is a weak front door here:
- it splits long output across messages;
- it needs escaping for Hermes commands;
- **the room is the context.** Whatever a bot can see, its model reads. That's why ARGUS is a separate bot in a separate room.

In a front door of our own, what the owner sees and what a session reads are separate. ARGUS's digest, alerts and untrusted reports can be panels no session ever loads.

Requirements:
1. Session continuity: start in the terminal, continue on the phone mid-stream.
2. Long documents, plans and diffs render as documents. Nothing is split or needs escaping.
3. Gates are buttons that work from a phone and show exactly what crosses the gate.
4. Notifications through a self-hosted push service (P2). Matrix only if it turns out to be the better doorbell.
5. The terminal client can do everything the web can, and the reverse.
6. Panels the owner sees and no session reads.
7. Starting a session is cheap: pick a project, item and phase, and the session opens with the right context.
8. Two-factor auth on the web. The terminal client signs in through Authelia too, not with a weaker side door.
9. Few dependencies. It holds every conversation, so T8 applies as it does to model-gate.
10. The current Matrix path stays alive until this has passed its gates.

### 3.2 Engine behind ACP (P3)

The agent loop is a replaceable part. The session service speaks the Agent Client Protocol (ACP) to a small **supervisor** of ours in each session pod. The supervisor:
- runs the engine as a subprocess;
- is the only endpoint the session service talks to, with auth;
- writes an event log to the data volume, so clients can reattach and replay;
- reloads the session after a pod restart;
- turns the engine's permission requests into our approval gates, denying on timeout.

The engine is **Goose**, with OpenCode 2 as the fallback (D52, [hands-on report](../spikes/engine-hands-on.md)). Both ran behind the same supervisor with no engine-specific code, which is what ACP was meant to prove. S4 also showed what the supervisor must own:
- **Crash recovery.** After a restart, Goose resumes an interrupted turn on its own, and the model re-ran a non-idempotent command. The supervisor loads a session only when its own log shows the last turn ended; otherwise it starts a new turn that says what was cut off.
- **Approvals.** Neither engine times out a pending approval, so the supervisor denies on timeout. It strips `allow_always` from every request, because Goose's grants the whole tool for every session; standing grants live only in our config.
- **Hygiene.** Goose writes full model request logs to the volume; the supervisor prunes them or switches them off.
- **Reachability.** `kubectl port-forward` can't reach a Kata pod, so the session service talks to session pods over the pod network, through a Cilium ingress rule, with health on a separate port.

In S4, a session pod (Goose, the supervisor and Kata's overhead) cost roughly half a resident Hermes.

All model traffic still goes through model-gate. Subscriptions don't change this ([findings](../spikes/subscriptions.md)): model-gate keeps using API keys, so no subscription token ever sits in a pod.

Idle sessions can be stopped freely. The session service holds a message until the pod is ready, which removes what made S3 fail (D51).

### 3.3 Session profiles (P4–P7)

A profile is everything a session may be, fixed at the start:

| Part | Enforced by |
|---|---|
| What it reads from the work item | the session service loads only those paths into context |
| What it writes | the work-repo broker's path allowlist, on the session's own branch |
| Tools | which tool servers the pod's network policy lets it reach |
| Egress | the pod's Cilium policy, one fixed template per profile |
| Model and budget | a model-gate role per profile, not per agent |
| Approvals | the supervisor's approval rules, through ACP |
| Exit gate | what must pass before the session's output counts |

| Profile | Reads | Tools and egress | Writes | Exit gate |
|---|---|---|---|---|
| **plan** | item, decisions, handoffs, promoted | work repo only | item.md, brief.md, proposed decisions | The owner merges |
| **research** | **brief.md only**, plus research/ | web-search, web-read (approved sites) | research/ | The owner promotes excerpts to promoted/ |
| **design** | item, brief, promoted, decisions, handoffs, site profile | repo-read for the project's repos; doc pages by per-URL approval | design/: the public doc and a private deploy note | denylist check on the public half, the owner merges, public PR to the project repo |
| **design-public** (public projects) | as design, minus the private deploy note | as design, plus web-search and web-read | design/ (public half) | as design |
| **build** | the public design doc at a pinned commit, plus feedback on revisions | today's builder (§9.1a), unchanged | a branch | verify, secret scan, diff check, the owner reviews |
| **deploy** | the deploy note, the app's deploy repo, live state | deploy-repo broker (PRs only; refuses SealedSecrets, as D53's forge broker does), cluster-read, Argo status. No internet, no Argo token, no prune | PR to the deploy repo | The owner merges (P9); Argo syncs |
| **evaluate** | eval/, the deploy note, failing results | cluster-read, metrics-query, cert-probe, Argo status, HTTP probe of the app's own ingress | eval/results; reopen a phase; open an item | the checks pass, or a reopen |
| **watch** (scheduled) | its findings history | today's GIDEON tools | findings; new items in the app's upkeep project | none: it opens items, it doesn't act |

Rules for every profile:
- **A session never gains a capability after it starts (P4).** To do something else, it writes a handoff and the owner starts a new session with the next profile. A session that has read untrusted text is never handed a new tool or channel.
- **The owner picks the phase at the start (P5).** There's no default. Each phase needs its inputs first: research needs a brief.md, design at least an item.md.
- **Merging to main is the owner's endorsement.** Everything a session writes is unreviewed until a gate merges it. research/ stays untrusted even after merging; only excerpts the owner promotes cross over.
- **Budgets per profile.** A long design session can't use up evaluate's or watch's budget. Each profile names a model-gate role, and the role maps to a provider and model.
- **design-public (P6)** is for public projects. It combines research and design in one session, which removes the biggest hand-off for most projects. Anything typed in it may leave in a search query, the same rule as CALEB's.

**Trifecta per profile:**
- **research:** untrusted input and a way out, but nothing private. brief.md is written to be shareable.
- **design:** private data and untrusted input (repo content). Its only ways out are per-URL approvals, where the owner sees the exact URL, and the gate on the public doc.
- **design-public:** untrusted input and a way out. The private deploy note is excluded and the site profile is one the owner approved as publishable.
- **build:** unchanged from §9.1a.
- **deploy and evaluate:** private data, but no internet. Their outputs are private PRs and private notes.

### 3.4 Projects and work items in git (P8)

A **project** is a unit of work, not a repository. A migration of every ingress to Gateway API touches nearly every repo. A library bump for a vulnerability touches one or two.

- **One private repo per project**, created from a template when the owner starts a project in the front door. They live in one Gitea org. Finished projects are archived, not deleted.
- **A project registry** lists each project's repos (public code, private `local/`, deploy repo, Argo application), whether the project is public or private, and each deploy repo's auto-merge setting.
- **Small fixes go into a standing upkeep project per app,** like a yearly maintenance epic, not a new repo each.

```
work/<project>/   (D68: Gitea org `work`; was <project>-work)
  items/<date>-<slug>/
    item.md        status, phase, links; owner-written
    brief.md       the question, written to be shareable: all research ever sees
    decisions.md   this item's decisions: number, date, who, what it supersedes
    research/      untrusted: reports and sources
    promoted/      excerpts the owner promoted: trusted input
    design/        drafts; the public doc goes to the project repo's docs/designs/,
                   the private deploy note goes to the deploy repo
    eval/          checks.yaml and results/
    handoffs/      one note per finished session: done, next, open questions
```

- **A gate is a merge.** Each session works on `session/<id>`. Automated checks are required status checks; the owner's approval is the merge, one tap in the front door.
- **Promote** is a commit by the session service's own Gitea identity, recording the owner's Authelia sign-in, as drafts' Open PR does today.
- **Transcripts stay out of git.** The session service keeps them; the handoff notes are what carries across sessions.
- **Gitea issues are a view only.** The broker controls files by path; issues it can't.
- **Design docs stay public** in the project repos, where the builder reads them at a pinned commit. Anything private goes in the deploy note, so the public-doc gate runs the denylist check (`scripts/check-private.sh`) before the owner reviews.

### 3.5 Deploy through GitOps (P9, D53)

D53 decided the GitOps side:
- **One private `<app>-deploy` repository per app** on the site's Gitea, beside the code repository. A project's registry entry lists them.
- **Two organizations set trust.** In `apps` the bot may open PRs but never merge, and Argo syncs automatically with self-heal. `platform` has no bot access, and Argo syncs only when the owner presses sync.
- **Nothing is pruned by automation.** An object removed from git shows as OutOfSync until the owner syncs with prune.
- **Sealed Secrets.** A sealed value can't be reviewed, so bot PRs that touch a SealedSecret are refused. Secrets in a deploy repo stay the owner's job.
- **Outside Argo:** Argo itself, the platform layers (storage, networking, runtime, forge, monitoring) and familiar (T4). `argocd` and `sealed-secrets` join the namespaces no familiar component may change.
- **Image bumps** are bot PRs to the app's deploy repository, merged by the owner.

What this proposal adds:
- **Every merge is the owner's for now (P9, as adopted).** Auto-merge after the gates stays a per-repository setting, all off. If manual merging becomes friction, the option is a third organization, `apps-auto`, where a separate merge identity, held by a deterministic gate service and never by an agent's broker, merges once required checks pass. The PR bot still never merges, and pruning stays the owner's. It's a two-way door.
- **The project registry never feeds Argo.** Registering an app is the owner's edit to an ApplicationSet (D53's fences); the registry only points at Argo applications.

### 3.6 Evaluate (P10–P12)

- **Checks are code (P10).** They live in the private `eval/checks.yaml`, because they name real hosts and queries. The public design doc keeps the criteria in prose. A deterministic **eval-runner** runs them, the feed-reader pattern. The model only explains failures and proposes what to reopen.
- **Who writes them (P11):** the design session drafts them, and the owner approves them at the design gate. The deploy session may tighten them, never loosen them without the owner's merge.
- **Check types:** `argo_healthy`, `http` (status, body, latency), `promql` (threshold), `cert_valid`, and `job` as the escape hatch: a test container run under Kata.
- **When:** right after sync, after 1 hour and after 24 hours, then daily as regression. A regression failure opens an item in the app's upkeep project, which gives the watch something GIDEON lacks today: knowing an app *works*, not just that it's running.
- **On failure:** an evaluate session proposes which phase to reopen, build or design, and the owner chooses. On auto-merge repos a revert PR is **proposed**, not merged automatically (P12). Repos can move to automatic reverts one at a time as they earn it.

A synthetic example:

```yaml
checks:
  - id: synced
    argo_healthy: { app: example-app }
  - id: history-page
    http: { url: https://example-app.example/history, status: 200, body_contains: "History", max_ms: 1000 }
  - id: no-crashloops
    promql: { query: 'increase(kube_pod_container_status_restarts_total{namespace="example-app"}[30m])', max: 0 }
  - id: cert
    cert_valid: { host: example-app.example, min_days: 14 }
schedule:
  after_sync: [now, 1h, 24h]
  regression: daily
```

### 3.7 What stays, what goes

**Stays:**
- model-gate, gaining an OpenAI-compatible adapter and per-provider blocking of server-side tools;
- every broker and tool server;
- Kata, the network policies, memory-auditor's role;
- the builder's pipeline (§9.1a);
- the feed-reader;
- the dead-man's switch, and Alertmanager as the primary alert path (D5).

**Changes:**
- JETHRO, CALEB and ARGUS stop being separate identities. Their roles become session profiles and panels under one front door.
- GIDEON's watch becomes scheduled watch sessions.
- Hermes stays only until the watch moves.
- drafts folds into the front door's document view.
- Matrix shrinks to a doorbell, or retires.

## 4. Migration (P13)

Every milestone is a usable slice with its own gate. Nothing live is switched off before its replacement has passed. The pilot project is one of the owner's apps, plus that app's upkeep project.

| # | Milestone | Builds | Gate |
|---|---|---|---|
| 0 | Foundations *(done)* | S4: engine decision. GitOps: ArgoCD installed, apps as the source of truth | Engine chosen (D52). One app syncing from git (D53) |
| 1 | Thinnest slice *(passed)* | First: test Goose with our HTTP MCP servers and per-MCP-tool approval rules (S4 didn't). Then project template and registry, work-repo broker, supervisor, a minimal session service, the **web client first**, the **plan** profile | A plan session started on the laptop, continued on the phone, handoff written, gate merged |
| 2 | Design | design and design-public profiles, per-URL doc approval, the denylist gate, documents in the front door | A design goes plan → design → public doc PR → today's builder builds it. JETHRO retired |
| 3 | Research | web-search and web-read (CALEB's plan, §9.5a), the research profile, Promote, web added to design-public | The Cilium routing question: research → promote → design |
| 4 | The loop closes | deploy profile and broker (D53's rules), eval-runner, evaluate profile | One app through the whole loop, including a deliberately failing check that reopens a phase |
| 5 | The watch moves | scheduled watch sessions, ARGUS's digest as a panel, push notifications, Matrix retired or a doorbell | A week of watch with nothing missed compared with today's GIDEON |
| 6 | Model-agnostic proven | model-gate's OpenAI-compatible adapter, per-provider server-tool blocking, one profile on a second provider (the old S2), builder engine swap if S4 favours it | One profile runs a week on a second provider |

Milestone 6 can move earlier: nothing before it needs another provider, since Goose speaks Anthropic's format to model-gate. Claude Code stays the builder until the supervisor exists; a Goose builder cost about 25% more per build in S4, in exchange for being provider-neutral.

## 5. Decisions (owner, 2026-12-06)

| # | Decision (P1–P14 became D54–D67) |
|---|---|
| P1 | Our own front door (F3): web and terminal clients on the same sessions. Not Matrix, and not Claude Code's remote features, which tie the engine to one provider |
| P2 | Notifications through a self-hosted push service; Matrix only if it proves the better doorbell |
| P3 | The engine is model-agnostic and replaceable behind ACP, with our supervisor in each pod; S4 picks it. Subscriptions don't change the choice. CALEB's build is paused (§9.5a) |
| P4 | A session's profile is fixed for its life; changing phase means a handoff and a new session |
| P5 | The owner picks the phase when a session starts; no default |
| P6 | design-public: research and design in one session, for public projects |
| P7 | Budgets per profile, each through its own model-gate role |
| P8 | One private repo per project (a project may span many repos), a project registry, automated creation, archive when done, a standing upkeep project per app |
| P9 | GitOps with Argo CD (D53); auto-merge after the gates is a per-repo setting, all off for now (2026-12-07); `apps-auto` is the later option |
| P10 | Acceptance checks are code, run by a deterministic eval-runner; the model only interprets |
| P11 | Design drafts the checks and the owner approves them; deploy may tighten, never loosen without the owner |
| P12 | On auto-merge repos, reverts start as proposals, never automatic |
| P13 | Migration order as in §4: web client first, one of the owner's apps as the pilot, design before research |
| P14 | The small-business assistant waits until this is validated well by the owner |

**Superseded or changed when this is adopted:**
- D33: one agent per capability becomes one front door with session profiles.
- D2: Hermes for every agent; it stays until milestone 5.
- D40: ARGUS's separate bot and room become a panel.
- D48 and D50: JETHRO's and CALEB's identities.
- D49: drafts folds into the front door.
- D36: apply-as-patches, for apps.

## 6. Open

- Goose with our HTTP MCP servers and per-MCP-tool approval rules (milestone 1's first task).
- The session service's transcript store: where, how long it's kept, and how it's audited (T3, T10).
- The terminal client's sign-in through Authelia.
- The site profile: what cluster facts a design session may see, and how the owner approves a version as publishable.
- How the per-profile pod templates and network policies are kept out of reach of the session service, as the dispatcher's Job templates are today.
- Resources: how many sessions can run at once on a small cluster, and whether builds still fit.
