# ADR-0015: Sandbox lifecycle: provisioner-made Kata pods, not Agent Sandbox (closes E-04)

- Status: accepted (owner, 2026-12-14; OD-18)
- Settles / affects: design §7.2, E-04, D-12, M3.2; ADR-0005 (durable execution), ADR-0014 (builds)

## Context

E-04 asked whether v3 should run its sandboxes as Kata Jobs (the v2 baseline) or adopt Kubernetes Agent
Sandbox (kubernetes-sigs/agent-sandbox, v1.0.14 as of 2026-12-10). The criteria: template enforcement,
isolation, cancellation and revocation, workspace restore, quota and cleanup, startup and peak overhead.

E-04 was deferred to M3.2 ("complete if needed"). M1 to M3 then built and ran a third option: **bare pods made by
the control plane's provisioner**, neither Jobs nor Agent Sandbox. Three pod shapes run this way: reasoning
worker, builder, and verifier.

## Decision

Keep the provisioner's Kata pods. Don't install Agent Sandbox. Keep Jobs only for the short deterministic tasks
that already use them (the inventory collector).

## Evidence, by E-04 criterion (from M1.2 to M3 in the cluster)

- **Template enforcement:**
  - The control plane is the only creator: its Role can create pods and token Secrets in the workers namespace
    and nothing else.
  - A ValidatingAdmissionPolicy, which the control plane can't change, pins the three shapes: image repository
    by digest, runtime class, service account without a token, labels, volumes, memory caps, and the token
    mounted only where allowed.
  - A server-side dry run on 2026-12-13 admitted the three real shapes and refused 8 variants.
- **Isolation:**
  - Kata (VM per pod), restricted Pod Security, read-only root, no privilege escalation.
  - Per-shape Cilium egress: reasoning workers reach the control plane, gateway, research and read brokers;
    builders reach the control plane, gateway, forge broker and go-proxy; verifiers reach the forge broker and
    go-proxy. None reaches the internet.
- **Cancellation and revocation:**
  - Tokens are bound to the execution's fence and epoch and die with it, whatever happens to the pod.
  - The reaper deletes any pod whose fence isn't live. Cancel, park, lease loss and restore recovery were all
    exercised.
  - Evicted verifiers restart without a verdict (57fcc88).
- **Workspace restore:** not needed as a sandbox feature. A reasoning worker's state lives in the control plane.
  A builder's checkpoint is its pushed branch (ADR-0014 B10): a correction round starts from it in a fresh pod.
  A paused or approval-waiting assignment holds no pod.
- **Quota and cleanup:**
  - Admission accounts for heavy work, builds at their own size (538b353), with the owner's rule above the
    request guard (123ab64).
  - Pods carry `activeDeadlineSeconds`; emptyDirs are bounded; secrets are deleted with their pod.
- **Startup and peak:**
  - A builder or verifier pod runs about 10 to 15 s after admission; there are no warm pools (design: none
    initially).
  - Measured peaks: builder about 1.0 to 1.1 GiB, verifier 0.8 to 1.3 GiB on stormkeep; reasoning worker
    73 MiB in the guest.

## Why not Agent Sandbox

- It would add an operator with cluster-wide CRDs and its own privileges, and its controller's memory, on a single
  node that is short of memory requests.
- Its distinctive features don't fit v3:
  - SandboxWarmPool: the design says no warm pools until measured.
  - Stable workspaces across pauses: v3 checkpoints to branches and the control plane, and holds no pod while
    waiting.
  - SandboxClaim templates: v3's templates are the provisioner's code plus the admission policy, which the
    owner reviews.
- v3 would still need its own fencing, tokens, reaping and admission on top, so the gain is small.

## Revisit when

- Long-lived interactive sandboxes are needed: workspaces that must survive many turns without a checkpoint.
- A second node or a managed cluster changes the cost side.
- Startup latency starts to matter: warm pools, once measured.
- Agent Sandbox's templates can carry v3's fence, token and admission model without duplicating it.

## Consequences

The provisioner and the admission policy stay v3's sandbox layer, and they change together.
