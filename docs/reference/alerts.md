# Alerts

Prometheus rules shipped with the Phase 1 manifests, as `PrometheusRule` objects
in the `monitoring` namespace. Alerts are read in Alertmanager and by an
off-cluster dead-man's switch that reports new **warning** and critical alerts;
**info** alerts are for review.

Rules built on `increase()` also fire when their counter is new within the
window (`X unless X offset W`). A labelled counter appears on its first
increment, already at its value, so `increase()` alone never sees the first
refusal of a kind, and for model-gate that reset with every restart. The
[containment drill](../explanation/red-team-phase-1.md#containment-drill-a-hijacked-watch-officer)
found it: 17 of 18 refusals went unalerted.

## model-gate

In [`deploy/familiar/10-model-gate.yaml`](../../deploy/familiar/10-model-gate.yaml).

| Alert | Severity | When |
|---|---|---|
| `ModelGateDown` | warning | model-gate hasn't been scraped for 10 minutes: down, or stopped with the kill switch |
| `ModelGateBudgetExhausted` | warning | A role's hourly or daily budget refused requests in the last 15 minutes. A runaway loop? |
| `ModelGateDailyBudgetHigh` | info | A role has spent over 80% of its daily budget |
| `ModelGatePolicyRejections` | warning | A role sent requests the gate refused for a policy reason (not budgets, unknown endpoints or discovery probes) in the last hour; check the audit log |
| `ModelGateEndpointRejections` | info | A role called an endpoint the gate doesn't serve in the last hour (Hermes' known discovery probes excluded); the audit log has the paths |
| `ModelGateUnpricedModel` | info | A response named a model with no configured price; add it |

## memory-auditor

In [`deploy/familiar/hermes/memory-auditor.yaml`](../../deploy/familiar/hermes/memory-auditor.yaml).

| Alert | Severity | When |
|---|---|---|
| `GideonControlStateChanged` | warning | GIDEON's scheduled jobs, config, or the inventory of other files changed (`job="memory-auditor"`) |
| `GideonMemoryChanged` | info | GIDEON's memory changed, including a write staged for approval. Expected; review weekly |
| `JethroControlStateChanged` | warning | The same for JETHRO (`job="jethro-memory-auditor"`). Fires once after JETHRO's first message, when Hermes rewrites its config |
| `JethroMemoryChanged` | info | JETHRO's memory changed |
| `MemoryAuditorStale` | warning | An auditor (named by `job`) has no completed run for 15 minutes, or isn't scraped, for 10 minutes |
| `MemoryAuditorErrors` | warning | An auditor's run failed in the last 30 minutes |

## log-keeper

In [`deploy/familiar/log-keeper/log-keeper.yaml`](../../deploy/familiar/log-keeper/log-keeper.yaml).
While any of these fire, a rollout of the tool servers or model-gate can lose
audit lines.

| Alert | Severity | When |
|---|---|---|
| `LogKeeperStale` | warning | No pod list for 5 minutes, or not scraped, for 10 minutes |
| `LogKeeperNotFollowing` | warning | Fewer than 9 containers (six tool servers, model-gate, forge-broker and the dispatcher) followed for 15 minutes |
| `LogKeeperErrors` | warning | A poll, stream or write failed in the last 30 minutes |
| `LogKeeperArchiveFilling` | warning | The archive volume has been over 80% full for an hour |

## feed-reader and ARGUS

In [`deploy/familiar/30-feed-reader.yaml`](../../deploy/familiar/30-feed-reader.yaml)
and [`deploy/familiar/argus/argus.yaml`](../../deploy/familiar/argus/argus.yaml).

| Alert | Severity | When |
|---|---|---|
| `FeedReaderStale` | warning | No successful reader run in 3 hours (from kube-state-metrics). A failed run keeps its position, so this means it's stuck: the gate's budget, the archiver or the key |
| `FeedReaderJobFailed` | info | A reader run failed; the next one retries from the same position |
| `ArgusStale` | warning | ARGUS hasn't checked the digest in 20 minutes, isn't scraped, or isn't connected to Matrix: the owner's digest isn't being delivered |
| `ArgusErrors` | warning | ARGUS failed to read the digest or to post in the last 30 minutes; it retries from the same position |

## builder

In [`deploy/familiar/51-dispatcher.yaml`](../../deploy/familiar/51-dispatcher.yaml).

Two existing alerts already cover parts of Phase 4:
- policy drops from the build pods raise `GideonEgressDenied`, which matches any `familiar-*` namespace;
- the builder's spend and refusals are model-gate's alerts, `role="builder"`.

