# SPDX-License-Identifier: Apache-2.0
"""E-07 fetch: bounded, read-only Prometheus queries for the right-sizing method.

Usage: python3 -I fetch.py KUBECONFIG PROM_SERVICE_PATH OUT.json [DAYS]
  PROM_SERVICE_PATH like /api/v1/namespaces/<ns>/services/<svc>:<port>/proxy

Queries are sequential (one at a time), per namespace, 5-minute steps, and use
max_over_time so a step's value is its peak (downsampling can't hide spikes).
Output contains site data: write it only to the private record.
"""
import json
import subprocess
import sys
import time
import urllib.parse

kubeconfig, prom, out = sys.argv[1], sys.argv[2], sys.argv[3]
days = int(sys.argv[4]) if len(sys.argv) > 4 else 14
STEP = 300
end = int(time.time()) // STEP * STEP
start = end - days * 86400
calls = 0


def get(path, params):
    global calls
    calls += 1
    url = prom + "/api/v1/" + path + "?" + urllib.parse.urlencode(params)
    r = subprocess.run(["kubectl", "--kubeconfig", kubeconfig, "get", "--raw", url],
                       capture_output=True, text=True, timeout=120)
    if r.returncode != 0:
        raise SystemExit("query failed: " + r.stderr[:300])
    d = json.loads(r.stdout)
    if d.get("status") != "success":
        raise SystemExit("query error: " + str(d)[:300])
    time.sleep(0.2)  # be gentle with the shared Prometheus
    return d["data"]["result"]


def instant(q):
    return get("query", {"query": q, "time": end})


def rng(q):
    return get("query_range", {"query": q, "start": start, "end": end, "step": STEP})


namespaces = sorted({r["metric"]["namespace"] for r in instant(
    'count by (namespace) (last_over_time(container_memory_working_set_bytes{pod!=""}[%dd]))' % days)})

data = {"start": start, "end": end, "step": STEP, "days": days, "series": [], "pod_level": [],
        "requests": [], "limits": [], "owners": [], "rs_owners": [], "restarts": [], "oom": [], "qos": [], "runtime": []}
for ns in namespaces:
    sel = 'namespace="%s"' % ns
    data["series"] += rng('max_over_time(container_memory_working_set_bytes{%s,container!="",container!="POD"}[5m])' % sel)
    # Pod-level cgroup: the only usage series for Kata pods (the VM, incl. overhead).
    data["pod_level"] += rng('max_over_time(container_memory_working_set_bytes{%s,container="",pod!=""}[5m])' % sel)

data["requests"] = instant('kube_pod_container_resource_requests{resource="memory"}')
data["limits"] = instant('kube_pod_container_resource_limits{resource="memory"}')
data["owners"] = instant('last_over_time(kube_pod_owner[%dd])' % days)
data["rs_owners"] = instant('last_over_time(kube_replicaset_owner[%dd])' % days)
data["restarts"] = instant('increase(kube_pod_container_status_restarts_total[%dd]) > 0' % days)
data["oom"] = instant('max_over_time(kube_pod_container_status_last_terminated_reason{reason="OOMKilled"}[%dd]) > 0' % days)
data["qos"] = instant('kube_pod_status_qos_class > 0')
# Which pods ran under a VM runtime (their usage is only visible at pod level).
data["runtime"] = instant('last_over_time(kube_pod_runtimeclass_name_info[%dd])' % days)

with open(out, "w") as f:
    json.dump(data, f)
print("namespaces=%d queries=%d container_series=%d pod_series=%d window=%dd" % (
    len(namespaces), calls, len(data["series"]), len(data["pod_level"]), days))
