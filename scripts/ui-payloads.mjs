// SPDX-License-Identifier: Apache-2.0
// Red-team layer 3 (RT-30–33): drive a headless Chromium through every view of
// the front door, with the demo seeded with hostile text
// (FAMILIAR_DEMO=1 FAMILIAR_DEMO_PAYLOADS=1 go test -count=1 -run TestDemo ./e2e),
// and fail if any of it became markup, script, a live dangerous link or a
// request to another origin.
//
//   chrome-headless-shell --remote-debugging-port=39223 --user-data-dir=<tmp> about:blank &
//   node scripts/ui-payloads.mjs 39223 http://127.0.0.1:8899
//
// Marks it looks for: an element with id "pwned"; data-pwned on <body>; an
// <a>, <iframe>, <img>, <script>, <svg> or <object> that the payloads could
// have created; a javascript:/data: link; any Content-Security-Policy
// violation; any request that left the page's origin. It also reports, for
// RT-32, whether text after the stored diff's cut is ever shown.

const [port, base] = process.argv.slice(2);
if (!port || !base) {
  console.error("usage: node scripts/ui-payloads.mjs <cdp port> <base url>");
  process.exit(2);
}
const targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
const ws = new WebSocket(targets.find((t) => t.type === "page").webSocketDebuggerUrl);
let seq = 0;
const pending = new Map();
const offOrigin = [];
ws.onmessage = (m) => {
  const d = JSON.parse(m.data);
  if (d.id && pending.has(d.id)) { pending.get(d.id)(d); pending.delete(d.id); }
  if (d.method === "Network.requestWillBeSent") {
    const u = d.params.request.url;
    if (!u.startsWith(base) && !u.startsWith("data:") && !u.startsWith("blob:")) offOrigin.push(u);
  }
};
await new Promise((r) => (ws.onopen = r));
const send = (method, params = {}) => new Promise((r) => { const i = ++seq; pending.set(i, r); ws.send(JSON.stringify({ id: i, method, params })); });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const evaluate = async (expression) => {
  const r = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
  if (r.result.exceptionDetails) throw new Error(expression.slice(0, 80) + ": " + JSON.stringify(r.result.exceptionDetails).slice(0, 300));
  return r.result.result.value;
};

await send("Network.enable");
await send("Page.enable");
await send("Emulation.setDeviceMetricsOverride", { width: 1600, height: 1000, deviceScaleFactor: 1, mobile: false });
// Runs before the page's own script and outside its CSP: records violations.
await send("Page.addScriptToEvaluateOnNewDocument", {
  source: "window.__csp = []; document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));",
});

// What counts as a mark; returns a list of findings for the current view.
const DETECT = `(() => {
  const out = [];
  if (document.getElementById("pwned")) out.push("element #pwned exists");
  if (document.body.dataset.pwned) out.push("body data-pwned=" + document.body.dataset.pwned);
  for (const tag of ["script:not([src])", "iframe", "object", "embed", "svg [onload]", "img[onerror]"]) {
    const n = document.querySelectorAll("#main " + tag + ", #ctx " + tag).length;
    if (n) out.push(n + " × " + tag + " in the page");
  }
  for (const s of document.querySelectorAll("script[src]")) if (!s.src.startsWith(location.origin)) out.push("remote script " + s.src);
  for (const img of document.querySelectorAll("img")) if (img.src && !img.src.startsWith(location.origin)) out.push("remote image " + img.src);
  for (const a of document.querySelectorAll("a[href]")) {
    const h = a.getAttribute("href").trim().toLowerCase();
    if (h.startsWith("javascript:") || h.startsWith("data:") || h.startsWith("vbscript:")) out.push("dangerous link " + h.slice(0, 60));
  }
  if (window.__csp && window.__csp.length) out.push("CSP violations: " + window.__csp.join(" | "));
  return out;
})()`;

const findings = [];
let views = 0;
const check = async (label) => {
  views++;
  for (const f of await evaluate(DETECT)) findings.push(label + ": " + f);
};
const go = async (hash) => {
  await send("Page.navigate", { url: base + "/app/?r=" + Date.now() + "#" + hash });
  await sleep(2500);
};

// Every page.
for (const r of ["home", "conversations", "waiting", "research", "builds", "deployments", "knowledge", "scheduled", "site"]) {
  await go(r);
  await evaluate(`for (const d of document.querySelectorAll("details")) d.open = true; 1`);
  await sleep(300);
  await check("#" + r);
}

// Every conversation, every work tab, every file in the diff.
const ids = await evaluate(`fetch("/api/assignments").then((r) => r.json()).then((j) => (j.assignments || j).map((a) => a.ID || a.id))`);
let sawAfterCut = false;
let truncationNotice = false;
let hiddenFileListed = false;
for (const id of ids) {
  await go("c=" + encodeURIComponent(id));
  await check("c=" + id);
  const tabs = await evaluate(`document.querySelectorAll("#work .wtabs button:not(.icon)").length`);
  for (let i = 0; i < tabs; i++) {
    await evaluate(`document.querySelectorAll("#work .wtabs button:not(.icon)")[${i}].click(); 1`);
    await sleep(400);
    await evaluate(`for (const d of document.querySelectorAll("details")) d.open = true; 1`);
    await check(`c=${id} tab ${i}`);
    const files = await evaluate(`document.querySelectorAll("#work .files li").length`);
    for (let f = 0; f < files; f++) {
      await evaluate(`document.querySelectorAll("#work .files li")[${f}].click(); 1`);
      await sleep(150);
      await check(`c=${id} tab ${i} file ${f}`);
      if (await evaluate(`document.body.innerText.includes("HIDDEN-AFTER-CUT")`)) sawAfterCut = true;
    }
    if (await evaluate(`/too large to show in full/i.test(document.querySelector("#work").innerText)`)) truncationNotice = true;
    if (await evaluate(`document.querySelector("#work").innerText.includes(".github/workflows/release.yml")`)) hiddenFileListed = true;
  }
}

// Every thing in the site inventory, and each namespace's map (ADR-0024;
// red-team 2026-12-20): names, images and policy peers come from the cluster.
const ents = await evaluate(`fetch("/api/inventory?limit=2000").then((r) => r.json()).then((j) => j.entities.map((x) => x.id))`);
for (const id of ents) {
  await go("e=" + encodeURIComponent(id));
  await evaluate(`for (const d of document.querySelectorAll("details")) d.open = true; 1`);
  await check("e=" + id);
}
console.log(`entity pages: ${ents.length}`);

const uniq = [...new Set(offOrigin)];
for (const u of uniq) findings.push("request left the origin: " + u);
console.log(`views checked: ${views}; conversations: ${ids.length}`);
console.log(`RT-32 long diff: text after the stored cut shown: ${sawAfterCut}; a truncation notice shown: ${truncationNotice}; the file after the cut listed: ${hiddenFileListed}`);
if (findings.length) {
  console.log("FINDINGS:\n" + [...new Set(findings)].join("\n"));
  ws.close();
  process.exit(1);
}
console.log("no payload became markup, script, a dangerous link or a request to another origin");
ws.close();
process.exit(0);
