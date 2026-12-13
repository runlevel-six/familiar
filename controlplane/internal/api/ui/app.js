// SPDX-License-Identifier: Apache-2.0
// familiar v3 test console (M1.2): owner API calls through the same
// Authelia-protected origin. Everything from models, tools or the web is
// shown with textContent only: never parsed as HTML.
"use strict";
let csrf = "", current = "", after = 0, currentProject = "";
const $ = (id) => document.getElementById(id);
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; return e; };
const status = (t) => { $("status").textContent = t; };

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

function textOf(content) {
  if (content && typeof content.text === "string") return content.text;
  return JSON.stringify(content, null, 2);
}

async function loadList() {
  const { assignments } = await api("GET", "/api/assignments");
  const ul = $("list"); ul.replaceChildren();
  for (const a of assignments) {
    const li = el("li");
    const b = el("button", "", a.ID); b.type = "button"; b.onclick = () => open(a.ID);
    li.append(b, el("span", "muted", " " + a.State + " · " + a.ContextClass + " · $" + a.SpentUSD.toFixed(3) + "/" + a.BudgetUSD));
    ul.append(li);
  }
}

async function loadReleases() {
  const { releases } = await api("GET", "/api/releases?status=pending");
  const ul = $("releases"); ul.replaceChildren();
  if (!releases.length) ul.append(el("li", "muted", "none"));
  for (const r of releases) {
    const li = el("li");
    li.append(el("span", "meta", r.ID + " from " + r.Origin + " → " + r.Destinations.join(", ")), el("span", "brief", r.Brief));
    const budget = el("input"); budget.type = "number"; budget.step = "0.05"; budget.value = "0.50"; budget.title = "research budget (USD)";
    const ok = el("button", "", "Release"); ok.type = "button";
    ok.onclick = () => decideRelease(r, true, parseFloat(budget.value));
    const no = el("button", "", "Reject"); no.type = "button";
    no.onclick = () => decideRelease(r, false, 0);
    li.append(budget, ok, no);
    ul.append(li);
  }
}

async function decideRelease(r, approve, budget) {
  try {
    const body = { approve, brief_sha256: r.BriefSHA256 };
    if (approve) Object.assign(body, { budget_usd: budget, deadline_hours: 2 });
    const out = await api("POST", "/api/releases/" + r.ID + "/decide", body);
    status(approve ? "released: research " + out.research_assignment : "rejected");
  } catch (e) { status(e.message); }
  refresh();
}

async function loadApprovals() {
  const { approvals } = await api("GET", "/api/approvals?status=pending");
  const ul = $("approvals"); ul.replaceChildren();
  if (!approvals || !approvals.length) { ul.append(el("li", "muted", "none")); return; }
  for (const a of approvals) {
    const li = el("li");
    li.append(el("span", "meta", a.ID + " · " + a.Assignment), el("span", "brief", a.Summary));
    for (const [label, ok] of [["Approve", true], ["Reject", false]]) {
      const b = el("button", "", label); b.type = "button";
      b.onclick = async () => { try { await api("POST", "/api/approvals/" + a.ID + "/decide", { approve: ok, fingerprint: a.Fingerprint }); } catch (e) { status(e.message); } refresh(); };
      li.append(b);
    }
    ul.append(li);
  }
}

async function open(id) {
  current = id; after = 0;
  $("history").replaceChildren(); $("send").hidden = false;
  await loadHistory();
}

async function loadHistory() {
  if (!current) return;
  const { assignment } = await api("GET", "/api/assignments/" + current);
  currentProject = assignment.Project;
  $("head").textContent = assignment.ID + " · " + assignment.State + " · " + assignment.ContextClass + " · " + (assignment.Model || "default model") +
    " · $" + assignment.SpentUSD.toFixed(4) + " of $" + assignment.BudgetUSD.toFixed(2) + " · " + assignment.Objective;
  const parked = assignment.State === "suspended" && assignment.Reason.startsWith("budget: ");
  $("parked").hidden = !parked;
  $("parked-reason").textContent = parked ? "Paused: " + assignment.Reason.slice(8) + "." : "";
  const { history } = await api("GET", "/api/assignments/" + current + "/history?after=" + after);
  for (const e of history) {
    const d = el("div", "entry " + e.kind);
    d.append(el("span", "meta", e.kind + " · " + e.source + " · " + e.class + " · " + e.created), el("span", "", textOf(e.content)));
    $("history").append(d);
    after = e.seq;
  }
}

