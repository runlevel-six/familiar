# Architecture

*Explanation: how familiar is put together, and why each piece is where it is. The normative design is
[docs/design.md](../design.md); the decisions behind it are the [ADRs](../decisions/).*

familiar's premise is that the agent may turn against you, through a prompt injection, a poisoned web page or plain
error. So nothing the model writes is trusted to enforce anything. Every control sits outside the model, in code and
configuration the model can't change. The diagrams below show where.

## The pieces

```mermaid
flowchart LR
    owner([Owner]) -- SSO --> door

    subgraph cp [Control plane]
        door[Front door and owner API]
        decide[Policy engine]
        sched[Assignments, admission, scheduler]
        db[(SQLite: assignments, history,<br/>knowledge, builds, deployments, audit)]
        door --- sched --- db
        decide --- db
    end

    subgraph sandboxes [Kata VMs, one pod per execution]
        worker[Reasoning worker]
        builder[Builder]
        verifier[Verifier: no credential]
    end

    subgraph brokers [Brokers: each holds one credential]
        gate[Model gateway]
        research[Research: search, read]
        reads[Cluster, metrics,<br/>vulnerability, Ceph reads]
        forge[Forge: push, propose, merge,<br/>pull request and CI status, release tags]
        repos[Repository reads]
        deploy[Deploy: Argo CD sync, rollback]
        goproxy[Go module proxy]
    end

    sched -- starts and reaps --> sandboxes
    sandboxes -- "execution tokens (verifier: fetch only)" --> brokers
    brokers -- "may this execution do X to Y?" --> decide
    sched -- "verified PRs, approved deployments" --> brokers

    gate --> llm[(Model provider)]
    research --> web[(Public web)]
    reads --> k8s[(Cluster APIs)]
    forge --> git[(GitHub, Gitea)]
    repos --> git
    deploy --> argo[(Argo CD)]
    alerts[Alertmanager] --> sched
    door -- "content-free notices" --> pushsvc[(Phone push services)]
```

- **The control plane** is the only component that decides. It holds the owner's policy, the durable state of all
  work, and the audit trail. Its owner API is reachable only through the single sign-on ingress. Workers and brokers
  each reach their own listener.
- **Sandboxes** run model-driven code: conversations, investigations, code changes. Each is a Kata VM with a pinned
  image, no Kubernetes token, a short-lived token bound to one execution, and network egress only to its brokers. An
  admission policy the control plane can't change fixes the only pod shapes allowed.
- **Brokers** hold the credentials. Each holds exactly one and asks the control plane about every call. Each also
  enforces its own narrow rules: the forge pushes only to a build's own branch; the deploy role never prunes and
  touches only the applications listed for it.
- **Phone notifications** go straight from the control plane to the phone vendors' push services, and carry no
  content. The phone wakes, signs in, and asks the control plane what to show, which answers with counts only.

## One call, one decision

Every action a worker takes goes through the same path. The worker never sees a credential, and a refusal is an
ordinary answer it must work with.

```mermaid
sequenceDiagram
    participant W as Worker (sandbox)
    participant B as Broker
    participant C as Control plane
    participant X as External system
    W->>B: request + execution token
    B->>C: may execution 47 do model.invoke on model:opus?
    Note over C: token valid and unexpired?<br/>assignment scope, template, grant,<br/>data class, budget, admission
    alt allowed
        C-->>B: allow (with limits, e.g. spend reservation)
        B->>X: call with the broker's credential
        X-->>B: result
        B-->>W: result (as untrusted data)
    else refused
        C-->>B: deny + reason
        B-->>W: refused: reason
    end
    C->>C: audit the decision
```

## Information classes

Each assignment has a data class that only ever rises as private material enters it. Destinations have a maximum
class. Private work can't search the web directly: it writes a brief, and the owner releases it or not.

```mermaid
flowchart LR
    priv[Private conversation<br/>site details allowed] -- writes a brief --> owner{Owner reads<br/>the exact text}
    owner -- release --> helper[Public research helper<br/>sees only the brief]
    owner -- reject --> priv
    helper -- search, read --> web[(Public web)]
    helper -- findings only --> priv
    priv -. "never directly" .-x web
```

## A build: from objective to pull request

The owner sets the objective, checkable success criteria, and the commands that verify them. Or GIDEON proposes a
build and the owner approves or edits it. The builder never judges its own work.

```mermaid
sequenceDiagram
    actor O as Owner
    participant C as Control plane
    participant B as Builder (sandbox)
    participant F as Forge broker
    participant V as Verifier (sandbox, no credential)
    O->>C: objective, criteria, verify commands
    C->>B: start (token for this build only)
    B->>F: fetch repo, push branch familiar/<build>
    B->>B: a second reader reviews the change<br/>(serious findings fixed, once)
    B->>C: candidate = commit X, and the review
    C->>V: start (fetch-only token for commit X)
    V->>F: fetch exactly commit X
    V->>V: run the owner's commands
    V-->>C: exit code (from the kubelet, not the model)
    alt passed
        C->>F: open pull request at commit X
        F-->>O: PR to review and merge
    else failed
        C->>B: failure as untrusted evidence (bounded retries)
    end
```

The review ([ADR-0027](../decisions/0027-review-before-merge.md)) is a separate agent with read-only access to the
commit and none of the builder's conversation. It runs in the builder's sandbox and decides nothing: the verdict is the
verifier's, and the judgement of the change is the owner's. The owner sees its findings beside the verdict. A pull
request, which may be public, says only how many there were.

