// This test checks the Memory tab shows pending approval, provenance and the
// delete warning, and sends the approve request.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><main></main><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-memory.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const mem = { id: 7, title: "Web tip", event: "", description: "Seen on a page", when_to_recall: "later", expires_at: "", weight: 0, origin: "agent", external: true, status: "pending", source: "chat" };
const sent = [];
w.api = async (m, p) => { sent.push(m + " " + p); return { ok: true, data: { memories: [mem], more: false, counts: { pending: 1 }, enabled: true, suggestions: 3, max: 2000, grace_days: 30 } }; };
(async () => {
  const box = w.document.querySelector("main");
  await w.memoryTab(box);
  const t = box.textContent;
  if (!t.includes("From outside content") || !t.includes("Approve") || !t.includes("Pending (1)") || !t.includes("Workers never do")) throw new Error("page is missing parts: " + t);
  [...box.querySelectorAll("button")].find((b) => b.textContent === "Approve").click();
  await new Promise((r) => setTimeout(r, 20));
  if (!sent.includes("POST /api/memory/7/approve")) throw new Error("approve not sent: " + sent);
  w.pageHead = (title, lede) => w.h("div", {}, w.h("h1", {}, title), w.h("p", {}, lede));
  const root = w.document.createElement("main");
  await w.memoryView(root);
  if (!root.querySelector(".page h1") || !root.textContent.includes("Memory") || !root.textContent.includes("Web tip")) throw new Error("memory page not drawn: " + root.textContent);
  console.log("ok: memory tab");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
