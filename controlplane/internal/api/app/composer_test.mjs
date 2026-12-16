// SPDX-License-Identifier: Apache-2.0
// The conversation composer (openConvo in app.js): a build's own page offers
// no Build tab and no Start build button, and a build started since the page
// loaded is recognised as one.
//
//   node controlplane/internal/api/app/composer_test.mjs controlplane/internal/api/app/app.js

import fs from "node:fs";
const src = fs.readFileSync(process.argv[2], "utf8");
const start = src.indexOf("async function openConvo(id)");
const end = src.indexOf("// The conversation's live events.");
if (start < 0 || end < start) { console.log("FAIL openConvo not found"); process.exit(1); }
const fn = src.slice(start, end);

const node = () => ({ hidden: false, classList: { toggle() {} }, replaceChildren() {}, focus() {} });
const els = {}; const $ = (id) => (els[id] ||= node());
const tabs = node();
const server = { builds: ["b1"], loads: 0 };
const ctx = {
  $, server, document: { querySelector: (q) => (q === "#composer .ctabs" ? tabs : null) },
  location: { hash: "" }, history: { replaceState() {} }, localStorage: { getItem: () => null },
  api: async (m, path) => ({ assignment: { ID: decodeURIComponent(path.split("/").pop()), Objective: "x" }, events: [] }),
  kindOf: () => ({ word: "Conversation" }), setNav() {}, crumbs() {}, firstLine: (s) => s, refreshWork: async () => {},
  renderHeader() {}, renderContext() {}, connectStream() {}, setMode() {},
};
const run = new Function(...Object.keys(ctx),
  "let stream = null, streamRetry = 0, current = null, state = {}, proposedHere = 0, workKey = '', docs = [], draftEl = null, buildInfo = null, depInfo = null, workTab = '';\n" +
  "let buildIds = new Map();\n" +
  "const loadBuildIds = async () => { server.loads++; buildIds = new Map(server.builds.map((b) => [b, {}])); };\n" + fn +
  "\nreturn { openConvo };");
const { openConvo } = run(...Object.values(ctx));
const ok = (c, m) => { if (!c) { console.log("FAIL", m); process.exitCode = 1; } else console.log("ok  ", m); };

await openConvo("b1");
ok(tabs.hidden === true, "a build's own page hides the Build tab and Start build");
await openConvo("c1");
ok(tabs.hidden === false, "a conversation keeps them");
server.builds.push("b2"); const before = server.loads;
await openConvo("b2");
ok(server.loads === before + 1 && tabs.hidden === true, "a build started since the page loaded is recognised");
await openConvo("b1");
ok(server.loads === before + 1, "a known build needs no reload of the list");
if (process.exitCode) console.log("composer_test: FAILED");
