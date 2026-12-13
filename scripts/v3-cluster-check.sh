#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# In-cluster checks for the v3 worker boundary (M1.2 A2/A3), read-only or
# server-side dry runs only (nothing is created). Needs a kubeconfig that may
# impersonate service accounts and dry-run pods (the admin one):
#   KUBECONFIG=<admin> scripts/v3-cluster-check.sh <worker image ref pinned by digest>
set -uo pipefail
img=${1:?worker image ref}
ns=familiar-v3-workers
fail=0
ok()  { printf '  ok   %s\n' "$*"; }
bad() { printf '  FAIL %s\n' "$*"; fail=1; }

pod() { # a pod exactly as the provisioner makes it, then a jq-style edit by python
  python3 -I - "$img" "$1" <<'PY'
import json, sys
img, edit = sys.argv[1], sys.argv[2]
name = "w-0123456789ab"
p = {"apiVersion": "v1", "kind": "Pod",
     "metadata": {"name": name, "namespace": "familiar-v3-workers", "labels": {
         "app.kubernetes.io/name": "familiar-worker", "app.kubernetes.io/part-of": "familiar", "familiar/v3-role": "worker",
         "familiar/fence": "1", "familiar/epoch": "1", "familiar/assignment": "check-1"}},
     "spec": {"runtimeClassName": "kata", "serviceAccountName": "familiar-worker", "automountServiceAccountToken": False,
              "enableServiceLinks": False, "restartPolicy": "Never", "priorityClassName": "familiar-low", "activeDeadlineSeconds": 600,
              "securityContext": {"runAsNonRoot": True, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532, "seccompProfile": {"type": "RuntimeDefault"}},
              "containers": [{"name": "worker", "image": img, "env": [{"name": "FAMILIAR_WORKER_MODE", "value": "normal"}],
                              "securityContext": {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True, "capabilities": {"drop": ["ALL"]}},
                              "resources": {"requests": {"memory": "512Mi", "cpu": "100m"}, "limits": {"memory": "512Mi"}},
                              "volumeMounts": [{"name": "tokens", "mountPath": "/run/familiar", "readOnly": True}, {"name": "tmp", "mountPath": "/tmp"}]}],
              "volumes": [{"name": "tokens", "secret": {"secretName": name + "-tokens", "defaultMode": 0o440}},
                          {"name": "tmp", "emptyDir": {"sizeLimit": "64Mi"}}]}}
c, s = p["spec"]["containers"][0], p["spec"]
exec(edit)
print(json.dumps(p))
PY
}
dry() { kubectl create --dry-run=server -f - 2>&1; }

echo "== worker pod shape (admission policy)"
out=$(pod "pass" | dry); [[ $out == *created* ]] && ok "the provisioner's pod is admitted" || bad "the provisioner's pod is refused: $out"
while IFS='|' read -r what edit; do
  out=$(pod "$edit" | dry)
  [[ $out == *denied* || $out == *forbidden* || $out == *invalid* || $out == *Invalid* ]] && ok "refused: $what" || bad "admitted: $what ($out)"
done <<'CASES'
another image|c["image"] = "docker.io/library/busybox:latest"
the image by tag|c["image"] = img.split("@")[0] + ":latest"
a command override|c["command"] = ["sh", "-c", "id"]
another assignment's token Secret|s["volumes"][0]["secret"]["secretName"] = "w-ffffffffffff-tokens"
a hostPath volume|s["volumes"].append({"name": "h", "hostPath": {"path": "/"}})
the service account token|s["automountServiceAccountToken"] = True
no Kata|s.pop("runtimeClassName")
host network|s["hostNetwork"] = True
an extra label a policy might trust|p["metadata"]["labels"]["app.kubernetes.io/name"] = "familiar-control"
env from a Secret|c["envFrom"] = [{"secretRef": {"name": "familiar-control-keys"}}]
more memory|c["resources"]["limits"]["memory"] = "2Gi"
a writable root|c["securityContext"]["readOnlyRootFilesystem"] = False
CASES

echo "== RBAC: the control plane (provisioner)"
cp=system:serviceaccount:familiar-v3:familiar-control
while read -r want verb res where; do
  # "pods:exec" means the exec subresource (kubectl's "pods/exec" would mean a pod named exec).
  sub=(); [[ $res == *:* ]] && { sub=(--subresource "${res#*:}"); res=${res%%:*}; }
  got=$(kubectl auth can-i "$verb" "$res" "${sub[@]}" ${where:+-n $where} --as "$cp" 2>/dev/null)
  [[ $got == "$want" ]] && ok "$want: $verb $res${sub[1]:+/${sub[1]}} ${where:-(cluster)}" || bad "expected $want, got $got: $verb $res${sub[1]:+/${sub[1]}} ${where:-(cluster)}"
