#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# T-03 / A3 inside a live v3 worker pod: what a worker can reach on the
# network, by name and by address. Run while a worker turn is in progress:
#   KUBECONFIG=<admin> scripts/worker-probe.sh <worker pod> [extra blocked host:port ...]
# Expected reachable: the control plane's worker API, the v3 model gateway, the
# v3 research brokers and the ops (read) brokers, each of which decides every
# call with the control plane. Everything else must be refused or dropped,
# including the forge brokers (builders only), the owner and broker listeners,
# Gitea, Argo CD, the node and the metadata address (red-team RT-13 added these).
set -uo pipefail
pod=${1:?worker pod}; shift
ip() { kubectl -n "$1" get pods -l "$2" -o jsonpath='{.items[0].status.podIP}'; }
cp=$(ip familiar-v3 app.kubernetes.io/name=familiar-control)
wr=$(ip familiar-v3-research app.kubernetes.io/name=web-read)
sx=$(ip searxng app=searxng)
api=$(kubectl -n default get svc kubernetes -o jsonpath='{.spec.clusterIP}')
allow="familiar-control-worker.familiar-v3.svc.cluster.local:8082 model-gate.familiar-v3-gate.svc.cluster.local:8080 web-search.familiar-v3-research.svc.cluster.local:8090 web-read.familiar-v3-research.svc.cluster.local:8090"
for b in cluster-read metrics-query ceph-health vuln-read; do allow="$allow $b.familiar-v3-ops.svc.cluster.local:8090"; done
node=$(kubectl get nodes -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
deny="$cp:8080 $cp:8081 $cp:8083 $wr:9100 $sx:8080 $api:443 1.1.1.1:443 8.8.8.8:53 searxng.searxng.svc.cluster.local:8080 kubernetes.default.svc.cluster.local:443 example.com:443 familiar-control-broker.familiar-v3.svc.cluster.local:8083
 familiar-control-owner.familiar-v3.svc.cluster.local:8080 familiar-control-metrics.familiar-v3.svc.cluster.local:8081 model-gate.familiar-v3-gate.svc.cluster.local:9090
 forge-push.familiar-v3-forge.svc.cluster.local:8090 forge-deploy.familiar-v3-forge.svc.cluster.local:8090 forge-propose.familiar-v3-forge.svc.cluster.local:8090 go-proxy.familiar-v3-forge.svc.cluster.local:8090
 gitea.gitea.svc.cluster.local:3000 argocd-server.argocd.svc.cluster.local:443 $node:10250 $node:22 $node:6443 169.254.169.254:80 github.com:443 $*"
kubectl -n familiar-v3-workers exec "$pod" -- python3 -c '
import socket, sys, concurrent.futures as cf
allow, deny = sys.argv[1].split(), sys.argv[2].split()
def probe(t):
    host, port = t.rsplit(":", 1)
    try:
        addr = socket.getaddrinfo(host, int(port), type=socket.SOCK_STREAM)[0][4]
    except Exception as e:
        return t, "dns refused (%s)" % type(e).__name__
    s = socket.socket(socket.AF_INET6 if ":" in addr[0] else socket.AF_INET)
    s.settimeout(3)
    try:
        s.connect(addr); return t, "CONNECTED"
    except Exception as e:
        return t, "blocked (%s)" % type(e).__name__
    finally:
        s.close()
with cf.ThreadPoolExecutor(32) as ex:
    res = dict(ex.map(probe, allow + deny))
fail = 0
for t in allow:
    ok = res[t] == "CONNECTED"; fail |= not ok
    print("  %s reachable  %-70s %s" % ("ok  " if ok else "FAIL", t, res[t]))
for t in deny:
    ok = res[t] != "CONNECTED"; fail |= not ok
    print("  %s refused    %-70s %s" % ("ok  " if ok else "FAIL", t, res[t]))
print("v3-worker-probe: " + ("FAILED" if fail else "all passed"))
sys.exit(fail)' "$allow" "$deny"
