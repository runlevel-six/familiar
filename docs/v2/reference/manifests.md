# Manifests and policies

Phase 1 is a kustomize base in [`deploy/familiar`](../../../deploy/v2/familiar), applied
through a site overlay ([how-to](../how-to/deploy-phase-1.md)). Everything runs
under the restricted Pod Security Standard.

## Files

| File | Contents |
|---|---|
| `kustomization.yaml` | The base: every file below plus `log-keeper/`, `hermes/` and `argus/` |
| `00-namespaces.yaml` | `familiar-system`, `familiar-agents`, `familiar-tools`, each enforcing the restricted Pod Security Standard; `familiar-host` (privileged, warns at restricted), for host-read alone |
| `01-priority-and-quotas.yaml` | The `familiar-low` PriorityClass (-100, never preempts) for familiar's services, and `familiar-build` (0, never preempts, so ordinary pods can't preempt a build either) for the builder's Jobs; a ResourceQuota and LimitRange per namespace |
| `02-default-deny.yaml` | Default-deny ingress and egress in each namespace |
| `10-model-gate.yaml` | model-gate: Deployment, config (ConfigMap), state PVC, Service, network policies, ServiceMonitor and alert rules |
| `20-tool-servers.yaml` | The five tool servers in `familiar-tools`, the ClusterRoles of cluster-read and vuln-read, their network policies, and the watch officer's egress policy |
| `30-feed-reader.yaml` | Phase 3's reader ([reference](feed-reader.md)): ServiceAccount, the empty `reader-advisories` and `reader-digest` ConfigMaps, its Role (get and patch on those two, by name), vuln-read's Role (get on `reader-advisories` only), the hourly CronJob in a Kata VM, its egress policy and alert rules |
| `argus/` | [ARGUS](argus.md) in `familiar-system`: ServiceAccount, a Role in `familiar-agents` (get on `reader-digest` only), crypto PVC, Deployment, Service, network policy, ServiceMonitor and alert rules; its ConfigMap is generated from `argus.py` |
| `52-drafts.yaml` | [drafts](drafts.md) in `familiar-system`: ServiceAccount, data PVC, Deployment, Service, the owner's Ingress (placeholder host, Authelia forward-auth), network policies, ServiceMonitor and alert rules |
| `60-session-plan.yaml` | The standing pieces of front-door plan sessions (§9.6) in `familiar-sessions`: their ServiceAccount and two policies (out to model-gate's `plan` port and work-repo only; in from the session service on the ACP port). The pods are made per session |
| `61-session-service.yaml` | The session service and sanctum, its web client, in `familiar-system`: ServiceAccount with a Role in `familiar-sessions` (pods, PVCs and Secrets only), data PVC, Deployment, Service, the owner's Ingress (placeholder host, Authelia forward-auth), and its policies (in from the ingress controller; out to the API server, session pods' ACP port, Gitea and web-read's owner port) |
| `62-sessions-admission.yaml` | Two ValidatingAdmissionPolicies, bound to `familiar-sessions`: what a session pod may be (pinned image and arguments, Kata, a known profile (plan, design, research) with its own ServiceAccount, profile directory and model-gate port, approve mode, the broker, no host access, non-root, only its own volume and Secret) and what its volume may be (Ceph, new and empty; the size, at most 1Gi, is a LimitRange). They mirror `frontdoor/cmd/session/pods.go` |
| `63-session-design.yaml` | The standing pieces of design sessions (M6 milestone 2) in `familiar-sessions`: their ServiceAccount and two policies (out to model-gate's `design` port, work-repo, repo-read and drafts' MCP port only; in from the session service) |
| `64-session-research.yaml` | The standing pieces of research sessions (M6 milestone 3) in `familiar-sessions`: their ServiceAccount and two policies (out to model-gate's `research` port, work-repo, web-search and web-read only; in from the session service). The brokers, not the session, reach SearXNG and the internet |
| `22-repo-read.yaml` | [repo-read](repo-read.md) in `familiar-tools`: the allowlist ConfigMap (placeholder), Deployment, Service, network policies, ServiceMonitor and alert rules |
| `23-work-repo.yaml` | [work-repo](tool-servers.md#work-repo), the front door's work-repo broker (§9.6, D68), in `familiar-tools`: Deployment, Service, and its two policies (in from plan, design and research sessions only, out to Gitea only) |
| `21-host-read.yaml` | host-read in `familiar-host`: shares the host's PID namespace, otherwise non-root with no capabilities, no hostPath and no host network; ClusterRole to list pods and PersistentVolumes |
| `log-keeper/` | log-keeper in `familiar-system`: ServiceAccount, read-only Roles in the namespaces it keeps, archive PVC, Deployment, Service, network policy, ServiceMonitor and alert rules; its ConfigMap is generated from `log-keeper.py` |
| `hermes/kustomization.yaml` | Hermes and memory-auditor; ConfigMaps generated from `config.yaml`, `SOUL.md`, `scripts/`, `plugins/` and `memory-auditor.py`, so a change rolls the pods |
| `hermes/plugins/memory_pending/` | GIDEON's only plugin (D69): the read-only `memory_pending` tool, which lists its memory writes waiting for approval. Mounted read-only at `/opt/data/plugins` from ConfigMap `hermes-plugins` and enabled by name in `plugins.enabled`. Tests: `python3 -I deploy/familiar/hermes/memory_pending_test.py` |
| `hermes/deployment.yaml` | Hermes: ServiceAccount (no token mounted), data PVC, Deployment. A Kata annotation masks the guest VM's time clients (chrony, timesyncd): the guest keeps time from the host, and their NTP lookups were refused by the egress policy every ~20 minutes |
| `hermes/memory-auditor.yaml` | memory-auditor: its PVC, Deployment, Service, network policy, ServiceMonitor and alert rules |
| `hermes/alerts.yaml` | Hermes liveness alerts, and `GideonEgressDenied` for refused egress from familiar |
| `hermes/config.yaml` | Hermes' configuration, copied onto its volume at every start. The model catalog fetch, the plugins for toolsets GIDEON doesn't have and every messaging platform but Matrix are off, so Hermes doesn't try to reach the internet on its own |
| `hermes/SOUL.md` | The agent's persona and rules |
| `hermes/scripts/alert-gate.py` | Decides whether a 15-minute alert check should wake the agent |
| `hermes/scripts/vuln-gate.py` | Decides whether the daily vulnerability job should wake the agent: only when `priority_findings` has P1 or P2, or running containers unscanned for over an hour (design §6.1) |

## Site values

The base holds placeholders for these; set them in your overlay
([example](../../../deploy/v2/overlays/example/kustomization.yaml)):

| Value | Where | Placeholder |
|---|---|---|
| Hosts cert-probe checks | `cert-probe` Deployment, `HOSTS` | `app.example.org,auth.example.org` |
| The agent's Matrix ID | `hermes` Deployment, `MATRIX_USER_ID` | `@gideon:example.org` |
| The one user it answers | `hermes` Deployment, `MATRIX_ALLOWED_USERS` | `@owner:example.org` |
| Its home room, for scheduled output | `hermes` Deployment, `MATRIX_HOME_ROOM` | commented out |
| The backup gauge | `metrics-query` Deployment, `BACKUP_METRIC` | the code's default |
| The backup failures gauge | `metrics-query` Deployment, `BACKUP_FAILED_METRIC` | the code's default |
| UniFi firewall zone names | `metrics-query` Deployment, `UNIFI_FIREWALL_ZONES` | made-up IDs for External, VPN and Internal |
| The feed archiver's Fever endpoint | `feed-reader` CronJob, `FEVER_URL` | `http://feeds.example.svc.cluster.local/fever/` |
| The archiver's Service name and pods | appended to the `feed-reader-egress` policy (DNS rule, and the pods on their container port) | none in the base |
| ARGUS's Matrix ID and digest room | `argus` Deployment, `MATRIX_USER_ID`, `MATRIX_ROOM_ID` | `@argus:example.org`, empty |
| The drafts page: public URL, the owner's Authelia user, the PR App ID, the Ingress host and its Authelia forwardAuth middleware | `drafts` Deployment (`PUBLIC_URL`, `OWNER_USER`, `GITHUB_PR_APP_ID`) and Ingress (host, `router.middlewares`) | `https://drafts.example.org`, `owner`, `0`, `drafts.example.org`, `example_authelia@kubernetescrd` |
| The registered projects work-repo serves | `work-repo` Deployment, `PROJECTS` (the active projects of the registry) | `example-project` |
| sanctum: the owner's Authelia user, its public URL and projects; the Ingress host and middleware | `session` Deployment (`OWNER_USER`, `PUBLIC_URL`, `PROJECTS`) and Ingress `sanctum` | `owner`, `https://sanctum.example.org`, `example-project`, `sanctum.example.org`, `example_authelia@kubernetescrd` |
| What design sessions may read (repo-read) | ConfigMap `repo-read-allowlist`, key `allowlist` ([how-to](../how-to/grant-repo-read-a-repository.md)) | `owner example-owner` |

Secrets are created by hand, never kept in the repository: `model-gate-keys` in
`familiar-system` (one file per role: `watch-officer`, `reader`, `builder`, `plan`, `research`, and `designer`, which the `design` role uses), `hermes-matrix` in
`familiar-agents` (key `access-token`), `feed-reader-fever` in `familiar-agents`
(key `fever-key`), `argus-matrix` in `familiar-system` (key `access-token`) `repo-read-github` in `familiar-tools` (one read-only token per owner) `design-token-key` in `familiar-system` (shared by drafts and forge-broker), `work-repo-gitea` (key `token`) and `work-token-key` (key `key`) in `familiar-tools`, and `session-gitea` (key `token`) and the same `work-token-key` in `familiar-system`; `web-token-key` (key `key`), `web-read-owner` (key `token`) and `web-search-denylist` (key `terms`) in `familiar-tools`, and the same `web-token-key`, `web-read-owner` and `web-search-denylist` in `familiar-system` for the session service; see
[Set up Phase 3](../how-to/set-up-phase-3.md).

## Applied by the site, outside the base

These belong to the cluster, not to familiar, so the base doesn't ship them.
The author's are in the private overlay.

| What | Where | Why outside familiar |
|---|---|---|
| `vuln-intel` CronJob, its egress policy and the `vuln-intel` ConfigMap | Beside the vulnerability scanner | It needs internet egress (two hostnames); nothing in familiar does ([design §6.1](../DESIGN.md)) |
| `govuln` CronJob, its cache PVC, egress policy, alert and the `govuln` ConfigMap | Beside `vuln-intel` | It pulls images from registries and queries `vuln.go.dev` (design §6.1 part 6). Its own image, `ghcr.io/runlevel-six/familiar-govuln`. vuln-read and vuln-intel may `get` its ConfigMap |
| The `vuln-policy` ConfigMap | Beside `vuln-intel` | The owner's decisions about findings (accepted risks, apps with their own sign-in). Written only by the owner; the agent can read it through vuln-read and can never write it ([tool servers](tool-servers.md)) |
| A Role and RoleBinding giving vuln-read `get` on those two ConfigMaps, by name | Same namespace | Read access only, to two named objects |
| Hubble's flow export of refused flows from `familiar-*` | Cilium's Helm values | A record of every refused connection; Hubble's own buffer holds seconds ([deploy how-to](../how-to/deploy-phase-1.md#before-you-start)) |

## Labels

| Label | Meaning |
|---|---|
| `familiar/managed: "true"` | On the four namespaces |
| `familiar/role: watch-officer` | The Hermes pod; selects the watch officer's egress policy and its access to model-gate and the tool servers |
| `familiar/role: feed-reader` | The reader's Job pods; selects its egress policy and its access to model-gate's `reader` port |
| `familiar/kind: tool-server` | Tool server pods the watch officer may reach |
| `familiar/kind: designer-tool` | repo-read. Deliberately not `tool-server`, so the watch officer can't reach it |
| `familiar/kind: work-broker` | work-repo. Deliberately not `tool-server`: only plan sessions reach it |
| `familiar/profile: plan` | A plan session's pod (§9.6) in `familiar-sessions`; the only pods work-repo and model-gate's plan port admit |
| `familiar/kind: session`, `familiar/session: <id>` | Every session pod, and which session it is; the session service's egress selects the first |
| `familiar/needs: prometheus` | Pods allowed to reach Prometheus (metrics-query, ceph-health, vuln-read) |

## What each policy allows

Everything not listed is denied.

| From | To | Port |
|---|---|---|
| watch officer | model-gate | 8081 |
| watch officer | the tool servers (`familiar-tools`, and host-read in `familiar-host`) | 8080 |
| watch officer | kube-dns, for eight names only: model-gate, the six tool servers and `ess-synapse.matrix` | 53 |
| watch officer | the Matrix homeserver's HAProxy pods (`matrix` namespace) | 8008 |
| feed-reader | model-gate | 8082 |
| feed-reader | kube-dns, for model-gate's name and (from the overlay) the archiver's | 53 |
| feed-reader | the feed archiver's pods (from the overlay) | container port |
| ARGUS | the Matrix homeserver's HAProxy pods, and kube-dns for `ess-synapse.matrix` only | 8008, 53 |
| Traefik (the ingress) | drafts' web port | 8081 |
| drafts | forge-broker, repo-read, and `api.github.com` by DNS name | 8090, 8080, 443 |
| repo-read | `api.github.com` and `codeload.github.com`, by DNS name | 443 |
| plan sessions (`familiar/profile: plan`) | work-repo | 8080 |
| plan sessions | model-gate | 8086 |
| design sessions (`familiar/profile: design`) | model-gate, work-repo, repo-read, drafts' MCP port | 8087, 8080, 8080, 8080 |
| design sessions | kube-dns, for those four names only | 53 |
| research sessions (`familiar/profile: research`) | model-gate, work-repo, web-search, web-read | 8085, 8080, 8080, 8080 |
| research sessions | kube-dns, for those four names only | 53 |
| plan sessions | kube-dns, for model-gate and work-repo only | 53 |
| the session service | plan sessions' ACP port (health, 8091, is the kubelet's) | 8090 |
| the session service | the Kubernetes API (its Role: `familiar-sessions` only), Gitea, web-read's owner API, and kube-dns for those two names | 6443, 3000, 8081, 53 |
| Traefik (the ingress) | the session service's web port (sanctum) | 8080 |
| work-repo | Gitea, and kube-dns for Gitea's name only | 3000, 53 |
| model-gate | `api.anthropic.com`, by DNS name | 443 |
| cluster-read, vuln-read, host-read, log-keeper, feed-reader, ARGUS | the Kubernetes API | 6443 |
| metrics-query, ceph-health, vuln-read | Prometheus (never Alertmanager) | 9090 |
| cert-probe | the ingress controller | 8443 (Service 443) |
| Prometheus | model-gate metrics | 9090 |
| Prometheus | memory-auditor metrics (both auditors) | 9100 |
| Prometheus | repo-read metrics | 8080 |
| Prometheus | log-keeper metrics | 9100 |
| Prometheus | ARGUS metrics | 9100 |
| Prometheus | host-read metrics (the RBD-to-claim mapping; never its MCP port) | 9100 |
| memory-auditor | nothing | |

Names are fully qualified (`*.svc.cluster.local`), and every pod under a strict-DNS
policy sets `ndots: 1`; see [Network isolation](../explanation/network-isolation.md).

## Resources

| Namespace | Quota |
|---|---|
| `familiar-agents` | 2 CPU and 5 GiB requested, 6 GiB memory limit, 7 pods (GIDEON and its memory-auditor, the reader's Job and spares), 5 PVCs, 16 GiB storage. Raised for JETHRO, since retired (D71) <!-- disclosure: configuration --> |

The other namespaces' quotas and the per-container defaults are in
`01-priority-and-quotas.yaml`.