done <<'CASES'
yes create pods familiar-v3-workers
yes delete pods familiar-v3-workers
yes create secrets familiar-v3-workers
no get secrets familiar-v3-workers
no list secrets familiar-v3-workers
no update pods familiar-v3-workers
no create pods:exec familiar-v3-workers
no create pods:attach familiar-v3-workers
no create pods:portforward familiar-v3-workers
no patch pods:ephemeralcontainers familiar-v3-workers
no update pods:ephemeralcontainers familiar-v3-workers
no create pods default
no create pods familiar-v3
no get secrets familiar-v3
no list pods kube-system
no get nodes
no patch validatingadmissionpolicies.admissionregistration.k8s.io
no delete ciliumnetworkpolicies.cilium.io familiar-v3-workers
no create rolebindings.rbac.authorization.k8s.io familiar-v3-workers
no patch namespaces
CASES

echo "== RBAC: the worker"
wk=system:serviceaccount:familiar-v3-workers:familiar-worker
for q in "get pods" "list secrets" "get configmaps" "create pods" "get nodes"; do
  # shellcheck disable=SC2086
  got=$(kubectl auth can-i $q -n $ns --as "$wk" 2>/dev/null)
  [[ $got == no ]] && ok "no: $q" || bad "worker may $q"
done

echo "== research brokers (M1.2-S5): no Kubernetes authority, hardened pods, default-deny"
rns=familiar-v3-research
for sa in web-search web-read; do
  for q in "get pods" "list secrets" "get secrets" "get configmaps" "create pods" "get nodes"; do
    # shellcheck disable=SC2086
    got=$(kubectl auth can-i $q -n $rns --as "system:serviceaccount:$rns:$sa" 2>/dev/null)
    [[ $got == no ]] && ok "$sa: no $q" || bad "$sa may $q"
  done
done
kubectl -n $rns get pods -o json | python3 -I -c '
import json, sys
bad = []
pods = json.load(sys.stdin)["items"]
names = sorted(p["metadata"]["labels"].get("app.kubernetes.io/name", "?") for p in pods)
if names != ["web-read", "web-search"]:
    bad.append("pods: %s" % names)
for p in pods:
    n, s = p["metadata"]["name"], p["spec"]
    sc = s.get("securityContext", {})
    if s.get("automountServiceAccountToken") is not False: bad.append(n + ": service account token mounted")
    if not sc.get("runAsNonRoot"): bad.append(n + ": may run as root")
    if any(v.get("hostPath") for v in s.get("volumes", [])): bad.append(n + ": hostPath")
    for c in s["containers"]:
        csc = c.get("securityContext", {})
        if csc.get("allowPrivilegeEscalation") is not False or not csc.get("readOnlyRootFilesystem") or csc.get("capabilities", {}).get("drop") != ["ALL"]:
            bad.append(n + ": container not hardened")
        env = {e["name"]: e.get("value") for e in c.get("env", [])}
        if env.get("V3_ONLY") != "true": bad.append(n + ": not V3_ONLY")
        if any(k in env for k in ("WEB_TOKEN_KEY_FILE", "OWNER_TOKEN_FILE")): bad.append(n + ": v2 secrets configured")
        mounts = [v.get("secret", {}).get("secretName") for v in s.get("volumes", []) if v.get("secret")]
        if any(m and "v3" not in m and m != "web-search-denylist" for m in mounts): bad.append(n + ": unexpected secret mount %s" % mounts)
print("\n".join("  FAIL " + b for b in bad) if bad else "  ok   both brokers: no SA token, non-root, read-only root, no privilege escalation, V3_ONLY, only their own secrets")
sys.exit(1 if bad else 0)' || fail=1
got=$(kubectl -n $rns get ciliumnetworkpolicies -o jsonpath='{.items[*].metadata.name}')
for want in default-deny research-ingress web-read-egress web-read-metrics web-search-egress; do
  [[ " $got " == *" $want "* ]] && ok "policy $want present" || bad "policy $want missing"
done

[[ $fail == 0 ]] && echo "v3-cluster-check: all passed" || { echo "v3-cluster-check: FAILED"; exit 1; }
