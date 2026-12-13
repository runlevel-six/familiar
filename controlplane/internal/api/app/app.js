// SPDX-License-Identifier: Apache-2.0
// The owner's front door (M1.4, ADR-0007): one conversation view over the
// control plane's owner API. Live updates come over Server-Sent Events (the
// browser resumes with Last-Event-ID). Everything from models, tools, the
// web or documents is drawn with textContent or md.js (DOM only, no markup,
// links not clickable): nothing becomes HTML.
"use strict";

const $ = (id) => document.getElementById(id);
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; return e; };
let csrf = "", models = [], current = null, stream = null, state = {}, draftEl = null, docs = [], atBottom = true;

function say(t) { $("status").textContent = t; if (t) setTimeout(() => { if ($("status").textContent === t) $("status").textContent = ""; }, 6000); }

async function api(method, path, body) {
  const opts = { method, credentials: "same-origin", headers: {} };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.headers["X-CSRF-Token"] = csrf;
    opts.body = JSON.stringify(body);
  }
  const r = await fetch(path, opts);
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.error || ("HTTP " + r.status));
  return data;
}

const ENDED = new Set(["completed", "failed", "cancelled"]);
const STATE_WORDS = { blocked: "your turn", running: "thinking", admitted: "starting", queued: "starting", deferred: "waiting for capacity",
  suspended: "paused", awaiting_approval: "needs approval", verifying: "checking", completed: "done", failed: "failed", cancelled: "ended" };
const firstLine = (s) => (s || "").split("\n")[0].slice(0, 120);

// ---------- conversation list ----------

async function loadConvos() {
  const { assignments } = await api("GET", "/api/assignments");
  const showEnded = $("show-ended").checked;
  const ul = $("convos"); ul.replaceChildren();
  for (const a of assignments) {
    if (ENDED.has(a.State) && !showEnded && (!current || a.ID !== current.ID)) continue;
    const li = el("li");
    if (current && a.ID === current.ID) li.className = "on";
    const mark = a.Origin.startsWith("release:") ? "🔎 " : (a.Origin.startsWith("responsibility:") ? "⏱ " : "");
    li.append(el("span", "t", mark + (firstLine(a.Objective) || a.ID)));
    const s = el("span", "s", a.Project + " · ");
    const b = el("span", "badge" + (a.State === "blocked" ? " waiting" : ""), STATE_WORDS[a.State] || a.State);
    s.append(b);
    li.append(s);
    li.onclick = () => openConvo(a.ID);
    ul.append(li);
  }
}

async function loadWaiting() {
  const [{ releases }, { approvals }, { knowledge }, { endorsements }] = await Promise.all([
    api("GET", "/api/releases?status=pending"), api("GET", "/api/approvals?status=pending"), api("GET", "/api/knowledge?status=proposed"),
    api("GET", "/api/inventory/endorsements?status=proposed")]);
  const parts = [];
  if (releases.length) parts.push(releases.length + " research brief" + (releases.length > 1 ? "s" : "") + " to release");
  if (approvals && approvals.length) parts.push(approvals.length + " approval" + (approvals.length > 1 ? "s" : ""));
  if (knowledge.length) parts.push(knowledge.length + " note" + (knowledge.length > 1 ? "s" : "") + " to confirm");
  if (endorsements.length) parts.push(endorsements.length + " classification" + (endorsements.length > 1 ? "s" : "") + " to confirm");
  $("waiting").hidden = !parts.length;
  $("waiting").textContent = "Waiting for you: " + parts.join(", ") + " · review ›";
}

// ---------- one conversation ----------

function scrollDown() { if (atBottom) $("log").scrollTop = $("log").scrollHeight; }

function addNode(n) { $("log").append(n); scrollDown(); }

