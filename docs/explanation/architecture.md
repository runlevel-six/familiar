# Architecture

*Explanation: how familiar is put together, and why each piece is where it is. The normative design is
[docs/v3/design.md](../v3/design.md); the decisions behind it are the [ADRs](../v3/decisions/).*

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
        forge[Forge: push, propose, merge]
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
    deploy --> argo[(Argo CD)]
    alerts[Alertmanager] --> sched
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
    B->>C: candidate = commit X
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
owner again. See [ADR-0016](../v3/decisions/0016-deployment-effects.md) and the
[M4.5 verification](../v3/m4.5-verification.md).

## Where things run

| Namespace | What |
|---|---|
| `familiar-v3` | The control plane |
| `familiar-v3-workers` | Sandboxes (Kata), created and reaped by the control plane |
| `familiar-v3-gate` | The model gateway |
| `familiar-v3-research` | Web search and read brokers |
| `familiar-v3-ops` | Cluster, metrics, vulnerability and Ceph read brokers; the inventory collector |
| `familiar-v3-forge` | Forge push, propose and deploy roles; the Go module proxy |

Generic manifests are in [`deploy/v3/`](../../deploy/v3/); each site's overlay pins images and holds its sealed
secrets, outside this repository.
