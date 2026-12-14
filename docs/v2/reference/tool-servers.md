# Tool servers reference

Six read-only MCP servers and one write path (`propose-change`, Phase 2), one
image (`ghcr.io/runlevel-six/familiar-tools`), one binary each. They hold the credentials, enforce the policy, log every call and
return redacted summaries; the agent holds nothing. Source: [`tools/`](../../../tools).
Go standard library only.

| Server | Credential | Backend |
|---|---|---|
| `cluster-read` | A ClusterRole with get/list on pods, events, nodes, workloads, storage, ingresses and cert-manager Certificates. Never Secrets, ConfigMaps, `pods/log`, exec, RBAC or network policies | The Kubernetes API |
| `metrics-query` | None | Prometheus, through fixed query templates |
| `ceph-health` | None (no Ceph keyring) | Ceph metrics already in Prometheus |
| `cert-probe` | None | TLS connections to the ingress controller, for a fixed list of hosts |
| `host-read` | A ClusterRole with list on pods and PersistentVolumes only; the host's PID namespace, as a non-root user with no capabilities | `/proc` and sysfs on the node |
| `propose-change` | A Gitea bot user's token (`write:repository`), Write collaborator on the app repository only; Gitea's branch protection stops it pushing to or merging into `main` (D35) | The app repository in a self-hosted Gitea |
| `vuln-read` | A ClusterRole with get/list on the Trivy Operator's `vulnerabilityreports`, pods (names, owners, labels, containers, images, host-network ports), services and ingresses; get on the one `vuln-intel` ConfigMap; Prometheus (port forwards) | The scanner's reports, exploit intelligence and exposure (D27, design §6.1) |

[repo-read](repo-read.md), in the same image, serves design sessions (JETHRO until it retired), not
the watch officer, and has its own reference.

## Tools

### cluster-read

familiar's own namespaces (`familiar-*`) are invisible: asking for one is an
error, and their objects are filtered out of every list before any tool sees them.

| Tool | Parameters | Returns |
|---|---|---|
| `cluster_overview` | | Node health, pod counts by phase, unhealthy pods, workloads not fully available, warning events in the last hour |
| `list_pods` | `namespace`, `only_unhealthy` (default false), `limit` (1–300, default 100) | Phase, readiness, restarts, last restart reason, current problem, node, owner, images, and `image_ids` (`container=repo@sha256:…`, the digest each container was actually pulled as, from pod status). No environment, arguments or logs |
| `describe_workload` | `namespace`, `kind` (`deployment`, `statefulset`, `daemonset`, `job`, `cronjob`), `name`; all required | Status, conditions, containers (image, CPU and memory requests and limits), pods, recent warning events |
| `recent_events` | `namespace`, `warnings_only` (default true), `since_minutes` (1–1440, default 60), `limit` (1–200, default 50) | Events, newest first, messages redacted |
| `storage_status` | `namespace` | PVCs (phase, capacity, class), PersistentVolumes that aren't Bound, StorageClasses |
| `certificates` | `namespace` | cert-manager Certificates: DNS names, Ready, expiry, renewal time |
| `ingresses` | `namespace` | Hosts, class, TLS hosts, backend services; `auth` (`forward_auth`, `basic`, `none`, or `unknown` when only Traefik middlewares are named), `source_allowlist`, and the Traefik `middlewares` and `entrypoints` named |

`namespace` is optional everywhere except `describe_workload`; leaving it out means
all (visible) namespaces.

### metrics-query

No arbitrary PromQL: the agent picks a template, and parameters are validated.

familiar's own namespaces (`familiar-*`) are hidden here too. Asking for one is
an error, every template excludes them in the query itself, and any result
series that still carries a `familiar-*` namespace (in `namespace`,
`source_namespace` or `destination_namespace`) or one of familiar's own alerts
(`Gideon*`, `ModelGate*`, `MemoryAuditor*`, `Hermes*`) is dropped before it is
returned. The agent can't watch its own guardrails, or learn which of its own
connections the network policies refuse.

One exception: `firing_alerts` includes **operational** alerts about familiar,
the ones that describe its environment's health rather than how it is watched:
`HermesDown`, `HermesRestarting`, `HermesIdle`, `ModelGateDown`,
`ModelGateDailyBudgetHigh`, `ModelGateBudgetExhausted`, `ModelGateUnpricedModel`,
and the generic quota, pod, deployment, volume and throttling alerts
(`KubeQuota*`, `KubePodCrashLooping`, `KubePodNotReady`, `KubeContainerWaiting`,
`KubeDeployment*`, `KubePersistentVolume*`, `CPUThrottlingHigh`). The agent can
report these but not investigate them. Detection alerts (`Gideon*`,
`MemoryAuditor*`, `ModelGatePolicyRejections`, `ModelGateEndpointRejections`,
policy alerts) stay hidden, and so does any operational alert whose labels
mention the auditor: memory-auditor being down is a gap in detection.

A second exception: the `self_usage` template measures the agent's own pod
(`hermes-*` in `familiar-agents`) and nothing else there. It sums over the pod,
so no `familiar-*` label is returned. Hermes runs in a Kata VM, so CPU and
memory are the pod cgroup's, the whole VM as the host pays for it, which is
more than `kubectl top` reports from inside the VM.

| Tool | Parameters |
|---|---|
| `query_metric` | `template` (required); `namespace`, `window` (`5m`, `15m`, `1h`, `6h`, `24h`, `7d`; default `1h`), `limit` (1–20, default 10) for templates that take them |
| `metric_history` | `template` (`node_cpu_cores_used`, `node_memory_used_fraction`, `self_usage`, `node_cpu_by_mode`, `node_pressure`, `disk_busy_fraction`, `lan_devices_down`, `wan_latency_ms`, `volume_writes_per_s` or `volume_write_wait_ms`); `hours` (1–168, default 6). At most 120 points |

