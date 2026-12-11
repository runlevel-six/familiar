// SPDX-License-Identifier: Apache-2.0
// sanctum's only script: the item picker on the home page, and on a
// session's page the live transcript (server-sent events), approval buttons,
// site-request cards (research) and the prompt box. Everything from the session is put in as text, never
// as HTML.
"use strict";

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

async function post(url, fields) {
  const body = new URLSearchParams(fields);
  const r = await fetch(url, { method: "POST", body, headers: { "X-Requested-With": "fetch", "Accept": "application/json" } });
  if (!r.ok) {
    let msg = r.statusText;
    try { msg = (await r.json()).error || msg; } catch (_) {}
    throw new Error(msg);
  }
}

// ---------- home: items of the chosen project ----------
function home() {
  const project = document.getElementById("project");
  const item = document.getElementById("item");
  const slugRow = document.getElementById("slug-row");
  if (!project) return;
  const qRow = document.getElementById("question-row");
  let needQuestion = false;
  const toggle = () => {
    slugRow.hidden = item.value !== "new";
    const phase = document.querySelector('input[name="phase"]:checked');
    const research = !!phase && phase.value === "research";
    if (qRow) {
      qRow.hidden = !research;
      qRow.querySelector("textarea").required = research && needQuestion;
    }
  };
  // Which phases the chosen item can start (D58), said before submitting.
  async function phases() {
    if (!project.value) return;
    try {
      const r = await fetch("/phases?project=" + encodeURIComponent(project.value) + "&item=" + encodeURIComponent(item.value || "new"), { headers: { "Accept": "application/json" } });
      if (!r.ok) return;
      const d = await r.json();
      for (const radio of document.querySelectorAll('input[name="phase"]')) {
        const p = d[radio.value];
        const note = document.querySelector('.phase-note[data-phase="' + radio.value + '"]');
        if (!p) continue;
        radio.disabled = !p.ok;
        if (!p.ok && radio.checked) radio.checked = false;
        if (note) note.textContent = "(" + p.note + ")";
        if (radio.value === "research") needQuestion = !!p.question;
      }
    } catch (_) {}
    toggle();
  }
  item.addEventListener("change", () => { toggle(); phases(); });
  for (const r of document.querySelectorAll('input[name="phase"]')) r.addEventListener("change", toggle);
  project.addEventListener("change", async () => {
    while (item.options.length > 1) item.remove(1);
    if (!project.value) return;
    try {
      const r = await fetch("/items?project=" + encodeURIComponent(project.value), { headers: { "Accept": "application/json" } });
      const data = await r.json();
      for (const name of data.items || []) item.add(new Option(name, name));
    } catch (_) {}
    toggle();
    phases();
  });
  toggle();
}

