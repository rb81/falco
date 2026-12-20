// Falco web UI: the safe Markdown renderer. Text is only ever inserted with
// textContent, never as HTML.
"use strict";

// safeUrl allows web, mail and selected app routes, never arbitrary hash URLs.
function safeUrl(u) {
  return u === "#/timers" || u === "#/review" || /^(https?:\/\/|mailto:)/i.test(u) ? u : null;
}

// inlineMd turns **bold**, *italic*, `code` and [text](url) into DOM nodes.
function inlineMd(text) {
  const out = [];
  const re = /(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(\[[^\]\n]+\]\([^\s)]+\))|(\*[^*\n]+\*)/g;
  let last = 0, m;
  while ((m = re.exec(text))) {
    if (m.index > last) out.push(text.slice(last, m.index));
    const t = m[0];
    if (m[1]) out.push(h("code", {}, t.slice(1, -1)));
    else if (m[2]) out.push(h("strong", {}, t.slice(2, -2)));
    else if (m[4]) out.push(h("em", {}, t.slice(1, -1)));
    else {
      const i = t.indexOf("](");
      const href = safeUrl(t.slice(i + 2, -1));
      const attrs = href && href[0] === "#" ? { href } : { href, target: "_blank", rel: "noopener noreferrer" };
      out.push(href ? h("a", attrs, t.slice(1, i)) : t);
    }
    last = m.index + t.length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

// codeBlock renders a fenced code block with a copy button.
function codeBlock(code, lang) {
  const copy = h("button", { type: "button", class: "code-copy", onclick: async () => {
    try { await navigator.clipboard.writeText(code); copy.textContent = "Copied"; setTimeout(() => { copy.textContent = "Copy"; }, 1500); } catch (e) { toast("Copy is not available here.", "bad"); }
  } }, "Copy");
  return h("div", { class: "code" }, h("div", { class: "code-bar" }, h("span", {}, lang || "text"), copy), h("pre", {}, h("code", {}, code)));
}

// pretty re-indents text that is valid JSON; anything else is returned as is.
function pretty(text) {
  const t = String(text == null ? "" : text);
  const c = t.trimStart()[0];
  if ((c !== "{" && c !== "[") || t.length > 400000) return t;
  try { return JSON.stringify(JSON.parse(t), null, 2); } catch (e) { return t; }
}

// tableCells splits one table row into trimmed cell texts. A pipe written as
// \| stays part of the cell.
function tableCells(line) {
  const t = line.trim().replace(/^\|/, "").replace(/(^|[^\\])\|$/, "$1");
  return t.split(/(?<!\\)\|/).map((c) => c.replace(/\\\|/g, "|").trim());
}

// isTableStart is true when a line is a header row and the next line is the
// "---|---" divider that makes it a table.
function isTableStart(line, next) {
  return line.includes("|") && next !== undefined && /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/.test(next) && next.includes("-") && (next.includes("|") || tableCells(line).length === 1);
}

// tableBlock builds a table from its header, divider and body lines. Cells
// follow the divider's alignment (:--, :-:, --:). The wrapper scrolls sideways
// so a wide table never breaks the page.
function tableBlock(head, divider, rows) {
  const align = tableCells(divider).map((c) => (c.startsWith(":") && c.endsWith(":") ? "center" : c.endsWith(":") ? "right" : "left"));
  const cell = (tag, text, n) => h(tag, Object.assign({ class: "al-" + (align[n] || "left") }, tag === "th" ? { scope: "col" } : {}), inlineMd(text));
  const header = tableCells(head);
  const body = rows.map((r) => { const c = tableCells(r); return h("tr", {}, header.map((_, n) => cell("td", c[n] || "", n))); });
  return h("div", { class: "md-table" }, h("table", {}, h("thead", {}, h("tr", {}, header.map((t, n) => cell("th", t, n)))), h("tbody", {}, body)));
}

// renderMarkdown converts a reply to safe DOM. It supports paragraphs,
// headings, lists, quotes, tables and code blocks; anything else shows as plain text.
// media is optional: it maps an artifact marker ("![alt](artifact:ID)" alone on
// a line) to an element, or null for an unknown ID, which then shows as text.
// refs is optional too: it maps a reference marker ("![label](ref:TYPE/ID)" alone
// on a line, or several markers on one line) to a card element each.
// card is optional: it maps a card marker ("![label](card:ID)" alone on a line)
// to a widget element, or null for an unknown ID, which then shows as text.
function renderMarkdown(src, media, refs, card) {
  const root = h("div", { class: "md" });
  const lines = src.replace(/\r\n/g, "\n").split("\n");
  let i = 0, para = [];
  const flush = () => { if (para.length) { root.append(h("p", {}, inlineMd(para.join("\n")))); para = []; } };
  while (i < lines.length) {
    const line = lines[i];
    const fence = line.match(/^```\s*([\w+-]*)\s*$/);
    if (fence) {
      flush();
      const body = [];
      i++;
      while (i < lines.length && !/^```\s*$/.test(lines[i])) body.push(lines[i++]);
      i++;
      root.append(codeBlock(body.join("\n"), fence[1]));
      continue;
    }
    const marker = media && line.match(artifactMarker);
    const shown = marker && media(marker[2], marker[1]);
    if (shown) { flush(); root.append(shown); i++; continue; }
    const cardMark = card && line.match(cardMarker);
    const cardShown = cardMark && card(cardMark[2], cardMark[1]);
    if (cardShown) { flush(); root.append(cardShown); i++; continue; }
    const refMarks = refs && refMarkers(line);
    if (refMarks) { flush(); for (const [label, type, id] of refMarks) root.append(refs(type, id, label)); i++; continue; }
    const head = line.match(/^(#{1,4})\s+(.*)$/);
    if (head) { flush(); root.append(h("h" + Math.min(6, head[1].length + 2), {}, inlineMd(head[2]))); i++; continue; }
    if (/^\s*([-*]|\d+\.)\s+/.test(line)) {
      flush();
      const ordered = /^\s*\d+\./.test(line);
      const itemRe = ordered ? /^\s*\d+\.\s+/ : /^\s*[-*]\s+/;
      const items = [];
      // Blank lines between items do not end the list, so "1. a", blank, "2. b"
      // stays one numbered list instead of restarting at 1.
      for (;;) {
        while (i < lines.length && itemRe.test(lines[i])) items.push(h("li", {}, inlineMd(lines[i++].replace(itemRe, ""))));
        let j = i;
        while (j < lines.length && lines[j].trim() === "") j++;
        if (j > i && j < lines.length && itemRe.test(lines[j])) { i = j; continue; }
        break;
      }
      const start = ordered ? parseInt(line, 10) : 1;
      root.append(h(ordered ? "ol" : "ul", start > 1 ? { start } : {}, items));
      continue;
    }
    if (/^>\s?/.test(line)) {
      flush();
      const q = [];
      while (i < lines.length && /^>\s?/.test(lines[i])) q.push(lines[i++].replace(/^>\s?/, ""));
      root.append(h("blockquote", {}, inlineMd(q.join("\n"))));
      continue;
    }
    if (isTableStart(line, lines[i + 1])) {
      flush();
      const rows = [];
      let j = i + 2;
      while (j < lines.length && lines[j].trim() !== "" && lines[j].includes("|")) rows.push(lines[j++]);
      root.append(tableBlock(line, lines[i + 1], rows));
      i = j;
      continue;
    }
    if (line.trim() === "") { flush(); i++; continue; }
    para.push(line);
    i++;
  }
  flush();
  return root;
}
