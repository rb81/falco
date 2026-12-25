// Node test for the Review page's Decided section: the immutable receipts of
// past approval decisions render below the waiting list with human words for
// the kind, the decision and who asked. It needs the jsdom package; without
// it the test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><main></main><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "pages.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const wait = () => new Promise((r) => setTimeout(r, 20));
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

const receipts = [
  { id: 2, kind: "contact", source: "contact_changes:2", summary: "Change Ann to Anne", requested_by: "agent", decision: "approved", decided_at: new Date(Date.now() - 60000).toISOString(), note: "" },
  { id: 1, kind: "library", source: "library_delete_requests:1", summary: "Delete \"old.txt\" from the Library", requested_by: "agent", decision: "rejected", decided_at: new Date(Date.now() - 120000).toISOString(), note: "the file was already gone" },
];

w.api = async (method, url) => {
  if (url.startsWith("/api/channel-messages")) return { ok: true, data: { messages: [] } };
  if (url.startsWith("/api/contact-changes")) return { ok: true, data: { changes: [] } };
  if (url.startsWith("/api/library-deletions")) return { ok: true, data: { requests: [] } };
  if (url.startsWith("/api/calendar-invites")) return { ok: true, data: { invites: [] } };
  if (url.startsWith("/api/memory")) return { ok: true, data: { memories: [] } };
  if (url === "/api/models") return { ok: true, data: { roles: {} } };
  if (url.startsWith("/api/approval-receipts")) return { ok: true, data: { receipts, total: receipts.length, more: false } };
  return { ok: false, status: 404, data: { error: "not mocked: " + url } };
};

(async () => {
  const main = w.document.querySelector("main");
  const stop = w.coreSections(main, ["review"]);
  await wait();
  const text = main.textContent.replace(/\s+/g, " ");

  // Nothing waiting: the empty state shows, and the Decided section still
  // lists the past decisions below it.
  check(text.includes("Nothing is waiting for you"), "no empty waiting state: " + text);
  check(text.includes("Decided"), "no Decided section: " + text);
  check(text.includes("Past approval decisions"), "no Decided lede: " + text);
  const heads = [...main.querySelectorAll("thead th")].map((th) => th.textContent.trim());
  check(heads.join("|") === "Type|Summary|Decision|When", "unexpected Decided columns: " + heads);
  const rows = [...main.querySelectorAll("tbody tr")];
  check(rows.length === 2, "one row per receipt: " + rows.length);
  // Newest first: the contact approval, then the library rejection.
  check(rows[0].textContent.includes("Contact") && rows[0].textContent.includes("Change Ann to Anne") &&
    rows[0].textContent.includes("Approved") && rows[0].textContent.includes("Asked by the agent"),
    "first receipt row: " + rows[0].textContent);
  check(rows[1].textContent.includes("Library") && rows[1].textContent.includes("Rejected") &&
    rows[1].textContent.includes("the file was already gone"),
    "second receipt row carries its note: " + rows[1].textContent);
  check(!text.includes("null"), "the page renders no null text: " + text);
  if (typeof stop === "function") stop();

  // A failed receipts fetch leaves the waiting list alone and shows no
  // Decided section rather than a broken one.
  w.api = async (method, url) => {
    if (url.startsWith("/api/approval-receipts")) return { ok: false, status: 500, data: { error: "receipts down" } };
    if (url.startsWith("/api/channel-messages")) return { ok: true, data: { messages: [] } };
    if (url.startsWith("/api/contact-changes")) return { ok: true, data: { changes: [] } };
    if (url.startsWith("/api/library-deletions")) return { ok: true, data: { requests: [] } };
    if (url.startsWith("/api/calendar-invites")) return { ok: true, data: { invites: [] } };
    if (url.startsWith("/api/memory")) return { ok: true, data: { memories: [] } };
    if (url === "/api/models") return { ok: true, data: { roles: {} } };
    return { ok: false, status: 404, data: { error: "not mocked: " + url } };
  };
  const main2 = w.document.createElement("main");
  w.document.body.append(main2);
  const stop2 = w.coreSections(main2, ["review"]);
  await wait();
  check(main2.textContent.includes("Nothing is waiting for you"), "a failed receipts fetch blanked the waiting list");
  check(!main2.textContent.includes("Decided"), "a failed receipts fetch showed a Decided section");
  if (typeof stop2 === "function") stop2();

  console.log("review-receipts.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
