// Node test for card markers and source names. It needs no DOM, so it always runs.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const ctx = vm.createContext({});
const file = path.join(__dirname, "..", "static", "cards.js");
new vm.Script(fs.readFileSync(file, "utf8") + "\nthis.cardMarker = cardMarker; this.cardSourceName = cardSourceName;", { filename: "cards.js" }).runInContext(ctx);
function check(ok, what) { if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const id = "a".repeat(32);

check(ctx.cardMarker.test("![Weather](card:" + id + ")"), "marker alone on a line");
check(!ctx.cardMarker.test("See ![Weather](card:" + id + ")"), "text before a marker stays text");
check(!ctx.cardMarker.test("![W](card:abc)"), "short id stays text");
check(!ctx.cardMarker.test("![W](card:" + id.toUpperCase() + ")"), "upper-case id stays text");
check(ctx.cardSourceName({ source: "agent" }) === "Written by the assistant", "agent source");
check(ctx.cardSourceName({ source: "plugin:Work calendar" }) === "Work calendar", "plugin source");

// Verify cardBook exposes version and increments it when new cards load.
const ctx2 = vm.createContext({
  api: async () => ({ ok: true, data: { cards: [{ id, conversation_id: "c1", label: "Weather", source: "agent", height: 1600 }] } }),
});
new vm.Script(fs.readFileSync(file, "utf8") + "\nthis.cardBook = cardBook;", { filename: "cards.js" }).runInContext(ctx2);
let changed = 0;
const book = ctx2.cardBook("c1", () => { changed++; });
check(book.version === 0, "cardBook starts at version 0");
check(book.find(id) === null, "unknown card returns null on first lookup");
setTimeout(() => {
  check(book.version === 1 && changed === 1 && book.find(id) !== null, "cardBook bumps version and notifies when cards arrive");
  console.log("ok");
}, 20);