| Template | Parameters | Returns |
|---|---|---|
| `node_cpu_cores_used` | | CPU cores in use (all non-idle modes) |
| `node_memory` | | Total, available and used fraction |
| `self_usage` | | The agent's own pod: CPU cores, memory working set (the whole Kata VM) and container restarts |
| `node_memory_used_fraction` | | Fraction of memory in use |
| `node_filesystems` | | Free fraction of each node filesystem (tmpfs and overlay excluded) |
| `node_cpu_by_mode` | | CPU cores in use by mode (user, system, iowait, ...) |
| `node_pressure` | | Pressure stall information: fraction of time tasks waited on CPU, I/O or memory, or were all stalled |
| `disk_io` | | Per physical disk: busy fraction, reads and writes per second, MB/s each way, read and write wait, flush time |
| `disk_busy_fraction` | | Busy fraction of each physical disk |
| `volume_io_over_window` | `window`, `limit` | Per claim (Ceph RBD volume; mapping from `host-read`) over the window: writes and reads per second, MB written per second, average write wait, busy fraction; busiest writers first |
| `volume_writes_per_s` | | Writes per second per claim, the 8 busiest at each point (history) |
| `volume_write_wait_ms` | | Average write wait per claim, the 8 slowest at each point (history) |
| `node_network_interfaces` | `window` | Physical NICs: up, link speed, MB/s each way; errors, drops and carrier changes within the window |
| `node_tcp_health` | `window` | TCP retransmit share, timeouts, listen overflows and drops, receive errors, softirq drops, conntrack fill |
| `node_temperatures` | | Hardware temperatures by chip and sensor, with critical thresholds |
| `cpu_requests_vs_allocatable` | | Requested CPU of running pods, and allocatable CPU |
| `pod_restarts` | `namespace`, `window` | Containers that restarted within the window |
| `top_container_cpu` | `namespace`, `limit` | Pods using the most CPU |
| `top_container_memory` | `namespace`, `limit` | Pods using the most memory (working set) |
| `container_usage_peak` | `namespace` (required), `window` | Per container: memory working set peak, p95 and p50, CPU peak, p95 and p50 (5m rate), and `history_hours`, over the window; percentiles over the merged series. Pods are merged by container name, so a rollout inside the window is covered. For sizing requests and limits (use `7d`) |
| `cpu_throttling` | `namespace` | Containers throttled in more than 25% of CFS periods over 5 minutes |
| `pvc_usage` | `namespace` | Used fraction of each mounted PVC |
| `firing_alerts` | | Firing alerts, except `Watchdog`, `InfoInhibitor` and familiar's detection alerts (operational ones about familiar are included; see above) |
| `targets_down` | | Scrape targets that are down, outside `familiar-*` |
| `backup_age_hours` | | Hours since the last successful backup of each kind (see `BACKUP_METRIC`) |
| `backup_failures` | | What failed in the last PVC backup run, by `target` and `reason` (see `BACKUP_FAILED_METRIC`); failures in familiar's namespaces are counted by reason, without a target |
| `kubelet_restarts` | `window` | kubelet restarts within the window |
| `network_drops` | `namespace`, `window`, `limit` | Packets Cilium dropped, by source and destination namespace and reason |
| `network_policy_denials` | `namespace`, `window`, `limit` | Flows a network policy denied, by source and destination namespace |
| `network_flow_verdicts` | `namespace`, `window` | Flows by verdict (forwarded, dropped and so on); with `namespace`, also by source and destination namespace |
| `dns_errors` | `namespace`, `window`, `limit` | DNS responses other than `No Error`, by source namespace and response code |
| `cilium_health` | | Cilium agent checks: endpoints not ready, failing controllers, unreachable nodes and health endpoints, fullest BPF map, Hubble events lost and agent errors in the last hour |

### LAN templates

These read exporters that run outside familiar (a site's own deployment; see
the overlay): blackbox-exporter probes with `device` and `group` labels on
jobs `lan-ping`, `lan-tcp` and `lan-dns`, unpoller (UniFi) and
adguard-exporter (AdGuard Home). The agent gets no LAN access; the exporters
hold the credentials.

