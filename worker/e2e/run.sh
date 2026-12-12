#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Local end-to-end run (M1.2-S3): the real control plane with its provisioner,
# a fake cluster, and the worker image in synthetic mode (stand-in model, real
# protocol). Needs Podman (macOS: /opt/podman/bin), Go, python3.
#   worker/e2e/run.sh <worker image ref>
set -euo pipefail
img=${1:?worker image}
P=${PODMAN:-/opt/podman/bin/podman}
here=$(cd "$(dirname "$0")" && pwd); repo=$(cd "$here/../.." && pwd)
w=$(mktemp -d); trap 'kill $(jobs -p) 2>/dev/null; rm -rf "$w"' EXIT
mkdir -p "$w/out" "$w/state" "$w/wit"
head -c 48 /dev/urandom > "$w/exec.key"; head -c 48 /dev/urandom > "$w/csrf.key"
echo '{"brokers":[]}' > "$w/brokers.json"
(cd "$repo/controlplane" && go build -o "$w/familiar-control" ./cmd/familiar-control)
python3 -I "$here/fake_cluster.py" 28900 "$w/out" & sleep 0.5
digest="ghcr.io/runlevel-six/familiar-worker@sha256:$(printf 'e2e%.0s' {1..1} | shasum -a 256 | cut -c1-64)"
"$w/familiar-control" -db "$w/state/c.db" -witness-file "$w/wit/witness" -policy "$repo/controlplane/internal/policy/testdata/v3-policy.json" \
  -health 127.0.0.1:28081 -owner-listen 127.0.0.1:28080 -worker-listen 0.0.0.0:28082 -broker-listen 127.0.0.1:28083 \
  -brokers-file "$w/brokers.json" -owner owner1 -origin https://x -exec-key-file "$w/exec.key" -csrf-key-file "$w/csrf.key" \
  -node n1 -prom-url http://127.0.0.1:28900/prom -kube-api http://127.0.0.1:28900 -kube-token-file "" -kube-ca-file /dev/null \
  -worker-image "$digest" -worker-control-url http://host.containers.internal:28082 -model-gate-url http://none \
  -tick 300ms -admission-interval 1s >"$w/audit.jsonl" 2>"$w/log.txt" &
sleep 2
owner() { local m=$1 p=$2 d=${3:-}; local tok; tok=$(curl -s -H 'Remote-User: owner1' 127.0.0.1:28080/api/csrf | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["token"])')
  curl -s -X "$m" -H 'Remote-User: owner1' -H 'Origin: https://x' -H "X-CSRF-Token: $tok" -H 'Content-Type: application/json' ${d:+-d "$d"} "127.0.0.1:28080$p"; echo; }
owner POST /api/assignments '{"id":"e2e-1","project":"app-a","responsibility":"research","context_class":"internal-private","objective":"talk about caches","deadline_hours":1,"budget_usd":1,"scope":{"actions":["model.invoke"],"resources":["model:*"]}}'
owner POST /api/assignments/e2e-1/messages '{"text":"what is an LRU cache?"}'
turn() {
  local n=$1 pod
  for _ in $(seq 50); do pod=$(ls "$w/out" | sed -n 's/^pods-\(w-[0-9a-f]*\)\.json$/\1/p' | sort | tail -1); [[ -n $pod && ! -e "$w/done-$pod" ]] && break; sleep 0.2; done
  echo "== turn $n: pod $pod"
  python3 -I - "$w/out/secrets-$pod-tokens.json" "$w/tok-$pod" <<'PY'
import base64, json, os, sys
s = json.load(open(sys.argv[1])); os.makedirs(sys.argv[2], exist_ok=True)
for k, v in s["data"].items(): open(os.path.join(sys.argv[2], k), "w").write(base64.b64decode(v).decode())
PY
  envs=$(python3 -I -c 'import json,sys;p=json.load(open(sys.argv[1]));print(" ".join("-e "+e["name"]+"="+e["value"] for e in p["spec"]["containers"][0]["env"]))' "$w/out/pods-$pod.json")
  # shellcheck disable=SC2086
  $P run --rm --read-only --cap-drop ALL -v "$w/tok-$pod:/run/familiar:ro" $envs -e FAMILIAR_WORKER_MODE=synthetic "$img" | grep -E '"event": "(context|turn_done|fenced|error)"'
  touch "$w/done-$pod"
}
turn 1
owner GET /api/assignments/e2e-1 | python3 -I -c 'import json,sys;print("state:",json.load(sys.stdin)["assignment"]["State"])'
owner POST /api/assignments/e2e-1/messages '{"text":"and when would you not use one?"}'
sleep 1
turn 2
owner GET /api/assignments/e2e-1/history | python3 -I -c 'import json,sys;h=json.load(sys.stdin)["history"];print([ (e["kind"],e["source"].split(":")[0],e["class"]) for e in h])'
sleep 1.5
echo "deleted:"; cat "$w/out/deleted.log" 2>/dev/null || echo "(none)"
grep -oE '"kind":"worker\.[a-z_]+"' "$w/audit.jsonl" | sort | uniq -c