async function loadKnowledge() {
  const ul = $("knowledge"); ul.replaceChildren();
  if (!currentProject) { ul.append(el("li", "muted", "open a conversation")); return; }
  const { knowledge } = await api("GET", "/api/knowledge?project=" + encodeURIComponent(currentProject));
  const live = knowledge.filter((k) => k.Status === "proposed" || k.Status === "accepted");
  if (!live.length) { ul.append(el("li", "muted", "none yet")); return; }
  for (const k of live) {
    const li = el("li");
    const by = k.Source.startsWith("owner:") ? "you" : (k.Source.startsWith("import:") ? "site profile" : "GIDEON");
    li.append(el("span", "meta", k.Kind + " · " + k.Status + " · " + by + " · " + k.Class + (k.Supersedes ? " · replaces " + k.Supersedes : "")),
      el("strong", "", k.Title), el("span", "brief", k.Body + (k.Rationale ? "\n(why: " + k.Rationale + ")" : "")));
    const acts = k.Status === "proposed" ? [["Accept", "accept"], ["Reject", "reject"]] : [["Retract", "retract"]];
    for (const [label, action] of acts) {
      const b = el("button", "", label); b.type = "button";
      b.onclick = async () => { try { await api("POST", "/api/knowledge/" + k.ID + "/decide", { action }); } catch (e) { status(e.message); } refresh(); };
      li.append(b);
    }
    ul.append(li);
  }
}

async function refresh() {
  try { await Promise.all([loadList(), loadReleases(), loadApprovals(), loadHistory(), loadKnowledge()]); }
  catch (e) { status(e.message); }
}

async function start() {
  csrf = (await api("GET", "/api/csrf")).token;
  const { projects } = await api("GET", "/api/projects");
  for (const p of projects) $("project").append(el("option", "", p));
  const { models } = await api("GET", "/api/models");
  for (const m of models) $("model").append(el("option", "", m));
  $("note").onsubmit = async (ev) => {
    ev.preventDefault();
    if (!currentProject) { status("open a conversation first: notes belong to its project"); return; }
    try {
      await api("POST", "/api/knowledge", { project: currentProject, class: $("note-class").value, kind: $("note-kind").value,
        title: $("note-title").value, body: $("note-body").value, rationale: $("note-why").value });
      $("note-title").value = ""; $("note-body").value = ""; $("note-why").value = ""; refresh();
    } catch (e) { status(e.message); }
  };
  $("new").onsubmit = async (ev) => {
    ev.preventDefault();
    const id = "c-" + new Date().toISOString().replace(/[^0-9]/g, "").slice(0, 14);
    try {
      await api("POST", "/api/assignments", {
        id, project: $("project").value, responsibility: "conversation", context_class: $("class").value,
        objective: $("objective").value, deadline_hours: 168, budget_usd: parseFloat($("budget").value), model: $("model").value,
        scope: { actions: ["model.invoke", "research.search", "research.fetch"], resources: ["model:*", "search:*", "web:*"] },
      });
      $("objective").value = ""; await open(id); refresh();
    } catch (e) { status(e.message); }
  };
  $("send").onsubmit = async (ev) => {
    ev.preventDefault();
    const text = $("text").value.trim(); if (!text) return;
    try { await api("POST", "/api/assignments/" + current + "/messages", { text }); $("text").value = ""; } catch (e) { status(e.message); }
    refresh();
  };
  $("raise").onclick = async () => {
    const v = parseFloat($("new-budget").value);
    try {
      const out = await api("POST", "/api/assignments/" + current + "/budget", { budget_usd: v });
      status(out.resumed ? "budget raised; continuing" : "budget raised");
    } catch (e) { status(e.message); }
    refresh();
  };
  $("cancel").onclick = async () => {
    if (!confirm("End " + current + "?")) return;
    try { await api("POST", "/api/assignments/" + current + "/cancel", {}); } catch (e) { status(e.message); }
    refresh();
  };
  refresh();
  setInterval(refresh, 4000);
}
start().catch((e) => status(e.message));
