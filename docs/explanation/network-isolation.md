# Network isolation

The network is familiar's main containment. If the agent can't reach a
destination, no amount of prompt injection gets data there. Every familiar
namespace starts from default-deny for both ingress and egress, and each
component then gets exactly the connections it needs. The table of what's
allowed is in [Manifests and policies](../reference/manifests.md#what-each-policy-allows).

In short:

- **Hermes** reaches model-gate's role port, the six tool servers and the
  Matrix homeserver, and can resolve only those eight names.
- **model-gate** is the only thing that reaches the internet, and only
  `api.anthropic.com` on port 443.
- **cluster-read** and **vuln-read** reach the Kubernetes API;
  **metrics-query**, **ceph-health** and **vuln-read** (for port forwards)
  reach Prometheus; **cert-probe**
  reaches the ingress controller; **host-read** reads the node's `/proc` and
  reaches the Kubernetes API for pod names.
- **memory-auditor** has no egress at all.
- **Nothing** in familiar reaches Alertmanager, whose unauthenticated API can
  create silences.
- **The exploit intelligence** vuln-read uses (CISA KEV and EPSS) is fetched by
  a daily CronJob outside familiar, next to the vulnerability scanner, allowed
  only those two hostnames; it writes one ConfigMap of validated IDs and
  scores, which vuln-read may read. Nothing in familiar gained internet egress
  for it.

## Allowing one hostname

Limiting model-gate to `api.anthropic.com` uses Cilium's `toFQDNs` rules: Cilium
watches the pod's DNS answers and allows connections only to the addresses it
learned for permitted names. Testing that before relying on it turned up several
ways it fails quietly. Re-run the test after every Cilium upgrade or config change
([how-to](../how-to/verify-fqdn-egress.md)).

Results on Cilium 1.20.5 (2026-11-22):

| Setup | `api.anthropic.com:443` | other hosts | raw IP | `api.anthropic.com:80` |
|---|---|---|---|---|
| No policy | reached | reached | reached | reached |
| Policy, L7 proxy off | reached | **reached** | **reached** | **reached** |
| Policy, L7 proxy on, DNS allowed for any name | reached | blocked | blocked | blocked |
| DNS limited to exact names, default `ndots:5` | **can't resolve** | blocked | blocked | blocked |
| **DNS limited to exact names, pod `ndots:1`** | **reached** | **blocked** | **blocked** | **blocked** |

What that taught:

1. **With Cilium's L7 proxy off, an FQDN policy fails open.** Cilium marks the
   policy `Valid=False` and enforces *nothing*. The only sign is the status
   condition. The proxy has to be on (it adds a `cilium-envoy` DaemonSet).
2. **The Cilium operator caches the old setting.** After changing Cilium's
   configuration, restart `cilium-operator` too, or policy status stays stale.
3. **Always check `Valid=True` after applying a policy**, and alert on invalid
   ones.
4. **Allow DNS for exact names only** (`matchName`). Allowing any name leaves
   DNS open as a way to send data out.
5. **Pods under strict DNS need `ndots: 1`.** With the default `ndots:5`, the
   resolver first tries search-domain variants of every name; the DNS proxy
   refuses them, and musl-based resolvers give up before trying the real name.
   So in-cluster names are written fully qualified
   (`model-gate.familiar-system.svc.cluster.local`) and listed one by one.
6. **Raw-IP connections are blocked.** Only addresses learned from allowed DNS
   answers work, and only on the allowed ports.

## Kata VMs and Service addresses

Hermes runs in a Kata Containers VM, which has its own kernel. With Cilium's
kube-proxy replacement, Cilium can translate a Service's ClusterIP to a pod
address at the socket level, inside the host kernel, when a connection is
opened. Connections from inside the VM never pass through those hooks, so the
VM's packets leave with the ClusterIP untranslated. On the author's cluster that
meant DNS to the CoreDNS ClusterIP was answered by a resolver on the LAN (with
NXDOMAIN for every cluster name), and the API server's ClusterIP timed out.

The fix is Cilium's `socketLB.hostNamespaceOnly=true`: socket-level translation
for host processes only, and per-packet translation at the pod's interface for
every pod, VM or not. Two things worth knowing:

- Cilium's `cilium-config` ConfigMap said `bpf-lb-sock: "false"` while the agent
  had socket load balancing enabled for pods. `cilium-dbg status --verbose` is
  the source of truth.
- Under default-deny policies, untranslated packets are dropped rather than
  leaking, so the failure shows up as a broken agent, not a quiet leak. The FQDN
  egress test passes under Kata exactly as under runc.

## Beyond the cluster network

Two paths leave the cluster without crossing a network policy, and both are
closed elsewhere:

- **Anthropic's server-side tools** (web fetch, web search, code execution, the
  MCP connector) would make the API itself fetch URLs for the agent.
  model-gate refuses them, along with any tool type it doesn't know.
- **The messaging channel.** Matrix runs inside the cluster with federation
  off, so the agent's only external audience is the owner's own devices.
  Server-side settings make every room encrypted; Hermes' own "E2EE required"
  setting only means it refuses to start without crypto.

## Recording what was refused

A refusal is only useful evidence if someone can see it later. Hubble's own
flow buffer holds a few thousand flows, seconds on a busy node, and its drop
metric records namespaces but no destination. So familiar's refused flows are
exported to a file on the node (Hubble's flow export, filtered to `DROPPED`
flows from `familiar-*`), and `GideonEgressDenied` alerts the owner on any
refused connection that isn't a DNS lookup.

The first week's review, before the export existed, counted about 17,500
refused DNS lookups from the agent's namespace: two thirds of all its lookups.
Every one was the software stack, none the agent:

- the Kata guest VM's time client (chrony) asking for `ntp.ubuntu.com` every
  ~20 minutes through the pod's DNS;
- Hermes fetching its model catalog from GitHub and its project site;
- each name asked twice, as written and with the cluster search suffix.

Containment held throughout, but noise like that hides a real attempt. They
are now switched off at the source (a kernel parameter masks the guest's time
clients, which keep time from the host anyway; Hermes' model catalog and
unused plugins are off), and the record shows nothing refused since. Lesson:
when the policy keeps refusing the same thing, find out who is asking and stop
them asking; don't let the refusals become background.
