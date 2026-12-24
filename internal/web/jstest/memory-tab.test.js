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
let versionHandler = async () => ({ ok: true, data: { versions: [] } });
const versionRequests = [];
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (p.endsWith("/versions")) { versionRequests.push(p); return versionHandler(); }
  return { ok: true, data: { memories: list, more: false, counts: { pending: 1, active: list.length }, enabled: true, suggestions: 3, max: 2000, grace_days: 30 } };
};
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
  must(t.includes("1 memory is waiting for your approval"), "pending notice missing above the table: " + t);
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

  // Clicking a row opens a read-only detail dialog with padding and a lazy,
  // accessible versions view. The pending memory's old text is rendered as text.
  row.click();
  const dlg = w.document.querySelector("dialog");
  must(dlg && dlg.querySelector(".dialog-body") && dlg.textContent.includes("Body 7"), "no detail dialog");
  const versionsButton = dlg.querySelector("button[aria-controls]");
  const versionsPanel = dlg.querySelector("#" + versionsButton.getAttribute("aria-controls"));
  const oldText = '<img src=x onerror="unsafe">' + "old\\".repeat(300);
  let finishVersionRequest;
  versionHandler = () => new Promise((resolve) => { finishVersionRequest = resolve; });
  versionsButton.click();
  must(versionsButton.getAttribute("aria-expanded") === "true" && versionsPanel.getAttribute("aria-busy") === "true" &&
    versionsPanel.textContent.includes("Loading older versions"), "loading state or expanded state missing");
  finishVersionRequest({ ok: true, data: { versions: [{ title: "Old title", event: "Old event", description: oldText,
    when_to_recall: "Old timing", changed_at: "2026-12-19T12:00:00Z" }] } });
  await wait();
  must(versionsPanel.textContent.includes("Current version") && versionsPanel.textContent.includes("Older version 1") &&
    versionsPanel.textContent.includes(oldText) && versionsPanel.textContent.includes("Changed") &&
    !versionsPanel.textContent.includes("2026-12-19T12:00:00Z"),
  "current and older pending versions are missing, or the raw timestamp is still shown: " + versionsPanel.textContent.slice(0, 500));
  must(!versionsPanel.querySelector("img") && versionRequests.includes("/api/memory/7/versions"),
    "version text was parsed as markup or the endpoint was not used");
  versionsButton.click();
  must(versionsPanel.hidden && versionsButton.getAttribute("aria-expanded") === "false", "versions view did not collapse");
  versionsButton.click();
  await wait();
  must(versionRequests.length === 1, "loaded versions were fetched again unnecessarily");
  dlg.remove();

  // Active memories with no prior edits show an explicit empty state.
  list = [mk(8, { status: "active" })];
  const activePage = w.document.createElement("main");
  versionHandler = async () => ({ ok: true, data: { versions: [] } });
  await w.memoryView(activePage);
  activePage.querySelector("tbody tr").click();
  const activeDialog = w.document.querySelector("dialog");
  activeDialog.querySelector("button[aria-controls]").click();
  await wait();
  const activePanel = activeDialog.querySelector("[aria-label='Older versions of Memory 8']");
  must(activePanel.textContent.includes("Current version") && activePanel.textContent.includes("No older versions"),
    "active empty state or current version is missing");
  activeDialog.remove();

  // Archived memories keep their history visible and expose failures with retry.
  list = [mk(9, { status: "archived" })];
  const archivedPage = w.document.createElement("main");
  let failVersionOnce = true;
  versionHandler = async () => {
    if (failVersionOnce) { failVersionOnce = false; return { ok: false, status: 503, data: { error: "History unavailable." } }; }
    return { ok: true, data: { versions: [{ title: "Archived wording", description: "Earlier archived text",
      event: "", when_to_recall: "", changed_at: "2026-12-18T12:00:00Z" }] } };
  };
  await w.memoryView(archivedPage);
  archivedPage.querySelector("tbody tr").click();
  const archivedDialog = w.document.querySelector("dialog");
  archivedDialog.querySelector("button[aria-controls]").click();
  await wait();
  const archivedPanel = archivedDialog.querySelector("[aria-label='Older versions of Memory 9']");
  must(archivedPanel.querySelector('[role="alert"]').textContent === "History unavailable.", "version error was not shown inline");
  archivedPanel.querySelector("button").click();
  await wait();
  must(archivedPanel.textContent.includes("Archived wording") && versionRequests.includes("/api/memory/9/versions"),
    "archived version retry failed");
  archivedDialog.remove();

  // Cancel resolves memoryForm to null rather than a MouseEvent.
  const cancelled = w.memoryForm(list[0], async () => ({ ok: true }));
  const cancelDlg = w.document.querySelector("dialog");
  [...cancelDlg.querySelectorAll("button")].find((b) => b.textContent === "Cancel").click();
  must((await cancelled) === null, "Cancel did not resolve to null");

  // Stacked dialogs get unique heading IDs for aria-labelledby.
  const d1 = w.openDialog("First", (done) => w.button("Close", () => done(null)));
  const d2 = w.openDialog("Second", (done) => w.button("Close", () => done(null)));
  const dlgs = [...w.document.querySelectorAll("dialog")];
  const id1 = dlgs[0].getAttribute("aria-labelledby"), id2 = dlgs[1].getAttribute("aria-labelledby");
  must(id1 && id2 && id1 !== id2, "stacked dialogs share aria-labelledby id");
  dlgs.forEach((d) => d.querySelector("button").click());
  await d1; await d2;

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

  // A pending count of zero shows no notice above the table and never the
  // text "null" (native replaceChildren used to stringify the null child).
  list = [mk(30, { status: "active" })];
  const zeroPending = w.document.createElement("main");
  w.api = async () => ({ ok: true, data: { memories: list, more: false, counts: { pending: 0, active: 1 }, enabled: true, suggestions: 3 } });
  await w.memoryView(zeroPending);
  must(zeroPending.querySelector("table.table"), "pending=0 page lost its table");
  must(!zeroPending.textContent.includes("null"), "pending=0 renders the text null: " + zeroPending.textContent);
  must(!zeroPending.textContent.includes("waiting for your approval"), "pending=0 still shows the waiting notice");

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