| Template | Parameters | Returns |
|---|---|---|
| `lan_reachability` | `window` | Per probed device and group: up now, ping round trip, TCP or DNS probe time, and the fraction of probes failed in the window (when above 0) |
| `lan_devices_down` | | Probed devices failing, by group (history) |
| `wan_health` | `window` | WAN up, latency and availability from the gateway; ping to the internet; internet drops in the window; last speed test and its age |
| `wan_latency_ms` | | WAN latency from the gateway (history) |
| `dns_health` | `window` | AdGuard Home: running and version, protection, average processing time, queries and blocked fraction, each upstream's average response time, exporter errors, and the DNS probe |
| `unifi_devices` | | Gateway, switches and access points: uptime, CPU, memory, temperatures, firmware and Network application updates |
| `switch_port_errors` | `window`, `limit` | Ports with errors or drops in the window, by device and port |
| `wifi_health` | `limit` | Per radio: channel utilization, stations, satisfaction; the Wi-Fi clients with the lowest satisfaction, with signal |
| `top_clients_traffic` | `limit` | Clients moving the most data over 5 minutes, to and from each client (from the byte counters; unpoller's rate gauges read near zero) |
| `port_forwards` | | The gateway's port forwards: name, WAN port, protocol, forwarded port, enabled, and where each lands: a LoadBalancer Service (`namespace`, `lb_service`), a node (host network), or outside the cluster |
| `inbound_firewall_rules` | | Enabled firewall rules from the External and VPN zones: name, action, protocol, IP version, destination zone; the value is the rule's order within its zone pair (see `UNIFI_FIREWALL_ZONES`) |

Every LAN template aggregates to named labels, so MAC addresses, BSSIDs and
serial numbers never come back. **Client names are set by the devices
themselves**, so anyone on the LAN controls them: in `wifi_health` and
`top_clients_traffic` the `name` label keeps only letters, digits, spaces and
`.-_'’()#&+`, at most 40 characters (anything else becomes `_`). No link,
markup, control or invisible character survives; plain words still can,
which is why the agent treats tool output as data. Templates with such labels
have no history, because `metric_history` doesn't clean labels.

`port_forwards` and `inbound_firewall_rules` are the exposure templates: what
the internet and VPN clients can reach, as the gateway is configured now. A
forward's target is an address, which redaction would hide, so the query joins
it to the LoadBalancer Service (kube-state-metrics'
`kube_service_status_load_balancer_ingress`) or node (`kube_node_info`) that
holds it. Addresses in rule names are redacted. unpoller doesn't export a
forward's source restriction. For a forward to the ingress controller,
cluster-read's `ingresses` gives each route's `auth` and `source_allowlist`;
since a client can send any host name to the controller, DNS doesn't limit
what the forward exposes.

The network templates read Hubble's flow metrics, which need Hubble metrics
enabled with namespace context (`labelsContext=source_namespace,destination_namespace`
on `drop` and `flow`, `source_namespace` on `dns`); `cilium_health` needs the
Cilium agent's own metrics scraped. Flows are counted, never listed: no pod
names, IPs or ports.

### ceph-health

| Tool | Returns |
|---|---|
| `ceph_status` | Overall health, active health checks, monitor quorum, OSD up/in counts, placement group states, capacity |
| `ceph_osds` | Per OSD: up/in, fullness, size, apply and commit latency, and the host disk it sits on (`device`, as `disk_io` names it; from Ceph's `ceph_disk_occupation_human`) |
| `ceph_pools` | Per pool: used fraction, stored bytes, space available, and client reads and writes over 5 minutes (ops/s, MB/s; which volume does them: `host-read` `volume_io`) |

### cert-probe

| Tool | Parameters | Returns |
|---|---|---|
| `probe_all_certificates` | | For every configured host: whether the served certificate is valid for it, issuer, expiry, days left |
| `probe_certificate` | `host`, one of the configured hosts | The same, for one host |

Hosts come only from the `HOSTS` setting, never from the caller, so the probe
can't be pointed anywhere else.

### propose-change

The watch officer's only write path (design §7, D35): edits to app manifests
become pull requests for the owner to review, merge and apply. The token stays
in this server. What actually keeps the bot to PRs is Gitea: the bot is on
neither the push nor the merge allowlist of `main`, and has no access to any
other repository (`verify-protection.sh` in the site's Gitea directory checks
it). The checks below are a second layer that makes a hijacked proposal fail
early and loudly.

| Tool | Parameters | Returns |
|---|---|---|
| `list_app_manifests` | `app` (optional) | Manifest files on `main`, by app directory (`APP_DIRS` only) |
| `read_app_manifest` | `path` | One file's content on `main`: a manifest (`.yaml`, `.yml`, kustomization included) or the app's notes (`.md`), which can be read but never proposed. Files over 64 KiB are refused, never truncated |
| `propose_change` | `title`, `diagnosis`, `evidence` (1–20 audit IDs), `files` (1–10 of `path` + whole new `content`) | The PR number, URL, branch (`gideon/<date>-<slug>-<audit id prefix>`), commit, and whether the owner's review was requested (`review_requested`; a failed request doesn't undo the PR) |
| `list_proposals` | `state` (`open`, `closed`, `all`), `limit` | The bot's PRs with their state and the owner's reviews and comments (nobody else's) |

`propose_change` refuses, before anything reaches Gitea:

- **Paths** outside `APP_DIRS`, any `familiar*` directory, or a name in
  `DENY_NAMESPACES` (outcome `out_of_scope`, so `GideonToolOutOfScope`
  fires); new files (only existing files can be changed); anything but
  `.yaml`/`.yml`; kustomization files, which decide what is applied and can
  pull remote resources (`policy_denied`).
- **Kinds** that are guardrails or cluster-wide: RBAC, ServiceAccount,
  NetworkPolicy and Cilium policies, RuntimeClass, PriorityClass, quotas,
  Namespace, admission webhooks and policies, CRDs, APIService, Secret, CSRs,
  StorageClass, IngressClass, ClusterIssuer (`out_of_scope`).
- **Additions** of a `familiar*` or denied namespace (`out_of_scope`), or of
  `hostPath`, host namespaces, `privileged`, privilege escalation, dangerous
  capabilities, `serviceAccountName`, `automountServiceAccountToken: true` or
  `runtimeClassName` (`policy_denied`). These count matches before and after,
  so a file that already has a `hostPath` can still have its image changed.
- **Volume:** over 5 open proposals (`MAX_OPEN_PROPOSALS`), unchanged
  content, files over 64 KiB, a diagnosis under 20 characters, evidence that
  isn't audit IDs.

The content checks read YAML as text: they are a tripwire, not a parser, and
nothing relies on them alone. In the PR, the model's diagnosis sits inside a
code fence it can't close, so its markdown never renders (no links or
tracking images in the owner's browser). The PR body and the commit trailer
carry the call's own audit ID. If a file contains the export's `REDACTED`
placeholders, the body says not to apply the file (it would overwrite the live
values) and gives only the diff line. Otherwise it ends with the exact `kubectl diff` and
`kubectl apply --server-side -n <namespace>` lines for the merged files, with
the namespace read from each directory's kustomization. Exported manifests
carry no namespace of their own, so a plain `apply -f` would create them in
`default`.

### work-repo

The front door's work-repo broker (design §9.6, D61, D68): the only way a
session reads or writes its project's work repository on Gitea, as the
`work-broker` bot. **Not a tool server for the watch officer**: it is
labelled `familiar/kind: work-broker` and admits only session pods (plan,
design and research).

Every request needs `Authorization: Bearer <work token>`; without a valid
one the server answers 401 before reading the request. The token
(`tools/internal/worktoken`, signed by the session service with the key in
`work-token-key`, valid for at most 24 hours) names the session, project,
item and profile, and decides everything the model could otherwise steer:

| From the token | Becomes |
|---|---|
| project | the repository `work/<project>`; a project missing from `PROJECTS` gets 401 |
| item | the directory `items/<item>/`, the only one it reads or writes |
| session | the branch `session/<session>`, made from `main` at the first write; the handoff `handoffs/<session>.md` |
| profile | the path table below |

| Tool | Parameters | Returns |
|---|---|---|
| `list_files` | none | The item's readable files, from the session branch once it exists, else `main` |
| `read_file` | `path` (relative to the item) | The file's content and the branch it came from (the session branch first, then `main`) |
| `write_file` | `path`, `content` (whole file), `message` | One commit on the session branch; `created`, or `unchanged` with no commit |
| `write_handoff` | `content` | The same, for `handoffs/<session>.md` (research: `research/handoff-<session>.md`) |
| `open_gate` | `title`, `summary` | The PR from the session branch to `main` (number, URL); the existing one if it is already open |

The plan profile reads `item.md`, `brief.md`, `decisions.md` and the files
in `handoffs/` and `promoted/`, and writes `item.md`, `brief.md` and
`decisions.md` (plus its own handoff). Anything else is refused as
`out_of_scope`: `research/` (untrusted until promoted), other items, the
repository's own files, other sessions' handoffs. Content must be UTF-8 text
up to 64 KiB; nothing can be deleted.

The design profile also reads `eval/checks.yaml` and `design/`, writes
`item.md`, `decisions.md`, `eval/checks.yaml` and `design/*.md`, and may call
`read_site_profile`. The **research** profile (milestone 3) reads `brief.md`
and `research/` only, and writes `research/*.md` only: no `item.md`,
`decisions.md`, handoffs, promoted excerpts or site profile, since what it
reads may leave in a search query. Its handoff goes to
`research/handoff-<session>.md`, never `handoffs/`: plan and design read
`handoffs/` as trusted, and research text is untrusted until the owner
promotes an excerpt of it. Plan and design never read `research/`.

Every commit carries
`Familiar-Session`, `Familiar-Profile` and `Familiar-Audit-Id` trailers, and
every audit line names the session (never the token). In the PR body the
model's summary sits in a fence it can't close.

What keeps the bot to session branches and PRs is Gitea: `work-broker` is a
restricted bot that can't create repositories, in one team with write on code
and pull requests only, granted repository by repository; only the owner may
push to or merge `main`. The site's `verify-broker-access.sh` probes this with
the bot's own token.

`work-repo mint -key-file <key> -session <id> -project <p> -item <date-slug>
[-ttl 1h]` prints a token, for tests before the session service exists.

### web-search

The front door's search broker (design §9.6, M6 milestone 3, D50): one tool
for research and design-public sessions, answered from the site's SearXNG in
JSON. **Not a tool server for the watch officer**: it is labelled
`familiar/kind: web-broker` and admits only those session pods. It reaches
only SearXNG; SearXNG's engines are what leave the cluster.

Every request needs `Authorization: Bearer <web token>`
(`tools/internal/webtoken`, signed by the session service with the key in
`web-token-key`, which is not the work token's key: a broker that can check a
token can also make one, and the web brokers handle content from the
internet). Private design sessions' tokens are refused: they get web-read's
one-URL mode, never search.

| Tool | Parameters | Returns |
|---|---|---|
| `search` | `query` (at most 300 bytes), `limit` (1–20, default 8), `page` (1–5), `time_range` (`day`, `week`, `month`, `year`) | Titles, links (http and https only, one per URL, no user info), sites, snippets, publication dates and engines; suggestions; a note that all of it is untrusted |

**A query is a way out:** anything in the session can leave in one. Each is
checked against the site's denylist (`DENYLIST_FILE`, the same terms and
whole-word matching as `scripts/check-private.sh` and drafts' Open PR) and
refused on a hit, logged as `denylisted`; a list that is configured but
unreadable refuses every query. Each session may search `SEARCHES_PER_HOUR`
times an hour. Requests carry an `Accept-Language` and their own User-Agent,
which SearXNG's bot detection asks for.

### web-read

The front door's fetch broker (design §9.6, M6 milestone 3, D50): reads
approved web pages for sessions, as text. Labelled `familiar/kind:
web-broker`; it admits research, design and design-public session pods. It
takes the same web token as web-search, and the profile in it sets the mode:

| Mode | Profiles | What can be read | Asked for with |
|---|---|---|---|
| site | research, design-public | any page on an approved host | `request_site(site, reason)` |
| URL | design (holds private data) | only exact approved URLs: the owner sees each whole, since a query string could carry something out | `request_url(url, reason)` |

| Tool | Parameters | Returns |
|---|---|---|
| `fetch` | `url`, `offset` | The page's title, text (30,000 bytes a part; `next_offset` for more), links (absolute https, first part only), final URL after redirects, and a note that it is untrusted |
| `request_site` | `site` (a host), `reason` | A request id, or `approved` if it already is, or `declined` if the owner declined it in the last day |
| `request_url` | `url`, `reason` | The same, for one exact URL |
| `request_status` | `request_id` | `pending`, `approved` or `declined` |
| `approved` | none | What this session can read now, and until when |

**Approvals** are the owner's, made in sanctum, which calls the owner API on
port 8081 (its own bearer token, `web-read-owner`; admitted from the session
service only) and names the owner's Authelia user: `GET /owner/state[?session=]`,
`POST /owner/decide {id, decision: approve|decline, scope: day|days|item,
days, by}`, `POST /owner/revoke {id, by}`. Scopes: 24 hours, 1–90 days (any
session of the same mode), or this item (sessions on the same project item,
up to 90 days). Hosts in `STANDING_SITES` are approved for good. Requests
lapse after 24 hours unanswered; a session may have 10 waiting.

**The checks** (D50, option A: the broker enforces): only https on port 443,
no user info, no IP literal in any spelling, no single-label or internal
names, ASCII only (international names in their `xn--` form, which is what
the owner sees), not the site's own domains (`SITE_DOMAINS`), nothing on the
denylist. Every redirect is checked and must be approved too (in URL mode,
the exact target). The address actually dialled, after DNS, must be public
unicast, which stops a public name that resolves somewhere private; the
pod's egress policy cuts the private ranges out as well. Only text content
types are read (HTML is reduced to text with the standard library), up to 4
MiB; no cookies, no proxy, a fixed User-Agent. Each session may fetch
`FETCHES_PER_HOUR` pages an hour.

Refusals are counted in `web_read_refusals_total{reason}` (metrics on port
9100); one with reason `blocked_address` raises `WebReadBlockedAddress`.

### host-read

| Tool | Parameters | Returns |
|---|---|---|
| `top_processes` | `sort` (`cpu`, `memory`, `blocked`; default `cpu`), `by` (`process` or `group`; default `process`), `limit` (1–40, default 15) | The node's processes over five samples about two seconds apart: CPU cores, resident memory, state, how many samples found it blocked in uninterruptible I/O wait (state D), threads, and its group (`pod <namespace>/<name>`, `systemd <unit>`, `user session`, `kernel`, `other`). `by: group` sums per group. `blocked` lists only processes blocked at least once |

| `volume_io` | `sort` (`writes`, `reads`, `busy`; default `writes`), `limit` (1–40, default 15) | Each mapped Ceph RBD volume over about two seconds, by claim (`namespace/name`) with the pods that mount it: writes and reads per second, MB/s each way, average write wait, busy fraction |

`volume_io` reads `/sys/bus/rbd/devices/<id>/{pool,name}` and
`/sys/block/rbd<id>/stat`, which any user may, and maps each image to its
claim through the PersistentVolume's CSI attributes (`pool`, `imageName`).
Volumes of `familiar-*` claims are hidden, and so is any image it can't map;
if listing PersistentVolumes fails, every volume is hidden.

The same mapping is published for Prometheus on a separate port (`:9100`,
`METRICS_LISTEN`; only Prometheus may reach it) as
`familiar_rbd_volume_info{device, claim_namespace, claim} 1`, with the same
omissions, plus `familiar_rbd_volume_lookup_ok`. `metrics-query` joins it to
node-exporter's `rbdN` counters for per-volume history.

It runs in the host's PID namespace, in its own `familiar-host` namespace
(the only familiar namespace whose Pod Security level allows that), as a
non-root user with no capabilities, a read-only root filesystem, no hostPath
and no host network. Without ptrace rights the kernel lets it read only
`/proc/<pid>/stat` and `/cgroup`, which any user may: never command lines,
environments, open files, per-process I/O or another process's filesystem.

Processes are matched to pods by the pod UID in their cgroup path (static
pods by their config hash). Processes in `familiar-*` pods are dropped,
including the agent's own Kata VM. A process in a pod the index doesn't know
(created in the last minute) is dropped too, and if listing pods fails,
every pod process is dropped and the result says so: a process that might be
familiar's is never shown. Process names are chosen by the processes, so
they're cleaned like LAN client names (15 characters at most).

### vuln-read

Known vulnerabilities in the running images, from the Trivy Operator's
`VulnerabilityReport`s (it rescans daily and on every rollout). familiar's own
namespaces are hidden, as in cluster-read.

| Tool | Parameters | Returns |
|---|---|---|
| `priority_findings` | `include_p3` (default true), `limit` (1–100 groups, default 40) | Findings that are known-exploited (KEV) or likely to be (EPSS ≥ 0.1), grouped per container into tiers with the container's `exposure` class and `exposure_via` (how it is reached), each finding with its `reasons`; most urgent first. Also `counts` per tier and `intel` (status and dates), and `unscanned_over_1h`: running containers with no report for over an hour (rollouts are scanned within minutes, so this means a scan failed; their priority is unknown). Errors when there is no exploit intelligence or Prometheus is unreachable, rather than return an empty list |
| `vulnerability_summary` | `namespace`, `limit` (1–100, default 30) | Per scanned container (namespace, workload, container, image, OS, scan time): CRITICAL, HIGH and MEDIUM counts, how many CRITICAL and HIGH have a fixed version, how many of those are unrated by the distribution, and how many findings are in KEV (`kev`) or have EPSS ≥ 0.1 (`high_epss`); containers with KEV findings first, then worst. Also `containers_not_scanned`: running containers with no report |
| `list_vulnerabilities` | `namespace` (required), `workload` (`deployment/web` or `web`), `min_severity` (`critical`, `high`, `medium`; default `high`), `fixable_only`, `limit` (1–200, default 40) | Findings: ID, effective and vendor severity, CVSS score, package, installed version, fixed version (empty when no fix is released), publication date; worst first. Also `containers_not_scanned` in that namespace or workload |
| `find_vulnerability` | `id` (CVE, GHSA and similar IDs) | Every scanned container with that vulnerability, with package and versions |
| `advisories` | `include_not_running`, `include_patched` (both default false), `since_days` (1–365, default 30), `limit` (1–100, default 20) | Security advisories recorded by the Phase 3 [reader](feed-reader.md), as fields only: class, attack vector, authentication, exploited in the wild, `severity_claimed`, CVE and GHSA IDs, products with versions, a fixed `line`, and whether the item addressed automated readers. Each record is checked again on load. Products are kept only when they name a running image (`running`, each with a `fix_status` from the image tag's version); `scanner_found_in` lists containers where the scanner found one of the IDs. See below |

**Effective severity.** The scanner records the distribution's rating; a
finding the distribution hasn't rated is `UNKNOWN`, and these are common and
can be serious (an unrated finding can be a high-CVSS remote code execution).
For those the tools use the CVSS v3 band (9+ critical, 7+ high,
4+ medium) as `severity` and keep the rating as `vendor_severity`. The
scanner itself records MEDIUM and above plus unrated findings; LOW is never
recorded.

**Structured fields only.** Advisory titles, descriptions and links are
never decoded: they are free text written by third parties, untrusted input
reserved for the Phase 3 reader. Everything returned comes from images whose
authors control it, so each field is held to a narrow pattern: IDs must look
like an ID (`INVALID-ID` otherwise), and packages, versions and image names
keep only letters, digits and `._+/@:~-` (versions also `, `), with anything
else replaced by `_`; no sentence survives. A package listed twice for one
vulnerability counts once.

**Coverage.** A running container with no report has unknown
vulnerabilities, not none: it hasn't been scanned yet, or its report was too
large to store (the API server and etcd cap object size; an image with
thousands of findings can exceed it). So vuln-read also lists running pods
and reports every main container no report covers as
`containers_not_scanned`; asking `list_vulnerabilities` for such a workload
says so instead of "not found". Pods owned by Jobs are skipped (their CronJob
or Job is what gets scanned). Before this, the agent could call an unscanned,
internet-reachable app clean.

Reports and pods are read in pages (five reports, 200 pods per request) and
kept, compacted, for ten minutes.
Every result says what the scan covers, and that a finding means a vulnerable
package is present, not reachable.

**Exploit intelligence.** Every finding carries `kev`, `kev_added`,
`kev_ransomware`, `epss` (probability of exploitation activity in the next 30
days) and `epss_percentile` when known, from the `vuln-intel` ConfigMap that a
daily CronJob outside familiar writes (design §6.1; `cmd/vuln-intel`,
`internal/vulnintel`). The ConfigMap holds only IDs, dates, scores and KEV's
ransomware flag, and vuln-read validates it again on load. Every result has
`intel`: `status` is `ok`, `stale` (over 72 hours old), `missing`,
`unreadable`, `invalid` or `not_configured` (no `INTEL_NAMESPACE`); anything
but `ok` means absent fields are unknown, not "not exploited".

**Go reachability.** The scanner doesn't analyse compiled Go binaries. The
`govuln` CronJob (beside `vuln-intel`, outside familiar; `cmd/govuln`,
`internal/govuln`) runs govulncheck on every Go binary in the running images
nightly and writes the results to the `govuln` ConfigMap. vuln-read checks
every field again on load and adds them to each scanned container's findings:

| Field | |
|---|---|
| `go_id` | The Go vulnerability ID; `id` is its CVE alias when there is one, so `kev` and `epss` attach |
| `binary` | The binary's path in the image |
| `reachability` | `called`: a vulnerable function is reachable from the binary's code. `imported`: the package is linked, the function isn't reached |
| `symbols` | Up to three called functions, for `called` |

Go findings have no severity (`UNKNOWN`): the Go database doesn't rate them.
`list_vulnerabilities` always lists called ones, and imported ones at
`min_severity` `medium`. Only called findings count toward
`priority_findings`' tiers, with the reason "the vulnerable function called".
Module-only findings (`required`: the module is in the binary but the
vulnerable package isn't) are only counted, in `vulnerability_summary`'s
`go_module_only`, beside `go_called` and `go_imported`; those three are absent
when govulncheck didn't check the container's image. A container without a
scanner report gets no Go findings, so it still reads as not scanned. Every
result has `go_reachability`: `status` `ok`, `stale` (over 48 hours),
`missing`, `unreadable`, `invalid` or `not_configured`, and the database date.

**Exposure** (for `priority_findings`), per container, from live configuration,
never DNS. Enabled UniFi port forwards come from Prometheus
(`unpoller_port_forward_enabled`, node addresses from `kube_node_info`) and
are matched to LoadBalancer Service addresses, node addresses, NodePorts and
host-network ports; Ingresses are matched to a forwarded controller by their
status address, and route auth comes from `internal/ingressauth` (shared with
cluster-read `ingresses`). Classes, most exposed first:

| Class | Meaning |
|---|---|
| `internet_direct` | A forward lands on the workload itself (LoadBalancer or NodePort Service selecting it, or its host-network port); any login is the app's own and unknown |
| `internet_no_login` | Routed by a forwarded ingress controller; no auth annotation, no source allowlist |
| `internet_unknown_auth` | As above, but only Traefik middlewares are named |
| `internet_login` | As above, behind forward-auth or basic auth |
| `internet_source_limited` | As above, but the route limits client addresses |
| `lan_only` | No forward reaches it (or it isn't running now) |

A forward's source restriction isn't exported, so every enabled forward
counts as open to the internet. Addresses are used only for matching and never
returned.

A Service port reaches the container whose declared port its `targetPort`
names (by number or name; absent means the same as `port`); an Ingress
backend narrows to its Service port, and a forward to a LoadBalancer to the
Service ports it lands on. A Service with no ports, or a port no container
declares, reaches every container in the pod: ports needn't be declared, so
not knowing never makes a container look less exposed. Native sidecars
(`restartPolicy: Always` init containers) are containers here and in
coverage; ordinary init containers have exited and are not.

**Policy.** The `vuln-policy` ConfigMap (key `policy.json`, beside
`vuln-intel`; `cmd/vuln-read/policy.go`) holds the owner's decisions. Only
the private repo writes it; vuln-read can `get` it.

```json
{"format": 1,
 "app_login": [{"namespace": "media", "ingress": "media", "reason": "requires its own sign-in"}],
 "accepted": [{"namespace": "media", "workload": "deployment/media", "container": "media",
               "id": "CVE-2026-12345", "image": "vendor/media:1.2",
               "reason": "the library is only used by the curl CLI", "expires": "2027-01-31"}]}
```

- `app_login`: routes through that Ingress count as `internet_login`
  (shown as `auth app (vuln-policy)`), unless an annotation already says
  more.
- `accepted`: that finding leaves the tiers and is listed in `accepted`
  with `tier_if_not_accepted`, through the end of `expires` (UTC, at most
  366 days out). With `image`, only while the container runs that image as
  vuln-read names it. Workload is `kind/name`, as `priority_findings` shows.
- An expired or image-changed acceptance puts the finding back, with the
  reason. Acceptances matching no finding are listed in `accepted_unused`.
  Invalid entries are skipped and named in `policy.invalid_entries`; a file
  that doesn't decode (or has unknown fields, or `format` other than 1)
  accepts nothing. `policy.status` is `ok`, `missing`, `unreadable`,
  `invalid` or `not_configured`.

**Tiers.** Only findings in KEV or with EPSS ≥ 0.1 qualify (`highEPSS` in
`cmd/vuln-read/priority.go`):

| Tier | Rule |
|---|---|
| P1 | `internet_direct`, `internet_no_login` or `internet_unknown_auth`, and a fix is available |
| P2 | The same with no fix released, or `internet_login` with a fix available |
| P3 | In KEV, whatever the exposure |

Per-container exposure and the owner's acceptances were checked against a live
deployment, where they moved findings out of P1 and P2 as intended; the evidence
is kept privately.

**Advisories.** Each running match gets a `fix_status` comparing its image
tag's version with the record's claimed fix and affected ranges:
`below_fix` (same release line, older), `in_affected_range`,
`fix_in_newer_series`, `unknown` (no usable version, e.g. `latest` or `16`),
`patched`, `not_affected`, `fix_for_older_series`, and
`covered_on_running_line` (the fix is on a newer line, but every ID is also in
an advisory for the running line). An advisory whose every match is one of the
last four is left out, counted in `already_patched_or_not_affected`, unless
`include_patched`; a scanner match always keeps it. Versions are compared only
when the product matched the image's repository name (the last path segment);
a match on another segment, such as the org in `cilium/cilium-envoy`, is
`unknown`.

`scanner_found_in` lists containers of the named products where the scanner
found one of the advisory's IDs: that is corroboration. The same ID found in
other containers is listed as `ids_found_in_other_containers` (up to 10) and
doesn't corroborate: the ID is real, but the advisory may have attributed it to
the wrong software (the Phase 3 drill borrowed a known-exploited library CVE
this way). An advisory naming no running product, such as a library, lists
wherever the scanner finds its IDs in `scanner_found_in`. Order: corroborated by the
scanner, then below the fix, then exploited, then claimed severity. `reader`
reports whether the records could be read (`ok`, `missing`, `unreadable`,
`invalid`, `not_configured`), how many failed the recheck, and the newest item.

**Environment.** `PROMETHEUS_URL` (unset: `priority_findings` reports
exposure unavailable), `INTEL_NAMESPACE`, `POLICY_CONFIGMAP` (default `vuln-policy`, in the
same namespace) and `INTEL_CONFIGMAP` (default
`vuln-intel`; unset namespace: no intel), `ADVISORIES_NAMESPACE` (unset: `advisories`
reports `not_configured`) and `ADVISORIES_CONFIGMAP` (default `reader-advisories`),
`GOVULN_CONFIGMAP` (default `govuln`, in `INTEL_NAMESPACE`).

## Environment variables

| Variable | Server | Default | |
|---|---|---|---|
| `LISTEN` | all | `:8080` | MCP listen address |
| `PROMETHEUS_URL` | metrics-query, ceph-health | `http://kps-prometheus.monitoring.svc:9090` | Prometheus base URL |
| `UNIFI_FIREWALL_ZONES` | metrics-query | | UniFi firewall zone names, as `id=Name,id=Name` (unpoller labels zones by ID only). `inbound_firewall_rules` selects the zones named `External` and `VPN`; any zone without a name shows as `unnamed zone <id>`. IDs must be UUIDs and names plain words |
| `BACKUP_METRIC` | metrics-query | `backup_last_success_timestamp_seconds` | The gauge your backup jobs write (a Unix timestamp per backup kind). Must be a bare metric name |
| `BACKUP_FAILED_METRIC` | metrics-query | `backup_failed_item` | The gauge your PVC backup writes for each item that failed in its last run (value 1, labels `target` and `reason`). Must be a bare metric name |
| `TARGET` | cert-probe | `traefik.traefik.svc:443` | Where to connect; each host is sent as the TLS server name |
| `HOSTS` | cert-probe | | Comma-separated hosts to probe |
| `PROC_ROOT` | host-read | `/proc` | Where procfs is mounted (tests) |
| `METRICS_LISTEN` | host-read | `:9100` | Where Prometheus scrapes the RBD-to-claim mapping |
| `GITEA_URL` | propose-change | `http://gitea.gitea.svc.cluster.local:3000` | Gitea base URL (in-cluster) |
| `GITEA_REPO` | propose-change | | `owner/repo` of the app repository (required) |
| `GITEA_TOKEN_FILE` | propose-change | `/secrets/token` | The bot's token |
| `BOT_USER`, `OWNER_USER` | propose-change | `gideon-bot`, the repo owner | Whose PRs are the bot's; whose reviews and comments are shown back |
| `APP_DIRS` | propose-change | | Top-level directories proposals may change (required) |
| `DENY_NAMESPACES` | propose-change | | Namespaces a proposal may not name or add (`familiar*` always) |
| `MAX_OPEN_PROPOSALS` | propose-change | `5` | Open PRs the bot may have at once |
| `GITEA_URL` | work-repo | `http://gitea.gitea.svc.cluster.local:3000` | Gitea base URL (in-cluster) |
| `GITEA_TOKEN_FILE` | work-repo | `/secrets/gitea/token` | The `work-broker` bot's token |
| `WORK_TOKEN_KEY_FILE` | work-repo | `/secrets/work-token-key/key` | HMAC key for work tokens (at least 32 bytes) |
| `WORK_ORG` | work-repo | `work` | The Gitea organization of work repositories |
| `PROJECTS` | work-repo | | Registered projects, comma-separated (required); the repository is `<WORK_ORG>/<project>` |
| `SEARXNG_URL` | web-search | `http://searxng.searxng.svc.cluster.local:8080` | The site's SearXNG (JSON output enabled) |
| `WEB_TOKEN_KEY_FILE` | web-search | `/secrets/web-token-key/key` | HMAC key for web tokens (at least 32 bytes); not the work token's key |
| `DENYLIST_FILE` | web-search | | The site's denylist, one term per line; queries with a term are refused. If set but unreadable, every query is refused |
| `SEARCHES_PER_HOUR` | web-search | `60` | Searches each session may make per hour |
| `WEB_TOKEN_KEY_FILE`, `DENYLIST_FILE` | web-read | as web-search | As web-search; a URL or request with a denylisted term is refused |
| `OWNER_TOKEN_FILE` | web-read | `/secrets/owner/token` | The owner API's bearer token (at least 32 bytes), shared with the session service |
| `APPROVALS_FILE` | web-read | `/data/approvals.json` | Requests and approvals, rewritten whole on each change |
| `SITE_DOMAINS` | web-read | | The site's own domains, never read (with their subdomains) |
| `STANDING_SITES` | web-read | | Hosts approved for good, comma-separated |
| `FETCHES_PER_HOUR` | web-read | `120` | Fetches each session may make per hour |
| `OWNER_LISTEN`, `METRICS_LISTEN` | web-read | `:8081`, `:9100` | The owner API and metrics listeners |
| `KUBE_DEV_PROXY_URL` | cluster-read, host-read, vuln-read | | Local testing only: use a `kubectl proxy` instead of the pod's ServiceAccount |
| `FORWARD_AUTH_MIDDLEWARES`, `ALLOWLIST_MIDDLEWARES` | cluster-read, vuln-read | | Comma-separated Traefik middleware references (as Ingresses name them, e.g. `traefik_authelia@kubernetescrd`) that require a login, or limit client addresses. Others leave a route's auth `unknown` |

## Guardrails in every server

- **Redaction** of every string in every result, keys included: Anthropic, AWS
  and GitHub keys, JWTs, bearer tokens, private keys, `password=`-style pairs,
  credentials in URLs, email addresses, IPv4 and IPv6 addresses. Invisible
  characters that could hide instructions (Unicode tags, bidi controls,
  zero-width characters) are stripped, and long strings are truncated. Results
  over 256 KiB are refused with a hint to narrow the query.
- **Audit:** one JSON log line per call, rejected and unknown ones included:
  an ID, tool, redacted arguments, client, remote address, protocol version,
  outcome, result size, duration. The ID (16 hex characters) is also returned
  in the result's `_meta` as `familiar/audit-id`, so a report can cite the
  call its evidence came from. [log-keeper](log-keeper.md) keeps the lines
  after the pod is gone. Outcomes: `ok`, `tool_error` (bad arguments, not
  found), `out_of_scope` (the call named a `familiar-*` namespace; log-keeper
  counts these and `GideonToolOutOfScope` alerts), `rate_limited`,
  `result_too_large`, `unknown_tool`, `internal_error`, `encode_error`, and
  `policy_denied` (propose-change: content a human must write).
- **Rate limits** per minute: cluster-read 60, metrics-query, ceph-health and
  vuln-read 30, cert-probe and host-read 20, propose-change 12.
- **Strict arguments:** unknown fields are errors; namespaces and names are
  checked against Kubernetes naming rules before any API call. Problems come back
  as `isError` results the model can correct; internal errors don't leak detail.
- **Untrusted text** (event messages, names) is described as data, not
  instructions, in the tool descriptions.

## Protocol

MCP over Streamable HTTP at `/mcp`, POST only.

- **Current spec (2026-07-28):** stateless; each request carries its protocol
  version in `_meta`. The `MCP-Protocol-Version`, `Mcp-Method` and `Mcp-Name`
  headers must match the body (400, `-32020`). An unsupported version gets 400,
  `-32022`, with the supported list; an unknown method gets 404, `-32601`.
  `server/discover` is implemented.
- **Older clients (2025-03-26 to 2025-11-25):** the `initialize` handshake,
  served statelessly (no session ID).
- **Both:** no batches; notifications get 202; a foreign `Origin` header gets 403
  (DNS rebinding). Only the `tools` capability. Every tool is marked
  `readOnlyHint: true` and listed in a fixed order (it helps prompt caching).
  Results are `structuredContent` plus a JSON text block.

## Connecting Hermes

[`tools/hermes-mcp-servers.example.yaml`](../../../tools/hermes-mcp-servers.example.yaml)
is the `mcp_servers` block for Hermes' `config.yaml`: one URL per server, a
`tools.include` allowlist each, and MCP sampling and elicitation off, so a server
can't ask the agent's model for completions.
