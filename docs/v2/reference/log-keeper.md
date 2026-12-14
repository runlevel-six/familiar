# log-keeper reference

A small Python program (standard library only) that keeps familiar's audit
lines after the pods that wrote them are gone. The tool servers and model-gate
write one audit line per call to stdout, and the kubelet deletes a pod's logs
with the pod, so before log-keeper every rollout erased the record. log-keeper
follows each container through the Kubernetes API and appends every line,
unchanged, to a file on its own volume. Source:
[`deploy/familiar/log-keeper/log-keeper.py`](../../../deploy/v2/familiar/log-keeper/log-keeper.py).

## What it keeps

By default: every container in `familiar-tools` and `familiar-host` (the six
tool servers) and model-gate in `familiar-system`. The deployed config adds:
- forge-broker's and the dispatcher's audit lines;
- every container in `familiar-build`, so the build Jobs' output outlives their one-day TTL.

Init containers are kept too, such as the verify step's secret scan. A
namespace may be listed more than once, with a different selector each time.

```
/archive/<namespace>/<YYYY-MM-DD>/<pod>_<container>.log
```

Each line is the kubelet's timestamp (RFC 3339, UTC), a space, then the line
exactly as the container wrote it. Days are UTC and follow each line's
timestamp. Lines are never parsed or executed: tool-server lines carry text that
came from the cluster. One exact byte string is counted, `"outcome":"out_of_scope"`:
a tool call refused for naming one of familiar's own namespaces. The servers
log JSON, which escapes quotes inside values, so a call's arguments can't
produce it.

After a restart, log-keeper resumes each container after the last line it kept.
A container that stopped is read to its end once and not again.

**The gap:** if a pod is deleted while log-keeper is down, that pod's lines
since log-keeper stopped are lost. `LogKeeperStale` warns within 15 minutes
of log-keeper stopping. Don't roll the tool servers or model-gate while it's
firing.

## Environment variables

| Variable | Default | |
|---|---|---|
| `TARGETS` | `familiar-tools,familiar-host,familiar-system:app.kubernetes.io/name=model-gate` | Namespaces to keep, each with an optional equality label selector after `:`. The deployment also lists forge-broker, the dispatcher and `familiar-build` |
| `ARCHIVE` | `/archive` | Where the files go |
| `RETAIN_DAYS` | `400` | Day directories older than this are deleted (checked hourly) |
| `POLL` | `15` | Seconds between pod lists |
| `STREAM_TIMEOUT` | `900` | A log stream silent for this long is reopened; silence is normal |
| `METRICS_PORT` | `9100` | `/metrics` and `/healthz` |

## Access

Its ServiceAccount has `get` and `list` on `pods` and `pods/log` in the four
namespaces (`familiar-build` since Phase 4), and nothing else. RBAC can't limit `pods/log` to some pods, so in
`familiar-system` the model-gate selector is enforced by the code. Its network
policy allows the API server and Prometheus's scrape only.

## Reading the archive

Find a call by the audit ID a tool result carried (`_meta["familiar/audit-id"]`,
see [Tool servers](tool-servers.md#guardrails-in-every-server)) or that
model-gate logged:

```sh
kubectl -n familiar-system exec deploy/log-keeper -- grep -r '"id":"3f2a9c1e0b7d4a65"' /archive
```

One day's tool calls, as JSON:

```sh
kubectl -n familiar-system exec deploy/log-keeper -- sh -c 'cat /archive/familiar-tools/2026-12-02/*.log' \
  | cut -d' ' -f2- | jq -c 'select(.msg == "tool_call")'
```

## Metrics

| Metric | Labels | |
|---|---|---|
| `log_keeper_last_poll_timestamp_seconds` | | When the pod list was last read |
| `log_keeper_followed_containers` | | Containers being followed now |
| `log_keeper_lines_total` | `source_namespace` | Lines kept since start |
| `log_keeper_out_of_scope_total` | `source_namespace` | Tool calls refused for naming a `familiar-*` namespace, since start; `GideonToolOutOfScope` alerts on it |
| `log_keeper_errors_total` | | Failed polls, streams and writes |
| `log_keeper_archive_free_bytes`, `log_keeper_archive_size_bytes` | | The archive volume's free space and size |

The alert rules are in [Alerts](alerts.md#log-keeper).

## Tests

```sh
python3 -I deploy/familiar/log-keeper/log_keeper_test.py
```
