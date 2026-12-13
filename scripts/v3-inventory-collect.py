#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Collect the cluster inventory with the owner's read-only credentials and
post it to the v3 control plane (M2.2), until an in-cluster collector is
approved.

    KUBECONFIG=<read-only> scripts/v3-inventory-collect.py --owner-url http://127.0.0.1:38180 --user <owner> \
        --origin <the control plane's -origin>

Reads every kind the control plane normalizes (no Secrets, no ConfigMaps),
drops what it never stores (env, command lines, annotations, managed fields)
before sending, and prints the collection summary. The control plane keeps
only its projection whatever arrives. Lists that fail (e.g. no Argo CD) are
left out, and the collection is then partial: it refreshes what it saw and
claims nothing absent.
"""
import argparse
import json
import subprocess
import sys
import urllib.request

KINDS = {
    "namespaces": "namespaces", "deployments": "deployments.apps", "statefulsets": "statefulsets.apps",
    "daemonsets": "daemonsets.apps", "cronjobs": "cronjobs.batch", "services": "services",
    "ingresses": "ingresses.networking.k8s.io", "persistentvolumeclaims": "persistentvolumeclaims",
    "storageclasses": "storageclasses.storage.k8s.io", "pods": "pods", "applications": "applications.argoproj.io",
}
DROP = {"env", "envFrom", "command", "args", "annotations", "managedFields", "data", "stringData", "lastAppliedConfiguration",
        "helm", "kustomize", "plugin"}  # Argo sources may carry inline values


def strip(v):
    if isinstance(v, dict):
        return {k: strip(x) for k, x in v.items() if k not in DROP}
    if isinstance(v, list):
        return [strip(x) for x in v]
    return v


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--owner-url", required=True)
    ap.add_argument("--user", required=True)
    ap.add_argument("--origin", required=True, help="the control plane's -origin")
    ap.add_argument("--source", default="kubectl")
    a = ap.parse_args()
    lists, missing = {}, []
    for kind, resource in KINDS.items():
        p = subprocess.run(["kubectl", "get", resource, "-A", "-o", "json"], capture_output=True, text=True)
        if p.returncode != 0:
            missing.append(kind)
            print(f"skip {kind}: {p.stderr.strip()[:200]}", file=sys.stderr)
            continue
        lists[kind] = {"items": [strip(i) for i in json.loads(p.stdout).get("items", [])]}
    ctx = subprocess.run(["kubectl", "config", "current-context"], capture_output=True, text=True).stdout.strip()
    hdr = {"Remote-User": a.user, "Origin": a.origin}
    with urllib.request.urlopen(urllib.request.Request(a.owner_url + "/api/csrf", headers=hdr), timeout=30) as r:
        tok = json.load(r)["token"]
    body = json.dumps({"source": f"{a.source}@{ctx}"[:100], "lists": lists}).encode()
    req = urllib.request.Request(a.owner_url + "/api/inventory/collections", data=body, method="POST",
                                 headers={**hdr, "X-CSRF-Token": tok, "Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=120) as r:
        col = json.load(r)
    print(json.dumps({k: col[k] for k in ("id", "complete", "entities", "relations")} |
                     {"unknown": len(col["unknown"]), "skipped": missing, "bytes_sent": len(body)}))


if __name__ == "__main__":
    main()
