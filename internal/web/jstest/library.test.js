// Node test for the Library page (library.js): it renders the page against a
// fake API and checks the usage card, the files table with status, type, size
// and actions, the empty state, and that the workspace choice is saved. It needs
// the jsdom package; without it the test prints "skipped" and passes.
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
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><div id="root"></div></body>', { runScripts: "outside-only" });
const w = dom.window;
const ctx = dom.getInternalVMContext();
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); }; // jsdom lacks it
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "library.js", "refs.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

const files = [
  { id: "f1", name: "report.pdf", format: "pdf", status: "ready", size: 2048, global: true, workspaces: [], chunks: 4, embedded: 2, author: "agent", created_at: "2024-01-01T00:00:00Z" },
  { id: "f2", name: "bad.docx", format: "docx", status: "failed", reason: "Password protected", size: 100, global: false, workspaces: ["w1", "gone"], created_at: "2024-01-01T00:00:00Z" },
];
const calls = [];
let list = files;
w.Workspaces = { list: [{ id: "w1", name: "Work" }, { id: "w2", name: "Home" }], nameOf: (id) => ({ w1: "Work", w2: "Home" })[id] || "" };
w.api = async (method, url, body) => {
  calls.push([method, url, body]);
  if (method === "GET") return { ok: true, data: { files: list, files_total: list.length, bytes: 2148, quota: 1 << 30, max_file_bytes: 1 << 20 } };
  return { ok: true, data: {} };
};
(async () => {
  const root = w.document.getElementById("root");
  const stop = await w.libraryView(root);
  stop();
  const text = root.textContent.replace(/\s+/g, " ");
  check(root.querySelector("h1").textContent === "Library", "page head");
  check(text.includes("from any chat") && !text.includes("own workspace"), "file access is described accurately");
  check(/2\.1 KiB|2 KiB/.test(text) && text.includes("of 1 GiB used"), "files heading says used of quota");
  check(text.includes("2 files"), "file count");
  const rows = root.querySelectorAll("tbody tr");
  check(rows.length === 2, "one row per file");
  check(rows[0].textContent.includes("Indexing") && rows[0].textContent.includes("PDF"), "status and type shown");
  check(rows[0].querySelector('[title*="2 of 4 parts"]'), "partial search preparation is shown");
  check(rows[1].textContent.includes("Failed"), "failed status shown");
  check(rows[0].textContent.includes("Added by agent") && !rows[1].textContent.includes("Added by agent"), "files the agent added are marked");
  check(root.textContent.includes("bad.docx: Password protected"), "failure reason shown in a notice");
  check(rows[0].querySelector('button[aria-label="Delete report.pdf"]') && !rows[0].querySelector('button[aria-label^="Try processing"]'), "a ready file has Delete but no retry");
  check(rows[0].querySelector('a[aria-label="View report.pdf"]').getAttribute("href") === "/api/library/f1/content?view=1", "PDF has a view link");
  check(rows[0].querySelector('a[download]').getAttribute("href") === "/api/library/f1/content", "file has a download link");
  check(!rows[1].querySelector('a[aria-label="View bad.docx"]') && rows[1].querySelector('a[download]'), "Office files download without an inline preview");
  check(rows[1].querySelector('button[aria-label="Try processing bad.docx again"]'), "a failed file has a labelled Try again");
  check(!text.includes("Reading") && !text.includes("Change"), "no vague Reading or Change wording");
  check(root.querySelector(".dropzone") && root.querySelector('input[type="file"]'), "drop zone and file picker exist");
  check(root.querySelector('[role="search"]'), "search form exists");

  w.refViewer({ type: "file", title: "report.pdf", media: { kind: "file", name: "report.pdf", url: "/api/library/f1/content", preview_url: "/api/library/f1/content?view=1" } });
  const fileDialog = w.document.querySelector("dialog");
  check(fileDialog.querySelector('a[href="/api/library/f1/content?view=1"]'), "chat file card has a view link");
  check(fileDialog.querySelector('a[download][href="/api/library/f1/content"]'), "chat file card has a download link");
  fileDialog.querySelector("button.primary").click();

  w.refViewer({ type: "file", title: "old.png", media: { kind: "image", name: "old.png", preview_url: "/api/attachments/a" } });
  const oldDialog = w.document.querySelector("dialog");
  check(oldDialog.querySelector('img[src="/api/attachments/a"]'), "historical image preview is shown");
  check(oldDialog.querySelector('a[href="/api/attachments/a?download=1"]').textContent.includes("processed image"), "historical download is labelled as processed");
  oldDialog.querySelector("button.primary").click();

  // "Used in" is one button whose text is the value.
  const scope = (row) => row.querySelector(".scope-text").textContent;
  check(scope(rows[0]) === "Global", "global file shows Global");
  check(scope(rows[1]) === "Work, Deleted workspace", "workspace file lists its workspaces: " + scope(rows[1]));
  check(root.textContent.includes("bad.docx: one of its workspaces no longer exists."), "a gone workspace is noted");

  // The tag dialog is a multi-select with a Global option.
  const toasts = [];
  w.toast = (t) => toasts.push(t);
  rows[0].querySelector('button.scope-btn').click();
  await new Promise((r) => setTimeout(r, 20));
  const dlg = w.document.querySelector("dialog");
  const boxes = [...dlg.querySelectorAll('input[type="checkbox"]')];
  check(boxes.length === 3 && boxes[0].checked && boxes[1].disabled && boxes[2].disabled, "global is chosen and the workspace boxes are disabled");
  check(dlg.querySelector("fieldset legend"), "the choices are a labelled group");
  boxes[0].checked = false; boxes[0].dispatchEvent(new w.Event("change"));
  const saveBtn = dlg.querySelector('button[type="submit"]');
  check(saveBtn.disabled && !boxes[1].disabled, "with nothing chosen, Save is off and workspaces can be picked");
  boxes[1].checked = true; boxes[1].dispatchEvent(new w.Event("change"));
  boxes[2].checked = true; boxes[2].dispatchEvent(new w.Event("change"));
  check(!saveBtn.disabled, "Save is on once a workspace is picked");
  dlg.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await new Promise((r) => setTimeout(r, 20));
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/f1" && JSON.stringify(c[2]) === '{"workspaces":["w1","w2"]}'), "saving sends the workspace list: " + JSON.stringify(calls.filter((c) => c[0] === "PUT")));
  check(!w.document.querySelector("dialog") && toasts.some((t) => t.includes("linked to Work, Home")), "dialog closes and a toast names the links");

  // Choosing Global sends global:true and clears the boxes.
  rows[1].querySelector('button.scope-btn').click();
  await new Promise((r) => setTimeout(r, 20));
  const dlg2 = w.document.querySelector("dialog");
  const b2 = [...dlg2.querySelectorAll('input[type="checkbox"]')];
  check(!b2[0].checked && b2[1].checked, "existing tags are pre-checked");
  b2[0].checked = true; b2[0].dispatchEvent(new w.Event("change"));
  check(!b2[1].checked && b2[1].disabled, "choosing Global clears the workspace boxes");
  dlg2.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await new Promise((r) => setTimeout(r, 20));
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/f2" && c[2].global === true), "global is sent as global:true");

  // The duplicate-upload toast says where the file is now available.
  toasts.length = 0;
  w.libUploaded({ name: "a.pdf" }, { duplicate: true, tags_changed: true, file: { global: false } }, "w1");
  w.libUploaded({ name: "a.pdf" }, { duplicate: true, tags_changed: true, file: { global: true } }, "");
  w.libUploaded({ name: "a.pdf" }, { duplicate: true, tags_changed: false, file: { global: true } }, "w1");
  w.libUploaded({ name: "a.pdf" }, { duplicate: false, tags_changed: false, file: {} }, "w1");
  check(toasts[0] === "Already in your Library \u2013 added to Work", "duplicate toast names the workspace: " + toasts[0]);
  check(toasts[1] === "Already in your Library \u2013 now global", "duplicate toast for global: " + toasts[1]);
  check(toasts[2] === "a.pdf is already in the Library and remains global; no workspace link or context mode was added.",
    "unchanged global duplicate reports that it was not linked");
  check(toasts[3].startsWith("Added a.pdf"), "new file toast");

  list = [];
  const root2 = w.document.createElement("div");
  w.document.body.append(root2);
  (await w.libraryView(root2))();
  check(root2.querySelector(".empty-state"), "empty state when there are no files");
  console.log("library.test.js: " + n + " checks passed");
})();
