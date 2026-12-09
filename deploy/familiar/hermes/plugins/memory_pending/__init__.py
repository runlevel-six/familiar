# SPDX-License-Identifier: Apache-2.0
"""memory_pending: GIDEON's read-only view of its staged memory writes (D69).

With memory.write_approval on, every memory write is staged under
$HERMES_HOME/pending/memory/ until Jase approves it (/memory approve <id>) or
rejects it (/memory reject <id>). Hermes' memory tool can stage but not list,
so on 2026-12-08 GIDEON staged batches that overlapped. Once an earlier
approval changed the entries they targeted, approving them failed: a batch is
all-or-nothing and its old_text is matched again at approval time.

This tool lists the queue and nothing else: no approve, reject or discard.
It reads through Hermes' own write_approval.list_pending, so it sees exactly
what /memory pending shows. It lives in the read-only plugins mount, from
git, like SOUL.md.
"""

import datetime
import json
import time

NAME = "memory_pending"
TOOLSET = "memory_review"
SCHEMA = {
    "name": NAME,
    "description": (
        "List your memory writes that are staged and waiting for Jase's approval: id, age, summary, "
        "and each operation (action, old_text, content). Read-only. Check it before staging a memory "
        "write: a batch whose old_text no longer matches the current memory (because an earlier "
        "approval changed that entry) will always fail, so ask Jase to reject it and restage one batch. "
        "Jase approves with /memory approve <id> and rejects with /memory reject <id>."),
    "parameters": {"type": "object", "properties": {}, "additionalProperties": False},
}
MAX_TEXT = 600  # characters per old_text/content shown


def _clip(s):
    s = s if isinstance(s, str) else ("" if s is None else str(s))
    return s if len(s) <= MAX_TEXT else s[:MAX_TEXT] + f"... [{len(s) - MAX_TEXT} more characters]"


def _ops(payload):
    if not payload:
        return []
    ops = payload.get("operations") if payload.get("action") == "batch" else [payload]
    out = []
    for op in ops if isinstance(ops, list) else []:
        if not isinstance(op, dict):
            continue
        item = {"action": op.get("action", "?")}
        for key in ("old_text", "content", "new_text"):
            if op.get(key):
                item[key] = _clip(op[key])
        out.append(item)
    return out


def describe(records, now):
    """The tool's answer for a list of pending records (oldest first)."""
    items = []
    for r in records:
        payload = r.get("payload") if isinstance(r.get("payload"), dict) else {}
        created = r.get("created_at")
        when = age = None
        if isinstance(created, (int, float)):
            when = datetime.datetime.fromtimestamp(created, datetime.timezone.utc).strftime("%Y-%m-%d %H:%M UTC")
            age = round((now - created) / 3600, 1)
        items.append({"id": r.get("id"), "staged_at": when, "age_hours": age,
                      "target": payload.get("target"), "summary": _clip(r.get("summary")),
                      "operations": _ops(payload)})
    return {"count": len(items), "pending": items,
            "checked_at": datetime.datetime.fromtimestamp(now, datetime.timezone.utc).strftime("%Y-%m-%d %H:%M UTC")}


def handle(args, **_kw):
    from tools.write_approval import list_pending  # Hermes' own reader of the pending store
    try:
        records = list_pending("memory")
    except Exception as exc:  # report, don't raise into the agent loop
        return json.dumps({"error": f"could not read the pending queue: {exc}"})
    return json.dumps(describe(records, time.time()), ensure_ascii=False)


def register(ctx):
    ctx.register_tool(name=NAME, toolset=TOOLSET, schema=SCHEMA, handler=handle,
                      description=SCHEMA["description"], emoji="📋")
