// SPDX-License-Identifier: Apache-2.0
// Markdown (from v2 sanctum, frontdoor/cmd/session/static/md.js): enough of it to read a design doc (headings, lists,
// tables, code, quotes, emphasis), and safe by construction. Parsing gives
// plain data (mdBlocks); drawing it (mdRender) only ever creates elements and
// sets textContent, so nothing in a document becomes markup. Nothing is
// hidden either: raw HTML and comments show as text, and links show as their
// text followed by the address, not as something to click (a link's address
// is a way for data to leave).
"use strict";

function mdInline(s) {
  const out = [];
  const re = /(`+)([\s\S]*?)\1|\*\*(.+?)\*\*|(?<![\w\\])__(.+?)__(?![\w])|(?<![\w*\\])\*(?![\s*])(.+?)(?<![\s\\])\*(?![\w*])|(?<![\w\\])_(?![\s_])(.+?)(?<![\s\\])_(?![\w])|\[([^\]\n]+)\]\(([^)\s]+)\)/g;
  let last = 0, m;
  while ((m = re.exec(s)) !== null) {
    if (m.index > last) out.push({ t: "text", text: s.slice(last, m.index) });
    if (m[1] !== undefined) out.push({ t: "code", text: m[2].replace(/^ (.*) $/, "$1") });
    else if (m[3] !== undefined || m[4] !== undefined) out.push({ t: "b", children: mdInline(m[3] !== undefined ? m[3] : m[4]) });
    else if (m[5] !== undefined || m[6] !== undefined) out.push({ t: "i", children: mdInline(m[5] !== undefined ? m[5] : m[6]) });
    else out.push({ t: "link", children: mdInline(m[7]), href: m[8] });
    last = re.lastIndex;
  }
  if (last < s.length) out.push({ t: "text", text: s.slice(last) });
  return out;
}

const LIST = /^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/;
const FENCE = /^\s{0,3}(```+|~~~+)\s*([\w+-]*)\s*$/;
const HEADING = /^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$/;
const RULE = /^\s{0,3}([-*_])(\s*\1){2,}\s*$/;
const TABLE_SEP = /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/;

function cells(line) {
  let s = line.trim();
  if (s.startsWith("|")) s = s.slice(1);
  if (s.endsWith("|") && !s.endsWith("\\|")) s = s.slice(0, -1);
  return s.split(/(?<!\\)\|/).map((c) => c.trim().replace(/\\\|/g, "|"));
}

function mdBlocks(text) {
  const lines = String(text).replace(/\r\n?/g, "\n").split("\n");
  const blocks = [];
  let i = 0;
  const startsBlock = (l, next) => FENCE.test(l) || HEADING.test(l) || RULE.test(l) || /^\s*>/.test(l) ||
    LIST.test(l) || (l.includes("|") && next !== undefined && TABLE_SEP.test(next));
  while (i < lines.length) {
    const l = lines[i];
    if (!l.trim()) { i++; continue; }
    let m;
    if ((m = l.match(FENCE))) {
      const close = m[1][0];
      const body = [];
      i++;
      while (i < lines.length && !(lines[i].trim().startsWith(close.repeat(3)) && lines[i].trim().replace(new RegExp("^\\" + close + "+"), "") === "")) body.push(lines[i++]);
      i++;
      blocks.push({ t: "code", lang: m[2], text: body.join("\n") });
      continue;
    }
    if ((m = l.match(HEADING))) { blocks.push({ t: "h", level: m[1].length, children: mdInline(m[2]) }); i++; continue; }
    if (RULE.test(l)) { blocks.push({ t: "hr" }); i++; continue; }
    if (l.includes("|") && i + 1 < lines.length && TABLE_SEP.test(lines[i + 1])) {
      const head = cells(l).map(mdInline);
      i += 2;
      const rows = [];
      while (i < lines.length && lines[i].trim() && lines[i].includes("|")) rows.push(cells(lines[i++]).map(mdInline));
      blocks.push({ t: "table", head, rows });
      continue;
    }
    if (/^\s*>/.test(l)) {
      const body = [];
      while (i < lines.length && /^\s*>/.test(lines[i])) body.push(lines[i++].replace(/^\s*> ?/, ""));
      blocks.push({ t: "quote", children: mdBlocks(body.join("\n")) });
      continue;
    }
    if ((m = l.match(LIST))) {
      const base = m[1].length;
      const ordered = /\d/.test(m[2]);
      const items = [];
      while (i < lines.length) {
        const li = lines[i].match(LIST);
        if (li && li[1].length === base && /\d/.test(li[2]) === ordered) {
          const pad = li[1].length + li[2].length + 1;
          const body = [li[3]];
          i++;
          while (i < lines.length) {
            const n = lines[i];
            if (!n.trim()) {
              // a blank line ends the item unless what follows is indented under it
              if (i + 1 < lines.length && lines[i + 1].search(/\S/) > base) { body.push(""); i++; continue; }
              break;
            }
            const ind = n.search(/\S/);
            if (ind > base) { body.push(n.slice(Math.min(ind, pad))); i++; continue; }
            if (LIST.test(n) || startsBlock(n, lines[i + 1])) break;
            body.push(n.trim()); i++; // a lazy continuation line
          }
          items.push(mdBlocks(body.join("\n")));
          continue;
        }
        break;
      }
      blocks.push({ t: "list", ordered, items });
      continue;
    }
    const para = [];
    while (i < lines.length && lines[i].trim() && !(para.length && startsBlock(lines[i], lines[i + 1]))) para.push(lines[i++].trim());
    blocks.push({ t: "p", children: mdInline(para.join(" ")) });
  }
  return blocks;
}

function mdDraw(parent, nodes) {
  for (const n of nodes) {
    let e;
    switch (n.t) {
      case "text": parent.appendChild(document.createTextNode(n.text)); continue;
      case "code": e = document.createElement("code"); e.textContent = n.text; break;
      case "b": e = document.createElement("strong"); mdDraw(e, n.children); break;
      case "i": e = document.createElement("em"); mdDraw(e, n.children); break;
      case "link":
        e = document.createElement("span"); e.className = "md-link"; mdDraw(e, n.children);
        const href = document.createElement("span"); href.className = "md-href"; href.textContent = " (" + n.href + ")";
        e.appendChild(href); break;
    }
    parent.appendChild(e);
  }
}

function mdRender(text) {
  const root = document.createElement("div");
  root.className = "md";
  const draw = (parent, blocks) => {
    for (const b of blocks) {
      let e;
      switch (b.t) {
        case "h": e = document.createElement("h" + Math.min(b.level + 1, 6)); mdDraw(e, b.children); break;
        case "p": e = document.createElement("p"); mdDraw(e, b.children); break;
        case "hr": e = document.createElement("hr"); break;
        case "code": { e = document.createElement("pre"); const c = document.createElement("code"); c.textContent = b.text; e.appendChild(c); break; }
        case "quote": e = document.createElement("blockquote"); draw(e, b.children); break;
        case "list":
          e = document.createElement(b.ordered ? "ol" : "ul");
          for (const it of b.items) { const li = document.createElement("li"); draw(li, it); e.appendChild(li); }
          break;
        case "table": {
          e = document.createElement("div"); e.className = "md-table";
          const t = document.createElement("table");
          const tr = document.createElement("tr");
          for (const c of b.head) { const th = document.createElement("th"); mdDraw(th, c); tr.appendChild(th); }
          const thead = document.createElement("thead"); thead.appendChild(tr); t.appendChild(thead);
          const tbody = document.createElement("tbody");
          for (const r of b.rows) {
            const row = document.createElement("tr");
            for (const c of r) { const td = document.createElement("td"); mdDraw(td, c); row.appendChild(td); }
            tbody.appendChild(row);
          }
          t.appendChild(tbody); e.appendChild(t); break;
        }
      }
      parent.appendChild(e);
    }
  };
  draw(root, mdBlocks(text));
  return root;
}

// layoutBrief: a research brief written as one paragraph with inline
// "(1) … (2) …" questions is shown as a lead line and a numbered list. Only
// line breaks are added: the words are the brief exactly as released.
function layoutBrief(text) {
  const t = String(text || "");
  if (/^\s*(\d+[.)]|[-*])\s/m.test(t)) return t; // already a list
  const marks = [...t.matchAll(/(^|\s)\((\d{1,2})\)\s/g)];
  if (marks.length < 2 || marks.some((m, i) => Number(m[2]) !== i + 1)) return t;
  const lead = t.slice(0, marks[0].index).trim();
  const items = marks.map((m, i) => t.slice(m.index + m[0].length, i + 1 < marks.length ? marks[i + 1].index : t.length).trim());
  return (lead ? lead + "\n\n" : "") + items.map((x, i) => (i + 1) + ". " + x).join("\n");
}

if (typeof module !== "undefined") module.exports = { mdBlocks, mdInline, layoutBrief };
