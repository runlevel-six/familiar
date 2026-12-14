#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Import Markdown documents into a v3 project as reference knowledge (M1.3).

Each file is split at its level-2 headings (and further at level-3 headings or
paragraphs when a section is long) into records of at most 15 KB, titled
"<file> § <heading>". The set is versioned by the files' git commit; importing
a new version supersedes the old one, the same version again is a no-op.

  kubectl -n familiar-v3 port-forward deploy/v2/familiar-control 38180:8080 &
  scripts/import-docs.py --project architecture --name familiar-design \\
      --class public docs/v3/design.md docs/v3/decisions/*.md

The owner identity and origin come from --user and --origin (the API sits
behind the identity proxy; the port-forward bypasses it, so only run this
from the owner's machine with the admin kubeconfig).
"""
import argparse
import json
import os
import re
import subprocess
import sys
import urllib.request

MAX = 15000


def chunks(title, body):
    """Split one section into records of at most MAX bytes."""
    if len(body.encode()) <= MAX:
        return [(title, body)]
    out, buf, n = [], [], 1
    parts = re.split(r"(?m)^(?=### )", body)
    pieces = []
    for p in parts:  # level-3 sections, then paragraphs if still too long
        if len(p.encode()) <= MAX:
            pieces.append(p)
        else:
            pieces.extend(x + "\n\n" for x in p.split("\n\n"))
    for p in pieces:
        if buf and len(("".join(buf) + p).encode()) > MAX:
            out.append((f"{title} (part {n})", "".join(buf).strip()))
            buf, n = [], n + 1
        buf.append(p[: MAX - 100] if len(p.encode()) > MAX else p)
    if buf:
        out.append((f"{title} (part {n})" if n > 1 else title, "".join(buf).strip()))
    return out


def sections(path):
    text = open(path, encoding="utf-8").read()
    name = os.path.basename(path)
    parts = re.split(r"(?m)^## ", text)
    head = parts[0].strip()
    out = []
    if head:
        out += chunks(f"{name} § (top)", head)
    for p in parts[1:]:
        heading, _, body = p.partition("\n")
        if body.strip():
            out += chunks(f"{name} § {heading.strip()}"[:200], body.strip())
    return [{"title": t, "body": b} for t, b in out if b.strip()]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--project", required=True)
    ap.add_argument("--name", required=True)
    ap.add_argument("--class", dest="cls", default="internal-private")
    ap.add_argument("--api", default="http://127.0.0.1:38180")
    ap.add_argument("--user", required=True, help="the owner's identity, as the proxy would assert it")
    ap.add_argument("--origin", required=True, help="the control plane's -origin")
    ap.add_argument("files", nargs="+")
    a = ap.parse_args()
    version = subprocess.run(["git", "log", "-1", "--format=%h", "--", *a.files], capture_output=True, text=True, check=True).stdout.strip()
    secs = [s for f in a.files for s in sections(f)]
    h = {"Remote-User": a.user}
    tok = json.load(urllib.request.urlopen(urllib.request.Request(a.api + "/api/csrf", headers=h)))["token"]
    body = json.dumps({"name": a.name, "version": version, "class": a.cls, "project": a.project, "sections": secs}).encode()
    req = urllib.request.Request(a.api + "/api/knowledge/import", data=body, method="POST",
                                 headers={**h, "Origin": a.origin, "X-CSRF-Token": tok, "Content-Type": "application/json"})
    out = json.load(urllib.request.urlopen(req))
    print(f"{a.name}@{version}: {len(secs)} sections from {len(a.files)} files; imported {out['imported']}")


if __name__ == "__main__":
    sys.exit(main())
