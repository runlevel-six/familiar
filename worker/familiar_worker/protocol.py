# SPDX-License-Identifier: Apache-2.0
"""The worker's side of the control plane's worker API (M1.2-S2).

Standard library only. The worker holds two tokens (mounted by the
provisioner): `worker` for this API, `broker` for model-gate and brokers.
"""
import json
import os
import urllib.error
import urllib.parse
import urllib.request


class Fenced(Exception):
    """The execution is no longer live: stop at once, write nothing more."""


class ProtocolError(Exception):
    pass


class ControlPlane:
    def __init__(self, base_url, worker_token, timeout=30):
        self.base = base_url.rstrip("/")
        self.token = worker_token
        self.timeout = timeout

    def _call(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data=data, method=method)
        req.add_header("Authorization", "Bearer " + self.token)
        if data is not None:
            req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                return json.loads(resp.read() or b"{}")
        except urllib.error.HTTPError as e:
            if e.code in (401, 409):
                raise Fenced(f"{method} {path}: {e.code}") from None
            raise ProtocolError(f"{method} {path}: {e.code} {e.read()[:300]!r}") from None

    def context(self):
        """The whole context, all pages."""
        out, after = None, 0
        while True:
            page = self._call("GET", f"/w/context?after={after}")
            if out is None:
                out = page
            else:
                out["history"].extend(page["history"])
            after = page["next_after"]
            if not page.get("more"):
                return out

    def append(self, entries):
        return self._call("POST", "/w/history", {"entries": entries})["seqs"]

    def heartbeat(self):
        self._call("POST", "/w/heartbeat", {})

    def request_release(self, brief, destinations):
        try:
            return self._call("POST", "/w/releases", {"brief": brief, "destinations": destinations})
        except ProtocolError as e:
            return {"error": str(e)}

    def propose_knowledge(self, record):
        """A proposed knowledge record (the owner confirms); errors come back as data."""
        try:
            return self._call("POST", "/w/knowledge", record)
        except ProtocolError as e:
            return {"error": str(e)}

    def search_knowledge(self, query):
        try:
            return self._call("GET", "/w/knowledge?" + urllib.parse.urlencode({"q": query}))
        except ProtocolError as e:
            return {"error": str(e)}

    def inventory(self, kind="", namespace="", query=""):
        params = {k: v for k, v in (("kind", kind), ("namespace", namespace), ("q", query)) if v}
        try:
            return self._call("GET", "/w/inventory" + ("?" + urllib.parse.urlencode(params) if params else ""))
        except ProtocolError as e:
            return {"error": str(e)}

    def inventory_relations(self, entity_id):
        try:
            return self._call("GET", "/w/inventory/relations?" + urllib.parse.urlencode({"id": entity_id}))
        except ProtocolError as e:
            return {"error": str(e)}

    def inventory_neighbors(self, entity_id, depth=1):
        try:
            return self._call("GET", "/w/inventory/neighbors?" + urllib.parse.urlencode({"id": entity_id, "depth": 2 if depth == 2 else 1}))
        except ProtocolError as e:
            return {"error": str(e)}

    def resource_usage(self, workload="", days=14):
        params = {"days": str(days)}
        if workload:
            params["workload"] = workload
        try:
            return self._call("GET", "/w/resources/usage?" + urllib.parse.urlencode(params))
        except ProtocolError as e:
            return {"error": str(e)}

    def rightsizing(self, days=14, actions="increase,decrease"):
        params = {"days": str(days), "format": "compact"}
        if actions and actions != "all":
            params["action"] = actions
        try:
            return self._call("GET", "/w/resources/rightsizing?" + urllib.parse.urlencode(params))
        except ProtocolError as e:
            return {"error": str(e)}

    def patches(self, days=14, workload=""):
        params = {"days": str(days)}
        if workload:
            params["workload"] = workload
        try:
            return self._call("GET", "/w/resources/patches?" + urllib.parse.urlencode(params))
        except ProtocolError as e:
            return {"error": str(e)}

    def drift(self):
        try:
            return self._call("GET", "/w/inventory/drift")
        except ProtocolError as e:
            return {"error": str(e)}

    def propose_endorsement(self, rec):
        try:
            return self._call("POST", "/w/inventory/endorsements", rec)
        except ProtocolError as e:
            return {"error": str(e)}

    def put_artifact(self, data, media_type):
        """Store bytes as this assignment's artifact; returns {digest, class, size}."""
        req = urllib.request.Request(self.base + "/w/artifacts", data=data, method="POST")
        req.add_header("Authorization", "Bearer " + self.token)
        req.add_header("Content-Type", media_type)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                return json.loads(resp.read() or b"{}")
        except urllib.error.HTTPError as e:
            if e.code in (401, 409):
                raise Fenced(f"POST /w/artifacts: {e.code}") from None
            raise ProtocolError(f"POST /w/artifacts: {e.code} {e.read()[:300]!r}") from None

    def get_artifact(self, digest):
        """One of this assignment's artifacts, as bytes."""
        req = urllib.request.Request(self.base + "/w/artifacts/" + urllib.parse.quote(digest, safe=":"), method="GET")
        req.add_header("Authorization", "Bearer " + self.token)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                return resp.read()
        except urllib.error.HTTPError as e:
            if e.code in (401, 409):
                raise Fenced(f"GET /w/artifacts: {e.code}") from None
            raise ProtocolError(f"GET /w/artifacts: {e.code} {e.read()[:300]!r}") from None

    def draft(self, text, tool=""):
        """The reply so far, for the owner's live view. Best effort, except
        that a dead execution (Fenced) stops the turn."""
        try:
            self._call("POST", "/w/draft", {"text": text[-65000:], "tool": tool[:64]})
        except ProtocolError:
            pass

    def propose_build(self, body):
        """A proposed build (the owner decides); errors come back as data."""
        try:
            return self._call("POST", "/w/build-proposals", body)
        except ProtocolError as e:
            return {"error": str(e)}

    def propose_thread_step(self, body):
        """A next step for the owner to decide (ADR-0021 §4–§5): changes to a build's pull request, or an owner
        action; errors come back as data."""
        try:
            return self._call("POST", "/w/thread-proposals", body)
        except ProtocolError as e:
            return {"error": str(e)}

    def request_access(self, project, why):
        """Ask the owner to let this conversation see another project (ADR-0025); errors come back as data."""
        try:
            return self._call("POST", "/w/access-requests", {"project": project, "why": why})
        except ProtocolError as e:
            return {"error": str(e)}

    def ci_log(self, build, check_run):
        """The log of a check that failed on a pull request of this conversation's builds (ADR-0021 §3);
        errors come back as data."""
        try:
            return self._call("POST", "/w/ci-log", {"build": build, "check_run": int(check_run)})
        except (ProtocolError, ValueError) as e:
            return {"error": str(e)}

    def propose_skill(self, body):
        """A proposed skill or runbook version (the owner decides); errors come back as data."""
        try:
            return self._call("POST", "/w/skills", body)
        except ProtocolError as e:
            return {"error": str(e)}

    def use_skill(self, name):
        """An approved skill's content, pinned to this assignment; errors come back as data."""
        try:
            return self._call("POST", "/w/skills/use", {"name": name})
        except ProtocolError as e:
            return {"error": str(e)}

    def submit_candidate(self, commit, review=None):
        """A build's candidate commit (M3): a fresh verifier checks it after this execution finishes. `review`: what
        the review of the change found (review.py), for the owner."""
        body = {"commit": commit}
        if review is not None:
            body["review"] = review
        return self._call("POST", "/w/candidate", body)

    def finish(self, code, error=""):
        body = {"code": code}
        if error:
            body["error"] = error  # an exception's type name only, never its text
        return self._call("POST", "/w/finish", body)


def read_tokens(directory):
    def one(name):
        with open(os.path.join(directory, name)) as f:
            return f.read().strip()
    return one("worker"), one("broker")
