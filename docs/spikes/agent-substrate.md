# S1: Agent Substrate evaluation

> **Status:** desk review done 2026-12-04, from the source at `agent-substrate/substrate@91062aca` (2026-12-04) and Google's announcement. **Decided 2026-12-04: not adopted (D41).** The idle footprint wasn't measured; the decision doesn't depend on it. Time box: 2 evenings (DESIGN §10).

## Recommendation

**Don't adopt Agent Substrate for Phase 4. Build the small dispatcher (DESIGN §9.1) on what's already running (Kata, Cilium `toFQDNs`, model-gate), and borrow one idea: credential injection at the egress proxy.**

- **It solves a different problem.** Substrate's main value is packing many mostly idle, stateful agents onto warm workers and suspending or resuming them in under 500 ms. Phase 4 runs one build at a time, as a batch Job that starts from a fresh clone and ends with a PR. Nothing is idle long enough to be worth snapshotting.
- **It's heavy for one node.** The minimum is an API server, a controller, an identity provider, a privileged node DaemonSet, an Envoy egress gateway, an ingress router, a pod-certificate controller, PostgreSQL and a GCS-style object store for snapshots. This cluster has no object store today.
- **It's GKE-shaped.** The two install targets it documents are GKE and kind. atelet mounts GKE's node paths (`/home/kubernetes/bin`, `/etc/srv/kubernetes/cri_auth_config.yaml`). Snapshot storage is a `gs://` URI, and kind gets one from an in-cluster rustfs. The maintainers say "the project is VERY young".
- **Its egress doesn't meet the install-not-publish requirement.** Rules match hostnames and ports only, with no HTTP method or path conditions. A `GET`-only registry proxy is still ours to build, exactly as DESIGN §9.2 planned. (The gateway is documented as a replaceable policy enforcement point, so that proxy could sit behind Substrate later.)

## Answers to the S1 questions

### Control-plane footprint on a single node
**Not measured.** Declared requests in `manifests/ate-install` add up to about 0.5 CPU and 1 GiB:
- atelet: 2 × 50m / 128 Mi
- atenet-egress: 200m / 512 Mi (limit 768 Mi)
- bundled PostgreSQL: 10m / 32 Mi (limit 2 CPU / 1 Gi)

The API server, controller, router, IdP and pod-certificate controller declare no requests. The object store (rustfs on kind) comes on top, and so does any warm worker pool. It would fit in this node's memory headroom (about 12.4 GiB used of 31 at Phase 0), but it's a whole stack to run for one Job at a time.

### Isolation backends: does it work with Kata?
**Yes.** Each `WorkerPool` runs one sandbox class:
- `gvisor`: `runsc`.
- `microvm`: "Kata Containers on Cloud Hypervisor", which needs `/dev/kvm`, exposed as the `ate.dev/kvm` device resource.

The `microvm` class uses the same family as the Phase 0 runtime choice (DESIGN §5.3), but not the same setup: ours is Kata on QEMU (`kata-qemu-runtime-rs`), and Substrate runs Kata on Cloud Hypervisor inside its own worker pods, not through our `kata` RuntimeClass. That would be a second Kata install. Plain containers aren't supported.

### How egress and secret injection are enforced
- **Egress:** in each sandbox, nftables sends all TCP except DNS to `atunnel`. atunnel opens an mTLS CONNECT tunnel to the egress gateway (Envoy), which applies the actor's `EgressPolicy`.
  - Rules are `http`, `https` (TLS terminated and re-originated) or `tls_passthrough`.
  - DNS is answered `NXDOMAIN` unless the name is in the policy.
  - Link-local addresses are dropped.
  - This doesn't depend on the CNI. Substrate's NetworkPolicies for its own namespace need a CNI that enforces them; Cilium does.
- **Secrets:** an `https` rule's `replaceHeaders` effect makes the gateway swap a placeholder header for a credential from a provider, such as Kubernetes Secrets (default-deny per namespace) or a minted actor JWT. The actor never holds the secret, so it can't read, snapshot or exfiltrate it.
- **Hostname and port only:** see the install-not-publish point above.

### Governance: the CNCF project vs. Agent Executor (AX)
- **In the CNCF (Sandbox):** Substrate itself (Apache-2.0), gVisor and OpenRL.
- **Outside it:** Agent Executor (`github.com/google/ax`), a separate Google repository. The README calls it a distributed agent runtime that demonstrates a harness built on Substrate.
- **Managed product:** Substrate 1.0 on GKE.

### Could it replace the Phase 4 dispatcher? Could it back agent-sandboxes v3+?
- **The dispatcher: no.** The dispatcher is the easy part: watch the forge, then create one Job. Substrate would replace Job lifecycle, which Kubernetes already does, and wouldn't remove the registry proxy or the forge broker.
- **agent-sandboxes v3+: maybe, later.** Interactive sessions that sit idle between prompts are the workload snapshot and resume is built for. The `microvm` class keeps a hardware boundary. Revisit once it has a documented non-GKE install with S3 snapshots.

### Does Hermes run on it?
**Not tried; probably not worth it.**
- Hermes is one long-lived agent holding a Matrix sync connection.
- Open TCP connections don't survive a restore, so every wake means reconnecting.
- Suspending one always-on agent saves little on a single node.

Nothing public shows Hermes, or the reported Hermes Enterprise work, on Substrate.

## What to borrow

- **Credential injection at the egress gateway (header replacement).** This fits the Phase 4 forge broker. The builder pushes with a placeholder `Authorization` header, and the proxy swaps in a repo-scoped token for the forge's hostname only. It's the same pattern as model-gate and needs no secret in the pod.
- **DNS answered only for allowlisted names.** Cilium's DNS proxy already gives us that.

## What's left

- **Idle footprint, measured:**
  - Options: a kind install off the node (gVisor class only, since there's no KVM in a laptop VM), or an install on the node, which needs an object store and the GKE path workarounds.
  - Skipped (Jase, 2026-12-04): not this cluster or project.
- **NVIDIA OpenShell:** not researched (DESIGN §10).

## Sources
- [Google: Sandboxing untrusted AI agents at scale](https://opensource.googleblog.com/2026/11/sandboxing-untrusted-ai-agents-at-scale.html)
- [agent-substrate/substrate](https://github.com/agent-substrate/substrate): `docs/reference/sandbox-classes.md`, `docs/guides/egress-traffic.md`, `docs/guides/egress-credential-injection.md`, `docs/guides/operator-install.md`, `api/ateapi/v1/ateapi.proto`, `manifests/ate-install/`
- [Qovery: Agent Substrate on your own cluster](https://www.qovery.com/blog/agent-substrate-density-resume-own-kubernetes-cluster) (requirements; no off-GKE run reported)