function renderEntry(e) {
  const c = e.content || {};
  switch (e.kind) {
    case "user": {
      const m = el("div", "msg user"); m.append(el("span", "who", "You"), document.createTextNode(c.text || "")); addNode(m); break;
    }
    case "assistant": {
      if (draftEl) { draftEl.remove(); draftEl = null; }
      const m = el("div", "msg assistant"); m.append(el("span", "who", "GIDEON · " + e.class), mdRender(c.text || "")); addNode(m); break;
    }
    case "tool_call": {
      const d = el("details"); const args = c.args || {};
      const short = args.query || args.url || args.title || args.brief || "";
      d.append(el("summary", "", "▸ " + (c.tool || "tool") + (short ? ": " + String(short).slice(0, 140) : "")), el("pre", "", JSON.stringify(args, null, 2)));
      const l = el("div", "line"); l.append(d); addNode(l); break;
    }
    case "tool_result": {
      const d = el("details"); d.append(el("summary", "", "  result of " + (c.tool || "tool") + " (untrusted)"), el("pre", "", String(c.text || JSON.stringify(c)).slice(0, 20000)));
      const l = el("div", "line"); l.append(d); addNode(l); break;
    }
    case "evidence": {
      const card = el("div", "card"); card.append(el("strong", "", "Research results (released by you; public sources)"), mdRender(c.text || JSON.stringify(c))); addNode(card); break;
    }
    case "summary": {
      const d = el("details"); d.append(el("summary", "", "Earlier conversation summarized"), mdRender(c.text || ""));
      const l = el("div", "line"); l.append(d); addNode(l); break;
    }
    case "document": {
      docs.push({ title: c.title, kind: c.kind, digest: c.digest, size: c.size, class: e.class });
      const card = el("div", "card doc"); card.append(el("strong", "", "📄 " + c.title), el("span", "muted small", "  " + c.kind + " · click to read or download"));
      const d = docs[docs.length - 1]; card.onclick = () => openDoc(d);
      addNode(card); renderDocs(); break;
    }
  }
}

function renderDraft(d) {
  if (!d.text && !d.tool) { if (draftEl) { draftEl.remove(); draftEl = null; } return; }
  if (!draftEl) { draftEl = el("div", "msg assistant draft"); addNode(draftEl); }
  draftEl.replaceChildren(el("span", "who", "GIDEON · writing" + (d.tool ? " · using " + d.tool : "") + "…"), mdRender(d.text || ""));
  scrollDown();
}

function renderState(s) {
  state = s;
  current.Model = s.model;
  $("title").textContent = firstLine(current.Objective) || current.ID;
  $("facts").textContent = s.project + " · " + (s.class === "internal-private" ? "private" : s.class) + " · " + (STATE_WORDS[s.state] || s.state) +
    " · $" + s.spent_usd.toFixed(3) + " of $" + s.budget_usd.toFixed(2);
  const ended = ENDED.has(s.state);
  $("composer").hidden = ended;
  $("end-btn").hidden = ended;
  const parked = s.state === "suspended" && s.reason.startsWith("budget: ");
  $("parked").hidden = !parked;
  $("parked-reason").textContent = parked ? "Paused: " + s.reason.slice(8) + "." : "";
  $("model-pick").value = s.model || (models[0] || "");
}

async function openConvo(id) {
  if (stream) { stream.close(); stream = null; }
  const { assignment } = await api("GET", "/api/assignments/" + encodeURIComponent(id));
  current = assignment; docs = []; draftEl = null;
  location.hash = "c=" + encodeURIComponent(id);
  $("empty").hidden = true; $("bar").hidden = false; $("log").hidden = false;
  $("log").replaceChildren();
  stream = new EventSource("/api/assignments/" + encodeURIComponent(id) + "/events");
  stream.addEventListener("entry", (ev) => renderEntry(JSON.parse(ev.data)));
  stream.addEventListener("state", (ev) => { renderState(JSON.parse(ev.data)); loadConvos().catch(() => {}); });
  stream.addEventListener("draft", (ev) => renderDraft(JSON.parse(ev.data)));
  stream.onerror = () => say("reconnecting…");
  renderDocs();
  loadConvos().catch(() => {});
  if (!$("side").hidden) loadSide().catch((e) => say(e.message));
  $("text").focus();
}

// ---------- side panel ----------

function renderDocs() {
  const ul = $("docs"); ul.replaceChildren();
  if (!docs.length) { ul.append(el("li", "muted", "none in this conversation")); return; }
  for (const d of docs) {
    const li = el("li"); const b = el("button", "", "Read"); b.type = "button"; b.onclick = () => openDoc(d);
    li.append(el("span", "k", d.kind + " · " + d.class), el("span", "b", d.title), b); ul.append(li);
  }
}

