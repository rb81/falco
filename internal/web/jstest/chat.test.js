// Node test that draws the chat screen in jsdom from a fake event stream and
// checks the buttons under a finished reply: Copy, Read aloud and Try again
// appear on the closing reply of a turn, and only there. It needs the jsdom
// package; without it the test prints "skipped" and passes. Point FALCO_JSDOM
// at a folder that has jsdom in its node_modules to run it.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (e) { console.log("skipped: jsdom is not installed"); process.exit(0); }

const dir = path.join(__dirname, "..", "static");
const html = fs.readFileSync(path.join(dir, "index.html"), "utf8");
const scripts = [...html.matchAll(/<script src="\/([^"]+)"><\/script>/g)].map((m) => m[1]).filter((f, i, all) => i <= all.indexOf("chat.js"));
const dom = new JSDOM('<!doctype html><body><div id="box"></div><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { url: "http://localhost/", runScripts: "outside-only", pretendToBeVisual: true });
const w = dom.window;
const ctx = dom.getInternalVMContext();
for (const f of scripts) new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);

// app.js owns these; the chat screen only needs their shape.
new vm.Script("const Activity = { byChat: {}, listeners: new Set() }; function setTop() {} const Notes = { refresh() {} };", { filename: "stub" }).runInContext(ctx);

let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const tick = (ms) => new Promise((r) => setTimeout(r, ms || 60));

// The stream sends the given events once and then stays open, returning a
// push() helper to inject more events later.
let pushEvent = null;
function sse(events) {
  const enc = new w.TextEncoder();
  let sent = false;
  return { status: 200, ok: true, body: { getReader: () => ({ read: () => {
    if (!sent) { sent = true; return Promise.resolve({ value: enc.encode(events.map(([name, data]) => "event: " + name + "\ndata: " + JSON.stringify(data) + "\n\n").join("")), done: false }); }
    return new Promise((resolve) => {
      pushEvent = (name, data) => resolve({ value: enc.encode("event: " + name + "\ndata: " + JSON.stringify(data) + "\n\n"), done: false });
    });
  } }) } };
}

const messages = [
  { id: 1, kind: "user", content: "Hello", attachments: [
    { id: "a".repeat(32), name: "notes.pdf", kind: "pdf", pages: 1, provenance: "original" },
    { id: "b".repeat(32), name: "old.png", kind: "image", provenance: "processed" },
    { id: "c".repeat(32), name: "old.pdf", kind: "pdf", provenance: "unavailable", text_available: false },
  ] },
  { id: 2, kind: "assistant", content: "Let me check." },
  { id: 3, kind: "call", content: "{}" },
  { id: 4, kind: "tool", content: "{}" },
  { id: 5, kind: "assistant", content: "All done." },
];
w.fetch = async () => sse([["messages", messages], ["status", { state: "idle", outcome: "done" }]]);
w.api = async (method, p) => {
  if (p === "/api/voice") return { ok: true, status: 200, data: { available: true, prefs: {}, plugins: [] } };
  return { ok: true, status: 200, data: p.includes("/artifacts") ? [] : {} };
};

(async () => {
  const root = w.document.getElementById("box");
  const stop = await w.chatView(root, "c1");
  await tick(200);
  const replies = [...root.querySelectorAll(".msg-assistant:not(.live)")];
  const chips = [...root.querySelectorAll(".file-chip")];
  check(chips.length === 3, "attachment chips appear");
  check(chips[0].querySelector('a[href$="/content?view=1"]') && chips[0].querySelector('a[download]'), "PDF original has view and download controls");
  check(chips[1].textContent.includes("Processed image; original not retained") && chips[1].querySelector('a[href$="?download=1"]').textContent.includes("processed image"), "historical image labels its processed download");
  check(chips[2].textContent.includes("Original not retained") && !chips[2].querySelector("a"), "historical PDF explains missing original");
  check(chips[2].textContent.includes("Extracted text unavailable"), "missing PDF text is reported separately");
  check(replies.length === 2, "both replies are drawn, got " + replies.length);
  check(!replies[0].querySelector(".actions"), "a reply before a tool step has no buttons");
  const labels = [...replies[1].querySelectorAll(".actions button")].map((b) => b.getAttribute("aria-label"));
  check(labels.join("|") === "Copy|Read aloud|Try again", "closing reply buttons: " + labels.join("|"));
  // The "Latest" button lives inside .dock so it floats above tall composers and notices.
  check(root.querySelector(".dock .jump") !== null, "Latest button is anchored inside .dock");
  // Triggering a redraw with no message changes must keep the existing DOM nodes
  // intact (the keyed renderer must not recreate assistant or attachment nodes).
  const firstReplyEl = replies[0];
  const userWithFilesEl = root.querySelector(".msg-user");
  pushEvent("status", { state: "running", outcome: "" });
  await tick(100);
  check(root.querySelector(".msg-assistant:not(.live)") === firstReplyEl, "assistant message node is preserved across redraws");
  check(root.querySelector(".msg-user") === userWithFilesEl, "user attachment message node is preserved across redraws");
  if (typeof stop === "function") stop();
  console.log("chat.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error("FAIL:", e && e.stack || e); process.exit(1); });
