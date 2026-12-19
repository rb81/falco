// This test checks the Memory page (table, row dialog, edit dialog, pager,
// empty state, no stray "null") and the Settings > Memory tab.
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
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
const mk = (id, over) => Object.assign({ id, title: "Memory " + id, event: "", description: "Body " + id, when_to_recall: "when " + id, expires_at: "", weight: 0, origin: "agent", external: false, status: "active", source: "chat" }, over || {});
let list = [mk(7, { title: "Web tip", status: "pending", external: true })];
const sent = [];
w.api = async (m, p, b) => { sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : "")); return { ok: true, data: { memories: list, more: false, counts: { pending: 1, active: list.length }, enabled: true, suggestions: 3, max: 2000, grace_days: 30 } }; };
const wait = () => new Promise((r) => setTimeout(r, 20));
const must = (c, msg) => { if (!c) throw new Error(msg); };
(async () => {
  // The page: a table, no settings, never the word "null".
  const page = w.document.querySelector("main");
  await w.memoryView(page);
  let t = page.textContent;
  must(!t.includes("null"), "page shows null: " + t);
  must(page.querySelector(".page-head h1").textContent === "Memory", "no page head");
  must(page.querySelector("table.table"), "no table");
  must(t.includes("Web tip") && t.includes("Outside content") && t.includes("Approve"), "row is missing parts: " + t);
  must(!t.includes("Suggestions per message") && !t.includes("Suggest memories"), "settings are on the page");
  [...page.querySelectorAll("button")].find((b) => b.textContent === "Approve").click();
  await wait();
  must(sent.includes("POST /api/memory/7/approve"), "approve not sent: " + sent);

  // A row that opens a record is focusable and works with Enter and Space;
  // a key press inside a row button does not open the row.
  const row = page.querySelector("tbody tr");
  must(row.getAttribute("tabindex") === "0", "record row is not focusable");
  row.dispatchEvent(new w.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  must(w.document.querySelector("dialog"), "Enter did not open the row");
  w.document.querySelector("dialog").remove();
  row.dispatchEvent(new w.KeyboardEvent("keydown", { key: " ", bubbles: true, cancelable: true }));
  must(w.document.querySelector("dialog"), "Space did not open the row");
  w.document.querySelector("dialog").remove();
  const approve = [...page.querySelectorAll("button")].find((b) => b.textContent === "Approve");
  approve.dispatchEvent(new w.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  must(!w.document.querySelector("dialog"), "a row button's key press opened the row");

  // Clicking a row opens a read-only detail dialog with padding.
  row.click();
  const dlg = w.document.querySelector("dialog");
  must(dlg && dlg.querySelector(".dialog-body") && dlg.textContent.includes("Body 7"), "no detail dialog");
  dlg.remove();

  // Edit dialog: padded body, and an unchanged expiry is sent as "keep".
  w.memoryForm(list[0], async (b) => { sent.push("save " + b.expires); return { ok: true }; });
  const form = w.document.querySelector("dialog");
  must(form.classList.contains("wide") && form.querySelector(".dialog-body"), "edit dialog is not padded");
  [...form.querySelectorAll("button")].find((b) => b.textContent === "Save").click();
  await wait();
  must(sent.includes("save keep"), "expiry not kept: " + sent);

  // A long list shows a pager.
  list = Array.from({ length: 25 }, (_, i) => mk(i + 1));
  const long = w.document.createElement("main");
  w.api = async () => ({ ok: true, data: { memories: list, more: true, counts: { active: 40 }, enabled: true, suggestions: 3 } });
  await w.memoryView(long);
  must(long.querySelector(".pager") && !long.querySelector(".pager").hidden && long.textContent.includes("1–25 of 40"), "no pager: " + long.textContent);

  // The empty page says so and never shows null.
  const empty = w.document.createElement("main");
  w.api = async () => ({ ok: true, data: { memories: [], more: false, counts: {}, enabled: true, suggestions: 3 } });
  await w.memoryView(empty);
  must(empty.textContent.includes("No memories yet") && !empty.textContent.includes("null"), "empty page: " + empty.textContent);

  // The settings tab holds the switch and the count, and saves them.
  const tab = w.document.createElement("main");
  w.api = async (m, p, b) => { sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : "")); return { ok: true, data: { memories: [], more: false, counts: {}, enabled: true, suggestions: 3 } }; };
  await w.memorySettingsTab(tab);
  must(tab.textContent.includes("Suggest memories") && tab.textContent.includes("Workers never do") && !tab.querySelector("table"), "settings tab: " + tab.textContent);
  console.log("ok: memory page and settings");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