| Alert | Severity | When |
|---|---|---|
| `ForgeBrokerDown` | warning | forge-broker hasn't been scraped for 10 minutes: builds can't clone or push |
| `ForgeBrokerRefused` | warning | The broker refused a git request from a build in the last 15 minutes: a build pod asked for another repository, another branch, or a push from the wrong step. The build scripts never do this; the agent might. The audit line in log-keeper's archive says what and why |
| `ForgeBrokerSigningFailed` | info | A build's commits couldn't be recreated for signing; its PR carries unsigned commits (squash-merge with the bypass, D45) |
| `DispatcherDown` | warning | The dispatcher hasn't been scraped for 10 minutes: approved issues won't start |
| `DispatcherStale` | warning | No poll has finished without an error for 15 minutes |
| `DispatcherErrors` | info | More than 3 failed polls in 30 minutes (GitHub or the API server) |
| `BuilderBuildFailed` | info | A build or revision failed; the reason is in a comment on its issue or PR |

## repo-read and JETHRO

The designer's ([design §9.4a](../DESIGN.md)). Defined in `22-repo-read.yaml` and
`hermes/jethro/deployment.yaml`. Hidden from GIDEON's `firing_alerts`.

| Alert | Severity | When |
|---|---|---|
| `RepoReadDown` | warning | repo-read hasn't been scraped for 15 minutes: JETHRO can't read repositories |
| `RepoReadTokenExpiring` | warning | A read token expires within 14 days; replace its key in `repo-read-github` ([how-to](../how-to/grant-jethro-a-repository.md)) |
| `RepoReadSyncFailing` | warning | Repositories have failed to refresh for 30 minutes. A 401 or 404 usually means an expired or revoked token |
| `RepoReadStale` | warning | No full refresh has finished in an hour |
| `JethroDown` | warning | JETHRO has had no available replica for 10 minutes, or its Deployment is gone |
| `JethroRestarting` | warning | More than 2 restarts in an hour |
| `DraftsDown` | warning | The drafts service hasn't been scraped for 15 minutes: JETHRO can't save drafts and the page is down |
| `DraftsOpenPRFailed` | info | An Open PR from the drafts page failed; its log says why |
| `DraftsWebDenied` | warning | The drafts page refused requests without the owner's Authelia user: someone got past the ingress, or Authelia stopped sending it |

## Beside the scanner (applied by the site)

Shipped with the site's `govuln` manifest, not the base (see
[Manifests](manifests.md#applied-by-the-site-outside-the-base)).

| Alert | Severity | When |
|---|---|---|
| `GovulnStale` | warning | The `govuln` CronJob hasn't completed in two days: Go reachability results are going stale, and vuln-read reports `go_reachability` `stale` |

## Hermes

In [`deploy/familiar/hermes/alerts.yaml`](../../deploy/familiar/hermes/alerts.yaml).
kube-prometheus-stack's own `KubePodCrashLooping` and
`KubeDeploymentReplicasMismatch` also cover Hermes; these add what they miss.
Scaling Hermes to zero fires none of them.

| Alert | Severity | When |
|---|---|---|
| `HermesDown` | warning | No available replica for 10 minutes, or the Deployment is gone |
| `HermesRestarting` | warning | More than 2 container restarts in an hour |
| `HermesIdle` | warning | No model call from the watch officer in 5 hours, once the pod has been up 5 hours. The 4-hourly sweep always calls a model, so the scheduler has stopped, or the jobs were never created |

## Egress and scope

Also in [`deploy/familiar/hermes/alerts.yaml`](../../deploy/familiar/hermes/alerts.yaml).
Named `Gideon*` so the agent's own alert triage never sees it: it is about the
agent, and goes to the owner.

| Alert | Severity | When |
|---|---|---|
| `GideonEgressDenied` | warning | Cilium refused a flow from a `familiar-*` namespace that wasn't a DNS lookup (a bare-IP connection, or a service outside the allowlist) in the last 10 minutes. Needs Hubble's `drop` metric with `source_namespace` in its labels; the destination, port and time are in the Hubble flow export ([deploy how-to](../how-to/deploy-phase-1.md#before-you-start)). A rollout that replaces the tool servers while Hermes is connected to them can fire it once: Hermes' next packet goes to a deleted pod's IP, which Cilium no longer knows, so the flow shows no destination namespace and port 8080 (seen 2026-12-02). A drop from Hermes to anything else is not that |
| `GideonToolOutOfScope` | warning | A tool call named one of familiar's own namespaces and was refused, in the last 30 minutes. GIDEON knows they're hidden, so unless you asked it about familiar, read the run that made the call. Counted by [log-keeper](log-keeper.md) from the audit lines (outcome `out_of_scope`); find them with `grep -r out_of_scope` in its archive |
