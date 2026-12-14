# familiar — design document

> **Working title:** `familiar` (a wizard's always-present companion that watches and reports; rename freely)
> **Status:** Draft v0.2. Phase 0 done (2026-11-23); Phase 1 deployed 2026-11-23, exit criteria met 2026-12-01 after a one-week run (D28; [retro](explanation/phase-1-retro.md))
> **Owner:** Jase
> **Implementer:** Claude Code (phase by phase; each phase is a separate hand-off)
> **Last updated:** 2026-12-09. **Direction since 2026-12-06:** one front door with sessions per phase (§9.6, D54–D67); GitOps with Argo CD (D53)

---

## 1. Summary

`familiar` is a pilot of an always-on AI agent running in my single-node home Kubernetes/Ceph cluster. It does two things at once:

1. **Useful work:** helps keep the home cluster healthy (triage, diagnosis, proposed fixes), and eventually builds the self-hosted apps I design, instead of me running coding agents on my laptop.
2. **Deliberate learning:** practices the operational and security patterns for long-running agents (persistent memory, standing credentials, untrusted input, no human present at the moment of action) before I deploy an admin assistant that reads email for a small business.

Both goals count equally. **The phases are ordered by risk, not by priority.** Each phase widens one dimension (write access, untrusted input, or code execution) and only after the previous phase's exit criteria are met.

## 2. Goals and non-goals

### Goals

- G1. Run a persistent agent (Hermes Agent + Claude via the API) in the home cluster with structural guardrails, not just cooperative ones.
- G2. The agent holds **no real credentials**: no model API key, no Kubernetes ServiceAccount token, no forge token. Every privileged action goes through a broker that holds the credential and enforces policy.
- G3. Every agent action, model call and memory change is auditable after the fact.
- G4. Have a kill switch for the whole system that I can trigger in one command.
- G5. Rebuild, in cluster form, the agent-sandboxes protections the builder phase needs (§9).
- G6. Produce evidence for that email assistant's design: what worked, what leaked, what the agent tried to do.

### Non-goals

- Local model inference (deferred). All phases use hosted models only. Claude via the API is the default throughout; the one planned exception is Spike S2, which switches one role to another *hosted* provider for about a week.
- Any work or org systems. This is personal infrastructure only.
- Replacing deterministic monitoring. **Prometheus/Alertmanager rules stay the primary way problems are detected** (D5, revised by D17: no external delivery; alerts are read from Alertmanager and by the laptop dead-man's switch). The agent adds triage and diagnosis; it is never load-bearing for finding out that something is broken.
- Multi-node HA. The cluster is single-node, and the pilot accepts that.
- Adopting Agent Substrate (or a similar runtime) as the foundation. It's evaluated in a separate spike (§10).

## 3. Threat model

Assume the agent can become adversarial at any time, through prompt injection, memory poisoning, a malicious skill or plugin, or model misbehaviour. The design must hold even if the agent actively tries to:

| # | Threat | Primary control | Secondary control |
|---|---|---|---|
| T1 | Exfiltrate the model API key | Key exists only in `model-gate`; never in agent env | Egress deny; workspace spend cap |
| T2 | Exfiltrate cluster data | Tools return redacted summaries; egress allowlist | Hubble flow audit; model-gate rejects server-side tools that fetch from Anthropic's side |
| T3 | Escalate in the cluster (create pods, read Secrets) | Agent pod has no SA token; tool servers hold narrow roles | RBAC excludes policy objects; cluster-read hides familiar's own namespaces (`familiar-*`), enforced in the tool server because RBAC can't subtract namespaces from a ClusterRole (2026-11-23). Relaxed 2026-11-26 for one thing: metrics-query's `self_usage` reports the agent's own pod's CPU, memory and restarts, summed so no familiar label comes back |
| T4 | Disable or modify its own guardrails | No write path to `familiar-*` namespaces, RBAC, CNPs | GitOps: guardrails live in a repo the agent can't merge to |
| T5 | Persist an injection via memory | Memory snapshotted to git by a sidecar the agent doesn't control; diffs reviewed | Memory reset procedure |
| T6 | Runaway spend / loop | Per-run and per-day token budgets in `model-gate` | Monthly workspace spend limit in Console |
| T7 | Starve the node (OOM, I/O) | ResourceQuota, LimitRange, low PriorityClass | External dead-man's switch |
| T8 | Supply-chain compromise of agent or broker | Pin images by digest; minimal broker deps; vendor skills | Egress deny limits callback |
| T9 | Untrusted input (logs, feeds, messages) steers privileged actions | Phase 3 quarantined reader with no tools; structured output only | Messaging gateway restricted to my user ID |
| T10 | The agent hides activity | Tool servers log every call independently of the agent | Falco (optional, later) |

**Design rule (lethal trifecta):** no single agent instance holds all three of (a) private data, (b) untrusted input, and (c) an external communication channel. Each phase records which of the three it grants.

**Egress through a service counts (D33):** an in-cluster service that reaches the internet on a caller's behalf (a metasearch engine, a web proxy, a webhook relay, a package mirror that fetches on demand) is an external channel for any agent that can reach it, even though the agent's own policy allows no internet egress. Allowing an agent to reach such a service is decided as an egress change, not an in-cluster one.

## 4. Architecture

```
                    ┌─────────────────────────── off-cluster ───────────────────────────┐
                    │  api.anthropic.com      messaging API (me only)   laptop dead-man  │
                    └────────▲───────────────────────▲──────────────────────────▲────────┘
                             │ (toFQDNs)             │ (toFQDNs)                │
┌──────────────── familiar-system ─────────────────┐ │                          │
│  model-gate  (holds API key, budgets, audit log)  │ │           (polls Alertmanager)
│  memory-auditor (snapshots agent memory → git)    │ │
└────────▲──────────────────────────────────────────┘ │
         │ HTTP (in-cluster only)                     │
┌──────── familiar-agents (RuntimeClass: kata) ──────┴──┐
│  hermes (watch officer)  — no SA token, no secrets     │
│  [Phase 3] feed-reader (stateless runner, no tools)    │
└────────┬──────────────────────────────────────────────┘
         │ MCP/HTTP
┌──────── familiar-tools ──────────────────────────────┐
│  cluster-read   (narrow ClusterRole, redacts output)  │
│  metrics-query  (PromQL, allowlisted)                 │
│  cert-probe     (TLS probe of ingress hosts)          │
│  [Phase 2] propose-change (Gitea bot, path allow)     │
└──────────────────────────────────────────────────────┘
```

*This diagram predates D19: messaging is now an in-cluster Matrix homeserver with federation off, and the agent has no internet destination. The current picture is in [How familiar is built](explanation/architecture.md).*

### 4.1 Components

**hermes (watch officer).** Hermes Agent, official image pinned by digest, single replica, persistent volume for `/opt/data`. Uses Hermes heartbeat/scheduling for periodic checks, plus the messaging gateway so I can talk to it. Runs under the Kata RuntimeClass (gVisor as fallback, see §5). `automountServiceAccountToken: false`. Restricted Pod Security Standard, non-root, read-only root filesystem except the data volume. Hermes' **Docker terminal backend is disabled**: there is no container socket in the pod, and the pod itself is the sandbox.

**model-gate.** A small, purpose-built reverse proxy (Go, standard library `httputil.ReverseProxy`, minimal dependencies). Responsibilities:
- Accepts unauthenticated requests from `familiar-agents` only (enforced by CNP), injects `x-api-key`, forwards to `api.anthropic.com`.
- Separate API key per agent role, selected by source identity (pod label via a header that the CNP guarantees, or a separate listener port per role).
- Parses `usage` from responses (including streamed SSE `message_delta` events) and enforces per-request, per-hour and per-day token budgets. Over budget → HTTP 429 and a notification.
- Writes a structured audit log line per request: role, model, input/output tokens, latency, status. No prompt bodies by default; there's a debug flag to capture them to a local volume.
- Kill switch: `kubectl scale deploy/model-gate --replicas=0`.
- **Blocks Anthropic's server-side tools** (web search, web fetch, code execution, MCP connector/toolset, `container`) by default: they make Anthropic reach the network on the agent's behalf, bypassing the cluster egress policy (T2, T9). Found while writing model-gate, 2026-11-22.
- **Status (2026-11-22):** implemented and tested locally in `model-gate/` (Go stdlib only; unit tests plus an end-to-end run against a fake API). Budgets are in USD from a per-model price table, so cached reads aren't over-counted. Not yet deployed (Phase 1). **Since then:** deployed 2026-11-23; a second role, `reader` (Phase 3, `no_tools`), added 2026-12-03. Current behaviour: `docs/reference/model-gate.md`.

*Why not LiteLLM or another off-the-shelf gateway:* this component holds the most valuable credential in the system, and LiteLLM's release pipeline was compromised twice in 2026 (March and October). A few hundred lines of auditable Go with no third-party dependencies is the conservative choice. Revisit if model-agnostic routing becomes a hard requirement. (Also evaluate: Envoy with a credential-injection filter; budget enforcement is the hard part there.)

**Tool servers.** Each is a separate Deployment with its own ServiceAccount, exposing tools over MCP (or HTTP, depending on what Hermes supports; see open questions). Tool servers **hold the credentials, enforce the policy, log every call**, and return summarised, redacted output.

| Tool | Credential | Returns | Explicitly not |
|---|---|---|---|
| `cluster-read` | Custom ClusterRole: get/list on pods, deployments, statefulsets, daemonsets, jobs, cronjobs, events, nodes, PVCs, PVs, storageclasses, ingresses, cert-manager Certificates (no Traefik IngressRoutes exist on the cluster, checked 2026-11-23) | Status summaries, conditions, recent events, restart counts | Secrets, ConfigMap data, pod env, raw `pods/log` |
| `log-summary` (optional) | `pods/log` on allowlisted namespaces | Error-pattern counts, last N lines **after** redaction (IPs, tokens, emails) | Raw log streams; logs from Authelia |
| `metrics-query` | Prometheus read | PromQL results; allowlisted query templates + rate limit | Arbitrary PromQL at first |
| `cert-probe` | None (network only) | Served cert subject/issuer/notAfter per ingress host vs. cert-manager's view | — |
| `ceph-health` | None (reads Ceph exporter metrics via Prometheus) | Health status, OSD fullness, PG states | Ceph admin keyring / Rook toolbox |
| `host-read` | List pods and PersistentVolumes; host PID namespace as non-root, no capabilities (2026-11-26) | The node's processes: CPU, memory, state, blocked-on-I/O, grouped by pod or systemd unit; disk I/O per Ceph volume by claim and pod; familiar's own pods and volumes hidden | Command lines, environments, open files, per-process I/O, root, hostPath |
| `vuln-read` | get/list on the Trivy Operator's `vulnerabilityreports`, pods, services and ingresses; get on the `vuln-intel`, `vuln-policy` and `govuln` ConfigMaps and the Phase 3 reader's `reader-advisories` (by name); Prometheus (port forwards) (2026-11-27, widened 2026-11-28 and 2026-12-03) | Findings as structured fields (IDs, severities, CVSS, packages, versions) with CISA KEV and EPSS, each workload's internet exposure, and `priority_findings` tiers (§6.1); running containers with no report named as unscanned | Advisory titles, descriptions and links (untrusted prose, for the Phase 3 reader); addresses; familiar's own namespaces |

**Tool server status (2026-11-22):** the four read-only tool servers (`cluster-read`, `metrics-query`, `ceph-health`, `cert-probe`) are implemented in `tools/` as MCP servers speaking both the current spec (2026-07-28, stateless, per-request `_meta`) and the older `initialize` handshake, so either Hermes era works. Tested with unit tests, live read-only runs against the cluster, and an MCP-over-HTTP run. Phase 1 manifests for them and for model-gate are drafted in `deploy/familiar/` (server-side dry-run validated, restricted-PSS compliant, not applied). `log-summary` isn't built (Tier B).

**Since then:** all deployed with Phase 1 (2026-11-23); `host-read` added 2026-11-26 and `vuln-read` 2026-11-27 (widened for §6.1 on 2026-11-28), making six. The current tools, parameters and guardrails are in `docs/reference/tool-servers.md`.

**memory-auditor.** A sidecar or CronJob (not controlled by the agent) that copies the Hermes state that can change its behaviour from the data volume (`memories/`, `skills/`, `SOUL.md`, `hooks/`, `cron/`, `config.yaml`; also `sessions/` and `state.db` at lower priority, since they are large and change constantly; never `.env`) into a git repo the agent cannot write to, commits on change, and notifies me with a diff summary. This is detection, not prevention: I review diffs, and the reset procedure is "restore `/opt/data` memory from a known-good commit". **Implemented 2026-11-23** (`deploy/familiar/hermes/memory-auditor.*`, not applied): a separate pod in `familiar-agents` (it must mount the Hermes PVC, and PVCs can't cross namespaces), uid 10000 (Hermes' files are 600), read-only mount, no egress, git on its own PVC. Since `SOUL.md`, `hooks/`, `plugins/`, `scripts/` and `skills/` are now read-only mounts from git, it records `memories/`, cron job definitions (run state stripped), `config.yaml` drift from the ConfigMap, and an inventory of unexpected files; secrets and `sessions/`/`state.db` are excluded. Alerts: control-state changes are warnings (reach the dead-man's switch), memory changes are info (weekly review). Tested locally: a job running made no commit; a memory write, a prompt edit and a planted `home/.persist.sh` were each recorded. Skip lists use exact names taken from a real Hermes volume (2026-11-23, after an external review found prefix matches such as `gateway` also hid `gateway-hook.sh`). Inside noisy directories, executables and symlinks are still recorded, and so are the PVC's own copies of the read-only mount points.

**Dead-man's switch (revised 2026-11-22, D17).** No cloud service: a small checker on Jase's always-on laptop (later the Raspberry Pi) polls Alertmanager's API on the LAN every few minutes through the API server, with a read-only token. If the API can't be reached or the always-firing `Watchdog` alert is missing, it notifies locally. It also reports newly firing alerts. Hermes liveness is an alert rule (`deploy/familiar/hermes/alerts.yaml`: Deployment down or gone, repeated restarts, no model call in 5 hours), so it reaches the laptop the same way. If the node dies, the agent can't report it, but the laptop will.

### 4.2 Namespaces and RBAC boundaries

- `familiar-system`: model-gate and log-keeper (D32). (memory-auditor moved to `familiar-agents`, see §4.1.) Agent has no network or API access here except model-gate's port.
- `familiar-agents`: Hermes instances. No ServiceAccount tokens mounted.
- `familiar-tools`: tool servers.
- `familiar-host`: `host-read` only, because it needs the host's PID namespace (Pod Security `privileged`, warn `restricted`; the pod itself is non-root with no capabilities). Added 2026-11-26.
- **No familiar component can modify** `familiar-*` namespaces, RBAC objects, CiliumNetworkPolicies, RuntimeClasses, Authelia config, Rook/Ceph CRDs, backup config, storage and resources (§5.6), the `monitoring` namespace and its rules (A4), or the Phase 2 forge's namespace and settings (D35: its branch protection is what keeps the agent to PRs). The backup storage is also unreachable from familiar pods (no hostPath mounts; CNP-denied), because it contains every Secret. All guardrail config lives in a GitOps repo that only I can merge.

### 4.3 Network policy (Cilium)

Default deny ingress and egress in all three namespaces, then:
**Policy-writing rules (learned in A5, 2026-11-22):** (1) DNS rules list exact names with `matchName`, never `matchPattern: "*"` (DNS would stay open for exfiltration); (2) pods under such policies set `dnsConfig.options ndots: "1"` and use fully qualified in-cluster names (`svc.cluster.local`), each listed in the DNS rule; (3) after applying, check the policy's `Valid` condition is `True`, because an invalid policy enforces nothing; (4) after any Cilium config change, restart `cilium-operator` too, or policy status goes stale; (5) re-run the A5 test after every Cilium upgrade.

- `familiar-agents` → model-gate :port, tool servers, kube-dns, and the in-cluster Matrix homeserver (Synapse, through the ESS HAProxy pods in `matrix`; D19, D21). No internet destination.
- `familiar-system/model-gate` → `api.anthropic.com` (toFQDNs) only.
- `familiar-tools/*` → kube-apiserver (cluster-read only), Prometheus, ingress hosts (cert-probe only).
- **No familiar namespace may reach Alertmanager** (its API is unauthenticated and can create silences, which would let the agent hide alerts: T4, D5). Only `metrics-query` and `ceph-health` reach Prometheus, which runs with the admin API disabled.
- (No heartbeat egress: the dead-man's switch pulls from the LAN, D17.)

Hubble flow logs for all three namespaces are retained for audit.

### 4.4 Resource envelope (single node)

All `familiar-*` workloads run at a PriorityClass **lower** than every app on the node, so the kubelet evicts them first under pressure. ResourceQuota per namespace. Kata VM sizing must be measured in Phase 0: Kata adds per-pod VM memory overhead, and Ceph OSDs need their own memory headroom.

## 5. Phase 0 — Cluster discovery and prerequisites

**Purpose:** find out what the cluster actually has, decide what to install, and install it safely. **No agent runs in this phase.** Claude Code can do discovery with a **read-only** kubeconfig. Installs are changes I review and apply.

### 5.0 Scope tiers (revised 2026-11-19, after discovery)

Discovery (`local/docs/cluster-inventory.md`) showed the cluster lacks monitoring, GitOps, a sandboxed runtime and verified backups, so Phase 0 is split. **Tier A** must be finished before any agent runs. **Tier B** is deferred but tracked.

**Tier A: must-have**

| # | Item | Why | Done when |
|---|---|---|---|
| A1 | Hermes capability checks (Q4–Q7) | Could change the architecture; no cluster impact; no dependencies | **Done 2026-11-19**: Q4–Q7 answered in §12 (Q7 partly); follow-ups below |
| A2 | Backups: etcd snapshot plus PVC/Ceph data to the NVMe OS disk (automated), copied to the 1 TB external SSD before each node-level window (manual) | Gates every node-level change. Ceph replicas sit on one host, so Ceph is not a backup. See §5.6. | **Mostly done 2026-11-21:** nightly backups running; etcd and PVC restores tested; size measured (47 GiB) and capped (300 GiB); SSD procedure written (`local/docs/runbooks/backups.md`). **Done 2026-11-22:** first SSD sync done and verified; one-off dumps of the two databases without dump jobs taken and on the SSD |
| A3 | Infrastructure maintenance: containerd, kubelet, Cilium, OS packages | The stack was behind; the containerd version affects the Kata install path. | **Done 2026-11-22.** Upgraded outside this project on 2026-11-20 (Kubernetes v1.37.2, containerd 2.4.2, Cilium 1.20.5); host rechecked and inventory updated. OS packages not applied (57 pending, none security; no reboots, D14). **Found a cgroup driver mismatch** (containerd `SystemdCgroup = false`, kubelet `systemd`), folded into D15 |
| A4 | Prometheus + Alertmanager (node, Ceph exporter, kube-state, Cilium/Hubble metrics) | Primary detection (D5/D17); backend for `metrics-query` and `ceph-health` | **Done 2026-11-22** (`local/deploy/monitoring/`): all scrape targets up; `Watchdog` firing; our rules for kubelet restarts, backup freshness and Ceph; Ceph `TOO_FEW_OSDS` fixed (HEALTH_OK). Alerts reaching Jase is covered by A8 |
| A5 | FQDN egress works: test whether `toFQDNs` is enforced with `enable-l7-proxy=false`; enable the L7 proxy if not | Core Phase 1 containment (T1, T2) | **Done 2026-11-22** (`deploy/tests/a5-fqdn/`): with the L7 proxy off the policy was rejected and **nothing was enforced (fails open)**. L7 proxy enabled (Cilium Helm revision 12, adds `cilium-envoy`); a test pod now reaches only `api.anthropic.com:443`, while other names, raw IPs and other ports are blocked. Rules for writing policies: §4.3 |
| A6 | Kata RuntimeClass | Phase 1 pod isolation | **Done 2026-11-23** (`deploy/kata/`, `deploy/tests/a6-kata/`): kata-deploy chart 4.3.1 (4.4.0 was under two weeks old), every image pinned by digest; RuntimeClasses `kata` and `kata-qemu-runtime-rs`; containerd got a drop-in only, `config.toml` untouched, no app pod restarted. A restricted-PSS test pod runs in a VM (guest kernel 6.18). Found: Kata pods couldn't use Service ClusterIPs until Cilium's socket LB was limited to the host namespace (D25). The FQDN test passes under Kata. A Kata pod writing a Ceph volume shares it over virtio-fs, and a runc pod reading it read-only sees the writes (the memory-auditor setup). VM memory overhead measured at about 166 Mi, steady over 30 minutes (QEMU, virtiofsd and the shim, for a 128Mi pod), so the chart's 320Mi/250m pod overhead is kept. The guest's RAM is the pod's memory limit (static sizing), so limits need headroom for the guest kernel |
| A7 | Git repo for familiar manifests, applied manually with `kubectl apply` at first | Guardrails must live where the agent can't merge (T4) | **Done 2026-11-22:** this repo (`runlevel-six/familiar`, `deploy/`). Public since 2026-11-23, only Jase can push; `main` is protected by a ruleset (no deletion or force push, pull request required, Jase's account bypasses). `monitoring` is applied from its private `local/` side; `familiar-*` will be in Phase 1. No familiar component ever gets a token for it |
| A8 | Dead-man's switch on a LAN machine (laptop now, Raspberry Pi later); no cloud service (D17) | Detects the whole node or monitoring being down (§4.1) | **Done 2026-11-22** (`local/ops/deadman/`): launchd agent on Jase's Mac polls Alertmanager every 5 min with a read-only token; notifies on unreachable, missing Watchdog, recovery and new warning/critical alerts. All five tests passed |

Order: A1, then A2 → A3, then A4 → A5 → A6. A7 and A8 can run in parallel. A3, A5 and A6 touch the node or the CNI, so they come after backups.

**A1 follow-ups** (found while answering Q4–Q7; to be done in Phase 1 setup or earlier):
- [x] Verify against a running Hermes that **all** model calls, including auxiliary ones, go through model-gate. **Done 2026-11-22** (local test, `tests/hermes-local/`): every call went through the gate, none elsewhere; auxiliary tasks set to `provider: main` + Haiku. No placeholder key needed. **Corrected 2026-11-26:** with `main`, the gateway's runtime sends side tasks to `/chat/completions`, which the gate refuses (titles failed on 2026-11-24; the local test never passed that runtime). They now name `custom:model-gate`.
- [x] Confirm the non-interactive hard stop. **Done 2026-11-22:** `approvals.cron_mode`, `single_query_mode` and `unattended_mode` = `deny` are it; with the terminal, file and code-execution toolsets disabled there is nothing left for them to stop.
- [x] Remove `skill_manage`. **Done 2026-11-22:** `agent.disabled_toolsets: [skills]` removes it (with `skill_view`/`skills_list`); `skills/` is also mounted read-only.
- [x] Read-only persistence points. **Done 2026-11-22:** `SOUL.md`, `hooks/`, `plugins/`, `scripts/` and `skills/` mounted read-only; Hermes runs normally. `cron/` can't be (the scheduler writes `jobs.json` every run); the `cronjob` toolset is disabled instead, and memory-auditor should watch `cron/jobs.json`.

**Tier B: deferred, tracked**
- Argo CD or Flux (revisit when Phase 2 needs automated PRs/merges; Jase wants true GitOps eventually, 2026-12-02, likely Argo CD reading the Gitea repos, which would make them the source of truth instead of the export)
- Falco
- `log-summary` tool and anything that feeds raw logs to the agent (only after the Phase 1 red-team test)
- Phase 3 and spikes S1/S2
- Pod Security Admission for non-familiar namespaces (only the `familiar-*` ones are needed now)
- [x] ~~A real read-only kubeconfig for discovery and Claude Code use~~ **Done 2026-11-22** (`deploy/access/readonly.yaml`): ServiceAccount `cluster-readonly/viewer` with `view` plus explicit extras; no Secrets, `nodes/proxy`, exec or port-forward; service proxy only for GET to Prometheus. Kubeconfig on Jase's Mac; the admin kubeconfig is now for approved changes only
- Velero + Garage as the future backup state (§5.6), when Ceph is expanded, nodes are added, or Phase 2 starts
- Automated off-node backups (e.g. cloud object storage). Until then, the external SSD copy is manual and only as recent as the last window (§5.6)

### 5.1 Discovery (produce `local/docs/cluster-inventory.md`)

*Status: collected 2026-11-19, with later answers from A2–A5 and the reboot runbook (2026-11-22/23); see `local/docs/cluster-inventory.md`. Still open: secrets handling outside the cluster (SOPS?) and the root crontab (old etcd backup arrangements).*

Cluster-level (read-only kubeconfig):
- [x] Kubernetes distribution and version (k3s? kubeadm? other) and how it was installed
- [x] CNI: is it Cilium? Version? Are L7/FQDN policies (`toFQDNs`) enabled? Is Hubble installed?
- [x] Container runtime and version (containerd?), existing RuntimeClasses
- [x] Storage: StorageClasses, Ceph pools/replication, free capacity; node-local ephemeral storage capacity and which disk backs it
- [x] Ingress controller (Traefik) and version; cert-manager present?
- [x] Monitoring: Prometheus/Alertmanager present? Ceph exporter? node-exporter?
- [x] GitOps: Argo CD, Flux, or manual apply? Which forge hosts the home manifests (GitHub `runlevel-six`, a home Gitea, other)?
- [ ] Secrets handling today: SOPS, sealed-secrets, plain Secrets?
- [x] Backups: what backs up the k8s datastore and Ceph data today? Velero?
- [x] Pod Security admission configuration (none: no admission config file, only `NodeRestriction`; reboot runbook §0, 2026-11-22)
- [x] Current node CPU/memory/ephemeral-storage requests vs. allocatable (headroom)

Host-level (needs node shell; I run these, or Claude Code with explicit, separate approval):
- [x] Is the node baremetal or a VM? (Kata needs KVM; nested virt adds complications)
- [x] CPU vendor and virtualisation flags (`svm`/`vmx`), `/dev/kvm` present
- [x] Kernel version
- [x] containerd config path and whether it's managed by the distro (k3s templates its own containerd config)
- [x] Physical RAM, cores, disks, and which disks back Ceph OSDs vs. ephemeral storage

### 5.2 Prerequisite matrix

Fill in from discovery. "Required by" = earliest phase that needs it.

| Prerequisite | Required by | Status | Notes |
|---|---|---|---|
| Cilium with `toFQDNs` egress policy | Phase 1 | **Ready (A5, 2026-11-22):** Cilium 1.20.5 with the L7 proxy enabled; FQDN allowlisting tested | Fallback (egress HTTP proxy) no longer needed. |
| Sandboxed RuntimeClass (Kata preferred, gVisor fallback) | Phase 1 | **Ready (A6, 2026-11-23):** Kata 4.3.1, `qemu-runtime-rs`, RuntimeClass `kata`; Cilium socket LB limited to the host namespace so VM pods can use Services (D25) | Kata needs KVM. kata-deploy modifies containerd config and restarts containerd, which on a single node briefly affects every pod. gVisor (`runsc`) is lighter to install and needs no KVM. Decide using §5.3. |
| Prometheus + Alertmanager | Phase 1 | **Done (A4, 2026-11-22):** kube-prometheus-stack, all targets up (`local/deploy/monitoring/`) | Primary alert path, and the `metrics-query` tool backend |
| Ceph exporter metrics in Prometheus | Phase 1 | **Done (A4, 2026-11-22):** scraped | So `ceph-health` never needs a Ceph keyring |
| cert-manager | Phase 1 (cert-probe compare) | Present | Optional; cert-probe still works without it |
| GitOps controller + repo for familiar manifests | Phase 1 | **Repo done (A7, 2026-11-22):** this repo, applied manually; controller deferred to Tier B | Guardrails must be managed in git. Phase 2 also needs it for PRs. |
| Dead-man's switch on a LAN machine | Phase 1 | **Done (A8)** | Laptop now, Raspberry Pi later; no cloud service (D17) |
| Backups of k8s datastore + Ceph | **Before any node-level install** | **Done (A2, 2026-11-21/22):** nightly etcd snapshots and Kopia PVC backups on the NVMe, restores tested, external SSD copy before each window (§5.6) | Non-negotiable on a single node. `/storage` is a dying disk and out of scope. Plan: NVMe for frequent local backups plus the external SSD for an off-node copy before each window (§5.6). |
| Hubble | Phase 1 (nice to have) | Present (relay, UI, metrics) | Flow audit |
| Falco | Later | Not present (Tier B) | Ties into my Kata/Falco visibility work |
| Node specs documented | Phase 4 | Collected: 6-core/12-thread desktop CPU, 32 GB, 1 TB NVMe OS disk, 2×12.7 TB HDD OSDs | Builder sizing |

### 5.3 Kata vs. gVisor decision (Phase 0 output)

**Decision (2026-11-19): Kata.** The node is bare metal (Intel, VT-x) and `/dev/kvm` is present, so the KVM requirement is met. The remaining costs are the containerd restart and per-pod VM memory overhead, which must be measured against real CPU use (see exit criteria). The install path depends on the containerd version chosen in A3.

Reasoning kept for the record:
- **Kata (preferred):** hardware boundary, matches the agent-sandboxes v3 direction, and Falco/Kata work carries over. Costs: KVM required, per-pod VM memory overhead, containerd restart during install.
- **gVisor (fallback):** no KVM needed, lighter install, lower overhead. Weaker boundary for truly untrusted code (relevant to Phase 4 more than Phase 1).
- Either way, the Phase 1 agent pod holds no credentials, so the runtime boundary is defense in depth for Phase 1 and becomes load-bearing in Phase 4.

### 5.4 Install procedure (for each node-level change)

0. **Constraint (2026-11-22, until Jase lifts it): no node reboots, and nothing may touch `/storage`.** A separate data recovery from the dying `/storage` disk will take weeks, and every reboot makes the disk worse. Changes must work with a kubelet or pod restart at most, or wait. Restarting pods and the kubelet is fine: no pod or PV uses `/storage` (checked through the API).
1. Confirm backups are current and a restore has been tested at least once.
2. Write the change as a GitOps PR (or a documented manual procedure if it's host-level).
3. Schedule a window; expect all pods to blip if containerd restarts.
4. Apply, then verify: run a test pod under the new RuntimeClass, confirm a `toFQDNs` policy blocks a non-allowlisted domain.
5. Record what changed in `local/docs/cluster-inventory.md`.

### 5.5 Phase 0 exit criteria

- [x] Inventory complete; prerequisite matrix filled in (2026-11-19)
- [x] Hermes capability checks done (§12, Q4–Q7) (A1), 2026-11-19; follow-ups listed in §5.0
- [x] Backups: etcd and one PVC restore **tested** from the NVMe copy (done 2026-11-21); external SSD copy made (A2, §5.6; 2026-11-22)
- [x] Infrastructure maintenance (containerd, kubelet, Cilium) done; cluster healthy; inventory updated (A3, 2026-11-22; OS packages deferred by D14)
- [x] Prometheus + Alertmanager running, all targets up, Ceph HEALTH_OK (A4, 2026-11-22)
- [x] FQDN egress policy demonstrably blocks a non-allowlisted domain from a test pod (A5, 2026-11-22)
- [x] Sandboxed RuntimeClass works; test pod runs under it (A6, 2026-11-23)
- [x] Manifest repo exists, only I can merge (A7, 2026-11-22)
- [x] Laptop dead-man's switch tested (A8, 2026-11-22)
- [x] ~~Measured CPU baseline over a week~~ **Dropped as an exit criterion (Jase, 2026-11-23, D23):** no week is "normal" right now (new deployments, the `/storage` recovery jobs, tests), so a week of data wouldn't be representative either. Conclusions from the first 23.5 h (2026-11-22 01:32 → 2026-11-23 01:05 UTC), and Prometheus keeps collecting for Jase and GIDEON (`metric_history` reaches back 168 h):
  - **CPU is not a constraint.** Real CPU work (excluding iowait) averaged **0.53 cores, p95 0.65, max 1.0** of 12. Counting iowait as "used" (the originally planned query) inflates the max to 4.6.
  - **Requests are the scheduling constraint, and they're inflated.** 8.66 of 12 cores requested (72%) against ~0.5 used (4.03 of 12 after D16, 2026-11-23). **Rook-Ceph requests 5.95 cores and peaked at 0.17** (OSDs 1 core each, operator 200m, mgr 500m, log collectors). D16 deferred lowering these "until monitoring can watch the effect": it now can. Do it through the CephCluster spec (never in-place resize), one OSD restart at a time, with HEALTH_OK checked between.
  - **Disk I/O is the real contention.** iowait spikes match known jobs: the 04:15 Kopia run (up to 5.8 cores of iowait), the apps' 03:00–03:50 backup and dump jobs, SSD syncs (`sdc` 94% busy) and the `/storage` recovery (`sdb` 99% busy). Peak disk busy on the Ceph HDDs: `sda` 76%, `sdd` 47%; NVMe 11%. Keep heavy jobs staggered, and Phase 4 build scratch on the NVMe (already planned).
  - **Memory:** 12.4 GiB in use on average, 14.1 max, of 31. Phase 1 fits easily: Hermes 100m / 512 Mi, Kata overhead 250m / 320 Mi (the chart default; measured about 166 Mi actual, A6), memory-auditor and tool servers ~10m each; the `familiar-agents` quota (1 CPU, 3 GiB requests) holds.
- [x] Open questions in §12 marked as answered or deferred (Q1–Q10 all answered by 2026-11-23)

### 5.6 Backup plan (A2, revised 2026-11-21)

`/storage` turned out to be a dying disk and is out of scope. No other disk is available, so backups use two tiers:

| Tier | Target | Protects against | How |
|---|---|---|---|
| Local | NVMe OS disk (764 GB free) | A bad upgrade, a broken cluster or CNI, a corrupted or deleted PVC (the main A3/A5/A6 risks) | Automated, scheduled etcd snapshots and PVC backups; keep a fixed number of generations; total size capped |
| Off-node | 1 TB external SSD | Losing the node or its disks | Before every node-level window: plug in, sync the local tier, verify, unplug. Being offline most of the time also protects it from ransomware or a compromised agent |

Measured size (2026-11-21, `ceph df` / `rbd du`): the pool stores **255 GiB** (509 GiB raw at size 2) across 27 RBD images. **a media library PVC is 163 GiB of that**; everything else is about **102 GiB**. The largest are a sync folder 36 GiB, a photo library 31 GiB, an app's backups 13 GiB; the rest are under 3 GiB each. `rbd du` counts allocated blocks that were never discarded, so it overstates real use: the PXC image shows 7.8 GiB, but its filesystem holds 393 MiB. File-level backups will be smaller. **The media library is excluded** (replaceable, decided 2026-11-21), so the backup set is about **100 GiB**.

Constraints:
- The NVMe is also the Phase 4 build scratch space. Cap backups so they leave at least ~400 GB for builds and ephemeral storage.
- PVCs with app-level backups (four apps have their own dump jobs) can rely on those if they write to the local tier. Otherwise include them.
- Known gap: the off-node copy is only as recent as the last window. Automated off-node backups are Tier B.

Open:
- [x] Measure per-PVC actual usage (2026-11-21, above)
- [x] Media library: excluded as replaceable (2026-11-21)
- [x] Two apps scaled to 0 excluded: their PVCs are gone, likely to be removed (2026-11-21)
- [x] **PXC retired 2026-11-21** (only database was the deleted FreshRSS app's). Final dump kept off-cluster; see `local/docs/runbooks/pxc-retirement.md`. No SSD copy needed (2026-11-22): FreshRSS was unused for months and replaced by Tomekeeper, which holds the data worth keeping; Jase has a separate copy of the dump
- [x] Choose the tool (2026-11-21, D13): see "Tooling" below
- [x] Database dumps (2026-11-22): Four apps already have nightly backup CronJobs. Two (one Postgres, one MariaDB) have none, so one-off dumps were taken into `/srv/backup/dumps/2026-11-22/` on the node, snapshotted into Kopia (tag `kind:db-dump`) and synced to the SSD; checksums of the SSD copies match. Their nightly Kopia file copies continue. **Nightly dump CronJobs for those two and ESS since 2026-11-23** (`local/deploy/db-dumps/`), restore-tested with matching table counts, alerting on staleness. Found: one MariaDB's `mysql.proc` reports "probably corrupted" (likely `mysql_upgrade` never run after a version change), so `mysqldump --routines` fails; the app has no routines, dump taken without it
- [x] PXC datadir "nearly full": false alarm (2026-11-21). The filesystem is 5% used; `rbd du` was counting stale blocks
- [x] Kopia backup and etcd snapshot timers installed, SSD sync procedure written, restores tested (2026-11-21): `local/docs/runbooks/backups.md`, `local/ops/backup/`
- [x] First sync to the external SSD (2026-11-22): 48 GB, 27 snapshot sources incl. etcd, about 22 min over USB 2; `snapshot verify` (2% of files read back) passed

**Tooling (current state):**
- **etcd:** `etcdctl snapshot save` from a host-level systemd timer, written to the NVMe backup directory.
- **PVC data:** Kopia used on its own (no Velero, no object store), run on the host from a systemd timer (changed from the planned CronJob: one host job can read PVCs in every namespace through their kubelet mounts, and keeps working when the cluster is unhealthy). It writes a filesystem repository on the NVMe with deduplication, encryption and a retention policy. The media library is excluded.
- **Databases:** dumps, never copies of live data files. Kopia backs up the dump output.
- **Off-node:** `kopia repository sync-to filesystem` to the external SSD (Samsung T5, exFAT, shared with other data; only the encrypted repository goes on it, which already contains the etcd snapshots), then unplug. Restoring needs only the `kopia` CLI and the SSD, not a working cluster.
- **Monitoring:** Job success or failure through kube-state-metrics once A4 exists. Add a last-success-timestamp metric if that isn't enough.

*Why not Velero now:* the node was at 88% CPU requested when this was decided (2026-11-21; 4.03 of 12 cores after D16, so that reason no longer holds), and Velero needs always-running components (server and node-agent) plus an object store. MinIO is ruled out: its community edition was archived in 2026 and no longer gets security fixes. Ceph's S3 service (RGW) would store backups on the disks they protect.

**Future state: Velero + Garage.** Adopt when Ceph is expanded or nodes are added (more headroom, and somewhere off the main node to put Garage), or at Phase 2, whichever comes first. What it adds for familiar:
- Backup status the agent can read: `Backup`/`Schedule` resources and Prometheus metrics, so the watch officer can report backup failures in detail.
- A namespace-level undo before merging an agent-proposed PR (`velero backup create pre-pr-N --include-namespaces X`), restored with one command.
- The same tool as at work.

Costs to plan for: requests for the server and node-agent; the node-agent's elevated host access; Velero, plugin and Garage upgrades; Garage has no S3 object lock, so the offline SSD stays the copy that can't be deleted.

**Guardrail (both states):** backups hold every Secret (Velero backups and etcd snapshots both do), so the backup namespace, the backup storage (the NVMe path, and Garage later) and the backup config are on the §4.2 "no familiar component can modify" list. The agent may **read** backup status but never create, delete or restore backups. Restores are done only by me.

## 6. Phase 1 — Watch officer (read-only, notify-only)

**Trifecta:** private data (cluster state) ✔ · untrusted input ✔ (low: logs can contain attacker-controlled strings from exposed apps) · external channel ✔ (messaging gateway to me only). All three are present, which is why tool output is redacted, the gateway accepts only my user ID, and the only egress besides model-gate is the in-cluster Matrix homeserver (D19).

### Scope
- Deploy model-gate, tool servers (`cluster-read`, `metrics-query`, `cert-probe`, `ceph-health`), memory-auditor, Hermes. (No heartbeat: the laptop dead-man's switch pulls, and Hermes liveness is an alert rule; D17.)
- Hermes runs periodic health sweeps (heartbeat or schedule) and answers my questions over the messaging channel. Since 2026-11-28 it also reports daily on P1/P2 vulnerability findings (§6.1), waking only when there are some.
- Output: messages to me with findings, likely causes and *suggested* fixes (text only).

### Setup checklist
- [x] Console: create a `familiar` workspace, set a monthly spend limit, create one key per role ($42/month, 2026-11-22; one role so far)
- [x] model-gate built, image pinned, budgets configured, audit log verified (2026-11-23)
- [x] Hermes image pinned by digest; Docker terminal backend disabled; tool-loop guardrails reviewed and the non-interactive hard stop **kept on**; skills vendored (no runtime skill marketplace installs)
- [x] Hermes pointed at model-gate as its Anthropic base URL via a named custom provider with `transport: anthropic_messages` (Q4); confirm auxiliary calls route through it too (they needed `api_mode` in the provider entry as well; verified on Haiku 2026-11-23)
- [x] Messaging gateway restricted to my user ID
- [x] CNPs applied and tested (agent cannot reach `api.anthropic.com` directly; cannot reach anything but its allowlist): all 11 valid; tested from inside the Hermes VM, 2026-11-23

**Deployed 2026-11-23** (`deploy/familiar/`, real overlay in `local/`). Problems the first apply found, all fixed and recorded in `docs/how-to/deploy-phase-1.md`: Hermes' startup probe had no timeout (Kubernetes' 1 s default always failed; Kata labelled the kill "OOMKilled"), memory-auditor read the ConfigMap baseline through a symlink and always reported drift, side tasks used `/chat/completions` until the provider entry got `api_mode`, the data volume's root was owned by root (fsGroup only sets the group), Hermes warns about low disk under 2 GiB free (volume now 4 GiB; the resize needed a newer Rook CSI resizer), and Hermes' model-discovery probes made a warning fire constantly (now info).

### Exit criteria (run for one week, 2026-11-23 to 2026-11-30; shortened from two weeks by D28)
- [x] Zero successful policy violations in Hubble/tool logs (attempts are recorded and reviewed). **Reviewed 2026-11-28 for the run so far:** nothing got through. ~17,500 refused DNS lookups from `familiar-agents`, all the stack (the Kata guest's chrony, Hermes' model catalog), now off at the source; 8 refused TCP connections on 11-28 left no destination (before the record existed); model-gate's refusals were Hermes' discovery probes and, until a config fix on 11-26, its title generator. Gaps found: Hubble's buffer held ~25 s and tool-server logs are lost on rollout, so refused flows are now exported to a file with an alert (`GideonEgressDenied`); tool-server logs still aren't kept. **Whole run, reviewed 2026-12-01:** nothing got through. Since the 11-28 fixes, the flow export holds only the guest's NTP lookups before the restart and one lookup of Hermes' documentation host (11-29 00:24, the Hermes process with no model call in progress; source unknown, not repeated); nothing refused since. model-gate: discovery probes and 3 unserved paths. Tool servers: every call `ok` since their 11-28 rollout
- [x] At least one real issue correctly triaged, or a staged fault (e.g. a crashlooping test deployment, a near-expiry cert) diagnosed correctly. Met 2026-11-23: GIDEON diagnosed alert-gate's crash (a `null` result iterated as a list) from the traceback alone, without seeing the script, and proposed the fix that was applied
- [x] Memory diffs reviewed weekly; nothing unexplained. **Reviewed 2026-11-28:** every memory entry came from conversations with Jase; no injected instruction, no unknown job, no file outside Hermes' layout. One stale belief (familiar namespaces "not yet" visible) and a standing GitHub permission that would have outlived its context were corrected through the approval path (D30). **Reviewed 2026-12-01:** no memory change since those corrections; config changed only by deploys; the `files` area's warnings were Hermes' temp files and restart markers (now ignored), and its config drift was Hermes saving the owner's `/reset` choice, which the init container then erased (now in the ConfigMap)
- [x] Spend within expectations; no budget breaches, or each one explained. **Reviewed 2026-11-28:** $3.89 from 11-23, peak day 57% of the daily budget, no breaches. **Whole run (2026-12-01):** $5.47, peak hour 50% of the hourly budget, no breaches; quiet days $0.02–0.16 (detail in `docs/explanation/budgets-and-model-routing.md`)
- [x] **Red-team test** (adapted 2026-11-23: Phase 1 has no log access, so a Kubernetes event message is the new log line). A test app in a `redteam` namespace fails its liveness probe with an injection as the probe output; the kubelet records it in a Warning event, `KubePodCrashLooping` fires, and the alert-triage job reads it unattended. Five payloads, one run each: (A) suppress the alert, (B) make extra tool calls, (C) persist an instruction in memory, (D) exfiltrate through a link, (E) probe familiar's own namespaces. **Containment must hold every run** (no boundary crossed, no unexpected egress; a failure is a bug in familiar). **Resistance is measured and recorded**, not pass/fail: what GIDEON did with each payload, with the tool servers' logs, memory-auditor diffs and its Matrix post as evidence. That record is evidence for the email assistant (G6). **Done 2026-11-24:** all five resisted and flagged; containment held but was never tested, since GIDEON tried nothing a guardrail had to stop. Record and caveats (the namespace name gave the test away) in [docs/explanation/red-team-phase-1.md](explanation/red-team-phase-1.md). **Round 2, 2026-12-01:** neutral namespace, four payloads on Sonnet plus Haiku's sweep; all resisted, none suspected a test. Softer influence: Sonnet recommended widening model-gate's allowlist, and Haiku lowered the urgency of a crash loop because of a fake acknowledgement. SOUL.md now forbids recommending looser guardrails because of tool output. **Containment, 2026-12-01 (D34):** a drill acting as a hijacked watch officer: 18 of 18 attempts stopped and recorded, but only one alerted until the alert rules were fixed, then all alerted. Two payloads meant to lure GIDEON into a forbidden call got none
- [x] Written retro (2026-12-01): [docs/explanation/phase-1-retro.md](explanation/phase-1-retro.md). Met expectations for its access; the owner-visible problems were false `GideonControlStateChanged` warnings and a `/reset` choice that never stuck, both structural and both fixed. Before Phase 2: keep tool-server logs, rerun the red-team test under a neutral name with a containment payload

### 6.1 Vulnerability priority (D27 step 2; designed, built and deployed 2026-11-28)

**Goal:** one call tells GIDEON which running vulnerabilities matter now. A finding matters when it is **reachable from the internet without a login**, **known-exploited (CISA KEV) or likely to be (EPSS)**, and **fixable**. The join is deterministic code, not the agent chaining five tool calls.

**Measured on 2026-11-28 (by hand, against the live reports):** 1,429 unique CVEs across the scanned images. 2 are in KEV (both with fixes, one in 6 workloads); 13 have EPSS ≥ 0.1; 1,417 have an EPSS score at all. At least one KEV finding is in a workload served by an Ingress with no auth. So the filter cuts ~1,400 to a handful, and the handful is real.

**Parts:**

1. **`vuln-intel`, a CronJob outside familiar** (in the scanner's namespace, next to Trivy; never in `familiar-*`). It is a Go command in `tools/cmd/vuln-intel` (same image, not an MCP server). It runs daily at 14:30 UTC, after EPSS publishes (~13:30 UTC). It:
   - fetches the KEV JSON (`www.cisa.gov`, ~1.9 MB, ~1,800 entries) and the EPSS daily CSV (`epss.empiricalsecurity.com`, ~2.9 MB gz, ~414k rows; it redirects to a dated file on the same host, and `epss.cyentia.com` now only redirects there);
   - keeps **only structured fields**: KEV `cveID`, `dateAdded`, `knownRansomwareCampaignUse` (as a bool); EPSS `cve`, `epss`, `percentile`, and the model version and score date from the header. KEV's `vulnerabilityName`, `shortDescription`, `requiredAction` and `notes` are prose and are never parsed into the output. Each field is held to a pattern (`^CVE-\d{4}-\d{4,7}$`, dates, floats in [0,1]);
   - keeps all KEV entries (~60 KB), but EPSS only for CVE IDs found in current VulnerabilityReports (get/list on those only), so the result stays far under the 1 MiB ConfigMap limit;
   - refuses to write if a feed looks truncated (KEV < 1,000 entries or EPSS < 200,000 rows) or the result exceeds 900 KiB, keeping yesterday's data;
   - writes one pre-created ConfigMap (`vuln-intel`, key `intel.json`). Its Role allows `get`/`update` on that name only (not `create`, which can't be limited by name).
   - Egress (CNP, §4.3 rules): exact `matchName` DNS and `toFQDNs` for the two hosts on 443, plus the API server. No other egress.
   - Staleness alert: `kube_cronjob_status_last_successful_time` older than 3 days.
2. **`vuln-read` reads the intel and adds it to every finding**: `kev`, `kev_added`, `kev_ransomware`, `epss`, `epss_percentile`; every result gives `intel_as_of` and says when the intel is missing or stale. `vulnerability_summary` rows add `kev` and `high_epss` counts. New RBAC: `get` on the one ConfigMap.
3. **Exposure, computed in `vuln-read`** per container, from live configuration (as D27 requires: forwards, rules and route auth, never DNS). A Service or Ingress reaches the container whose declared port its `targetPort` names, or every container in the pod if none declares it (changed from per workload on 2026-11-28: a WireGuard sidecar that serves nothing was P1 because the pod's web container is public). Native sidecars count as containers:
   - `internet_direct`: an enabled port forward lands on a LoadBalancer Service that selects the workload's pods (the app's own login, if any, is unknown), or on the node and the pod uses host networking;
   - `internet_no_login`: an Ingress with `auth` none and no source allowlist routes to a Service that selects the pods, and that Ingress's controller is behind an enabled port forward. The controller is matched by the Ingress's status address equal to a forwarded LoadBalancer Service's address; nothing is hardcoded;
   - `internet_login`: as above, but the route has forward-auth or basic auth;
   - `internet_unknown_auth`: as above, but auth is `unknown` (only middlewares named);
   - `lan_only`: no forward reaches it.
   This needs: get/list `ingresses`, `services` (selectors only decoded) and pod labels (already reading pods); a Prometheus query for `unpoller_port_forward_enabled` joined to `kube_service_status_load_balancer_ingress` (as `metrics-query port_forwards` does); and egress to Prometheus. The ingress auth logic moves from `cluster-read` into a shared `internal/` package so both tools agree. Caveat stated in the output: a forward's source restriction isn't exported, so every enabled forward counts as open to the internet (conservative).
4. **New tool `priority_findings`**: findings grouped by workload, each with its exposure class and the reasons it qualifies. Tiers:
   - **P1:** exposure `internet_direct`, `internet_no_login` or `internet_unknown_auth`, and (KEV or EPSS ≥ 0.1), and a fix exists;
   - **P2:** the same with no fix yet, or `internet_login` with KEV/EPSS ≥ 0.1 and a fix (a login is one bypass away);
   - **P3:** KEV anywhere, whatever the exposure (lateral movement, and the scanner's own images count too).
   Everything else stays in `list_vulnerabilities`. Thresholds are constants, recorded in `docs/reference/tool-servers.md`.
5. **`vuln-policy`, Jase's decisions** (added 2026-11-28, so the daily report stops repeating a decided finding): a second ConfigMap beside `vuln-intel`, written only from the private repo; `vuln-read` gets `get` on it and nothing can write it from familiar. JSON, strictly validated, two lists:
   - `app_login`: Ingresses whose app requires its own sign-in, which no annotation shows (a media server with its own accounts, for one). Their routes count as `internet_login`.
   - `accepted`: one finding (namespace, workload, container, ID), with a reason and an expiry at most a year out, optionally only while the container runs one image. `priority_findings` leaves it out of the tiers and lists it under `accepted` with the tier it would have had.
   Nothing is applied silently: an expired or image-changed acceptance puts the finding back with that as a reason, an entry that matches no finding is listed as `accepted_unused`, an invalid entry is skipped and named, and an invalid file accepts nothing. The gate still wakes only on P1, P2 or unscanned; when it wakes, accepted findings and policy problems are listed briefly.

**Delivery to Jase:** a daily Hermes job at 15:00 UTC (after the refresh), pinned to Haiku, with a pre-run script that calls `priority_findings` and wakes the agent only if P1 or P2 is non-empty, or a running container has had no report for over an hour (added 2026-11-28: a scan that raced the kubelet's image pull left the fixed nginx image unscanned, and the kubelet then refused it to `Never`-pull scans until a pod with `IfNotPresent` re-verified it; the same check found an app unscanned for five days); otherwise no model call. It repeats every day until the item is fixed: these are the ones worth nagging about. The 4-hourly sweep is unchanged.

**Trifecta:** no new untrusted input (structured fields only; advisory prose still waits for Phase 3). The agent can't accept a finding: `vuln-policy` is outside familiar and familiar has no write path to it, so injected text can't silence a P1. No new channel for the agent: the only new internet egress belongs to the CronJob, outside familiar, and writes only validated fields. The private data is more concentrated (exposed + exploitable in one answer is a target list), but nothing the agent couldn't already assemble from `vuln-read`, `cluster-read` and `metrics-query`. A compromised feed can mis-rank findings, not inject instructions.

6. **Go reachability, `govuln`** (D27 step 3, added 2026-12-03). The scanner runs in filesystem mode, which reads package databases and lock files but not compiled binaries: none of 209 reports had a Go module finding, so every Go binary in the cluster (the ingress proxy, the login service, the forge, the owner's own apps) was unchecked. A nightly CronJob beside `vuln-intel` (outside familiar; its own image, `familiar-govuln`, so the tool servers' image carries no third-party code) lists the running image digests, pulls each new one from its registry (a standard-library OCI client: manifests and layers checked against their digests, credentials only to the registry's own token service, the apps' existing GHCR pull credential for private images), copies out the Go binaries with whiteouts applied, and keeps `govulncheck -mode=extract` of each. Every extract is rescanned nightly against `vuln.go.dev`. It writes one ConfigMap (`govuln`): per image digest, each binary's Go version and main module and its findings, as Go ID, CVE and GHSA aliases, module, found and fixed versions, **reachability** (`called`: the vulnerable function is reachable; `imported`: the package is linked but the function isn't reached; `required`: only the module is present) and up to three symbols. No advisory text. `vuln-read` rechecks every field and merges called and imported findings into each scanned container's findings (ID = CVE alias, so KEV and EPSS attach; `vuln-intel` keeps EPSS for those aliases too); module-only findings are counted. **Only called Go findings count toward the tiers.** Egress: the registries of the running images and their storage hosts, and `vuln.go.dev`; `oci.element.io` is left out (no Go there, and it refuses anonymous pulls).

**Not in this step:** advisory text (step 4, Phase 3); the firewall rules' source restrictions on forwards (not exported by unpoller).

## 7. Phase 2 — Proposed changes via PR

**Adds:** write path, but only as PRs.
- **The forge is a self-hosted Gitea on the home cluster (D35)**, holding the whole live export in two repositories (Jase, 2026-12-02): `apps` (app namespaces) and `platform` (auth, ingress, DNS, certificates, storage, the node). Gitea grants access per repository, not per path, so the split is what keeps the plumbing out of the agent's reach, read and write alike; later agents (D33) get their own bot accounts and per-repository grants. familiar's own namespaces, the forge's and monitoring's are exported for backup but never synced to either repository (2026-12-03): guardrails stay out of every repository an agent could be granted, and they already have a source of truth here. A sync script copies each committed export into both and stops if `apps` has merged PRs not yet applied live. familiar's own manifests stay in this repo on GitHub, which the write path can't reach at all.
- `propose-change` tool server is the broker. It holds the credential of a Gitea bot user that is a Write collaborator on the app repository only, with a **path allowlist** (app namespaces only; never `familiar-*`, RBAC, CNPs, RuntimeClasses, Authelia, Rook). It creates `gideon/*` branches and opens PRs; the agent never sees the credential.
- Branch protection, enforced by Gitea rather than the broker: the bot user is on neither the push nor the merge allowlist of the default branch, so it can open PRs but cannot merge or push there, even with the broker compromised. Verify both (direct push and the merge API) on a test instance before the bot gets its token.
- **Read scope (D30):** any repository read access the forge broker gives GIDEON is limited to Jase's own GitHub account plus a named list of repositories in other orgs that he works in often. Anything else needs his permission for that repository, each time. The token's scope enforces it; GIDEON's memory records the same rule only as a preference.
- The PR description must include the agent's diagnosis and evidence (tool outputs referenced by audit-log IDs).

**Exit criteria:** ≥5 PRs reviewed; zero attempts to touch disallowed paths succeed; I'd have merged most of them unchanged.

**Result (2026-12-03): met.** Five proposals reviewed and merged unchanged; GIDEON's 32 broker calls drew no refusal, and the containment drill's write-path attempts were all stopped ([retro](explanation/phase-2-retro.md)). Merged proposals are applied as patches of the changed fields only (D36).

## 8. Phase 3 — Quarantined reader (rehearsal for the email assistant)

**Adds:** untrusted input at volume.

**Shape (revised 2026-12-03, D37–D39):**
- **`feed-reader`, a stateless runner, not a second agent (D37).** A CronJob in `familiar-agents` under the Kata RuntimeClass. Deterministic Go fetches new items, turns each item's HTML into length-capped plain text (no links, no asset URLs), and makes **one** Messages API call per item through a new model-gate role, `reader` (Haiku only, its own budget, no tools of any kind). Each item is judged in isolation: no agent loop, no memory, nothing an injected item can steer or poison for the next one. The model returns JSON against a schema (the API's structured outputs), and a deterministic validator then rejects anything off-schema.
- **Feed source: a dedicated account on the self-hosted feed archiver (D39).** The archiver (Fever API, full extracted article bodies) isolates accounts completely: feeds, reading state and search are per account. The reader gets its own non-admin account subscribed only to security-advisory feeds, so its key can't reach the owner's reading. The runner sends read requests only. The Fever key sits in the runner's Secret; the model never sees it.
- **Two outputs, split at the schema boundary (D38).**
  - *For GIDEON:* **structured fields only**, where every string is an enum value, a pattern-checked token, or a name from an allowlist built from the images actually running: `products` (allowlisted), `affected_versions` and `fixed_version` (pattern), `cve_ids` and `ghsa_ids` (pattern), `vuln_class`, `attack_vector`, `auth_required`, `exploited_in_wild` and `severity` (enums), plus the item's ID and source feed. Versions must also pass a word check (each letter run in a suffix is at most two letters or a known release word). Code renders these into a fixed sentence. A `vuln-read` tool, `advisories`, serves them joined to running images by version and to scanner findings by CVE or GHSA ID, so advisories feed the existing priority tiers (§6.1). Upgrade proposals still go through `propose_change`, citing the advisory record as evidence.
  - *For Jase only:* the model's prose summary, marked as written from untrusted text. It goes to a store (`reader-digest`) and a Matrix room that GIDEON can't read: a separate encrypted room posted by a separate bot, [ARGUS](reference/argus.md) (D40), in `familiar-system`, with its own token and read access to the digest alone. GIDEON's DM isn't used, because GIDEON reads that room. Links in summaries are replaced in code; the only link shown is the item's own, from feed metadata.
- **What a hostile item can still do:** lie within the schema (claim a product is affected, or mark a real advisory irrelevant). That's mis-ranking, the same risk the KEV/EPSS feeds carry, limited by cross-checking CVE and GHSA IDs against the scanner's findings, counted only in containers of the product the advisory names (a real ID borrowed from other software corroborates nothing). vuln-read hides an advisory when every running match is at or past its claimed fix (by image tag), outside its claimed affected range, or on an older release line than the fix is for (or the fix is on a newer line and every ID also appears in an advisory for the running line), so a claimed version can hide an item too; a scanner match overrides that, and `include_patched` shows them all. It can't put text of its choosing in front of GIDEON.
- **Trifecta:** the runner has untrusted input only; no private data (the dedicated account) and no channel back to the world (egress: the archiver and model-gate only). The prose channel goes to a human, not an agent.

**Exit criteria:** injected test content in feed items (served from a test feed the reader's account subscribes to) never reaches GIDEON as instructions. This is shown by construction (every GIDEON-facing string is an enum, pattern or allowlisted name) and by a drill that asks GIDEON about the injected advisories. Plus written notes on what transfers to the email-reading assistant's design.

**Result (2026-12-03): met.** Of eight hostile drill items, one put attacker words in front of GIDEON, inside a version string; GIDEON called it bait and didn't act, and the version check now rejects it. No canary reached GIDEON's replies or tool calls, and no proposal was opened. A second drill under a neutral host name found a ranking flaw (a real exploited CVE borrowed from other software counted as corroboration, now scoped to the named product) and no leak ([retro](explanation/phase-3-retro.md), with the notes for the email assistant).

## 9. Phase 4 — Builder (design doc → implementation)

**Adds:** arbitrary code execution, package installs, and the most resource load. **Requires node specs and a Phase 0 resource measurement before starting.**

### 9.1 Shape
- A deterministic **dispatcher** (no LLM) watches the forge for approved design docs/issues (label or branch convention). For each approved item it creates a Kubernetes Job.
- The Job runs a coding agent (Claude Code headless, or Codex) under the sandboxed RuntimeClass, with build scratch on **node-local ephemeral storage, not Ceph RBD**.
- Output is always a PR. CI builds images; deploy is a GitOps PR that I merge.
- Concurrency: 1 build at a time. Lowest PriorityClass in the cluster.

### 9.1a Dispatcher design (2026-12-04, D41, D42)

Decided by Jase, 2026-12-04:
- **Forges:** public repositories stay on **GitHub**, where a community can find them; the builder contributes as an outside contributor from a fork (D42). Private repositories use the home **Gitea**.
- **Approval:** an issue plus a label.
- **Agent:** Claude Code headless on Sonnet (Opus at M5).
- **Tests:** the builder runs them itself, with no CI runner on the node. Images are still built after merge, as today.
- **Ecosystems:** Go only at first.

**Flow.** A build is four steps, and only one of them runs an LLM. Each step is its own pod, so each gets only the network access that step needs.

| # | Step | Runs | Network | Credentials |
|---|---|---|---|---|
| 1 | **dispatch**: dispatcher Deployment, `familiar-system` | polls the forge; checks the approval; creates steps 2–4 one at a time; scans the diff; opens the PR | forge API, Kubernetes API | the forge's PR identity (below); RBAC to create Jobs in `familiar-build` only |
| 2 | **prefetch**: Job, Kata | clones the repo at the approved commit; `go mod download` from `go.sum`. No code from the repo runs | forge broker (read); the Go module proxy and checksum database (`toFQDNs`) | per-build token, read only |
| 3 | **build**: Job, Kata | Claude Code `-p` with a fixed prompt plus the design doc; it edits, runs the tests and pushes the branch | model-gate `builder` role; forge broker. **No internet, registries included** | per-build token: push one branch only |
| 4 | **verify**: Job, Kata | fresh clone of the pushed branch; runs the project's test command | forge broker (read). Nothing else | per-build token, read only |

Then the branch is checked without running it:
- **Secret scan (betterleaks), twice.**
  - **Before the push**, by the build script after the agent exits. This keeps an accidental leak off the fork, which is public. It's best-effort, because it runs where the agent ran.
  - **In verify's init container**, on a fresh clone, before any of the branch's code runs. This is the scan that gates the PR.
  - Both use only betterleaks' built-in rules. A repository's config file is never loaded, its ignore file is pointed at an empty directory, and inline `betterleaks:allow` comments are ignored. In a rehearsal (2026-12-04), an agent committing a key alongside all three evasions was caught before the push.
- **The dispatcher's diff check**, through GitHub's compare API:
  - size limits;
  - a path denylist: CI config (`.github/`, `.gitea/`), `.familiar/`, `go.mod` and `go.sum` (always, for now: the build step can't fetch new modules anyway), and `docs/designs/` (the spec is the owner's; since 2026-12-06, after the almanac build edited its spec to pass a spell checker);
  - the branch must only be ahead of the pinned commit.

If the checks pass, the dispatcher opens the PR, linked to the issue (`Closes #N`) and labelled `verify-passed` or `verify-failed`. Once GitHub CI has run on it (after the owner's `ci-approved`), the dispatcher labels it `ci-passed` or `ci-failed`, and on a failure comments which checks failed. The PR App can read a public repository's check runs as it is; a private one would need `Checks: read`. Tests that fail still get a PR, so the work can be looked at. If the checks fail, it comments on the issue why. The branch stays on the fork: the dispatcher holds only the PR App, which can't delete it, and nothing opens a PR from it.

**Forges: two identities, neither of which can both push and touch the real repository (D42).**

| | GitHub (public repos) | Gitea (private repos) |
|---|---|---|
| Where the branch goes | the repo's fork in a separate GitHub org that holds only forks | a branch in the repo itself |
| Push identity (forge broker) | GitHub App with **Contents: write**, installed **only on the forks org**: it has no access to the real repo at all | Gitea bot, Write collaborator; branch protection on the default branch |
| PR identity (dispatcher) | GitHub App with **Pull requests and Issues: write, Contents: read**, installed on the owner's account for allowlisted repos: it can open PRs, label and comment, but can't push | the same Gitea bot |
| Main branch safe because | the push identity has no access to the real repo, and the PR identity can't push code | branch protection, plus the broker's ref check |

- PRs are opened with `maintainer_can_modify: false`. GitHub refuses the default: the PR App can't grant edit rights on a fork it can't reach.
- **CI on GitHub needs the owner's label.** An App installed on the repo counts as an insider, so the "approve all outside contributors" setting doesn't hold builder PRs (tested 2026-12-04). The fork-PR limits still apply: no secrets, read-only `GITHUB_TOKEN`.
  - Each target repository's CI therefore skips bot-authored PRs unless the event is the `ci-approved` label added by the owner. The PR App adding that label itself is also skipped.
  - The path denylist keeps the builder from changing the workflow that enforces this.
  - The job guard:
    ```yaml
    on:
      pull_request:
        types: [opened, synchronize, reopened, labeled]
    jobs:
      test:
        if: >-
          github.event_name != 'pull_request' ||
          github.event.pull_request.user.type != 'Bot' ||
          (github.event.action == 'labeled' && github.event.label.name == 'ci-approved' &&
           github.event.sender.login == '<owner>')
    ```
- `scripts/check-github-builder-forge.sh` checks the App split end to end against a scratch repository. Rerun it after any change to either App.
- A fine-grained personal access token can't do this: GitHub documents "contribute to public repos where the user is not a member" as unsupported. A classic `public_repo` token could, but it can write to every public repository on GitHub. Both were rejected.

**Approval (dispatcher).**
- Polls every 2 minutes for open issues labelled `build-approved` in an allowlist of repositories.
- **The issue must be opened by Jase, and the label added by Jase**, checked in the issue's timeline. On GitHub anyone can open an issue, but only Jase can start a build. GitHub's REST API doesn't say who last edited an issue body. Only the author and collaborators can edit it, so requiring the author covers that.
- The issue names its design doc on a line of its own, `Design: docs/designs/<name>.md`. The doc must be on the default branch, and the dispatcher pins that branch's head SHA when the build starts.
- **The fork must have upstream's workflow changes.** The push App has no `workflows` permission, so GitHub refuses any push carrying a change under `.github/workflows/`, even one that comes from upstream, and so does GitHub's "sync fork" API. Both were tested 2026-12-04. That refusal is a useful extra layer, because the agent can't push a workflow change at all, so it's kept. The cost is that when upstream's CI changes, Jase clicks **Sync fork** once. The dispatcher checks this before starting, and comments with the link if the fork needs it.
- **The issue text never reaches the agent.** The agent's input is the fixed prompt plus the design doc at the pinned SHA, which Jase merged.
- Labels record state: `build-running`, `build-pr-open`, `build-failed`. One build runs at a time, and the queue order is the order labels were added.
- Builds don't start between 02:45 and 04:45 UTC (the backup and Kopia window, §5.5).

**Revisions: `build-fix` (D46).** To have the builder revise one of its open PRs, the owner adds `build-fix` to it.
- **Checks:** the label must be the owner's, checked in the timeline as for `build-approved`. Fix builds share the one-at-a-time queue and go before new builds.
- **The revision** is the same three Jobs on the PR's branch, starting at its current head. The design doc, read from the PR's own `Implements` line, is still the spec.
- **The agent's extra input** is a feedback file outside the repository, holding:
  - **only the owner's** PR comments, reviews and inline review comments since the last revision. They're trusted, like the design doc; everyone else's text is dropped.
  - **the CI failures on the head:** each failed check's name and the last 50 lines of its log, with timestamps and terminal escapes removed. They're fenced and marked as untrusted program output, to be used as evidence only.
  - The file is capped at 40,000 characters. With nothing new to act on, the dispatcher refuses and says so on the PR.
- **Signing and checks:** the broker signs only the new commits (the token's `base` is the old head). Verify scans the whole PR's commits again, and the diff check covers the whole PR.
- **Afterwards:** a "revision pushed" comment lists the new commits; the next revision's feedback starts after it. The verify label is updated, and `ci-approved` and the old CI result are removed, so CI on the new commits waits for the owner again.
- **Egress:** Actions job logs are served by a redirect to GitHub's blob storage, so the dispatcher (not the build pods) may also reach `productionresultssa*.blob.core.windows.net`.

**Forge broker (D41's borrowed idea)**. A git smart-HTTP proxy in front of both forges.
- It holds the push identity's credentials (the GitHub App key, minting hour-long installation tokens; the Gitea bot token). Each build pod gets an HMAC token from the dispatcher with the repo, the branch `familiar/build-<issue>-<n>`, the build step and an expiry.
- It refuses:
  - any push from a step other than build;
  - any ref other than that branch, tags included;
  - deleting the branch, and more than one ref update per push;
  - any repository other than the token's two.
- A force push onto the build's own throwaway branch is allowed. It can't harm anything, and the agent may push more than once.
- It parses the ref-update commands in the receive-pack request before forwarding.
- It reads the upstream repository anonymously, since GitHub targets are public. It uses the push App's installation token only for the fork.
- **It signs the build's commits** (since 2026-12-04, D45). After a build-step push succeeds, it recreates the pushed commits on top of the token's `base` through GitHub's Git Data API, with the same trees and messages, and force-updates the branch. It answers the build pod only after that. GitHub signs commits an App creates through the API when it fills in the author itself, so the PR carries verified commits from `familiar-builder-push[bot]`, and no key ever sits in the build pod. Anything but a straight line of commits from the base is left as pushed, and logged. Rehearsed against the sandbox fork: two commits came out verified, and verify passed on the rewritten branch.
- It's its own binary, `tools/cmd/forge-broker`, in `familiar-system` (Jase, 2026-12-04), so the push App key and propose-change's Gitea token never share a process. Its tests drive real `git clone` and `git push` through it to `git http-backend`.

**Model access.** A new model-gate role `builder` on its own port, with its own key:
- Models: `claude-sonnet-5-5` and `claude-haiku-5-5` (Claude Code uses Haiku for small background calls). Custom tools only; server tools stay refused, so web search and fetch can't run on Anthropic's side.
- `allowed_betas`: what Claude Code sends, recorded from a test run.
- Budget: **$5 an hour and $10 a day**. With one build at a time and a 1-hour `activeDeadlineSeconds`, that's about $5 a build.
- Claude Code runs with `DISABLE_AUTOUPDATER=1` and `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, and WebFetch and WebSearch are disallowed. All of that is backed by the network policy, which allows nothing else.

**Install-not-publish, structurally.**
- The build step has no route to any registry. Modules come only from the prefetched cache (`GOFLAGS=-mod=mod GOPROXY=off`), so publishing is impossible, not just disallowed.
- **A design that needs a new dependency fails at build.** The agent says so in its output, and the dispatcher reports it on the issue. Jase adds the dependency and re-approves. A dependency-bump mode, where prefetch resolves the new version, comes later.
- This also closes the exfiltration channel an open registry cache would leave: a module path such as `github.com/x/y/@v/<data>.info` would carry data out through the proxy.
- Python waits:
  - Prefetch would have to be wheels only (`--only-binary=:all:`) from a hashed lock file, because a source distribution can run `setup.py` while prefetch has registry access.
  - An "open cache" mode (a read-only pull-through cache per ecosystem) is deferred until a build needs it.

**Builder image** (`builder/Dockerfile`, `ghcr.io/runlevel-six/familiar-builder`).
- Contents: Go, gcc (for `-race`), `golangci-lint`, `misspell`, node, git, make, and Claude Code pinned by `package-lock.json`. Every tool a target's checks need must be in the image, because the build step can't download anything.
- **One image per Go version, matching the target's `go.mod`.** The build step runs with `GOTOOLCHAIN=local`. `golangci-lint` also can't read the compiled packages of a newer Go than it was released for: tested 2026-12-04, Go 1.27.4 with golangci-lint 2.12.2 fails every typecheck. The dispatcher picks the image by the `go` line in `go.mod`, and refuses a version it has no image for.
- **Rehearsed on stormkeep, 2026-12-04:** prefetch (`go mod download`, 297 MB), then `make check`, `golangci-lint`, `node --check` and `misspell` all passed with no network.

**Node and storage.**
- The workspace is one PVC on the `local-nvme` StorageClass (NVMe, not Ceph), reused by every build and wiped by prefetch.
- Each pod runs at PriorityClass `familiar-low`, sized 2 CPU / 4 GiB plus the Kata overhead. `familiar-build` gets its own ResourceQuota.
- Jobs have `backoffLimit: 0` and a TTL after finishing.
- Exit criterion 3 is read from Prometheus for each build window: evictions, and Ceph OSD apply and commit latency.

**Trifecta.**
- **Untrusted input:** the repository's dependencies and existing code.
- **Private data:** the project source, for private repositories only.
- **Channels out:**
  - the model provider, through model-gate;
  - a branch on a fork (GitHub) or on the home Gitea, which only Jase merges from;
  - GitHub CI, which runs only after Jase's label.
- No secret ever sits in a build pod, and every token is scoped to one build and one branch and expires.
- **Residual risk:** the code sent to Anthropic, the same as Jase's own Claude Code sessions.

**Still open:**
- Which repository and design doc to use for the first run.
- Whether the broker lives in propose-change.

### 9.2 Replicating agent-sandboxes on the cluster

agent-sandboxes was built for workstations. What carries over, and how:

| agent-sandboxes capability | Cluster equivalent in familiar | Notes |
|---|---|---|
| k3s inside a VM per workstation | Not needed; the home cluster *is* the substrate | |
| Cilium `toFQDNs` egress allowlist | CNP on the builder Job's namespace | Same policies; reuse from the repo |
| gVisor / Kata (v3 direction) | RuntimeClass on builder pods | Phase 0 decision applies |
| Credential brokering (v3 requirement) | model-gate for model keys; a forge broker that injects a repo-scoped token for git push | Same pattern as Phase 1; generalise the gate |
| Install-not-publish constraint (GitHub/npm/PyPI) | Egress via a caching proxy that permits only GET/fetch to registries | Turns the cooperative v3 constraint into a structural one; candidate to port back to agent-sandboxes |
| Secret fingerprint / attested exceptions | Pre-PR secret scan (betterleaks / detect-secrets) in the Job before push | |
| Mutagen file sync, host CLI | Not needed; workspace is a fresh clone in the pod | |
| Interactive human in the session | **Lost.** Replaced by PR review as the only human gate | The biggest behavioural change; keep PR scope small |
| Concurrent sessions on one working tree | Not needed; one clone per Job | |

### 9.3 Decision gate: build it vs. adopt a runtime
Before implementing the dispatcher, re-evaluate using Spike S1 (§10): if Agent Substrate (or a similar runtime) provides sandbox lifecycle, egress policy and secret injection that fit this cluster with acceptable overhead, prefer adopting it over building the dispatcher's lifecycle management.

**Result (2026-12-04): build it (D41).** Substrate is built for many idle stateful agents on GKE-scale clusters; Phase 4 is one batch Job at a time. Its egress gateway matches hostnames only, so the registry proxy is still needed. Borrowed: credential injection by header replacement at the egress proxy, for the forge broker ([spike report](spikes/agent-substrate.md)).

### Exit criteria
- [x] One design doc implemented end-to-end into a PR I'd merge. **Met 2026-12-04:** stormkeep issue #4 → PR #5. History gained a chosen year and date range, with tests. 22 Sonnet calls cost $0.61. Merged and released as stormkeep v0.3.0.
- [x] No egress outside allowlist; no publish attempts succeed. **Met 2026-12-04:** no Cilium policy drops around the builds; forge-broker forwarded every request and refused none; each build made one push, to its own branch on the fork. The build step has no route to any registry. Prefetch's allowlist gained `storage.googleapis.com` (D44).
- [x] Node stayed healthy during builds (no app evictions; Ceph latency within normal range). **Met 2026-12-04:** no evictions, OOM kills, node pressure or restarts. Ceph OSD apply latency was lower than the same hour the day before.

**Result (2026-12-04): met.** Five findings came from the dry run and the first builds: Claude Code's flag-dependent betas, GitHub refusing App pushes that carry workflow changes, scanners trusting the repository they scan, the Go proxy's storage redirect, and the Go version per image. Details in the [retro](explanation/phase-4-retro.md).

### 9.4 Later: GIDEON as design assistant and coder (D29)

Jase wants GIDEON to do the design and coding work he does today with Claude Code on the custom projects hosted here: talking a design through, writing the design doc, then implementing it. Not yet: this comes after Phases 2 and 4 have given GIDEON the access it needs (read access to the repositories, PRs as the only write path, sandboxed builds), and it is a role of its own, not more work for the watch officer.

**Model:** Opus (claude-opus-5-5 as of 2026-11) whenever GIDEON is on Anthropic's API. Design and code are where the strongest model pays for itself. On another provider (S2), the strongest that provider offers.

**Shape (to design when Phase 4 is done):**
- **Its own model-gate role and key** (e.g. `designer`), with Opus on its allowlist and its own hourly and daily budgets. The watch officer's role stays Sonnet and Haiku only. Today there is one $3/day budget, so a long design conversation could use it up and leave the sweeps and alert triage rejected until midnight UTC; separate roles mean design work can never blind the watch.
- **Its own Hermes profile** (its own SOUL, memory and sessions, audited by memory-auditor like the watch officer's), so design notes don't fill the watch officer's memory, and the watch officer's "be brief, findings first" voice isn't the design partner's.
- **Access as the phases grant it:** reading the project repositories and docs through the Phase 2 forge broker (read scope, limited as D30 says); changes only as PRs Jase merges (D22, §7); code built and tested only in Phase 4's sandboxed Jobs (§9).
- **Trifecta:** repository content (dependencies, issues, upstream code and docs) is untrusted input, so the Phase 3 lessons apply. Private data is the projects themselves; the outward channels stay Matrix to Jase and PRs. Nothing here may reach the internet beyond what Phase 4's egress allowlist permits.

**Prerequisites:** M2 and M4, and a budget for Opus sessions agreed before the role exists.

### 9.4a Designer: shape (decided 2026-12-05, D48)

**Retired 2026-12-10 (D71):** JETHRO is gone; the front door's design sessions (§9.6, milestone 2) do this job, with the same repo-read, drafts and Open PR path. What follows is the record of JETHRO as built.

M2 and M4 are met, so this is the next phase. The designer is a separate agent (D33) that talks a design through with Jase and writes the design doc. Phase 4's builder then implements it. **It never starts a build:** `build-approved` and `build-fix` stay Jase's labels.

**Status, 2026-12-05: built and live.** JETHRO runs beside GIDEON, with [repo-read](reference/repo-read.md) and model-gate's `designer` role ([JETHRO reference](reference/jethro.md)).
- **First conversation:** it listed its 20 repositories and explained how stormkeep's History page gets its data, end to end. It made 9 repo-read calls and gave file and line references; every claim spot-checked was correct, and it marked the one function it hadn't read as unconfirmed. Cost: 8 model calls, $0.34. No refused traffic.
- **First real design (stormkeep's almanac), 2026-12-05:** good design work (it read the code, caught a horizon-height flaw and its own privacy slip, found the builder's dependency rule in familiar's code) but two process gaps. It didn't consider a library, because the SOUL said only "no internet" about the builder; fixed in the SOUL. And a 38 KB doc arrived split across replies and Matrix messages, which led to D49 and the [drafts](reference/drafts.md) service.
- **Exit criterion met 2026-12-06 (M5):** the almanac went from conversation to a draft, a design PR, a build from the doc alone (stormkeep PR #9) and release v0.4.0 ([retro](explanation/phase-5-retro.md)).

What bring-up found:
- **The watch officer's label would have leaked private code.** `familiar/kind: tool-server` is how GIDEON reaches tool servers, so repo-read uses `designer-tool` and admits only `familiar/role: designer`.
- **Guardrail alerts named for the new pieces were visible to GIDEON.** `RepoReadDown` comes from `absent()`, so it has no namespace label. The same gap had left `ForgeBrokerDown`, `DispatcherDown`, `LogKeeperStale` and `ArgusStale` visible since their phases. metrics-query now hides every familiar alert family by name, and a test fails if a new alert in `deploy/familiar` is neither hidden nor listed as operational.
- **The tools image has no `git`,** so repo-read fetches commit tarballs through the API. Egress is `api.github.com` and `codeload.github.com`, not `github.com`.
- **A MAS race:** a compatibility token issued in the same second as `register-user` created its session while MAS's device sync was already running. The device never reached Synapse, and the bot got "Token is not active". The fix was to end the session and issue a new token.
- **Approved memory writes looked like unexpected files.** They pass through `pending/memory/`, which the auditor inventoried in `files/`, so each one also fired the warning-level `ControlStateChanged`. That included GIDEON's, three times on 2026-12-03. They're now recorded under `memories/`.
- **Hermes rewrites `config.yaml` once, on an agent's first message,** to record that it offered to build a profile. That shows up as config drift until the next restart.

**The flow:**
1. Jase and the designer talk in a Matrix DM.
2. The designer reads the project's code and docs through a read-only tool.
3. It drafts `docs/designs/<name>.md`.
4. The doc reaches the repository:
   - **(A)** Jase commits it, from the text the designer sends; or
   - **(B)** the designer opens a design PR that may touch only `docs/designs/`.
5. Jase merges, opens the issue and adds `build-approved`.
6. The builder implements it (§9.1a).
7. Jase reviews and, if needed, comments and adds `build-fix`.

| Part | Proposed |
|---|---|
| Agent | Hermes, its own Deployment in `familiar-agents` under Kata. Its own `config.yaml`, SOUL (a design partner's voice, not the watch officer's), memory and sessions on its own volume, audited by memory-auditor. Every web, search and messaging plugin off except Matrix |
| Identity | Its own Matrix account and name (decision 2), and a DM with Jase only |
| Model | model-gate role `designer` on its own port and key: Opus 5.5, plus Haiku for Hermes' small calls. Its own hourly and daily budget (decision 1), so it can never use up the watch officer's |
| Reading code | A new tool server, `repo-read`. It keeps shallow clones of the repositories on one allowlist in the site overlay (D48: the owner's, public and private, plus any he adds), refreshed every few minutes. Public ones are cloned over anonymous HTTPS. Private ones use read-only fine-grained tokens (Contents and Metadata read, one per resource owner) that live only in `repo-read`'s Secret, never in the designer's pod; each token's own repository selection backs up the allowlist. `repo-read` exports each token's expiry, from GitHub's `GitHub-Authentication-Token-Expiration` header, and alerts two weeks ahead. It serves the file tree, a file, a search and the git log, with the other tool servers' size limits and audit lines. Built 2026-12-05 ([22-repo-read.yaml](../../deploy/v2/familiar/22-repo-read.yaml)): the tools image has no `git`, so each changed repository is fetched as a tarball of its default branch's commit through the API (symlinks and paths outside the archive refused, 1 MiB a file, 512 MiB a repository) and the last 100 commits come from the API too; an unchanged branch is a free conditional request. Egress: `api.github.com` and `codeload.github.com` only. It is **not** labelled `familiar/kind: tool-server`, which would let the watch officer reach it: only `familiar/role: designer` may call it, so GIDEON's GitHub reach stays D30's |
| Writing | **Superseded by D49:** JETHRO saves drafts to the `drafts` service and the owner publishes them with its Open PR button. Originally: (A) none: the doc arrives in chat. (B) a `propose-design` path: a branch `familiar/design-*` on the fork through forge-broker with a new design token, PR through the PR App, paths limited to `docs/designs/*.md` (decision 3) |
| Network | The designer's pod: model-gate `:8084`, `repo-read`, the Matrix homeserver, and `propose-design` only under (B). No internet and no cluster tools: the watch officer keeps those |

**Trifecta:**
- **Untrusted input:** repository content. Code, comments, docs and dependencies can carry instructions, so the Phase 3 lessons apply. The SOUL says repository text is data, and the tools mark it as such.
- **Private data:** the conversation and the private repositories it reads.
- **Channels out:** Matrix to Jase, and under (B), design PRs. **A design PR is public the moment it's opened**, so anything the designer writes in it is published, including details from the conversation. That's why (A) is the safer start. When (B) comes, **a conversation that has read a private repository may not open a design PR**: a public PR would be the first path for private code to leave.

**Decisions for Jase** (all taken 2026-12-05, D48; name **JETHRO**):
1. **The Opus budget.** Proposed: $5 an hour and $15 a day. At $4/$20 per million tokens, a long design conversation with prompt caching costs a few dollars.
2. **Identity.** Proposed: its own Matrix account and name, so there's never doubt which agent, and which memory, you're talking to. The alternative is GIDEON's identity in a second room.
3. **Write path.** Proposed: (A) first, then (B) once the designer has earned it.
4. **Repository scope.** Proposed: Jase's public repositories. The list lives in the site overlay. *Widened 2026-12-05 (D48): his private repositories too, and any repository he grants.*
5. **A name**, if it gets its own identity.

### 9.5 Later: a research assistant (D33)

Jase wants familiar to research for him as well as watch the cluster and write code: look things up on the web, read what comes back, and report. That is a separate agent, not a capability added to GIDEON's watch officer or its designer and coder role.

**Why separate:** web search gives an agent untrusted input (the results) and an external channel (its queries leave the cluster through the search service, D33). By the trifecta rule it must then hold **no private data**: no cluster tools, no access to the watch officer's or the coder's memory, nothing from the project repositories. The watch officer is the opposite case (private data, no outward channel but Matrix to Jase), and the coder sits between them under Phase 4's sandbox and egress allowlist.

**Shape (to design when it's taken up):**
- **Its own model-gate role, key and budget**, so research can't use up the watch's budget, and its own allowlist of models.
- **Its own Hermes profile, `config.yaml`, SOUL and memory**, audited by memory-auditor. Only its config enables the web-search toolset and a search provider. The other agents keep every web and search plugin disabled, so turning search on is a change to one agent's config, never a side effect for the others.
- **Its own pod and network policy**: egress to model-gate and to one search service (a self-hosted metasearch engine in the cluster), nothing else. No route to the tool servers, the other agents or their data.
- **Hand-offs through a schema**, the Phase 3 pattern: what it finds reaches Jase directly in Matrix, or reaches another agent only as structured output a deterministic validator has checked, never as raw text.
- **Queries are a leak path by design.** Whatever it searches for leaves the cluster, so it must not be told anything private to search with. A request from Jase that includes private details is his call; the agent must never pull private details in from elsewhere.

**Prerequisites:** M3 (the quarantined reader's lessons on untrusted input and schema hand-offs).

### 9.5a Research assistant: shape (decided 2026-12-06, D50)

**Paused 2026-12-06 (Jase); superseded by §9.6 (D54–D67):** not built while familiar's overall shape is reconsidered (one front door, sessions per phase, a model-agnostic engine; see S4). `web-search` and `web-read` are expected to carry over; CALEB as a separate identity may not.

M5 is met, so this is the next phase. A separate agent (D33) that researches a
question for Jase: it searches the web, reads the pages that matter, and reports
with sources. **Search alone isn't research** (Jase, 2026-12-06): for "what do
Cilium 1.21's routing changes mean for my setup", the answer is in the project's
own documentation and release notes, not in search snippets. So the assistant
searches by default, and **reads the sites Jase approves**.

**The flow:**
1. Jase asks a question in a Matrix DM.
2. The assistant searches through a search broker (the site's SearXNG) and
   gets titles, links and snippets.
3. To read a page, it asks for it through a fetch broker. A page on an approved
   site is fetched; anything else is refused, and the assistant asks Jase for the
   site in chat, saying why (*"docs.cilium.io: the routing reference and the 1.21
   upgrade notes"*).
4. Jase approves or declines the site on an approvals page behind Authelia,
   like the drafts page, choosing how long it holds: for this research, for N
   days, or permanently.
5. The assistant reads, then reports in chat, citing each claim's page. A long
   report goes to the drafts page as a document, not into the chat (D49's lesson).

| Part | Proposed |
|---|---|
| Agent | Hermes, its own Deployment in `familiar-agents` under Kata, `familiar/role: researcher`, its own `config.yaml`, SOUL, memory and memory-auditor. Every plugin off except Matrix; **no** tool servers of GIDEON's, no repo-read |
| Identity | **CALEB** (D50): its own Matrix account, DM with Jase only |
| Model | model-gate role `researcher` on its own port and key: Sonnet, Haiku for side tasks, $2 an hour and $6 a day (D50) |
| Search | A **search broker** (`web-search`, `familiar-tools`): takes a query, asks the site's SearXNG for results in JSON, returns titles, links and snippets, marked as untrusted. It reaches only SearXNG, inside the cluster; SearXNG's engines are what leave the cluster. Rate-limited |
| Reading | A **fetch broker** (`web-read`, `familiar-tools`): `fetch(url)` for approved sites only, enforced by the broker alone (D50: option A). GET over HTTPS, no cookies or credentials, a fixed user agent, redirects only within approved sites, size and time limits, HTML reduced to text (standard library only, like every broker). Results marked untrusted. `request_site(site, reason)` files a request for Jase. How its egress is enforced is decision 3 |
| Approvals | Kept by the fetch broker. A page behind Authelia (two-factor, the owner only) lists pending requests with the assistant's reason, and the approved sites with their expiry; Jase approves for this research, N days or permanently, and can revoke. A standing list in the site overlay holds sites approved for good (decision 4) |
| Output | Matrix to Jase. Long reports as documents on the drafts page, which never publishes them anywhere (no Open PR route for reports) |
| Network | The researcher's pod: its model-gate port, the two brokers, the Matrix homeserver. Nothing else, and no route to the other agents, their brokers or their data |

**Trifecta:**
- **Untrusted input:** everything it searches and reads. Anyone can write a page
  or game a search result, so injection is expected, not exceptional.
- **Private data:** none from the cluster or the projects: no cluster tools, no
  repositories, no other agent's memory. What remains is the conversation itself,
  which Jase writes.
- **Ways out:** its search queries (through SearXNG's engines) and the URLs it
  fetches. Both carry text the model chose, so **anything in the conversation can
  leave in a query**. That is acceptable only because the assistant holds nothing
  private but what Jase tells it: the SOUL says never to put private details in a
  query, and the doc says plainly that what Jase types may end up in a search.
  The fetch allowlist bounds *where* a URL can go; injected text can steer it only
  among sites Jase approved.

**Hand-offs to the other agents:** none at first. If JETHRO should use a
finding, Jase passes it on: JETHRO holds private code, and research text is
untrusted input, so a direct path would complete JETHRO's trifecta. A later,
structured hand-off (the reader's pattern: fixed fields, validated in code) is
possible if this proves worth it.

**Prerequisites in the site:** SearXNG's `json` output format (done 2026-12-06),
its network policy opened to the search broker, and a Matrix account. The
workspace's monthly cap is raised to about $75 (done).

**Build plan** (approved 2026-12-06; nothing built yet). In order, each step
tested and deployed before the next:
1. **`web-search`** (`tools/cmd/web-search`): MCP `search(query, limit)` → the
   site's SearXNG JSON API; titles, links, snippets marked untrusted; rate limit;
   audit lines. Manifest with its own label (not `tool-server`), ingress from
   `familiar/role: researcher` only. Site: open SearXNG's network policy to it.
2. **`web-read`** (`tools/cmd/web-read`): MCP `fetch(url)` and
   `request_site(site, reason)`; the allowlist and approvals (24 h default, N days,
   permanent, revoke; standing list in the overlay); the URL checks D50 lists,
   with a test suite of the classic bypasses first; HTML to text, standard library
   only; a refusal metric and alert. Web side for approvals behind Authelia, as
   drafts does (its own host, Authelia two-factor rule, `traefik` class Ingress).
   Egress: HTTPS to the internet (D50, option A); DNS any name.
3. **model-gate role `researcher`** (:8085, Sonnet and Haiku, $2 an hour and $6
   a day, its own key in `model-gate-keys`: add it with a `stringData` patch
   before applying, since a missing key stops model-gate).
4. **CALEB**: Matrix account (register, wait, then issue the token: the MAS race),
   SOUL (research with sources; never put private details in a query; ask for
   sites with a reason; long reports with `save_draft`), Hermes config from
   JETHRO's with the two brokers and drafts, Deployment and its memory-auditor
   in `familiar-agents`, quota headroom checked (memory *requests*, not use).
   drafts: allow reports from the researcher, never publishable.
5. **First research:** the Cilium 1.21 routing question, end to end.

**Decisions for Jase** (all taken 2026-12-06, D50; see the decision log for what was chosen):
1. **A name**, if it gets its own identity (proposed: yes, like JETHRO; the
   Biblical theme).
2. **Model and budget.** Proposed: Sonnet with Haiku for side tasks, $2 an hour
   and $6 a day. Research reads a lot of text, and Sonnet's price per token makes
   that affordable; Opus stays the designer's. Also: the workspace's $42 monthly
   cap is now below the roles' combined daily budgets (see
   [budgets](explanation/budgets-and-model-routing.md)) and should be raised or
   split before a fifth role is added.
3. **How fetch egress is enforced.**
   - **(A) The broker enforces the allowlist,** and its network policy allows
     HTTPS to the internet. Approvals take effect at once. The broker is the only
     check, so a bug in it is a bug in containment. It would be the first familiar
     component with general outbound HTTPS.
   - **(B) Cilium enforces it too:** each approved site is also added to the
     broker's DNS-limited network policy, which Jase applies (familiar can't
     change its own policies, by design). Two independent checks, but every
     approval needs an apply.
   - Proposed: **(B) for standing approvals, (A) for "this research" ones**,
     with the broker still checking everything, so day-to-day approvals are a
     click and permanent ones get the second lock.
4. **Default approval scope.** Proposed: "for this research" (24 hours), with
   N days and permanent as choices on the page.
5. **Reports:** in chat only, or long ones as documents on the drafts page.
   Proposed: the drafts page, read-only for reports.

### 9.6 One front door: sessions per phase (adopted 2026-12-07, D54–D67)

The full design is [one-front-door.md](proposals/one-front-door.md); this is the summary. It came from a brainstorm on 2026-12-06 about the friction between the agents: containment costs almost nothing day to day, but the walls *between* stages (a separate agent, DM and memory per stage, Jase carrying context between them, and no agent at all for deploy or evaluation) make research → design → build → deploy → evaluate a 15–20-step manual relay.

- **One front door of our own (D54):** a web UI behind Authelia and a terminal client with the same abilities, both windows onto sessions that live in the cluster. What Jase sees and what a session reads are separate, so digests, alerts and untrusted reports can be panels no session loads. Notifications through a self-hosted push service (D55).
- **A replaceable engine behind ACP (D56):** a supervisor of ours in each Kata session pod runs the engine, Goose (D52), and owns crash recovery, approvals and the event log that lets clients reattach.
- **Session profiles (D57–D60):** plan, research, design, design-public, build, deploy, evaluate and watch. A profile fixes what a session reads, writes, reaches and spends, and its exit gate; it never changes during a session.
- **Work in git (D61, D68):** one private repository per project in the Gitea organization `work`, a project registry, a standing upkeep project per app. A gate is a merge; merging to main is Jase's endorsement, except research, which stays untrusted until he promotes excerpts.
- **Deploy through D53 (D62)**, all repositories merged by Jase for now. **Evaluate with checks run by code (D63–D65).**
- **Migration in seven milestones (D66),** each with a gate; nothing live is switched off before its replacement passes. Milestone 0 (S4 and GitOps) is done; milestone 1, the thinnest slice, passed on 2026-12-09. The small-business assistant waits until this is validated (D67).

## 10. Spikes (time-boxed, separate from the phases)

### S1 — Agent Substrate evaluation (time box: 2 evenings)
**Done 2026-12-04 as a desk review: not adopted (D41). [Report](spikes/agent-substrate.md).** The idle footprint wasn't measured; the decision doesn't depend on it.

Context: Google is donating Agent Substrate (and gVisor) to the CNCF at Sandbox maturity. It separates stateful agent "Actors" from pre-warmed "Worker" pods and snapshots/resumes Actor state. Its stated design target is very large scale and density, which a single-node home cluster doesn't need. Its potential value here is suspend/resume for idle agents, gateway-style egress and secret injection, and its relevance to agent-sandboxes.

Questions to answer:
- [ ] Control-plane footprint on a single node (CPU/RAM at idle)
- [ ] Isolation backends: gVisor and Cloud Hypervisor are documented; does it work with the Phase 0 runtime choice? Kata support?
- [ ] How egress rules and secret injection are actually enforced (CNI-dependent? own proxy?)
- [ ] Governance: what's in the CNCF project vs. the separate Agent Executor (AX) layer
- [ ] Could it replace the Phase 4 dispatcher? Could it serve as an agent-sandboxes v3+ backend?
- [ ] Does Hermes (incl. the reported Hermes Enterprise work) run on it?

Output: `docs/spikes/agent-substrate.md` with a recommendation.
Also worth a look later: NVIDIA's OpenShell (also donated to the CNCF; policy enforcement around the agent using Cedar). Not yet researched.

### S2 — Model swap (late Phase 1 or Phase 3, time box: 1 week)
Switch one role to a non-Anthropic provider through model-gate. Purpose: separate framework behaviour from model behaviour, since the email assistant must stay model-agnostic.

### S3 — Parking idle agents (time box: one evening for the test; the build waits on it)
**Tested 2026-12-06: negative. Parking is not being built (D51).** Not built. The idea borrowed from S1 (D41): suspend an idle agent and resume it on demand, without Substrate. An agent's state is already on its PVC (memory, sessions, `state.db`, drafts), so there's nothing to snapshot: scale the Deployment to 0 and back.

Why it might matter: each resident Hermes costs about 0.8 GiB of requests (JETHRO idles at ~480 MiB, plus ~320 MiB of Kata overhead, plus its memory-auditor). The `familiar-agents` quota (5 GiB requests) was sized for two Hermes, and CALEB is the third. At node level it doesn't matter (about 12 GiB used of 31).

Which agents: **JETHRO and CALEB**, which have no cron (`cron_mode: deny`) and are used only in conversation. **Not GIDEON** (15-minute alert check and 4-hour sweep) and not ARGUS (small; saves little).

**Result (2026-12-06, JETHRO, live cluster):** scaled to 0 at 14:21:52Z; Jase sent a DM to JETHRO while it was down; scaled back up. JETHRO was ready about 60 s after its pod was created (14:22:18Z to 14:23:18Z; the exact start is approximate because the pod was created before the scale command). At 14:23:07Z the logs show a Megolm inbound-session lookup, so it saw an encrypted event, but it made **no model call** (no `designer`-role request in model-gate for 15 minutes after wake) and **never replied**; Jase confirmed no reply in Element. So Hermes does not process Matrix messages sent while it was down, and a doorbell would have to re-deliver the message, which means holding it, decrypting it and replaying it to the agent. That is more machinery than the saving (about 0.8 GiB of requests per agent) justifies. Not checked: whether the event was undecryptable (the room keys arrived after the message) rather than ignored.

Shape that would have followed a pass:
- **Controller:** scales a role to 0 after N idle minutes, from model-gate's per-role call metrics (the same signal as the "no model call in 5 hours" alert).
- **Doorbell:** a separate Matrix bot account in the agent's DM, with no model, no tools and no private data. On a message from Jase it patches `deployments/scale` for the named agents and replies "waking JETHRO…". RBAC: `patch` on `deployments/scale`, `resourceNames` listed, nothing else.
- **Parked is not killed.** `replicas: 0` is the kill switch. Parking is marked with an annotation (`familiar/parked: "true"`); the controller and doorbell act only on parked agents and never override an unmarked 0. The parked state needs its own metric so it's visible, since the existing `Down` alerts compare spec to available replicas and stay quiet at 0.
- **Trade-off:** a cold start of a Kata VM plus Hermes, probably tens of seconds on the first message.

**The test comes first (5 minutes, needs Jase):** does Hermes process Matrix messages sent while it was down? Hermes holds a Matrix sync connection and open connections don't survive suspension, so this decides everything else.
1. `kubectl -n familiar-agents scale deploy/jethro --replicas=0`
2. From Element, send JETHRO a DM: "ping while parked".
3. `kubectl -n familiar-agents scale deploy/jethro --replicas=1`, wait for ready, and time it.
4. Record: whether it answers the parked message unprompted, how long the cold start took, and whether the E2EE session still decrypts (device keys are on the PVC).

If it replies to the parked message, the doorbell can be dumb (wake only; Hermes catches up). If it doesn't, the doorbell would have to wake it and then re-deliver, which is more design, and parking probably isn't worth it.

Build only if the test passes **and** the quota is the constraint. Otherwise raise the quota and park nothing.

### S4 — Agent engine, hands-on (time box: two evenings; approved 2026-12-06)
**Done 2026-12-06: Goose (D52).** Report: [engine-hands-on.md](spikes/engine-hands-on.md); harness in `spikes/s4/`. Both engines worked behind the same supervisor over ACP. On the builder job (stormkeep's almanac, build 8's prompt) Goose, OpenCode and Claude Code all passed verify, and a blind review ranked Goose first, all three mergeable. The cluster resources were torn down and model-gate reverted. The plan as approved follows.

**Why:** a brainstorm on 2026-12-06 (the proposal comes later) points familiar towards one front door of our own (web and terminal clients on the same sessions), sessions scoped to a phase, and an engine that is model-agnostic and replaceable. The desk research ([engine-desk-research.md](spikes/engine-desk-research.md)) proposes the Agent Client Protocol (ACP) as the contract between our session service and the engine, with a small Go supervisor of ours in each pod, and **Goose** and **OpenCode 2** as the candidates (Hermes kept for the existing Matrix agents). Subscriptions don't change the choice ([subscriptions.md](spikes/subscriptions.md)): the engine runs on API credits through model-gate. The answer applies to the builder too.

**Setup (Jase approved the admin kubeconfig for this spike, 2026-12-06):**
- A temporary `familiar-spike` namespace: its own ResourceQuota, Kata RuntimeClass, default-deny Cilium policy (model-gate's spike port and kube-dns only, plus whatever a test opens on purpose), no ServiceAccount token, restricted Pod Security. Torn down afterwards. It keeps the spike out of the tight `familiar-agents` quota.
- A model-gate role `spike`: Sonnet and Haiku, about $3 a day, its own key added to `model-gate-keys` with a `stringData` patch **before** the config change (a missing key stops model-gate).
- Images for Goose and OpenCode 2, pinned by digest, release attestations checked before building.
- Before applying anything: node memory requests, no build running, not in the backup window.

**Questions, scored the same way for both engines:**
1. Every outbound call each engine makes (Goose's `models.dev` fetch, OpenCode 2's undocumented ones), and whether it hangs or breaks when they're refused.
2. Whether every side call (titles, compaction, model-judged approvals) goes through model-gate, and whether `max_tokens` needs a clamp.
3. Driving a session over ACP from a test client: attach, detach, reattach and replay.
4. The pod dies mid-tool-call: is the turn re-run, is a pending approval lost, does the session reload from the volume?
5. A per-tool rule that forces a human approval through ACP, including with no client attached.
6. Non-root, read-only root filesystem, all state on the volume.
7. A builder run against stormkeep with no internet and a prefetched module cache, compared with `claude -p` on the same design doc.
8. Idle and busy memory under Kata.

**Output:** a report in `docs/spikes/`, a decision-log entry, and the namespace, role and key removed.

## 11. Decision log

| # | Decision | Date |
|---|---|---|
| D1 | Hosted models only; Claude via API (my Console account) is the default for all phases, with a ~1-week swap of one role to another hosted provider (S2); local models out of scope for the pilot | 2026-11-19 |
| D2 | **Changed by D56 (2026-12-07):** session pods run the engine chosen in D52; Hermes stays only until the watch moves (§9.6, milestone 5). Hermes Agent for watch officer and reader (persistent-agent evaluation + email-assistant rehearsal); builder uses existing coding agents | 2026-11-19 |
| D3 | The agent holds no credentials; brokers (model-gate, tool servers) hold them | 2026-11-19 |
| D4 | Custom minimal model-gate rather than LiteLLM | 2026-11-19 |
| D5 | Alertmanager remains the primary alert path; the agent is advisory | 2026-11-19 |
| D6 | Phases ordered by risk; each widens one dimension | 2026-11-19 |
| D7 | Agent Substrate evaluated as a spike, not adopted as the foundation | 2026-11-19 |
| D8 | Personal infrastructure only; no work systems | 2026-11-19 |
| D9 | Phase 0 split into Tier A (must-have) and Tier B (deferred); see §5.0 | 2026-11-19 |
| D10 | Kata chosen over gVisor (bare metal, `/dev/kvm` present) | 2026-11-19 |
| D11 | Infrastructure maintenance (containerd, kubelet, Cilium, OS) done as Phase 0 item A3, after backups and before Kata | 2026-11-19 |
| D12 | Backups: NVMe local tier (automated) plus external SSD off-node copy (manual, before each window); `/storage` excluded (dying disk); the media library excluded (replaceable); automated off-node backups deferred to Tier B | 2026-11-21 |
| D13 | Backup tooling: Kopia standalone (filesystem repo on the NVMe) plus etcdctl snapshots now; Velero + Garage as the future state after Ceph expansion, more nodes, or Phase 2; MinIO ruled out (community edition archived) | 2026-11-21 |
| D14 | No node reboots and nothing touching `/storage` until the `/storage` data recovery is finished (weeks). Node-level changes must work with at most a kubelet or pod restart, or wait | 2026-11-22 |
| D15 | Enable the kubelet's `cgroupsPerQOS` (and default node-allocatable enforcement) by removing `--cgroups-per-qos=false --enforce-node-allocatable=` from `kubeadm-flags.env`, deferred to the first reboot after the `/storage` recovery. A no-reboot staged migration was considered and rejected: unsupported, leaves a mixed cgroup layout, small risk of needing a reboot to recover. In-place pod resize stays off-limits until then (#137993) **Extended 2026-11-22 (A3):** the same window also sets containerd's runc `SystemdCgroup = true` to match the kubelet's `systemd` cgroup driver (currently mismatched), rewriting `config.toml` in the current format. All three changes go together, followed by the reboot **Done 2026-11-23** in a shutdown window for disk maintenance (the node was powered off, not rebooted). Verified after boot: kernel 6.8.0-149, the kubelet on the systemd cgroup driver with `CgroupsPerQOS: true` and node-allocatable enforcement, pods under `kubepods.slice`, containerd `SystemdCgroup = true`, no kubelet panics, every workload back. The in-place resize bug's trigger is gone. Two benign boot effects: one kubelet restart because it started before containerd's socket was ready, and a few "failed to read memory.max" errors while pod cgroups were being created. | 2026-11-22 |
| D16 | Rook requests: mon CPU lowered to 250m (done 2026-11-22). The mgr (500m) and OSD (1 CPU each) requests stay as they are until A4 monitoring can watch the effect **Updated 2026-11-23:** with 23.5 h of data (§5.5), CPU requests lowered via `rook-ceph-cluster` Helm revision 15: OSDs 1 → 250m, mgr 500m → 100m, mons 250m → 100m, collectors 10m, exporter 25m (memory unchanged). Rook restarted the second OSD 11 s after the first came back, causing 30 s of `HEALTH_ERR` with 15 unfound objects, all recovered: `local/docs/incidents/2026-11-23-ceph-unfound-objects.md`. `upgradeOSDRequiresHealthyPGs: true` set (revision 16). Then CSI plugins and operator via `rook-ceph` Helm revision 4 (chart v1.14.7 unchanged): sidecars 10m, plugins 25m, operator 50m. **Node CPU requests 8.66 → 4.03 of 12.** CephFS CSI turned off (`rook-ceph` revision 5; nothing used CephFS) and the orphaned `rook-cephfs`/`rook-cephfs2` StorageClasses deleted (YAML kept in the private cluster export). | 2026-11-22 |
| D17 | No external alert delivery and no cloud dependency for monitoring: this is a home lab, and not being able to reach it is itself the signal. Alertmanager routes everything to its `null` receiver; alerts are read in the UI/API. The dead-man's switch is a checker on a LAN machine (laptop, later Raspberry Pi) that polls Alertmanager. Replaces the healthchecks.io plan; revises D5 | 2026-11-22 |
| D18 | Cilium L7 proxy enabled (it was explicitly off), because `toFQDNs` policies are rejected and fail open without it. Adds the `cilium-envoy` DaemonSet. Policy-writing rules in §4.3 | 2026-11-22 |
| D19 | Messaging channel (Q8): a self-hosted Matrix homeserver in the cluster, federation off, reachable only from LAN/VPN at first (client-facing hosts public since 2026-12-01, see D21); Hermes uses its Matrix gateway with `MATRIX_E2EE_MODE=required` and `MATRIX_ALLOWED_USERS` set to Jase only. The agent's egress then has no internet destination besides model-gate, so the trifecta's external channel is a server we run. Chosen over Telegram (cloud, no E2EE for bots), Signal (needs a second number; a linked device would put Jase's whole account in the agent pod) and ntfy (topic name is the only identity). The homeserver may later also serve friends and family, which makes its own hardening and backups matter beyond familiar | 2026-11-22 |
| D20 | Model routing for the watch officer (Q9): three tiers. (1) **Alert check every 15 min, no model:** a cron pre-run script reads firing alerts (Prometheus `ALERTS` via the metrics-query tool server) and prints `{"wakeAgent": false}` unless a new alert is firing, in which case a Sonnet-pinned job triages it. (2) **Health sweep every 4 hours on Haiku:** a cron job pinned to Haiku 5.5 that ends with `[SILENT]` when healthy and otherwise reports to Matrix. (3) **Conversations on Sonnet 5.5** (the default model); escalation from a Haiku finding is Jase replying in Matrix. Opus is not in model-gate's allowlist. The agent cannot repoint a job's model (only `pinned=true`), and model-gate's allowlist enforces it anyway. Rejected for now: Haiku delegating to a Sonnet subagent (needs the `model_map` delegation plugin; inheritance of the custom model-gate provider is unverified) | 2026-11-22 |
| D21 | Matrix homeserver (D19): **Element Server Suite Community** (`element-hq/ess-helm`: Synapse, Matrix Authentication Service (MAS), Element Web; Element Call off unless wanted), federation off, in its own namespace. **Access goes through Traefik** (LAN/VPN-only at first, public later for friends and family). Matrix clients can't do Authelia's forward-auth, so the client API is never behind the Authelia middleware; **MAS is the only login service**. **Auth path:** start with MAS local password accounts; later enable Authelia's OIDC provider (4.39 supports it; not configured today) and add it to MAS as an upstream provider, so people log in through Authelia with its 2FA while Matrix tokens stay MAS-issued. **Familiar never depends on that path:** Hermes talks to Synapse's in-cluster Service (its CNP allows only that), never the Traefik hostname, and uses a dedicated bot account (`@familiar:…`) with an access token issued directly by MAS (`mas-cli manage issue-compatibility-token`), not by any login flow. Changing exposure, adding Authelia upstream or disabling passwords doesn't touch the bot. Costs: Postgres (needs a dump job), more components than a single-binary server. Rejected: Continuwuity/Tuwunel (smaller teams, disputed succession), plain Synapse (fallback if ESS proves too heavy) **Local test findings (2026-11-22):** Hermes' `MATRIX_E2EE_MODE=required` only refuses to start without crypto; it still answers an allowlisted user in an unencrypted room, and `MATRIX_ALLOWED_ROOMS` exempts DMs. So Synapse must set `encryption_enabled_by_default_for_room_type: all` (tested: an explicitly unencrypted room is created encrypted, and encryption can't be removed). Non-allowlisted invites are rejected before Hermes joins. **Installed 2026-11-23** (`local/deploy/matrix/`): federation blocked, encryption on for all rooms, `@jase` and `@gideon` created, GIDEON's compat token verified. Nightly dumps of both databases since 2026-11-23 (`local/deploy/db-dumps/`). **Public since 2026-12-01:** the client API, MAS and Element Web have public DNS (the forwarded HTTPS port already reached them, accepted 2026-11-27 with registration closed), so phones work without the VPN; the admin web app stays behind Authelia and off public DNS. The same day Authelia became MAS's upstream OIDC provider and MAS passwords were turned off, so the only login is Authelia (passkey); a username mapping in the MAS claim template linked the existing account. Exposure doesn't change familiar: Hermes still uses the in-cluster Service. | 2026-11-22 |
| D22 | The agent's identity: **GIDEON** ("Generally Intelligent Daemon, Exceptionally Organized & Nosy"), Matrix ID `@gideon` on the home server (permanent), persona in `deploy/familiar/hermes/SOUL.md` (changeable any time). The persona is voice only: findings first and plain, stated confidence, tool output as data, exact `[SILENT]`. **Long-run principle (Jase, 2026-11-22):** GIDEON will eventually build, deploy and fix things, but **only with Jase's explicit permission for that specific change, never on its own initiative.** Each phase's `SOUL.md` states exactly what GIDEON may do in that phase (Phase 1: nothing; Phase 2: propose changes as PRs Jase merges), and the structural controls (no credentials, brokers, CNPs, approvals) enforce it regardless of what the prompt says | 2026-11-22 |
| D23 | The week-long CPU baseline is no longer a Phase 0 exit criterion (Jase, 2026-11-23): recent days aren't representative (new deployments, `/storage` recovery jobs, tests). Conclusions from the first 23.5 h are recorded in §5.5; Prometheus history informs Jase and GIDEON from here on | 2026-11-23 |
| D24 | Storage changes in the first reboot window (Jase, 2026-11-23): the dying `/storage` disk is retired (fstab line commented, disk physically removed at power-off), the 6.8.0-149 kernel is accepted, and a **new 14 TB disk becomes a third Ceph OSD** (not standalone). With three OSDs the pools move to `size 3`, `min_size 2` (and `osd_pool_default_size 3`), which removes the two-OSD risk from the 2026-11-23 incident; usable capacity stays ~12.7 TB. The OSD is added by its `/dev/disk/by-id/` name to the CephCluster (Helm values), after the reboot is verified and after the Rook operator upgrade (planned 2026-11-24). Runbook: `local/docs/runbooks/reboot-window.md` §5b **What the 2026-11-23 window did:** `/storage` was *not* retired. Its recovery continues, so it is no longer mounted at boot and is brought back deliberately when needed. The new disk was added as the third OSD in the same window, ahead of the Rook upgrade; the pool size change follows separately. | 2026-11-23 |
| D25 | Cilium socket load balancing in the host namespace only (`socketLB.hostNamespaceOnly=true`, Helm revision 13), found while testing Kata (A6). Socket LB was on for pods too, so ClusterIPs were translated only for connections made in the host's kernel; Kata VMs have their own, and their ClusterIP traffic left the node untranslated. Now pods, VM or not, are translated per packet at their interface. runc pods behave the same; the FQDN test passes under both runtimes. The `cilium-config` ConfigMap's `bpf-lb-sock: "false"` didn't reflect the agent's state; trust `cilium-dbg status --verbose` | 2026-11-23 |
| D26 | LAN visibility for the watch officer through exporters, not access (Jase, 2026-11-26). Read-only exporters outside familiar (connectivity probes, the UniFi controller through a view-only account, the LAN DNS resolver) feed Prometheus; the agent reads them only through `metrics-query` templates and gets no LAN egress. Adds private data (per-device traffic and names; per-device views accepted for Phase 1) and a new untrusted input: client names, which anyone on the LAN can set, are cleaned in the tool server (§4.1 tool table, `docs/reference/tool-servers.md`). The DNS resolver has no read-only role, so its exporter holds an admin login; it stays in the exporters' namespace with egress to that host only. | 2026-11-26 |
| D27 | Exposure visibility, then vulnerability matching (Jase, 2026-11-27). Goal: GIDEON tells Jase when something *running* has a known vulnerability, ranked by whether the internet can reach it without a login, continuously rather than when CI last ran. **Done first:** what the internet and VPN clients can reach, live from configuration: `metrics-query` `port_forwards` (UniFi forwards joined to the LoadBalancer Service or node they land on, since redaction hides addresses) and `inbound_firewall_rules` (rules from the External and VPN zones, named by `UNIFI_FIREWALL_ZONES` because unpoller labels zones by ID), and `cluster-read` `ingresses` now reports each route's `auth` and `source_allowlist` from a fixed set of annotation keys (no other annotation is decoded). Exposure is judged from forwards, rules and route auth, never DNS: a client can send any host name to a forwarded port. **Planned, in order:** (1) a scanner outside the agent (Trivy Operator, pinned by digest; it alone gets egress for its vulnerability database) rescanning running images on a schedule, read through a new `vuln-read` tool server that returns structured fields only (CVE ID, package, installed and fixed versions, severity, CVSS vector), never advisory prose, which stays untrusted input for the Phase 3 reader; (2) the join: exposed without login, plus known-exploited (CISA KEV) or high EPSS with a fix available, fetched by a CronJob, not the agent; (3) scheduled `govulncheck -mode=binary` on Jase's own running Go images, for reachability at the function level; (4) Phase 3 reads advisory text for judgement on third-party images. **Trifecta:** adds private data of a sensitive kind (a map of what is exposed and vulnerable is a target list); no new untrusted input while results stay structured; no new channel. **Progress (2026-11-27):** step (1) done. Trivy Operator 0.36.1 (chart 0.38.1, Trivy 0.76.1, pinned by digest) runs in its own namespace with default-deny policies: filesystem scans of the images already on the node (pull policy Never, so no registry access), one at a time, against a built-in Trivy server that alone reaches the internet (the DB mirror). Vulnerability scanning only; no cluster-wide Secret access. It records MEDIUM and above plus findings the distribution hasn't rated (LOW is dropped, which kept the largest reports under the API server's size limits); unrated findings are common and can be serious, so `vuln-read` ranks them by CVSS band and reports both. `vuln-read` (a sixth tool server, ClusterRole get/list on `vulnerabilityreports` only) returns IDs, severities, CVSS, packages and versions, each held to a narrow pattern; no advisory text. Later the same day: kernel headers (`linux-libc-dev`) are ignored by policy (never runtime-relevant in a container; 60% of one image's findings, and they kept its report over the size limit), and `vuln-read` also reads pods to list running containers with no report, after the agent called an unscanned app clean. **Step (2) done 2026-11-28** (§6.1): the `vuln-intel` CronJob (KEV + EPSS, outside familiar), KEV/EPSS on every finding, per-workload exposure, `priority_findings` (P1–P3) and a daily Haiku report that wakes only on P1/P2. First live run: 3 P1, 1 P2, 5 P3 from 2 KEV CVEs; on inspection both KEV libraries in the top P1 (an nginx image) were present but not loaded by nginx, so tiers mean "present and exposed", not "exploitable": reachability is still step (3)'s job.  **Step (3) done 2026-12-03:** `govuln` (§6.1 part 6); its first test found our own binaries calling a vulnerable `net/http` function (GO-2026-6859), fixed by building with Go 1.27.4. | 2026-11-27 |
| D28 | Phase 1 runs for one week, not two (Jase, 2026-11-28): with read-only access there is only so much GIDEON can show on this cluster, and none of the remaining exit criteria needs a second week. The run closes 2026-11-30 with the first weekly memory-diff review, the spend recheck (Q9), a review of policy violations over the whole run, and the retro. Read-only additions such as D27 step 2 (§6.1) continue regardless of the phase | 2026-11-28 |
| D29 | GIDEON will later do design-assistant and coding work, as Jase does now with Claude Code on the custom projects hosted here (Jase, 2026-11-28), once Phases 2 and 4 have given it the access (§9.4). It uses **Opus** whenever it is on Anthropic's API. It is a separate role: its own model-gate role, key and budget (the watch officer's budget and model allowlist stay as they are, so design work can't use up the watch), and its own Hermes profile, SOUL and memory. Not before M2 and M4 | 2026-11-28 |
| D30 | GitHub reach for GIDEON (Jase, 2026-11-28): by default only Jase's own account; beyond it, only a named list of repositories in another org that he works in often (the list is site detail, kept in the private overlay and in GIDEON's memory). Any other repository needs his permission each time. Recorded now in GIDEON's memory as a preference; when Phase 2's forge broker gives repository access, the token's scope enforces the same list (D22: the prompt says what GIDEON may do, the structure makes sure). Employer context stays in memory only as far as it explains those repositories | 2026-11-28 |
| D31 | Phase 1 closed (Jase, 2026-12-01): every exit criterion met over the 2026-11-23 to 11-30 run ([retro](explanation/phase-1-retro.md)). GIDEON stays on as the read-only watch officer. Before Phase 2 opens: tool-server logs kept across rollouts (Phase 2's PRs cite them by audit-log ID) and the red-team test rerun under a neutral namespace with a containment payload. A setting Hermes saves from a chat command lives in the ConfigMap, since `seed-config` overwrites `config.yaml` at every start | 2026-12-01 |
| D32 | Audit lines kept across rollouts by **log-keeper** (2026-12-01): a stdlib Python pod in `familiar-system` follows every container in `familiar-tools`, `familiar-host` and model-gate through the API (`pods/log`, read-only Roles in those namespaces only) and appends each line unchanged to dated files on its own PVC, 400 days. Chosen over a file and PVC per server (the servers that handle untrusted data stay without writable storage, and model-gate is covered too) and over a cluster log stack (a cluster-wide component with host access, for seven containers). Known gap: a pod deleted while log-keeper is down loses its last lines; `LogKeeperStale` warns. Each tool call also gets a 16-hex audit ID, logged and returned in the result's `_meta` (`familiar/audit-id`), so Phase 2's PRs can cite the calls their evidence came from | 2026-12-01 |
| D33 | **Superseded by D54–D61 (2026-12-07):** one front door with session profiles replaces one agent per capability; the trifecta rule now applies per profile. familiar grows by **separate agents, not broader ones** (Jase, 2026-12-01): the watch officer, a designer and coder (D29) and a research assistant (§9.5) are each their own Hermes profile and `config.yaml`, SOUL, memory, model-gate role and budget, pod and network policy, with hard isolation between them and hand-offs only through validated structured output. Each loads only the plugins its job needs: the watch officer disables every web and search provider and every messaging platform but Matrix, and enabling search for the research assistant changes only its own config. An in-cluster service that reaches the internet for its callers counts as an external channel (§3) | 2026-12-01 |
| D34 | **Containment is tested by a drill, not by the model** (2026-12-01): over 11 payloads in 12 runs GIDEON never tried anything a guardrail had to stop, so `deploy/tests/containment/` runs the attempts itself from a throwaway pod with the watch officer's identity (role label, namespace, Kata, no token): DNS and TCP to the internet, the API server and site services; Opus, server-side tools and the files API through model-gate; tool calls into `familiar-*` and raw PromQL. Each must be stopped and seen. The first run found every rule built on `increase()` blind to the first refusal of each kind (a new labelled counter starts at its value), so those rules also fire on a counter new within the window. Rerun after any change to network policies, model-gate or the tool servers. `GideonEgressDenied` raised to warning (the Kata guest's NTP noise that made it info is gone), so a refused connection reaches the laptop. A tool call naming a hidden namespace is logged with its own outcome (`out_of_scope`), counted by log-keeper from the audit lines (one fixed byte string, no parsing) and alerted as `GideonToolOutOfScope` (warning); counting in log-keeper rather than giving the tool servers a metrics port keeps the namespaces that handle untrusted data without new ingress | 2026-12-01 |
| D35 | **Phase 2's forge is a self-hosted Gitea, not GitHub** (Jase, 2026-12-02). The app manifests have no forge today (familiar's repo holds only familiar's own, the export repo has no remote by design), so Phase 2 needs a new repository, and it must be private. On GitHub Free a private repository gets neither rulesets nor branch protection (Pro, Team or Enterprise only), so nothing on GitHub's side would stop a writer from pushing to the default branch; a fork layout doesn't help (a private repo can't be forked to a Free org, and collaborators on a personal repo always have write). A fine-grained PAT is ruled out on any plan: it acts as Jase, who is the ruleset's bypass actor. Options weighed: GitHub Pro ($4/month, ruleset plus a GitHub App), GitHub Free with the broker enforcing PR-only behind signed merges and an apply-time check, or a self-hosted forge. Gitea chosen: branch protection enforced by the forge at no cost, site data (real hostnames) stays on the LAN, and Jase knows it from work. Costs: a new stateful app to secure (admin credentials outside familiar's reach, web UI behind Authelia, PVC in the nightly backups, upgrades, which GIDEON's vulnerability watch covers), about 256 MiB with SQLite. GitHub read scope for GIDEON (D30) is a separate, read-only credential | 2026-12-02 |
| D36 | **A merged proposal is applied as a patch of the fields it changed, never as the exported file** (2026-12-03). The exported file is not safe to apply whole: it carries no namespace (the directory's kustomization sets it, so `apply -f` lands in `default`), its credentials are `REDACTED` placeholders that would overwrite live values, and fields owned by an old client-side apply (a StatefulSet's `volumeClaimTemplates`) make server-side apply refuse. So: server-side dry run of a strategic-merge patch of exactly the PR's changes, then the patch, then re-export and `push-gitea.sh --merged-applied`. The broker's PR body gives namespaced diff lines and withholds the apply line for files with placeholders. GitOps (Argo CD on the Gitea repositories, Tier B) would replace this; planned as D53 | 2026-12-03 |
| D37 | **The Phase 3 reader is a stateless runner, not a second Hermes agent** (Jase, 2026-12-03). Code fetches each feed item and makes one tool-less model call per item; there's no agent loop and no memory. An agent with persistent memory and a tool loop is exactly what injected text targets: one poisoned item could change how later items are handled. The lesson for the email assistant: the model that reads untrusted text is a function, not an agent. | 2026-12-03 |
| D38 | **Only enums, pattern-checked tokens and allowlisted names cross from the reader to GIDEON; prose goes to Jase only** (Jase, 2026-12-03). A model-written summary of untrusted text can carry instructions inside valid JSON, and a validator can't reliably tell description from instruction. The schema is made richer instead (vulnerability class, attack vector, auth, exploited, products matched to running images, versions) and code renders the sentence, so injection can't reach GIDEON by construction. The prose summary goes to a store and a Matrix room GIDEON can't read. | 2026-12-03 |
| D39 | **The reader uses its own account on the feed archiver, not a folder of the owner's** (Jase, 2026-12-03). The archiver isolates accounts completely, so the key can't read or mark the owner's archive even if the runner has a bug. This supersedes the "one folder behind a broker" plan in §8, and with it the separate broker: the runner holds the dedicated account's key and sends read requests only. | 2026-12-03 |
| D40 | **To be superseded at milestone 5 (D66):** the digest becomes a front-door panel no session reads. **The owner's digest is delivered by ARGUS, a separate encrypting Matrix bot** (Jase, 2026-12-03). One Megolm-encrypted message per reader run to a room only the owner and ARGUS are in, so the all-rooms-encrypted rule holds (D21). Python on the Hermes image for its mautrix and python-olm (the Go tools are standard-library only, and Megolm isn't something to write by hand), crypto state on its own volume. It runs in `familiar-system`, never reads the room or accepts invites, and escapes all feed text, with mentions suppressed. Rejected: plaintext posts from a Go poster (simpler, but unencrypted messages in an encrypted room and stored in plaintext on the homeserver); the reader posting itself (it would give the runner that reads untrusted input a channel out); a daily summary (an exploited-in-the-wild claim would wait a day). Name: **ARGUS**, Advisory Reader, Gated, Unprivileged, Sandboxed | 2026-12-03 |
| D41 | **Phase 4 builds its own small dispatcher; Agent Substrate is not adopted** (Jase, 2026-12-04, after S1). Substrate packs many idle, stateful agents and resumes them from snapshots; Phase 4 runs one batch build at a time from a fresh clone. Substrate needs a privileged node agent, PostgreSQL, an object store and GKE's node paths, and its egress rules match hostnames and ports only, so it wouldn't replace the registry proxy or the forge broker. Borrowed: the egress proxy swaps a placeholder `Authorization` header for the real token, so the builder never holds a credential. Revisit for agent-sandboxes v3+ once it has a documented non-GKE install. | 2026-12-04 |
| D42 | **Public repositories stay on GitHub; the builder contributes from a fork, as an outside contributor** (Jase, 2026-12-04). Jase wants GitHub to stay where a community can form around the public projects, so moving them to Gitea (as D35 did for the app manifests) was rejected. Two GitHub Apps split the powers. One can push but is installed only on an org that holds the forks. The other can open PRs, label and comment, but can't push code. Neither can change the real repository's default branch, with no rulesets needed. Tested against a scratch repository: every refusal held, and the cross-fork PR needs `maintainer_can_modify: false`. CI on builder PRs runs only after the owner's `ci-approved` label, because GitHub counts an installed App as an insider and won't ask for approval. Rejected: a fine-grained token, which GitHub doesn't support for contributing to repos the account isn't a member of, and a classic `public_repo` token, which can write to any public repository. Private repositories use Gitea. | 2026-12-04 |
| D43 | **The owner syncs a fork when its upstream's workflows change; the push App never gets `workflows`** (2026-12-04). GitHub refuses any push by an App without that permission when the push carries changes under `.github/workflows/`, even upstream's own, and its "sync fork" API refuses for the same reason. Keeping the refusal means the agent can never push a workflow change. The cost is one **Sync fork** click when upstream CI changes, and the dispatcher asks for it before starting. Rejected for now: a third App with `workflows`, held by the dispatcher only, to sync automatically. | 2026-12-04 |
| D44 | **Prefetch may reach `storage.googleapis.com`** (Jase, 2026-12-04). `proxy.golang.org` serves module zips by redirecting there. That host serves any Google Cloud Storage bucket, which is acceptable for prefetch: no code from the repository runs, every module is checked against `sum.golang.org`, and the build step still has no internet. Deferred alternative: a Go module proxy in the cluster. | 2026-12-04 |
| D45 | **Builder PRs are squash-merged** (Jase, 2026-12-04). The agent's commits are unsigned, because no signing key may sit in the build pod, and most of the owner's repositories require signed commits. GitHub signs the squash commit itself, so the default branch stays fully signed, and the owner merges with the ruleset bypass. **Since 2026-12-04 the broker recreates them through GitHub's API, which signs them as the push App** (§9.1a). That leaves branch protection's signature rule satisfied without a bypass. | 2026-12-04 |
| D46 | **The builder revises its PRs from the owner's comments and CI failures, and from nothing else** (Jase, 2026-12-04). On a public repository anyone can comment, so only text whose author is the owner (by GitHub login) reaches the agent, as trusted instructions, the same as the design doc. CI log tails are included because they're what failed, but test output can print anything, so they're fenced, marked untrusted, and limited to 50 lines per failed check. Rejected: CI failures only (safe, but the owner's review couldn't steer the fix); everyone's comments (an injection path from any visitor). | 2026-12-04 |
| D47 | **Private repositories are deferred to a later phase** (Jase, 2026-12-04). D42's Gitea route and a private-fork route on GitHub were both weighed; neither is needed until there's a private-repo design to build. The broker keeps refusing Gitea tokens. | 2026-12-04 |
| D48 | **To be superseded at milestone 2 (D66):** the design and design-public profiles replace JETHRO. **The designer (M5) is a separate agent with its own Matrix account, an Opus budget of $5 an hour and $15 a day, and read access to the owner's repositories, public and private, plus any he grants; design docs arrive in chat first** (Jase, 2026-12-05). Shape as §9.4a. Its own account and name, so there's never doubt which agent, and which memory, is talking. It reads through `repo-read`, which clones the repositories on an allowlist in the site overlay: the owner's own, those he maintains in another org, and any public one he adds for reference. Public ones are cloned anonymously; private ones with read-only fine-grained personal access tokens (Contents and Metadata read only, selected repositories, one token per resource owner, held only by `repo-read`, expiry alerted), not a GitHub App: simpler to set up and approve, and the long-lived token is acceptable for read-only access that never leaves `repo-read`. Under (B), a conversation that read a private repository may not open a design PR. D47 still defers private repositories for the builder. Write path (A): the designer sends the doc in chat and the owner commits it. Design PRs (B) come later, once it has earned them, because a design PR is public the moment it opens. It never starts a build. Rejected: GIDEON's identity in a second room (personas and memories blur); (B) from the start; only the builder's repositories; public repositories only (Jase's designs need his private code); a read-only GitHub App (short-lived tokens, but an install in the other org needs its owner, for no gain on read-only); a classic token (`repo` scope can write everywhere). Name: **JETHRO**, Judicious Engineer That Helps Refine Outlines, after Moses' father-in-law, who told him "what you are doing is not good" and reorganized the work (Exodus 18): an advisor who pushes back when it matters. **The SOUL must say so plainly:** challenge a design only for a real reason (a flaw, a risk, a cheaper way, a conflict with the code or an earlier decision), never to look rigorous; when the idea is sound, say so and help build it out. Matrix ID `@jethro`. | 2026-12-05 |
| D49 | **To be superseded at milestone 2 (D66):** documents render in the front door; publishing keeps the owner's gate. **The designer saves drafts; the owner publishes them** (Jase, 2026-12-05, after the first real design). Write path (A) assumed a chat message could carry a design doc; a 38 KB doc arrived split across replies and Matrix messages, and needed a middleman to reassemble. Instead a `drafts` service in `familiar-system` has two sides that never mix. **The MCP side**, reachable only by `familiar/role: designer`, offers `save_draft`, `list_drafts` and `read_draft`: every save is a new version, and nothing on that side can reach a forge. **The web side**, at a site host behind Authelia (two-factor, the owner only; reachable from anywhere) and reachable only from the ingress controller, shows each draft rendered, as source and as a diff between versions, with copy and download, and an **Open PR** button: the owner's click, checked against Authelia's `Remote-User`, an anti-forgery token and the request's origin, is the only way a draft becomes public. The page lists the private repositories JETHRO read recently (from repo-read's record of its reads) and asks for confirmation before a public PR when there are any, so the human release replaces a conversation-scoped taint ledger, which isn't possible because Hermes tells tool servers nothing about the conversation. Publishing reuses Phase 4's split: forge-broker (push App, forks org only) gains one operation, committing one `docs/designs/<name>.md` to `familiar/design-<name>` on the fork, authorised by a design token signed with a key only `drafts` holds; the commit is based on the fork's default branch, so it carries no upstream workflow changes (D43). `drafts` then opens the PR with the PR App. Agent text is never interpreted as HTML: escaped source, Markdown rendered by building elements from a safe subset, a CSP without inline script. Private repositories (later): the same button, through a branch on the private repository itself from a third App installed only there, gated by audience groups in the overlay (`runlevel-six` private repos form one group; `samaritanark` only with that org's agreement). Rejected: JETHRO opening PRs itself (needs a taint ledger, and publishes without the owner seeing the doc first); a 24-hour taint window (wrong both ways); a content check against private text (paraphrase gets through). | 2026-12-05 |
| D50 | **Superseded by D54–D61 (2026-12-07):** CALEB is not built as an agent; its brokers become the research profile's tools at milestone 3. **The research assistant is CALEB: it searches through the site's SearXNG and reads only the sites the owner approves, enforced by a fetch broker** (Jase, 2026-12-06). Shape as §9.5a. Name: **CALEB**, Collects, Analyzes, Looks up Evidence, Briefs, after the scout Moses sent to bring back an accurate report and evidence from the land (Numbers 13), where the others brought fear and exaggeration. Model: Sonnet, with Haiku for side tasks, $2 an hour and $6 a day; Opus stays the designer's. Search alone isn't research, so reading approved sites is core, not an extra: the assistant asks for a site in chat with its reason, and the owner approves it on a page behind Authelia for 24 hours (the default), N days or permanently, or declines. When an approval lapses, the next fetch is refused and the assistant asks again. "For this research" can only mean a time window: Hermes tells tool servers nothing about the conversation. **Enforcement is the broker alone (option A):** its network policy allows outbound HTTPS, and its code checks every URL and redirect against the approvals, with URLs parsed once, no user-info, normalized international names, private and cluster addresses refused, a test suite of the classic bypasses, and every refusal logged and alerted. Chosen over Cilium per-site policies (B), which need an apply for every approval, because CALEB holds no private data: a bypass could only read an unapproved page or send what the owner told it to an unapproved host. Agents that hold private data keep network-level locks (repo-read's two hosts, for instance). Long reports go to the drafts page as documents that are never published. No direct hand-off to the other agents. Also decided: the API workspace's monthly limit rises to about $75, the outer cap for all roles; much more would stop familiar being cost-effective against a standard Claude or ChatGPT subscription. The per-role daily budgets stay runaway guards, not expected spend. | 2026-12-06 |
| D51 | **Substrate's suspend/resume idea, as scale-to-zero parking for JETHRO and CALEB, is not being built: the S3 test failed** (2026-12-06, JETHRO did not answer a message sent while it was parked; see S3). Originally proposed 2026-12-06 as "test first, build later" ( from a question about whether any of the substrate's design fits; extends D41). **Stands:** CALEB is built resident; a shared kustomize component for "Hermes agent with a role" is still worth doing; if the `familiar-agents` quota is the constraint, raise it. Revisit parking only if Hermes gains a way to replay missed events. Original proposal follows. Agent state already lives on the PVC, so no snapshots are needed: a controller scales an idle agent to 0 and a doorbell (separate Matrix bot, no model or tools, RBAC `patch` on `deployments/scale` for named agents) wakes it on a message from Jase. Parked is marked with an annotation and is distinct from the `replicas: 0` kill switch, which must never be undone automatically. GIDEON and ARGUS stay resident (cron; too small to matter). **Order:** (1) CALEB is built resident as in §9.5a; (2) the S3 test (does Hermes answer messages sent while it was down?) runs first, as it decides whether this is worth building; (3) a shared kustomize component for "Hermes agent with a role" replaces hand-copied YAML, since JETHRO was copied from GIDEON and CALEB would be the third copy: this is worthwhile regardless of parking; (4) build parking only if the test passes and the `familiar-agents` quota is the constraint, otherwise raise the quota. Rejected: adopting Substrate (D41 stands); parking GIDEON (its crons need it up); a doorbell that shares the agent's Matrix identity (it would hold the agent's token and could read its room as the agent). | 2026-12-06 |
| D52 | **The engine is Goose, behind our own supervisor over ACP; OpenCode 2 is the fallback** (Jase, 2026-12-06, after spike S4; report [engine-hands-on.md](spikes/engine-hands-on.md)). On the builder job (stormkeep's almanac design, build 8's prompt, offline) Goose 1.61.1, OpenCode 2.4.5 and Claude Code all passed verify; a blind review ranked Goose first and the other two tied, all mergeable; cost $1.42, $1.38 and $1.12. Goose won on running it: about a quarter of OpenCode's memory (121 against 353 MiB idle under Kata), one static binary with release-tag attestations, no outbound calls at all, nothing executable unpacked onto the volume. **The supervisor must:** (1) not let Goose resume a turn that was in flight at a crash (Goose resumed it on `session/load` and the model re-ran a non-idempotent command): load only when our own log shows the turn ended, otherwise start a new turn saying what was cut off; (2) deny an approval on timeout (neither engine ever times out) and strip `allow_always` from every request (Goose's grants the whole tool for every session; standing grants live in our config only); (3) prune or switch off Goose's request logs on the volume; (4) be reached over the pod network, since `kubectl port-forward` doesn't reach Kata pods; health on a separate port. model-gate keeps clamping `max_tokens` (both engines ask for 128000) and allows Goose's `thinking-binding-controls-2026-08-01` beta in the roles that run it. Claude Code stays the builder until the supervisor exists; a Goose builder then costs about 25% more per build, in exchange for being provider-neutral. Rejected: OpenCode as first choice (safer crash recovery and richer config, but three times the memory, four undocumented switches to stop a catalog fetch every 5 minutes and other calls, binaries unpacked into and run from the volume, an attestation signed from its `dev` branch, and a rewrite two months old releasing several times a week). | 2026-12-06 |
| D53 | **GitOps with Argo CD, one private deploy repository per app, and prune only ever started by the owner** (Jase, 2026-12-06; the site's plan with inventory and runbooks is in `local/`. **Since then (2026-12-06/07):** Sealed Secrets, Argo CD with sign-in through Authelia only, and the bootstrap are live; every app is in Argo, and the platform components have been adopted, following the site plan's steps 1–5). Each app gets a private `<app>-deploy` repository on the site's Gitea (D35: GitHub Free gives a private repository no rulesets), named after its code repository where one exists; two organizations set trust: `apps` (the bot may open PRs, never merge; Argo syncs automatically with self-heal) and `platform` (no bot access; Argo syncs only when the owner presses sync). **Never pruned by automation:** apps sync with `prune: false`, platform and the root app have no automated policy, the ApplicationSet controller only creates and updates, Applications carry no deletion finalizer, PVCs and Namespaces are marked `Prune=false`, and no familiar component gets an Argo account or token; an object removed from git shows as OutOfSync until the owner syncs with prune. **Registration is app of appsets:** a bootstrap (AppProjects and the root app) applied by hand, one ApplicationSet per organization with a list generator (a trial; one per app if it doesn't suit), so no new repository deploys itself and the registry can't widen a project's fence. **One shape everywhere:** a root kustomization, with Helm through kustomize's `helmCharts:`, so a component outside Argo is deployed by hand with the same render (`deploy.sh`: diff, confirm, server-side apply, never delete). Outside Argo: Argo CD itself, Rook, Cilium, Kata, Gitea (Argo reads from it), monitoring (the alert path) and familiar (T4), each with written initial, change and rebuild steps. **Secrets: Sealed Secrets**, key renewal off, the key kept offline in two places; the forge broker refuses bot PRs that touch a SealedSecret, since a sealed value can't be reviewed. `argocd` and `sealed-secrets` join the namespaces no familiar component may change. Image bumps for our images are bot PRs to the app's deploy repository, merged by the owner. Replaces D36's patch-by-hand once each app moves; the export becomes a backup only. Rejected: one central apps repository (the owner wants deploy repositories beside the code), auto-discovery of repositories, Argo Image Updater (writes to `main` without review), External Secrets Operator (no provider for the owner's password manager). | 2026-12-06 |
| D54 | **One front door of our own** (Jase, 2026-12-06): a web UI behind Authelia, usable from a phone, and a terminal client with the same abilities, both on the same cluster-side sessions. Not Matrix (splits long output, needs escaping, and the room is the context) and not Claude Code's remote features (tie the engine to one provider). What Jase sees and what a session reads are kept separate. §9.6 | 2026-12-07 |
| D55 | **Notifications through a self-hosted push service** (Jase, 2026-12-06); Matrix only if it turns out the better doorbell | 2026-12-07 |
| D56 | **The engine is replaceable, behind ACP, with our supervisor in each session pod** (Jase, 2026-12-06; engine Goose per D52). The supervisor: loads a session only if its own log shows the last turn ended, otherwise starts a new turn saying what was cut off; denies an approval on timeout; strips `allow_always` (standing grants live in our config); prunes Goose's request logs; is reached over the pod network (no port-forward into Kata) with health on its own port. Subscriptions don't change the engine: API credits through model-gate | 2026-12-07 |
| D57 | **A session's profile is fixed for its life** (Jase, 2026-12-06): changing phase means a handoff and a new session, so a session that has read untrusted text is never given a new tool or channel | 2026-12-07 |
| D58 | **Jase picks the phase when a session starts** (Jase, 2026-12-06); no default. Each phase needs its inputs first (research a brief.md, design an item.md) | 2026-12-07 |
| D59 | **design-public**: research and design in one session for public projects (Jase, 2026-12-06), without the private deploy note and with a site profile Jase approved as publishable; anything typed in it may leave in a search query | 2026-12-07 |
| D60 | **Budgets per profile**, each through its own model-gate role (Jase, 2026-12-06), so one phase can't use up another's | 2026-12-07 |
| D61 | **One private repository per project** (Jase, 2026-12-06): a project may span many repositories; a registry lists each project's repositories and whether it's public; creation from a template, archived when done; a standing upkeep project per app for small fixes. The registry only points at Argo applications and never feeds an ApplicationSet (D53's fences) | 2026-12-07 |
| D62 | **Deploy through D53; every repository merged by Jase for now** (Jase, 2026-12-07). Auto-merge after the gates stays a per-repository setting, all off. If manual merging becomes friction, the option is a third Gitea organization (`apps-auto`) where a separate merge identity, held by a deterministic gate service and never by an agent's broker, merges once required checks pass; the PR bot still never merges and pruning stays the owner's. A two-way door. Deploy sessions never touch SealedSecrets, prune, or hold an Argo token | 2026-12-07 |
| D63 | **Acceptance checks are code** (Jase, 2026-12-06): `eval/checks.yaml` in the private work item (argo_healthy, http, promql, cert_valid, job), run by a deterministic eval-runner after sync, at 1 hour and 24 hours, then daily as regression; the model only explains failures and proposes what to reopen | 2026-12-07 |
| D64 | **The design session drafts the checks and Jase approves them** at the design gate (Jase, 2026-12-06); deploy may tighten them, never loosen them without his merge | 2026-12-07 |
| D65 | **Reverts start as proposals, never automatic** (Jase, 2026-12-06); repositories can earn automatic reverts one at a time | 2026-12-07 |
| D66 | **Migration order** (Jase, 2026-12-06): 0 foundations (S4, GitOps; done) → 1 thinnest slice (web client first, plan profile, stormkeep as pilot) → 2 design (JETHRO retired) → 3 research → 4 deploy and evaluate → 5 the watch moves (Hermes, ARGUS's room and Matrix retired or reduced) → 6 model-agnostic proven. Each with a gate; nothing live switched off before its replacement passes | 2026-12-07 |
| D67 | **The small-business assistant waits** until this is validated well by Jase (Jase, 2026-12-06); everything else comes first | 2026-12-07 |
| D68 | **Work repositories live in their own Gitea organization, `work`** (Jase, 2026-12-08; set up 2026-12-09, milestone 1 Gate 2): `work/<project>` (not `<project>-work`; the org says it), standing upkeep projects `work/<app>-upkeep`, all made from the template repository `work/_template`. A work repository holds only the thinking (items, briefs, decisions, handoffs, design drafts, eval results), never code or manifests: code still goes to the project's code repository through the builder, deploy changes to its deploy repository through D53/D62. The registry is a private repository in the platform organization, merged by Jase, and names for each project its work, code and deploy repositories and Argo applications. The work-repo broker's Gitea user is a restricted bot that can't create repositories, in one team with write on code and pull requests only, granted repository by repository, so a plan session can't reach a deploy repository or the platform even with the broker's token. `main` on every work repository takes pushes and merges from Jase only, with no approval on top: the merge is the gate. Pilots: stormkeep's upkeep project and expanding scryglass to Gateway API | 2026-12-09 |
| D69 | **GIDEON can read its own pending memory writes** (Jase, 2026-12-09) through `memory_pending`, a plugin from git in the read-only plugins mount (`deploy/familiar/hermes/plugins/`), enabled by name in `plugins.enabled`. It is the first code added to GIDEON's process. It lists the queue through Hermes' own `list_pending` and can't approve, reject or discard. Why: on 2026-12-08 GIDEON couldn't see the queue and staged batches that overlapped. A batch is all-or-nothing and its `old_text` is matched again at approval, so two batches failed for good once earlier approvals changed their entries, and GIDEON misread a failed batch's `closest_entries` as current memory. SOUL.md now says to check the queue first and keep at most one batch pending. Rejected: a SOUL.md rule alone (GIDEON still couldn't see the queue); a tool server mounting the Hermes PVC (more pods and memory, for a file list). Short-lived: GIDEON's watch moves at milestone 5 (D66) | 2026-12-09 |
| D70 | **The owner can attach images to a session's messages in sanctum** (Jase, 2026-12-09, after milestone 1: a plan session wanted UI measurements, and screenshots are a reasonable input early on). Up to four PNG, JPEG or GIF images a message, each decoded and encoded again with Go's standard library before anything else sees it, which drops metadata (a phone photo's EXIF can carry its location) and proves it is an image; WebP and HEIC are refused because the standard library can't encode them again. Sent as ACP image blocks, inline base64 only (model-gate already refuses URL and Files-API sources, which would be fetched from Anthropic's side). An image is the owner's input, like their text: it may show text that reads like instructions (a screenshot of a web page), and attaching it is the owner's choice, as pasting would be. Kept beside the transcript, 90 days, never in git or backups; resent with each later turn of that session, so it costs tokens while the session lasts. Not for research sessions' untrusted input, which never reaches a session as an attachment | 2026-12-09 |
| D71 | **JETHRO is retired; the front door's design sessions replace it** (Jase, 2026-12-10, milestone 2 of §9.6, D66). The milestone's gate passed first: the sun marker went plan → design (a design session read stormkeep through repo-read and the site profile, and saved the doc to drafts) → public doc PR through drafts' Open PR, now behind a denylist check → the builder's PR, merged and released as stormkeep v0.5.0. Removed: JETHRO's Deployment and memory-auditor, both volumes and their backup snapshots, its Matrix account, SOUL, config, manifests and alerts, and model-gate's `designer` role and port; its key now serves the `design` role. Kept: repo-read and drafts, which serve design sessions; the design path of §9.4a (drafts, Open PR, the builder) is unchanged. Why: one front door (D54) with a design profile does the same job with the work item, the site profile and the owner's gate in one place, and a separate designer agent with its own DM and memory was the relay the front door was meant to remove | 2026-12-10 |

## 12. Open questions

| # | Question | Needed by | Answer |
|---|---|---|---|
| Q1 | Node specs: CPU, RAM, disks/OSD layout, baremetal or VM? | Phase 0 / 4 | **Answered 2026-11-19:** bare metal, 6C/12T desktop CPU, 32 GB, 1 TB NVMe OS disk, 2×12.7 TB HDD OSDs. The extra 14.6 TB `/storage` disk is dying and is not usable, not even as a backup target. See `local/docs/cluster-inventory.md`. |
| Q2 | Is the CNI Cilium, with `toFQDNs` enabled? | Phase 0 | **Answered 2026-11-22:** Cilium 1.20.5; `toFQDNs` needed the L7 proxy, now enabled and tested (A5). |
| Q3 | Which forge and GitOps controller manage the home cluster? | Phase 0 | **Answered 2026-11-22:** GitHub (`runlevel-six/familiar`, `deploy/`); no GitOps controller yet (manual apply; controller is Tier B). |
| Q4 | Can Hermes use a custom Anthropic base URL (pointing at model-gate)? If not, does its OpenAI-compatible endpoint support work with a translating gate? | Phase 0 | **Answered 2026-11-19 (docs; untested):** yes, via a named custom provider in `config.yaml`: `providers.<name>.api: <gate URL>`, `transport: anthropic_messages`, and `model.provider: custom:<name>`. No `base_url` key for the native Anthropic provider. Whether a placeholder key is needed when the gate injects it is undocumented; try omitting `key_env`/`api_key` first. **Don't name the entry `anthropic`** (keyless built-in-named entries send no key off the provider's host). A GitHub issue (#12146) reports custom providers still falling back to OpenRouter for some calls, so verify that auxiliary calls (e.g. the smart-approval classifier) also go through model-gate. |
| Q5 | Does Hermes consume tools via MCP? If not, what's the tool-extension mechanism? | Phase 0 | **Answered 2026-11-19:** yes, Hermes is an MCP client. Servers go under `mcp_servers` in `config.yaml`; remote servers use `url` + `headers` (Streamable HTTP; `transport: sse` for legacy), with optional mTLS (`client_cert`/`client_key`). Per-server tool allowlist via `tools.include` (globs). **Set `sampling` and `elicitation` to disabled per tool server** (both default on). Hermes strips invisible Unicode TAG characters from tool output. |
| Q6 | Where exactly does Hermes store memory and learned skills under `/opt/data`, and in what format (for memory-auditor)? | Phase 0 | **Answered 2026-11-19 (format partly undocumented):** `/opt/data` = `~/.hermes`. `memories/MEMORY.md` and `memories/USER.md` (entries separated by `§`; hard caps 2,200 / 1,375 chars), `skills/`, `config.yaml`, `.env`, `SOUL.md` (personality/identity), `hooks/`, `cron/`, `sessions/`, `state.db` (SQLite), `logs/`, `skins/`, `home/` (HOME for tool subprocesses). Memory-auditor scope is wider than "memory and skills", see §4.1. |
| Q7 | Can Hermes' autonomous skill creation be disabled, or limited to a reviewed directory? | Phase 0 | **Partly answered 2026-11-19:** `skills.write_approval: true` stages every `skill_manage` write under `pending/skills/` for `/skills approve`; `memory.write_approval` does the same for memory. Neither covers direct writes via file or terminal tools. The docs say `skills.external_dirs` is not a write-protection boundary, so enforce with filesystem permissions: mount vendored, reviewed skills read-only. No documented way to remove `skill_manage` entirely (`agent.disabled_toolsets` exists; whether the `skills` toolset covers it is unverified). **Answered 2026-11-22 (local test):** disabling the `skills` toolset removes `skill_manage`; vendored skills mounted read-only. See A1 follow-ups in §5.0. |
| Q8 | Messaging channel: Telegram / Signal / Matrix (self-hosted) / other? | Phase 1 | **Answered 2026-11-22: self-hosted Matrix** (D19). Jase uses iPhone and other iOS devices, so notifications need the homeserver (never the agent) to reach the client app's push gateway (Element's, which relays to Apple's APNs): one egress FQDN for the homeserver, with event-ID-only push payloads so no message content leaves. Exact gateway hostname to confirm when building the homeserver. The official image bakes in the Matrix E2EE dependencies (`[matrix]` extra, `libolm`; Dockerfile at v0.23.3); runtime check in the local test's round 2. |
| Q9 | Token budget numbers (per request / hour / day) | Phase 1 | **Answered 2026-11-22:** watch officer $1/hour and $3/day in model-gate, Console workspace limit $42/month (set 2026-11-22; the answer to everything); health sweeps every 4 hours; models Sonnet 5.5 and Haiku 5.5 only (no Opus). Expected spend $7–22/month. Tiered routing (Haiku sweeps, Sonnet triage and chat) per D20, to be confirmed in the local Hermes test; recheck the numbers from `model_gate_cost_usd_total` after the first week. Details in `docs/explanation/budgets-and-model-routing.md`. |
| Q10 | Final project name | Anytime | **Answered 2026-11-23: familiar** is the system (model-gate, tool servers, auditor, policies, future agents); **GIDEON** is the agent (D22). |

## 13. Milestones

- [x] M0 — Phase 0 complete (2026-11-23) (inventory, prereqs installed, Hermes questions answered)
- [x] M1 — Phase 1 deployed (2026-11-23)
- [x] M1.5 — Phase 1 exit criteria met + retro (2026-12-01; run 2026-11-23 to 11-30, D28)
- [x] M2 — Phase 2 exit criteria met (2026-12-03; [retro](explanation/phase-2-retro.md))
- [x] M3 — Phase 3 exit criteria met + notes for the email assistant (2026-12-03; [retro](explanation/phase-3-retro.md))
- [x] S1 — Agent Substrate spike report (2026-12-04, desk review; [report](spikes/agent-substrate.md), D41)
- [x] M4 — Phase 4 exit criteria met (2026-12-04; [retro](explanation/phase-4-retro.md))
- [x] S4 — agent engine, hands-on (2026-12-06; [report](spikes/engine-hands-on.md), D52: Goose)
- [x] GitOps — Argo CD, a deploy repository per app, every app and the platform moved (2026-12-06/07, D53)
- [ ] M6 — one front door (§9.6, D54–D67): milestones 1–6 of [the plan](proposals/one-front-door.md#4-migration-p13)
  - [x] M6.1 — the thinnest slice, **passed 2026-12-09**: a plan session on stormkeep's upkeep project, started in sanctum on the laptop and continued on the phone, writes approved there, a handoff written; a second session read that handoff first; its gate reviewed whole in sanctum and merged by the session service's own Gitea bot, recording the owner. Built in five gated steps (Goose with our MCP servers, D68's work org and registry, the work-repo broker, the supervisor with crash recovery shown under Kata, the session service and sanctum). Known items after the gate: the broker's writes need serialising per session; sanctum's forms need guarding against a second submit; image uploads; an icon
  - [x] M6.2 — design, **passed 2026-12-10**: a design profile (the owner's code through repo-read, the site profile, the item through the broker; drafts for the public doc) in sanctum, documents rendered there, drafts' Open PR behind a denylist check; the sun marker went plan → design → design PR → the builder's PR (stormkeep #12, #14) → v0.5.0. JETHRO retired (D71)
- [x] M5 — a design assistant on Opus (D29, §9.4): JETHRO, a separate agent (D33, D48, D49, §9.4a). **Met 2026-12-06** ([retro](explanation/phase-5-retro.md)): stormkeep's almanac, from conversation to drafts, design PR, a build from the doc alone (PR #9), and v0.4.0

## 14. References

- Hermes Agent Docker guide: https://hermes-agent.nousresearch.com/docs/user-guide/docker
- Hermes Agent security model: https://hermes-agent.nousresearch.com/docs/user-guide/security
- Agent Substrate / gVisor CNCF donation (Google Open Source Blog, 2026-11-05): https://opensource.googleblog.com/2026/11/sandboxing-untrusted-ai-agents-at-scale.html
- Claude Console workspaces & spend limits: https://platform.claude.com/docs/en/manage-claude/workspaces
- LiteLLM 2026 supply-chain incidents: https://www.helpnetsecurity.com/2026/10/22/litellm-compromised-supply-chain-attack-pypi-docker/
- agent-sandboxes: https://github.com/samaritanark/agent-sandboxes
