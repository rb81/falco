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
  check(/2\.1 KiB|2 KiB/.test(text) && text.includes("of 1 GiB"), "quota facts sit above the table");
  const filesHead = [...root.querySelectorAll(".section-head")].find((h) => { const t = h.querySelector("h2"); return t && t.textContent.startsWith("Files"); });
  const headHint = filesHead && filesHead.querySelector(".hint");
  check(headHint && /of 1 GiB/.test(headHint.textContent) && /files up to/.test(headHint.textContent), "the quota is the Files head's one quiet hint line");
  check(!root.querySelector(".facts"), "no facts block floats between the head and the table");
  const headCount = filesHead && filesHead.querySelector(".count");
  check(headCount && headCount.textContent === "2 files", "section head carries the count as a neutral badge: " + (headCount && headCount.textContent));
  check(text.includes("2 files"), "file count");
  const rows = root.querySelectorAll("tbody tr");
  check(rows.length === 2, "one row per file");
  check(rows[0].textContent.includes("Indexing") && rows[0].textContent.includes("PDF"), "status and type shown");
  check(rows[0].querySelector('[title*="2 of 4 parts"]'), "partial search preparation is shown");
  check(rows[1].textContent.includes("Failed"), "failed status shown");
  check(rows[0].textContent.includes("Added by agent") && !rows[1].textContent.includes("Added by agent"), "files the agent added are marked");
  check(rows[1].textContent.includes("Password protected"), "failure reason shows under the file name");
  check(![...root.querySelectorAll(".notice")].some((n) => n.textContent.includes("Password protected")), "the failure reason is not repeated in a detached notice");

  // openMenu clicks a row's actions menu open (once) and returns its items.
  const openMenu = (row) => {
    const btn = row.querySelector('button[aria-haspopup="menu"]');
    if (btn.getAttribute("aria-expanded") !== "true") btn.click();
    return [...row.querySelectorAll('[role="menuitem"]')];
  };
  const item = (row, label) => openMenu(row).find((b) => b.textContent.trim() === label);
  check(JSON.stringify(openMenu(rows[0]).map((b) => b.textContent.trim())) === JSON.stringify(["View", "Download", "Change where used…", "Delete"]),
    "a ready PDF row menu lists its actions in plain words");
  check(JSON.stringify(openMenu(rows[1]).map((b) => b.textContent.trim())) === JSON.stringify(["Download", "Change where used…", "Try again", "Delete"]),
    "a failed Office row menu lists its actions in plain words");

  // Document View still opens its native browser preview, not a download.
  const opened = [];
  w.open = (url) => { opened.push(url); };
  const saved = [];
  const anchorClick = w.HTMLAnchorElement.prototype.click;
  w.HTMLAnchorElement.prototype.click = function () { saved.push([this.getAttribute("href"), this.getAttribute("download")]); };
  item(rows[0], "View").click();
  item(rows[0], "Download").click();
  check(opened[0] === "/api/library/f1/content?view=1", "View opens the inline preview: " + opened[0]);
  check(saved.some(([href, name]) => href === "/api/library/f1/content" && name === "report.pdf"), "Download fetches the original file: " + JSON.stringify(saved));
  check(!item(rows[1], "View") && item(rows[1], "Download"), "Office files download without an inline preview");
  check(item(rows[0], "Delete") && !item(rows[0], "Try again"), "a ready file has Delete but no retry");
  check(item(rows[1], "Try again"), "a failed file has Try again");
  const media = new vm.Script(`libTable([
    { id: "audio", name: "Voice note", format: "audio/wav", status: "ready", size: 1024, workspaces: [] },
    { id: "image", name: "Photo", format: "image/png", status: "ready", size: 1024, workspaces: [] },
    { id: "video", name: "Clip", format: "video/mp4", status: "ready", size: 1024, workspaces: [] }
  ], {fixed: true})`).runInContext(ctx);
  root.append(media);
  const mediaRows = media.querySelectorAll("tbody tr");
  const stopped = [];
  w.HTMLMediaElement.prototype.pause = function () { stopped.push(this.tagName); };
  w.HTMLMediaElement.prototype.load = function () {};
  for (const [i, id, label, name, tag] of [
    [0, "audio", "Play", "Voice note", "audio"],
    [1, "image", "View", "Photo", "img"],
    [2, "video", "Play", "Clip", "video"],
  ]) {
    const url = "/api/library/" + id + "/content";
    const row = mediaRows[i];
    check(!item(row, label === "View" ? "Play" : "View"), "only the right preview action appears for " + id);
    item(row, label).click();
    const dialog = w.document.querySelector("dialog[open]");
    const preview = dialog && dialog.querySelector(`${tag}[src="${url}?view=1"]`);
    check(preview && (tag === "img" ? preview.alt === name : preview.controls && preview.autoplay), label + " opens an accessible " + id + " preview in the app");
    check(opened.length === 1 && !saved.some(([href]) => href === url), "opening the media preview does not open a tab or download");
    preview.dispatchEvent(new w.Event("error"));
    check(!dialog.querySelector(".notice").hidden && preview.hidden, "a failed preview shows an inline error");
    check(dialog.querySelector(`a[download][href="${url}"]`), "the dialog has a separate download link");
    dialog.querySelector("button.primary").click();
    await Promise.resolve();
    check(!w.document.querySelector("dialog[open]") && (tag === "img" || stopped.includes(tag.toUpperCase()) && !preview.hasAttribute("src")),
      "closing the dialog stops playback and removes the preview");
    item(row, "Download").click();
    check(saved.some(([href, filename]) => href === url && filename === name) && !w.document.querySelector("dialog[open]"),
      "the Download action saves the original file without opening a preview");
  }
  w.HTMLAnchorElement.prototype.click = anchorClick;
  media.remove();
  check(root.querySelector(".dropzone") && root.querySelector('input[type="file"]'), "drop zone and file picker exist");
  check(root.textContent.includes("or use Add files above"), "the drop zone points at the Add files button");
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

  // "Used in" shows read-only chips; the row menu carries the change action.
  const scope = (row) => [...row.querySelectorAll(".tag-chip")].map((c) => c.textContent).join(", ");
  check(scope(rows[0]) === "Global", "global file shows a Global chip");
  check(scope(rows[1]) === "Work, Deleted workspace", "workspace file lists its workspaces as chips: " + scope(rows[1]));
  check(root.textContent.includes("1 file links to a workspace that no longer exists."), "a gone workspace is noted once");
  check(!root.querySelector("button.scope-btn"), "no cut-off scope button remains");

  // The tag dialog is a multi-select with a Global option, opened from the row menu.
  const toasts = [];
  w.toast = (t) => toasts.push(t);
  item(rows[0], "Change where used…").click();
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

  // Choosing Global sends global:true and clears the boxes. The save reloaded
  // the list, so the rows are queried again.
  const rows2 = root.querySelectorAll("tbody tr");
  item(rows2[1], "Change where used…").click();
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

  // An unknown status falls back to a human word, not the raw value.
  check(w.libStatus({ status: "mine" })[1] === "Unknown", "unknown status shows as Unknown");

  // A failed upload shows one inline notice, not a notice plus a toast.
  const badToasts = [];
  w.toast = (t, kind) => { if (kind === "bad") badToasts.push(t); };
  const goodApi = w.api;
  w.api = async (method, url, body) => (method === "POST"
    ? { ok: false, status: 500, data: { error: "The Library could not store the file." } }
    : goodApi(method, url, body));
  const upInput = root.querySelector('input[type="file"]');
  Object.defineProperty(upInput, "files", { value: [new w.File(["hello"], "note.txt")], configurable: true });
  upInput.dispatchEvent(new w.Event("change"));
  await new Promise((r) => setTimeout(r, 20));
  w.api = goodApi;
  check(root.textContent.includes("note.txt: The Library could not store the file."), "a failed upload shows an inline notice");
  check(badToasts.length === 0, "a failed upload is not also reported as a toast: " + JSON.stringify(badToasts));

  list = [];
  const root2 = w.document.createElement("div");
  w.document.body.append(root2);
  (await w.libraryView(root2))();
  check(root2.querySelector(".empty-state"), "empty state when there are no files");
  console.log("library.test.js: " + n + " checks passed");
})();