// ---------- a session's page ----------
function session() {
  const body = document.body;
  const id = body.dataset.session;
  if (!id) return;
  const csrf = body.dataset.csrf;
  const log = document.getElementById("log");
  const state = document.getElementById("state");
  const approvals = new Map(); // JSON of request id -> card
  const tools = new Map();     // tool call id -> line
  let agent = null;            // the agent message being streamed
  let atBottom = true;

  window.addEventListener("scroll", () => {
    atBottom = window.innerHeight + window.scrollY >= document.body.scrollHeight - 80;
  });
  const add = (node) => {
    log.appendChild(node);
    if (atBottom) window.scrollTo(0, document.body.scrollHeight);
  };
  const note = (text) => { agent = null; add(el("div", "note", text)); };
  const settle = (key, label) => {
    const card = approvals.get(key);
    if (!card) return;
    approvals.delete(key);
    card.classList.add("done");
    for (const b of card.querySelectorAll("button")) b.disabled = true;
    card.querySelector(".status").textContent = label;
  };

  // What a tool call would do, readable: short fields as "key: value", each
  // long text (a document) rendered, with its exact characters one tap away.
  // An approval must show exactly what is being approved.
  function inputView(input) {
    const box = el("div", "input");
    if (input === null || typeof input !== "object" || Array.isArray(input)) {
      box.appendChild(el("pre", "", JSON.stringify(input, null, 2)));
      return box;
    }
    const fields = el("dl", "fields");
    const docs = [];
    for (const [k, v] of Object.entries(input)) {
      if (typeof v === "string" && (v.length > 120 || v.includes("\n"))) { docs.push([k, v]); continue; }
      fields.appendChild(el("dt", "", k));
      fields.appendChild(el("dd", "", typeof v === "string" ? v : JSON.stringify(v)));
    }
    if (fields.childNodes.length) box.appendChild(fields);
    for (const [k, v] of docs) {
      box.appendChild(el("div", "doc-label", k + " (" + v.length + " characters)"));
      const looksMarkdown = /^(markdown|content|text|body|summary)$/.test(k) && !/\.(ya?ml|json)$/.test(String(input.path || ""));
      box.appendChild(looksMarkdown ? mdRender(v) : el("pre", "", v));
      const raw = el("details", "raw");
      raw.appendChild(el("summary", "", "Show the exact text"));
      raw.appendChild(el("pre", "", v));
      box.appendChild(raw);
    }
    return box;
  }

  function approval(m) {
    agent = null;
    const key = JSON.stringify(m.id);
    const p = m.params || {};
    const tc = p.toolCall || {};
    const card = el("div", "approval");
    card.appendChild(el("b", "", "Approval: " + (tc.title || "a tool call")));
    if (tc.rawInput !== undefined) card.appendChild(inputView(tc.rawInput));
    const row = el("div", "row");
    for (const o of p.options || []) {
      const b = el("button", o.kind && o.kind.startsWith("reject") ? "secondary" : "", o.kind === "allow_once" ? "Allow" : o.kind === "reject_once" ? "Deny" : (o.name || o.optionId));
      b.type = "button";
      b.addEventListener("click", async () => {
        for (const x of row.querySelectorAll("button")) x.disabled = true;
        try { await post("/s/" + id + "/answer", { csrf, req: key, option: o.optionId }); }
        catch (e) { card.querySelector(".status").textContent = e.message; for (const x of row.querySelectorAll("button")) x.disabled = false; }
      });
      row.appendChild(b);
    }
    card.appendChild(row);
    card.appendChild(el("div", "hint status", ""));
    approvals.set(key, card);
    add(card);
  }

  function update(u) {
    switch (u.sessionUpdate) {
      case "agent_message_chunk": {
        const t = (u.content && u.content.text) || "";
        if (!agent) { agent = el("div", "msg agent", ""); agent.raw = ""; add(agent); }
        agent.raw += t;
        agent.replaceChildren(mdRender(agent.raw)); // rendered as it streams
        if (atBottom) window.scrollTo(0, document.body.scrollHeight);
        break;
      }
      case "tool_call": {
        agent = null;
        const line = el("div", "tool", "▸ " + (u.title || u.toolCallId));
        tools.set(u.toolCallId, line);
        add(line);
        break;
      }
      case "tool_call_update": {
        const line = tools.get(u.toolCallId);
        if (line && u.status) { line.classList.remove("completed", "failed"); line.classList.add(u.status); }
        break;
      }
    }
  }

  function handle(m) {
    const p = m.params || {};
    switch (m.method) {
      case "session/update": update(p.update || {}); break;
      case "session/request_permission": approval(m); break;
      case "_sanctum/prompt": {
        agent = null;
        const m = el("div", "msg you", p.text || "");
        if (p.images && p.images.length) {
          const row = el("div", "thumbs");
          for (const name of p.images) {
            const a = el("a"); a.href = "/s/" + id + "/img/" + encodeURIComponent(name); a.target = "_blank"; a.rel = "noopener";
            const img = el("img"); img.src = a.href; img.alt = "attached image"; img.loading = "lazy";
            a.appendChild(img); row.appendChild(a);
          }
          m.appendChild(row);
        }
        add(m);
        break;
      }
      case "_sanctum/answer": settle(p.id, (p.option || "").startsWith("allow") ? "allowed" : "denied"); break;
      case "_supervisor/notice":
        if (p.kind === "permission-denied") settle(JSON.stringify(p.id), "denied by the supervisor");
        note(p.message || p.kind);
        break;
      case "_sanctum/notice":
        if (p.kind === "disconnected" || p.kind === "stopped" || p.kind === "ended") for (const k of [...approvals.keys()]) settle(k, "the pod stopped; it asks again when it runs");
        note(p.message || p.kind);
        break;
      case "_supervisor/turn_ended": agent = null; add(el("hr", "turn-end")); break;
    }
  }

  // Site requests (research): cards from web-read's owner API, kept as
  // they are while they wait, so a typed number of days isn't lost.
  if (body.dataset.web) {
    const box = document.getElementById("sites");
    const cards = document.getElementById("site-cards");
    const list = document.getElementById("site-list");
    const shown = new Map(); // request id -> card
    const until = (t) => new Date(t).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
    function siteCard(req) {
      const card = el("div", "site-card");
      card.appendChild(el("div", "hint", "The session asks to read a site:"));
      card.appendChild(el("div", "target", req.target));
      if (req.reason) card.appendChild(el("div", "reason", req.reason));
      const row = el("div", "row");
      const status = el("div", "hint status", "");
      const decide = async (fields) => {
        for (const x of row.querySelectorAll("button, input")) x.disabled = true;
        try { await post("/s/" + id + "/site", Object.assign({ csrf, req: req.id }, fields)); status.textContent = "sent"; loadSites(); }
        catch (e) { status.textContent = e.message; for (const x of row.querySelectorAll("button, input")) x.disabled = false; }
      };
      const button = (label, cls, fields) => {
        const b = el("button", cls, label); b.type = "button";
        b.addEventListener("click", () => decide(typeof fields === "function" ? fields() : fields));
        row.appendChild(b);
      };
      button("24 hours", "", { decision: "approve", scope: "day" });
      button("This item", "", { decision: "approve", scope: "item" });
      const days = el("input"); days.type = "number"; days.min = "1"; days.max = "90"; days.value = "7";
      days.setAttribute("aria-label", "days");
      button("Days:", "secondary", () => ({ decision: "approve", scope: "days", days: days.value }));
      row.appendChild(days);
      button("Decline", "secondary", { decision: "decline" });
      card.appendChild(row);
      card.appendChild(status);
      return card;
    }
    async function loadSites() {
      try {
        const r = await fetch("/s/" + id + "/sites", { headers: { "Accept": "application/json" } });
        if (!r.ok) return;
        const d = await r.json();
        const ids = new Set();
        for (const req of d.pending || []) {
          ids.add(req.id);
          if (!shown.has(req.id)) { const c = siteCard(req); shown.set(req.id, c); cards.appendChild(c); }
        }
        for (const [k, c] of shown) if (!ids.has(k)) { c.remove(); shown.delete(k); }
        // Every request answered since the last message: one tap tells the session.
        const decided = d.decided || [];
        const cont = document.getElementById("site-continue");
        cont.hidden = shown.size > 0 || decided.length === 0;
        const dl = document.getElementById("site-decided");
        dl.replaceChildren(...decided.map((t) => el("li", "", t)));
        list.replaceChildren();
        for (const h of d.standing || []) list.appendChild(el("li", "", h + " (standing)"));
        for (const a of d.approved || []) list.appendChild(el("li", "", a.target + " — until " + until(a.expires) + (a.scope === "item" ? ", this item" : "") + ", by " + a.by));
        if (!list.childNodes.length) list.appendChild(el("li", "hint", "none yet"));
        box.hidden = false;
      } catch (_) {}
    }
    const contBtn = document.getElementById("site-continue-btn");
    contBtn.addEventListener("click", async () => {
      const status = document.querySelector("#site-continue .status");
      contBtn.disabled = true;
      try { await post("/s/" + id + "/sites/continue", { csrf }); status.textContent = "sent"; atBottom = true; }
      catch (e) { status.textContent = e.message; }
      setTimeout(() => { contBtn.disabled = false; status.textContent = ""; loadSites(); }, 4000);
    });
    loadSites(); setInterval(loadSites, 5000);
  }

  const es = new EventSource("/s/" + id + "/events");
  es.onmessage = (ev) => { try { handle(JSON.parse(ev.data)); } catch (_) {} };

  async function poll() {
    try {
      const r = await fetch("/s/" + id + "/state", { headers: { "Accept": "application/json" } });
      const d = await r.json(); const s = d.state || {};
      state.textContent = d.ended ? "ended" : s.Approvals ? s.Approvals + " waiting" : s.Turn ? "working" : s.Running ? "ready" : s.Starting ? "starting" : "stopped";
      state.className = "tag " + (s.Approvals ? "warn" : s.Running || s.Turn ? "" : "dim");
    } catch (_) {}
  }
  poll(); setInterval(poll, 4000);

  const form = document.getElementById("prompt");
  if (form) {
    form.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const cancel = ev.submitter && ev.submitter.id === "cancel";
      const text = form.elements.text.value.trim();
      const files = form.elements.images ? form.elements.images.files : [];
      if (!cancel && !text && files.length === 0) return;
      try {
        if (cancel) await post("/s/" + id + "/cancel", { csrf });
        else {
          const send = ev.submitter; if (send) send.disabled = true;
          const fd = new FormData();
          fd.append("csrf", csrf); fd.append("text", text);
          for (const f of files) fd.append("images", f);
          const r = await fetch("/s/" + id + "/prompt", { method: "POST", body: fd, headers: { "X-Requested-With": "fetch", "Accept": "application/json" } });
          if (send) send.disabled = false;
          if (!r.ok) { let msg = r.statusText; try { msg = (await r.json()).error || msg; } catch (_) {} throw new Error(msg); }
          form.elements.text.value = ""; if (form.elements.images) form.elements.images.value = "";
        }
        atBottom = true; poll();
      } catch (e) { note(e.message); }
    });
  }
}

// Plain forms (start, merge, end): once sent, their buttons wait for the
// answer, so a second tap doesn't send them again. The server also ignores
// a repeat; this just makes it visible.
for (const f of document.querySelectorAll("form")) {
  if (f.id === "prompt") continue; // sent by fetch, above
  f.addEventListener("submit", () => {
    setTimeout(() => { for (const b of f.querySelectorAll("button")) { b.disabled = true; } }, 0);
  });
}

// A document page: render the Markdown source beside it (md.js).
function docPage() {
  const src = document.getElementById("doc-src");
  const out = document.getElementById("doc-render");
  if (src && out && src.dataset.md) out.appendChild(mdRender(src.textContent));
}

home();
session();
docPage();