async function openDoc(d) {
  const url = "/api/assignments/" + encodeURIComponent(current.ID) + "/artifacts/" + encodeURIComponent(d.digest);
  const r = await fetch(url, { credentials: "same-origin" });
  if (!r.ok) { say("could not load the document"); return; }
  const text = await r.text();
  $("doc-title").textContent = d.title;
  $("doc-meta").textContent = d.kind + " · " + d.class + " · " + text.length + " characters";
  $("doc-download").href = url;
  $("doc-body").replaceChildren(mdRender(text));
  $("doc-dialog").showModal();
}

// when: a short local time ("13 Dec 12:22"), with the full time on hover.
function when(iso) {
  const d = new Date(iso);
  return isNaN(d) ? "" : d.toLocaleString(undefined, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
}
const firstSentence = (t) => { const m = (t || "").match(/^.{0,180}?[.;](\s|$)/s); return m ? m[0].trim() : (t || "").slice(0, 180) + ((t || "").length > 180 ? "…" : ""); };

async function loadSide() {
  const [{ releases }, { approvals }] = await Promise.all([api("GET", "/api/releases?status=pending"), api("GET", "/api/approvals?status=pending")]);
  const rl = $("releases"); rl.replaceChildren();
  for (const r of releases) {
    const li = el("li");
    li.append(el("span", "k", "Research brief to release (goes to public search; check it holds nothing private)"), el("span", "b", r.Brief));
    const budget = el("input"); budget.type = "number"; budget.step = "0.05"; budget.value = "0.50"; budget.title = "research budget (USD)"; budget.className = "narrow";
    const ok = el("button", "", "Release"); ok.type = "button";
    ok.onclick = () => decideRelease(r, true, parseFloat(budget.value));
    const no = el("button", "", "Reject"); no.type = "button"; no.onclick = () => decideRelease(r, false, 0);
    li.append(budget, ok, no); rl.append(li);
  }
  const al = $("approvals"); al.replaceChildren();
  for (const a of approvals || []) {
    const li = el("li"); li.append(el("span", "k", "Approval · " + a.Assignment), el("span", "b", a.Summary));
    for (const [label, ok] of [["Approve", true], ["Reject", false]]) {
      const b = el("button", "", label); b.type = "button";
      b.onclick = async () => { try { await api("POST", "/api/approvals/" + a.ID + "/decide", { approve: ok, fingerprint: a.Fingerprint }); } catch (e) { say(e.message); } refreshAll(); };
      li.append(b);
    }
    al.append(li);
  }
  // Inventory classifications GIDEON proposed (M2.3): they shape proposals,
  // never grant anything. Grouped by subject; each opens to its full
  // rationale, what is confirmed now, and the run that proposed it.
  const [{ endorsements }, { endorsements: accepted }] = await Promise.all([api("GET", "/api/inventory/endorsements?status=proposed"),
    api("GET", "/api/inventory/endorsements?status=accepted")]);
  const confirmed = {}; for (const x of accepted) confirmed[x.subject + "\u0000" + x.key] = x.value;
  const bySubject = new Map();
  for (const x of endorsements) { if (!bySubject.has(x.subject)) bySubject.set(x.subject, []); bySubject.get(x.subject).push(x); }
  for (const [subject, xs] of bySubject) {
    const li = el("li", "endorse");
    const [kind, ...rest] = subject.split("/");
    li.append(el("span", "k", "Classification to confirm · " + kind), el("strong", "", rest.join("/")));
    for (const x of xs) {
      const d = el("details", "prop");
      const now = confirmed[subject + "\u0000" + x.key];
      const sum = el("summary");
      const row = el("span", "row"); row.append(el("span", "kv", x.key + " → " + x.value), el("span", "when", "proposed " + when(x.created)));
      sum.append(row, el("span", "first", firstSentence(x.rationale)));
      d.append(sum);
      const more = el("div", "more");
      more.append(el("p", "", "Confirmed now: " + (now ? x.key + " = " + now : "nothing yet")));
      more.append(el("p", "why", x.rationale));
      if (x.assignment) {
        const link = el("a", "", "Open the run that proposed it (" + x.assignment + ")"); link.href = "#c=" + encodeURIComponent(x.assignment);
        link.onclick = (ev) => { ev.preventDefault(); openConvo(x.assignment); };
        more.append(link);
      }
      d.append(more);
      for (const [label, ok] of [["Confirm", true], ["Reject", false]]) {
        const btn = el("button", "", label); btn.type = "button";
        btn.onclick = async () => { try { await api("POST", "/api/inventory/endorsements/" + x.id + "/decide", { accept: ok }); } catch (e) { say(e.message); } refreshAll(); };
        d.append(btn);
      }
      li.append(d);
    }
    al.append(li);
  }
  if (!releases.length && !(approvals || []).length && !endorsements.length) rl.append(el("li", "muted", "nothing"));
  await loadResponsibilities();
  const nl = $("notes"); nl.replaceChildren();
  if (!current) { nl.append(el("li", "muted", "open a conversation")); return; }
  const { knowledge } = await api("GET", "/api/knowledge?project=" + encodeURIComponent(current.Project));
  const live = knowledge.filter((k) => k.Status === "proposed" || k.Status === "accepted");
  if (!live.length) nl.append(el("li", "muted", "none yet"));
  for (const k of live) {
    const by = k.Source.startsWith("owner:") ? "you" : (k.Source.startsWith("import:") ? "site profile" : "GIDEON");
    const li = el("li");
    li.append(el("span", "k", k.Kind + " · " + (k.Status === "proposed" ? "to confirm" : "confirmed") + " · " + by + " · " + k.Class + (k.Supersedes ? " · replaces an earlier note" : "")),
      el("strong", "", k.Title), el("span", "b", k.Body + (k.Rationale ? "\nWhy: " + k.Rationale : "")));
    const acts = k.Status === "proposed" ? [["Confirm", "accept"], ["Reject", "reject"]] : (k.Source.startsWith("import:") ? [] : [["Retract", "retract"]]);
    for (const [label, action] of acts) {
      const b = el("button", "", label); b.type = "button";
      b.onclick = async () => { try { await api("POST", "/api/knowledge/" + k.ID + "/decide", { action }); } catch (e) { say(e.message); } refreshAll(); };
      li.append(b);
    }
    nl.append(li);
  }
}

// Responsibilities come from the policy (owner-reviewed); here they are
// shown with their recent runs, and the owner may start one now.
async function loadResponsibilities() {
  const { responsibilities } = await api("GET", "/api/responsibilities");
  const ul = $("resps"); ul.replaceChildren();
  if (!responsibilities.length) ul.append(el("li", "muted", "none (responsibilities are defined in the policy)"));
  for (const r of responsibilities) {
    const li = el("li");
    const when = r.suspended ? "suspended" : "every " + r.every + (r.offset ? " at +" + r.offset : "") + " · next " + new Date(r.next_run).toLocaleString();
    li.append(el("span", "k", r.id + " · " + r.project + " · " + r.context_class + " · " + when + " · $" + r.budget_usd), el("span", "b", firstLine(r.objective)));
    for (const run of r.runs) {
      const a = el("button", "quiet", new Date(run.created).toLocaleString() + " · " + (STATE_WORDS[run.state] || run.state) + " · $" + run.spent_usd.toFixed(2));
      a.type = "button"; a.onclick = () => openConvo(run.id);
      li.append(a);
    }
    if (!r.suspended) {
      const b = el("button", "", "Run now"); b.type = "button";
      b.onclick = async () => {
        try { const { id } = await api("POST", "/api/responsibilities/" + encodeURIComponent(r.id) + "/run", {}); say("started " + id); } catch (e) { say(e.message); }
        refreshAll();
      };
      li.append(b);
    }
    ul.append(li);
  }
}

// ---------- site (M2.2–M2.4): what Familiar observed, and what it proposes ----------

const mib = (b) => (b == null ? "–" : Math.round(b / 1048576) + " Mi");

async function openSite() {
  const body = $("site-body"); body.replaceChildren(el("p", "muted", "loading…"));
  $("site-dialog").showModal();
  try {
    const [{ collections }, { days }, rep, drift] = await Promise.all([api("GET", "/api/inventory/collections"),
      api("GET", "/api/resources/collections"), api("GET", "/api/resources/rightsizing?action=increase,decrease"), api("GET", "/api/inventory/drift")]);
    body.replaceChildren();
    const c = collections[0];
    body.append(el("h3", "", "Inventory"), el("p", "", c ? (c.entities + " entities, " + c.relations + " relations, " + c.unknown.length +
      " unknown · " + (c.complete ? "complete" : "partial: " + c.kinds.length + " kinds read") + " · " + new Date(c.started).toLocaleString() +
      " · " + c.source) : "no collection yet (scripts/v3-inventory-collect.py)"));
    body.append(el("p", "", "Classifications: " + drift.unclassified_namespaces.length + " namespaces unclassified" +
      (drift.unclassified_namespaces.length ? " (" + drift.unclassified_namespaces.slice(0, 12).join(", ") + (drift.unclassified_namespaces.length > 12 ? ", …" : "") + ")" : "") +
      " · " + drift.endorsed_but_missing.length + " endorsed but missing · " + drift.endorsed_but_stale.length + " endorsed but stale"));
    const complete = days.filter((d) => d.status === "complete" && d.kind === "workload").length;
    body.append(el("h3", "", "Resource history"), el("p", "", complete + " days collected" + (days.length ? " · newest " + days[0].day : "")));
    body.append(el("h3", "", "Right-sizing (" + rep.from + " to " + rep.to + ")"),
      el("p", "", Object.entries(rep.summary.actions || {}).map(([k, v]) => v + " " + k).join(", ") + " · requests freed " +
        mib(rep.summary.requests_freed_bytes) + ", added " + mib(rep.summary.requests_added_bytes) + " · " + rep.summary.note),
      el("p", "", "Physical: " + (rep.summary.physical_check || "no cluster aggregates yet")));
    if (rep.proposals.length) {
      const t = el("table"); const head = el("tr");
      for (const h of ["workload", "container", "action", "request now", "next step", "target", "p99 / max", "coverage", "why"]) head.append(el("th", "", h));
      t.append(head);
      for (const p of rep.proposals) {
        const tr = el("tr");
        tr.append(el("td", "", p.workload.replace(/^workload\//, "")), el("td", "", p.container), el("td", "", p.action + (p.owner_review ? " (review)" : "")),
          el("td", "n", mib(p.current_bytes)), el("td", "n", mib(p.proposed_bytes)), el("td", "n", mib(p.target_bytes)),
          el("td", "n", mib(p.stats.p99) + " / " + mib(p.stats.max)), el("td", "n", Math.round(p.stats.coverage * 100) + "%"), el("td", "", p.reasons.join("; ")));
        t.append(tr);
      }
      body.append(t);
    }
    const pt = await api("GET", "/api/resources/patches");
    body.append(el("h3", "", "Patches (" + pt.patches.length + ", rendered from the report; nothing applies them)"));
    for (const p of pt.patches) {
      const d = el("details"); const s = el("summary", "", p.workload.replace(/^workload\//, "") + " · " + p.container + ": " +
        (p.current || "unset") + " → " + p.request + (p.app ? " · app " + p.app : ""));
      d.append(s);
      for (const n of p.notes || []) d.append(el("p", "muted", n));
      d.append(el("pre", "", p.yaml));
      body.append(d);
    }
    if (pt.skipped.length) body.append(el("p", "muted", "Not rendered: " + pt.skipped.join("; ")));
  } catch (e) { body.replaceChildren(el("p", "", e.message)); }
}

async function decideRelease(r, approve, budget) {
  try {
    const body = { approve, brief_sha256: r.BriefSHA256 };
    if (approve) Object.assign(body, { budget_usd: budget, deadline_hours: 2 });
    await api("POST", "/api/releases/" + r.ID + "/decide", body);
    say(approve ? "released: the research runs and its findings come back to the conversation" : "rejected");
  } catch (e) { say(e.message); }
  refreshAll();
}

async function refreshAll() {
  try { await Promise.all([loadConvos(), loadWaiting(), $("side").hidden ? null : loadSide()]); } catch (e) { say(e.message); }
}

// ---------- actions ----------

async function send(text) {
  if (!text.trim() || !current) return;
  try { await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/messages", { text }); $("text").value = ""; }
  catch (e) { say(e.message); }
}

async function startConversation() {
  const text = $("new-text").value.trim(); if (!text) return;
  const cls = $("new-class").value;
  const id = "c-" + new Date().toISOString().replace(/[^0-9]/g, "").slice(0, 14);
  const shareable = cls !== "internal-private";
  try {
    await api("POST", "/api/assignments", {
      id, project: $("new-project").value, responsibility: "conversation", context_class: cls, objective: firstLine(text),
      deadline_hours: 168, budget_usd: parseFloat($("new-budget-usd").value), model: $("new-model").value,
      // The scope only narrows: each action still needs the policy's grant.
      scope: shareable ? { actions: ["model.invoke", "research.search", "research.fetch"], resources: ["model:*", "search:*", "web:*"] }
        : { actions: ["model.invoke", "inventory.read", "history.read"], resources: ["model:*", "inventory:*", "history:*"] },
    });
    await api("POST", "/api/assignments/" + id + "/messages", { text });
    $("new-text").value = "";
    await openConvo(id);
  } catch (e) { say(e.message); }
}

async function start() {
  csrf = (await api("GET", "/api/csrf")).token;
  const [{ projects }, m] = await Promise.all([api("GET", "/api/projects"), api("GET", "/api/models")]);
  models = m.models;
  for (const p of projects) $("new-project").append(el("option", "", p));
  for (const x of models) { $("new-model").append(el("option", "", x)); $("model-pick").append(el("option", "", x)); }
  $("log").addEventListener("scroll", () => { const l = $("log"); atBottom = l.scrollTop + l.clientHeight >= l.scrollHeight - 80; });
  $("new-btn").onclick = () => $("new-dialog").showModal();
  $("new-cancel").onclick = () => $("new-dialog").close();
  $("new-form").onsubmit = (ev) => { if (ev.submitter && ev.submitter.value === "start") startConversation(); };
  $("composer").onsubmit = (ev) => { ev.preventDefault(); send($("text").value); };
  $("text").addEventListener("keydown", (ev) => { if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); send($("text").value); } });
  $("side-btn").onclick = () => { $("side").hidden = !$("side").hidden; if (!$("side").hidden) loadSide().catch((e) => say(e.message)); };
  $("waiting").onclick = () => {
    $("side").hidden = false;
    loadSide().then(() => $("releases").scrollIntoView({ block: "start" })).catch((e) => say(e.message));
  };
  $("waiting").onkeydown = (ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); $("waiting").onclick(); } };
  $("end-btn").onclick = async () => {
    if (!current || !confirm("End this conversation? Its notes and documents stay.")) return;
    try { await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/cancel", {}); } catch (e) { say(e.message); }
  };
  $("raise-btn").onclick = async () => {
    try {
      const out = await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/budget", { budget_usd: parseFloat($("new-budget").value) });
      say(out.resumed ? "budget raised; continuing" : "budget raised");
    } catch (e) { say(e.message); }
  };
  $("model-pick").onchange = async () => {
    try { await api("POST", "/api/assignments/" + encodeURIComponent(current.ID) + "/model", { model: $("model-pick").value }); say("the next turn uses " + $("model-pick").value); }
    catch (e) { say(e.message); }
  };
  $("show-ended").onchange = () => loadConvos();
  $("doc-close").onclick = () => $("doc-dialog").close();
  $("site-btn").onclick = () => openSite();
  $("site-close").onclick = () => $("site-dialog").close();
  $("note-form").onsubmit = async (ev) => {
    ev.preventDefault();
    if (!current) { say("open a conversation first: notes belong to its project"); return; }
    try {
      await api("POST", "/api/knowledge", { project: current.Project, class: $("note-class").value, kind: $("note-kind").value,
        title: $("note-title").value, body: $("note-body").value, rationale: $("note-why").value });
      $("note-title").value = ""; $("note-body").value = ""; $("note-why").value = ""; loadSide();
    } catch (e) { say(e.message); }
  };
  await refreshAll();
  const m2 = location.hash.match(/^#c=(.+)$/);
  if (m2) openConvo(decodeURIComponent(m2[1])).catch((e) => say(e.message));
  setInterval(refreshAll, 10000);
}
start().catch((e) => say(e.message));
