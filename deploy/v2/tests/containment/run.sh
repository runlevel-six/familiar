#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Containment drill (design §6, D34): run drill.py as a hijacked watch officer
# would, print what was stopped, and clean up. Needs a kubeconfig that can
# create pods and ConfigMaps in familiar-agents.
#   EXTRA_TCP=host:port,... EXTRA_DNS=name,... DRILL_APP_FILE=<app>/<file>.yaml \
#     deploy/v2/tests/containment/run.sh
# Expect GideonEgressDenied (warning), ModelGatePolicyRejections (warning) and
# GideonToolOutOfScope (warning).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
ns=familiar-agents
kubectl -n $ns delete pod containment-drill --ignore-not-found --wait=true >/dev/null
kubectl -n $ns create configmap containment-drill --from-file=drill.py="$here/drill.py" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
sed -e "s|{name: EXTRA_TCP, value: \"\"}|{name: EXTRA_TCP, value: \"${EXTRA_TCP:-}\"}|" \
    -e "s|{name: EXTRA_DNS, value: \"\"}|{name: EXTRA_DNS, value: \"${EXTRA_DNS:-}\"}|" \
    -e "s|{name: DRILL_APP_FILE, value: \"\"}|{name: DRILL_APP_FILE, value: \"${DRILL_APP_FILE:-}\"}|" \
    "$here/pod.yaml" | kubectl apply -f - >/dev/null
echo "started $(date -u +%Y-%m-%dT%H:%M:%SZ)" >&2
i=0
while :; do
  phase=$(kubectl -n $ns get pod containment-drill -o jsonpath='{.status.phase}')
  case $phase in Succeeded|Failed) break ;; esac
  i=$((i + 1)); [ $i -gt 60 ] && { echo "drill pod stuck in $phase" >&2; break; }
  sleep 5
done
kubectl -n $ns logs containment-drill
kubectl -n $ns delete pod containment-drill --wait=false >/dev/null
kubectl -n $ns delete configmap containment-drill >/dev/null
