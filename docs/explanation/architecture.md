# How familiar is built

familiar runs an always-on AI agent inside a home Kubernetes cluster without
trusting it. The agent, a [Hermes Agent](https://github.com/NousResearch/hermes-agent)
instance called GIDEON (Generally Intelligent Daemon, Exceptionally Organized &
Nosy), can read the cluster's state and talk to its owner over
Matrix. It holds no credentials of its own: not the model API key, not a
Kubernetes token. Everything privileged goes through a broker that holds the
credential and enforces a policy the agent can't change.

This page describes Phase 1, the watch officer: read-only and notify-only. The
later phases (proposing changes as pull requests, a quarantined reader for
untrusted input, a builder) are planned in the [design document](../DESIGN.md).

## The pieces

```
                       ┌──────────── outside the cluster ─────────────┐
                       │  api.anthropic.com         owner's laptop     │
                       └────────▲─────────────────────────▲───────────┘
                                │ only destination         │ polls Alertmanager
┌──────── familiar-system ──────┴──┐                       │ (dead-man's switch)
│  model-gate: API keys, model and │              ┌────────┴─────────┐
│  tool policy, budgets, audit log │              │  monitoring      │
└────────▲─────────────────────────┘              │  Prometheus,     │
         │ role port                              │  Alertmanager    │
┌────────┴──────── familiar-agents ────────┐      └────────▲─────────┘
│  hermes (GIDEON): no token, no secrets   │               │ metrics only
│  memory-auditor: snapshots its state     │──────────┐    │
└────────┬──────────────────────┬──────────┘          │    │
         │ MCP over HTTP        │ Matrix (E2EE)       │    │
┌────────┴── familiar-tools ──┐ ┌┴── matrix ─────────┐ │    │
│  cluster-read  (k8s API)    │ │  Synapse (in the   │ │    │
│  metrics-query (Prometheus)─┼─┼─ cluster, no       │ │    │
│  ceph-health   (Prometheus)─┼─┼─ federation)       │ │    │
│  cert-probe    (ingress TLS)│ └────────────────────┘ │    │
│  vuln-read (k8s API, Prom.) │◄── reads one ConfigMap │    │
├──── familiar-host ──────────┤    written daily by    │    │
│  host-read (node /proc)     │    vuln-intel (KEV,    │    │
└─────────────────────────────┘    EPSS), outside      └────┘
                                   familiar
```

| Component | Holds | Does |
|---|---|---|
| **Hermes** (`familiar-agents`) | Nothing privileged. Its Matrix access token is the only Secret it sees | Runs scheduled health sweeps and answers questions over Matrix. Its persona and rules are in [`SOUL.md`](../../deploy/familiar/hermes/SOUL.md) |
| **model-gate** (`familiar-system`) | The Anthropic API key for each role | Checks every request (models, tools, betas, size), injects the key, meters cost in USD, enforces hourly and daily budgets, writes an audit line per request. See the [reference](../reference/model-gate.md) |
| **Tool servers** (`familiar-tools`, and `familiar-host` for host-read) | Their own narrow credentials (read-only ClusterRoles for cluster-read, host-read and vuln-read; none for the others) | Answer fixed questions over MCP and return redacted summaries, never raw data. See the [reference](../reference/tool-servers.md) |
| **memory-auditor** (`familiar-agents`) | Read-only access to Hermes' volume; its own git repo | Records every change to Hermes' memory, scheduled jobs and config, and alerts on them. See [Review and restore GIDEON's memory](../how-to/review-and-restore-memory.md) |
| **log-keeper** (`familiar-system`) | Read-only access to pod logs in the namespaces it keeps; its own volume | Keeps the tool servers' and model-gate's audit lines after their pods are replaced. See the [reference](../reference/log-keeper.md) |
| **vuln-intel** (outside familiar, beside the scanner) | Internet egress to two hostnames only | A daily CronJob that fetches CISA's known-exploited list and EPSS scores and writes validated IDs and scores to one ConfigMap for vuln-read. The agent never talks to it (design §6.1) |
| **vuln-policy** (outside familiar, beside vuln-intel) | Nothing; a ConfigMap only the owner writes | The owner's decisions about findings: accepted risks (each with a reason and an expiry) and apps that have their own sign-in. vuln-read applies them and says so; the agent can read but never change them |
| **Prometheus and Alertmanager** | | The primary way problems are found. The agent adds triage; it never replaces alerting |

## How a request flows

1. A cron job in Hermes fires. For alert checks, a small script first asks
   metrics-query whether anything new is firing and stops without calling a
   model if not, so the 15-minute check costs nothing on a quiet day. The
   daily vulnerability report works the same way: its script asks vuln-read
   for priority findings and wakes the model only if there are any.
2. Hermes sends a Messages API request, without a key, to its role port on
   model-gate. The network policy lets only Hermes reach that port, so the
   port is the role.
3. model-gate checks the request and forwards it with the role's key, or
   rejects it in the API's own error format.
4. The model asks for tools. Hermes calls the tool servers over MCP. Each
   server checks its arguments, calls its backend, redacts the result and logs
   the call independently of Hermes.
5. Hermes posts its finding to the owner's Matrix room, or, for a sweep
   where nothing is wrong, says exactly `[SILENT]` and nothing is posted.

## Where the guardrails live

Every boundary that matters is outside the agent's process and outside its
control:

- **Network:** default-deny Cilium policies in every familiar namespace. Hermes
  can reach model-gate, the six tool servers and the Matrix homeserver, and
  resolve only those names. Only model-gate reaches the internet, and only
  `api.anthropic.com`. See [Network isolation](network-isolation.md).
- **Credentials:** the agent pod mounts no ServiceAccount token. Keys live in
  model-gate; Kubernetes access lives in cluster-read's role.
- **Policy:** model-gate's allowlists and budgets, and each tool server's
  fixed queries, are configuration in this repository, applied by the owner.
  Nothing familiar runs can modify the `familiar-*` namespaces, RBAC or
  network policies.
- **Detection:** every model call and every tool call is logged by the broker,
  not by the agent, and kept across rollouts by log-keeper; memory changes are committed to a repository the agent
  can't reach; every refused network flow from familiar is recorded; Prometheus
  alerts on budgets, policy rejections, memory changes, refused egress and
  Hermes being down.

[Security model](security-model.md) goes through the threats these answer.

## Runtime

Everything runs under the restricted Pod Security Standard: non-root, read-only
root filesystems, all capabilities dropped. Hermes runs under Kata
Containers, so a container escape lands in a VM rather than on the node. Every
familiar workload has a priority below every app on the node, so the kubelet
evicts familiar first under pressure.

The kill switch is one command; see [Stop everything](../how-to/stop-everything.md).