## A conversation's thread

Code changes start in a conversation and stay attached to it ([ADR-0021](../decisions/0021-change-threads.md)). The
builds GIDEON proposed there, follow-ups on their pull requests and retries form the conversation's thread. A
watcher follows each pull request through the forge broker (open, checks, merged) and, for an app deployed by
merging, the Argo CD rollout after the merge. It reads, never merges or syncs. GIDEON proposes the next step in the
thread: changes to an open pull request, an action only the owner can take (written out exactly), or a release tag
on a merged commit. Each waits for the owner.

```mermaid
flowchart LR
    conv[Conversation] -- proposes --> b1[Build]
    b1 -- verified --> pr[Pull request]
    pr -- "watched: checks, merge" --> conv
    conv -- "proposes changes" --> b2[Follow-up build,<br/>same branch]
    b2 --> pr
    pr -- owner merges --> merged[Merged]
    merged -- "watched: Argo CD rollout" --> conv
    conv -- "proposes a tag" --> tag[Release tag]
```

## Waiting instead of failing

A build has two clocks ([ADR-0022](../decisions/0022-park-dont-fail.md)): its work time, counted only while it holds
compute (9 hours by default; the owner can raise it), and the lifetime of the owner's last approval or message (30
days); when that lapses, waiting work is closed as expired, and retrying it is a fresh approval. When Familiar itself
is at fault (a sandbox that won't start, a lost run, an API error), the owner's work retries a few times, then
waits for the owner with a reason that says the problem is Familiar's, not the work's. A run that saved progress
continues from it, and a resume note records where the work stopped. Running out of work time or budget also
waits for the owner rather than failing. So does scheduled work that reaches a spending limit, up to three days and
never past half its period; an alert check keeps its own short deadline.

## What a model call costs, and where it runs

The gateway holds an estimate of each call against the assignment's limit before it sends it, and replaces that with
the real cost. An agent's next call mostly repeats its last one, which the provider bills at a small fraction of the
price while its cache is warm, so the gate holds the repeated part at that price. The month's budget on Home informs;
the limits stop spending.

A site can also let only public work be processed outside the US
([ADR-0028](../decisions/0028-where-and-how-hard-models-run.md)). The control plane says whether the work is public, and the
gateway writes the location into the request over whatever the worker sent.

## What the owner sees

The front door is built around what needs the owner ([ADR-0023](../decisions/0023-front-door-what-needs-you.md)).
Home lists every decision waiting under **Needs you**, then work running, waiting and conversations where it's the
owner's turn, and marks what changed since the owner's last visit. A change is one card, however many builds it
took.

A conversation reads only its own project. When the owner refers to another project's work, GIDEON asks to see it
([ADR-0025](../decisions/0025-cross-project-access.md)); the card is written by the control plane from the policy,
saying what approving would let that one conversation read and what it still couldn't.

## The site map

The inventory collector reads the cluster's lists every six hours, including its network policies
([ADR-0024](../decisions/0024-site-map.md)). The control plane turns those policies into "may reach" relations:
what a policy allows, not traffic seen. From them it draws the site map (one box per namespace, an arrow where a
policy lets one reach another, and a map of each namespace), gives every thing a page that links back to the
Familiar project and builds behind it, and works out what a deployment touches for its approval card. That last
part comes from the records, never from GIDEON's description of its change. GIDEON reads the same relations to
say what a change would touch.

## A deployment: exact effect, watched, reversible

For a repository the owner made deployable, a verified PR becomes a deployment the owner approves by its exact
fingerprint: the PR, base and head commits, diff, application and observation window. Anything that moves since
approval voids it.

```mermaid
stateDiagram-v2
    [*] --> proposed: verified PR
    proposed --> approved: owner approves the fingerprint
    proposed --> expired: 24 h
    approved --> failed: precondition fails<br/>(head moved, base moved, app unhealthy)
    approved --> merging: preconditions hold
    merging --> syncing: merged at exactly the approved head
    syncing --> observing: Argo synced to exactly the merge
    observing --> succeeded: healthy for the window
    observing --> rolling_back: degraded or not converging
    rolling_back --> rolled_back: healthy at the previous revision<br/>(repo suspended, revert build opened)
    rolling_back --> failed: not recovered<br/>(every deployment suspended)
    succeeded --> [*]
    rolled_back --> [*]
    failed --> [*]
```

A suspension holds until the owner resumes. Under standing authority (A3), which only the owner grants per
repository in the policy, a deployment starts approved, with every other safeguard; a suspended repository needs the
owner again. See [ADR-0016](../decisions/0016-deployment-effects.md) and the
[M4.5 verification](../records/m4.5-verification.md).

## Where things run

| Namespace | What |
|---|---|
| `familiar-v3` | The control plane |
| `familiar-v3-workers` | Sandboxes (Kata), created and reaped by the control plane |
| `familiar-v3-gate` | The model gateway |
| `familiar-v3-research` | Web search and read brokers |
| `familiar-v3-ops` | Cluster, metrics, vulnerability and Ceph read brokers; the inventory collector; log-keeper, which keeps every audit line for 400 days |
| `familiar-v3-forge` | Forge push, propose and deploy roles; repository reads; the Go module proxy |

Generic manifests are in [`deploy/base/`](../../deploy/base/); each site's overlay pins images and holds its sealed
secrets, outside this repository.
