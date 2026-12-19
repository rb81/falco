// Node test for markdown lists: items split by blank lines stay one list, and
// a list that starts above 1 keeps its start number. It uses a tiny stand-in
// for the DOM helper, so it needs no jsdom and always runs.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const node = (tag, attrs, kids) => ({ tag, attrs: attrs || {}, kids: [kids].flat(Infinity).filter((k) => k != null) });
const ctx = vm.createContext({
  h: (tag, attrs, ...kids) => node(tag, attrs, kids),
});
const file = path.join(__dirname, "..", "static", "ui-markdown.js");
new vm.Script(fs.readFileSync(file, "utf8") + "\nthis.renderMarkdown = renderMarkdown;", { filename: "ui-markdown.js" }).runInContext(ctx);
function check(ok, what) { if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

// The stand-in element needs append() for renderMarkdown's root.
const realH = ctx.h;
ctx.h = (tag, attrs, ...kids) => {
  const el = realH(tag, attrs, ...kids);
  el.append = (...more) => { el.kids.push(...more); };
  return el;
};

const lists = (src) => ctx.renderMarkdown(src).kids.filter((k) => k.tag === "ol" || k.tag === "ul");
const gap = lists("1. one\n\n2. two\n\n3. three");
check(gap.length === 1 && gap[0].kids.length === 3, "blank lines between items keep one list");
check(lists("1. a\n\ntext\n\n1. b").length === 2, "text between items ends the list");
check(lists("3. c\n4. d")[0].attrs.start === 3, "a list keeps its start number");
check(lists("- a\n\n- b")[0].tag === "ul" && lists("- a\n\n- b")[0].kids.length === 2, "bullets also merge");
console.log("ok");
