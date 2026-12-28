// Node test for the Library files section of the workspace settings
// (Workspaces.libraryPanel in workspaces.js): it lists the workspace's files,
// uploads tagged with the workspace (and tells about duplicates), moves a global
// file in, shows tag chips, removes this workspace's tag from a shared file at
// once and from a file's last tag only after a delete-or-global choice, makes a
// file global, deletes one, keeps files when the workspace is deleted, and
// never offers the Full text context mode for media files (images and audio
// have no text, so their links are reference-only; a link saved as Full text
// before that rule shows the problem and a way back to Reference). It needs
// the jsdom package; without it the test prints
// "skipped" and passes.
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
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "library.js", "workspaces.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const tick = () => new Promise((r) => setTimeout(r, 20));

const mine = { id: "m1", name: "brief.pdf", format: "pdf", status: "ready", size: 10, global: false, workspaces: ["w1"], chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z" };
const global = { id: "g1", name: "handbook.txt", format: "text", status: "ready", size: 10, global: true, workspaces: [], chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z" };
let inWs = [mine], inGlobal = [global];
let dup = null;
const contextModes = new Map([["m1", "reference"], ["s1", "reference"]]);
let failNextModeSave = false, failNextModeLoad = false;
let deferPageOne = false, releasePageOne = null, pageOneStarted = () => {};
let deferModes = false, releaseModes = null, modesStarted = () => {};
const calls = [];
const ev = (code) => new vm.Script(code).runInContext(ctx);
ev('Workspaces.list = [{ id: "w1", name: "Work" }, { id: "w2", name: "Home" }]');
const shared = { id: "s1", name: "shared.pdf", format: "pdf", status: "ready", size: 10, global: false, workspaces: ["w1", "w2"], chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z" };
inWs.push(shared);
w.api = async (method, url, body) => {
  calls.push([method, url, body]);
  if (method === "GET") {
    if (url === "/api/workspaces/w1/library-context") {
      if (failNextModeLoad) { failNextModeLoad = false; return { ok: false, data: { error: "Could not read the saved modes." } }; }
      const response = { ok: true, data: { files: inWs.map((f) => ({ id: f.id, name: f.name, format: f.format, status: f.status, mode: contextModes.get(f.id) || "reference" })) } };
      if (deferModes) {
        deferModes = false;
        modesStarted();
        return new Promise((resolve) => { releaseModes = () => resolve(response); });
      }
      return response;
    }
    const list = url.includes("workspace=global") ? inGlobal : inWs;
    const query = new URLSearchParams(url.split("?")[1] || "");
    const offset = Number(query.get("offset") || 0), limit = Number(query.get("limit") || 200);
    const response = { ok: true, data: { files: list.slice(offset, offset + limit), files_matching: list.length, files_total: inWs.length + inGlobal.length, max_file_bytes: 100 } };
    if (deferPageOne && offset === 200) {
      deferPageOne = false;
      pageOneStarted();
      return new Promise((resolve) => { releasePageOne = () => resolve(response); });
    }
    return response;
  }
  if (method === "PUT") {
    if (url.startsWith("/api/workspaces/w1/library-context/")) {
      if (failNextModeSave) { failNextModeSave = false; return { ok: false, status: 500, data: { error: "Could not save the mode." } }; }
      const id = url.split("/").pop();
      contextModes.set(id, body.mode);
      return { ok: true, data: { file_id: id, mode: body.mode } };
    }
    const id = url.split("/").pop();
    if (body.global) { inGlobal = inGlobal.concat(inWs.filter((f) => f.id === id)); inWs = inWs.filter((f) => f.id !== id); }
    else if (body.workspaces) { inGlobal.filter((f) => f.id === id).forEach((f) => { f.global = false; f.workspaces = body.workspaces; }); inWs = inWs.concat(inGlobal.filter((f) => f.id === id)); inGlobal = inGlobal.filter((f) => f.id !== id); }
    else if (body.remove_workspace) {
      const f = inWs.find((x) => x.id === id);
      if (f.workspaces.length === 1 && !body.when_last) return { ok: false, status: 409, data: { error: "choose" } };
      if (f.workspaces.length === 1 && body.when_last === "global") inGlobal = inGlobal.concat(f);
      inWs = inWs.filter((x) => x.id !== id);
      return { ok: true, data: { file: null, deleted: body.when_last === "delete" } };
    }
  }
  if (method === "DELETE") inWs = inWs.filter((f) => f.id !== url.split("/").pop());
  if (method === "POST" && url.startsWith("/api/library?")) return { ok: true, data: dup || { duplicate: false, file: mine } };
  return { ok: true, data: {} };
};
w.confirmDialog = async () => true;

(async () => {
  const el = ev("Workspaces").libraryPanel("w1");
  w.document.getElementById("root").append(el);
  await tick();
  const fileRows = (panel) => [...panel.querySelectorAll(".workspace-files > li")];
  const modeButton = (panel, file) => panel.querySelector('button[role="combobox"][aria-label="Include in chats: ' + file + '"]');
  // rowMenu opens the actions menu of the row holding `name` and returns its items.
  const rowMenu = (name) => {
    const row = fileRows(el).find((r) => r.querySelector(".record-name").textContent === name);
    const btn = row.querySelector('button[aria-haspopup="menu"]');
    if (btn.getAttribute("aria-expanded") !== "true") btn.click();
    return [...row.querySelectorAll('[role="menuitem"]')];
  };
  const menuItem = (name, label) => rowMenu(name).find((b) => b.textContent.trim() === label);
  check(el.querySelector("h3").textContent === "Library files", "section is titled");
  check(calls[0][1] === "/api/library?limit=200&offset=0&workspace=w1", "lists the first page of this workspace: " + calls[0][1]);
  const rows = fileRows(el);
  check(rows.length === 2 && rows[0].textContent.includes("brief.pdf") && rows[0].textContent.includes("Ready"), "file rows with status");
  check(el.matches(".card") && [...el.querySelectorAll(".card-body > .group > legend, .lib-move > .group > legend")]
    .map((legend) => legend.textContent).join("|") === "Files in this workspace|Move a global file here",
    "one Library card contains both bordered groups");
  check(el.textContent.split("brief.pdf").length === 2 && rows[0].contains(modeButton(el, "brief.pdf")),
    "the file name appears once and its mode is in the same row");
  const chipText = (row) => [...row.querySelectorAll(".tag-chip")].map((c) => c.textContent).join("|");
  check(chipText(rows[0]) === "Work" && chipText(rows[1]) === "Work|Home", "tags are shown as chips: " + chipText(rows[1]));
  check(!el.querySelector('button[role="combobox"][aria-label^="Available to"]'), "no workspace picker per row");
  check(el.querySelector('input[type="file"]') && [...el.querySelectorAll("button")].some((b) => b.textContent === "Add files"), "add files control");
  check(modeButton(el, "brief.pdf").textContent.includes("Reference"),
    "saved default mode is a labelled, accessible choice");
  check(el.textContent.includes("untrusted data") && el.textContent.includes("Workers never receive workspace files"),
    "mode explanation describes untrusted text and worker isolation");

  // Changing a mode saves it and announces the new saved state.
  const chooseMode = (file, label) => {
    const btn = modeButton(el, file);
    btn.click();
    const opt = [...el.querySelectorAll('[role="option"]')].find((o) => o.textContent.trim() === label);
    opt.dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
    opt.click();
  };
  chooseMode("brief.pdf", "Full text");
  await tick();
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/workspaces/w1/library-context/m1" && c[2].mode === "full_text"),
    "mode choice is persisted for its workspace link");
  check(modeButton(el, "brief.pdf").textContent.includes("Full text") &&
    w.document.getElementById("toasts-polite").textContent.includes("Saved. New replies use this mode."), "saved mode remains visible and announced");

  // A failed mode save restores the last saved value and shows an inline error.
  failNextModeSave = true;
  chooseMode("brief.pdf", "Reference");
  await tick();
  check(modeButton(el, "brief.pdf").textContent.includes("Full text") &&
    rows[0].querySelector('[role="alert"]').textContent.includes("Could not save the mode.") &&
    !rows[1].querySelector('[role="alert"]').textContent, "failed mode save reverts with an error on the affected file");

  // Upload is tagged with this workspace.
  const input = el.querySelector('input[type="file"]');
  const file = new w.File(["hello"], "new.txt");
  Object.defineProperty(input, "files", { value: [file], configurable: true });
  input.dispatchEvent(new w.Event("change"));
  await tick();
  check(calls.some((c) => c[0] === "POST" && c[1] === "/api/library?name=new.txt&workspace=w1"), "upload is tagged with the workspace");

  // Move a global file in.
  check(el.textContent.includes("Move a global file here"), "global files can be moved in");
  const sel = el.querySelector(".lib-move button[role=combobox]");
  sel.click();
  const opt = [...el.querySelectorAll('.lib-move [role="option"]')].find((o) => o.textContent === "handbook.txt");
  opt.dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
  opt.click();
  [...el.querySelectorAll(".lib-move button")].find((b) => b.textContent === "Move here").click();
  await tick();
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/g1" && JSON.stringify(c[2].workspaces) === '["w1"]'), "move here tags the file with the workspace");
  check(fileRows(el).length === 3, "moved file now listed");

  // Make a file global again.
  menuItem("brief.pdf", "Make global").click();
  await tick();
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/m1" && c[2].global === true), "make global clears the tag");
  check(!el.textContent.includes("brief.pdf"), "file left the list");

  inWs.push({ ...shared, id: "s2", name: "spare.pdf" });
  // A duplicate upload tells where the file is now available.
  const toasts = [];
  w.toast = (t) => toasts.push(t);
  dup = { duplicate: true, tags_changed: true, file: shared };
  Object.defineProperty(input, "files", { value: [file], configurable: true });
  input.dispatchEvent(new w.Event("change"));
  await tick();
  check(toasts.includes("Already in your Library \u2013 added to Work"), "duplicate toast: " + JSON.stringify(toasts));
  dup = null;

  // A duplicate global file stays global instead of claiming a workspace link.
  const linkUpdates = calls.filter((c) => c[0] === "PUT" && c[1].startsWith("/api/library/")).length;
  dup = { duplicate: true, tags_changed: false, file: { ...global, global: true, workspaces: [] } };
  Object.defineProperty(input, "files", { value: [file], configurable: true });
  input.dispatchEvent(new w.Event("change"));
  await tick();
  check(toasts.some((text) => text.includes("remains global; no workspace link or context mode was added")),
    "duplicate global upload truthfully reports that workspace context was not added");
  check(calls.filter((c) => c[0] === "PUT" && c[1].startsWith("/api/library/")).length === linkUpdates,
    "duplicate global upload does not silently change its tags");
  dup = null;

  // Delete a file outright.
  menuItem("spare.pdf", "Delete").click();
  await tick();
  check(calls.some((c) => c[0] === "DELETE" && c[1] === "/api/library/s2"), "delete removes the file");

  // Removing a shared file's tag needs no choice.
  const removeBtn = (name) => menuItem(name, "Remove from workspace");
  removeBtn("shared.pdf").click();
  await tick();
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/s1" && c[2].remove_workspace === "w1" && c[2].when_last === undefined) && !w.document.querySelector("dialog"), "removing one of several tags asks nothing");
  check(!el.textContent.includes("shared.pdf"), "the file left this workspace's list");

  // The last tag needs an explicit choice; cancelling changes nothing.
  const before = calls.length;
  removeBtn("handbook.txt").click();
  await tick();
  let dlg = w.document.querySelector("dialog");
  check(dlg && dlg.textContent.includes("belongs to no other workspace"), "last tag asks for a choice");
  check([...dlg.querySelectorAll("button")].some((b) => b.textContent === "Make it global") && [...dlg.querySelectorAll("button")].some((b) => b.textContent === "Delete the file"), "both choices are offered");
  [...dlg.querySelectorAll("button")].find((b) => b.textContent === "Cancel").click();
  await tick();
  check(calls.length === before || !calls.slice(before).some((c) => c[0] === "PUT"), "cancel sends nothing");
  removeBtn("handbook.txt").click();
  await tick();
  dlg = w.document.querySelector("dialog");
  [...dlg.querySelectorAll("button")].find((b) => b.textContent === "Make it global").click();
  await tick();
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/g1" && c[2].remove_workspace === "w1" && c[2].when_last === "global"), "choice is sent as when_last");

  // Deleting the workspace from its settings page keeps its files and uses
  // one confirmation.
  ev("globalThis.Convs = { load() {} }");
  const base = w.api;
  w.api = async (method, url, body) => {
    if (method === "GET" && url === "/api/workspaces/w1") return { ok: true, data: { id: "w1", name: "Work", instructions: "" } };
    if (method === "DELETE" && url.startsWith("/api/workspaces/")) { calls.push([method, url, body]); return { ok: true, data: {} }; }
    return base(method, url, body);
  };
  let asked = "";
  w.confirmDialog = async (t) => { asked = t; return true; };
  calls.length = 0;
  const wsRoot = w.document.getElementById("root");
  await ev("workspacePage(document.getElementById('root'), 'w1')");
  await tick(); await tick();
  check(wsRoot.querySelector(".page-head h1").textContent === "Work", "the settings page titles the workspace");
  [...wsRoot.querySelectorAll("button")].find((b) => b.textContent === "Delete workspace").click();
  await tick(); await tick();
  check(asked === "Delete this workspace?" && calls.some((c) => c[0] === "DELETE" && c[1] === "/api/workspaces/w1"), "workspace deletion keeps files with a plain confirmation");

  let hideCopy = "", confirmedHide = false;
  w.confirmDialog = async (title, body) => { hideCopy = title + " " + body; return confirmedHide; };
  w.api = async (method, url, body) => { calls.push([method, url, body]); return { ok: true, data: {} }; };
  const backOffice = ev('Workspaces.group({ id: "back-office", name: "Back Office", system: true }, [], null, null)');
  const regular = ev('Workspaces.group({ id: "w1", name: "Work" }, [], null, null)');
  const hide = backOffice.querySelector('button[aria-label="Hide the Back Office workspace"]');
  check(hide?.querySelector("path").getAttribute("d") === ev("ICONS.eyeOff") &&
    regular.querySelector('button[aria-label="Settings for Work"] path').getAttribute("d") === ev("ICONS.gear"),
    "Back Office shows a crossed-out eye for Hide and ordinary workspaces keep their settings gear");
  const hiding = () => calls.some(([method, url, body]) => method === "PUT" && url === "/api/settings/back-office" && body.show === false);
  hide.click();
  await tick();
  check(hideCopy.includes("Settings > Agent") && !hiding(), "the confirmation explains how to restore the workspace before hiding it");
  confirmedHide = true;
  hide.click();
  await tick();
  check(hiding(), "confirming the hide action saves the existing Back Office setting");
  w.api = base;

  // Media files (images and audio) have no text to extract, so Full text is
  // never offered for them: the link is reference-only in the UI, and the
  // server refuses a full-text save for it too.
  inWs = [
    { id: "img1", name: "photo.png", format: "image/png", status: "ready", size: 10, global: false, workspaces: ["w1"], chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z" },
    { id: "txt1", name: "notes.txt", format: "text", status: "ready", size: 10, global: false, workspaces: ["w1"], chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z" },
  ];
  contextModes.clear();
  contextModes.set("img1", "reference");
  contextModes.set("txt1", "reference");
  const mediaPanel = ev("Workspaces").libraryPanel("w1");
  failNextModeLoad = true;
  const unavailablePanel = ev("Workspaces").libraryPanel("w1");
  w.document.getElementById("root").append(mediaPanel);
  w.document.getElementById("root").append(unavailablePanel);
  await tick();
  check(fileRows(unavailablePanel).length === 2 && !modeButton(unavailablePanel, "notes.txt") &&
    unavailablePanel.querySelector('[role="alert"]').textContent.includes("Could not read the saved modes."),
    "failed mode load leaves the file list usable without guessing saved modes");
  unavailablePanel.querySelector('[role="alert"] button').click();
  await tick();
  check(modeButton(unavailablePanel, "notes.txt") && !unavailablePanel.querySelector(".notice.bad"),
    "retry restores the modes in their file rows");
  check(!modeButton(mediaPanel, "photo.png"),
    "a media file is offered no chat-context choice at all");
  check(modeButton(mediaPanel, "notes.txt"),
    "a text file keeps its chat-context choice");
  check(fileRows(mediaPanel)[0].textContent.includes("Reference only"), "the media row shows Reference only");

  // A link saved as Full text before media became reference-only names the
  // problem and offers the way back, never the broken option itself.
  contextModes.set("img1", "full_text");
  const legacyPanel = ev("Workspaces").libraryPanel("w1");
  w.document.getElementById("root").append(legacyPanel);
  await tick();
  check(!modeButton(legacyPanel, "photo.png"),
    "a broken media link still offers no mode choice");
  const fix = [...legacyPanel.querySelectorAll("button")].find((b) => b.textContent === "Use Reference");
  check(fix && fileRows(legacyPanel)[0].textContent.includes("Switch to Reference to resume replies."),
    "a broken media link explains the problem and offers the way back");
  fix.click();
  await tick(); await tick();
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/workspaces/w1/library-context/img1" && c[2].mode === "reference"),
    "the way back saves Reference mode");
  check(![...legacyPanel.querySelectorAll("button")].some((b) => b.textContent === "Use Reference"),
    "the fixed link no longer shows the repair");

  // Every linked file remains manageable beyond the first 200-file page.
  inWs = Array.from({ length: 401 }, (_, i) => ({
    id: "page-" + i, name: "page-" + String(i + 1).padStart(3, "0") + ".txt",
    format: "text", status: "ready", size: 10, global: false, workspaces: ["w1"],
    chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z",
  }));
  contextModes.clear();
  for (const f of inWs) contextModes.set(f.id, "reference");
  const scheduledTicks = [];
  const nativeSetTimeout = w.setTimeout.bind(w);
  w.setTimeout = (callback, delay, ...args) => {
    if (delay === 3000 || delay === 15000) { scheduledTicks.push(callback); return scheduledTicks.length; }
    return nativeSetTimeout(callback, delay, ...args);
  };
  const paged = ev("Workspaces").libraryPanel("w1");
  w.document.getElementById("root").append(paged);
  await tick();
  check(fileRows(paged).length === 200 &&
    paged.querySelector(".pager-status").textContent === "1–200 of 401",
  "first page shows its range and does not hide linked files");
  paged.querySelector('.pager button[aria-label="Next page"]').click();
  await tick();
  check(fileRows(paged).length === 200 &&
    paged.querySelector(".pager-status").textContent === "201–400 of 401" &&
    modeButton(paged, "page-201.txt"),
  "next page exposes linked files and their context modes");

  // A delayed poll for page two must not replace the later page-three view.
  let startPagePoll;
  const pagePollStarted = new Promise((resolve) => { startPagePoll = resolve; });
  pageOneStarted = startPagePoll;
  deferPageOne = true;
  Object.defineProperty(w.document, "hidden", { configurable: true, value: false });
  const pollPageTwo = scheduledTicks.shift()();
  await pagePollStarted;
  paged.querySelector('.pager button[aria-label="Next page"]').click();
  await tick();
  check(fileRows(paged).length === 1 &&
    paged.textContent.includes("page-401.txt") &&
    paged.querySelector(".pager-status").textContent === "401–401 of 401",
  "later page request updates the list first");
  releasePageOne();
  await pollPageTwo;
  await tick();
  check(fileRows(paged).length === 1 &&
    paged.textContent.includes("page-401.txt") &&
    paged.querySelector(".pager-status").textContent === "401–401 of 401",
  "older poll response cannot overwrite the user's later page");

  // A poll that captured old modes before a save cannot repaint them afterward.
  let startModePoll;
  const modePollStarted = new Promise((resolve) => { startModePoll = resolve; });
  modesStarted = startModePoll;
  deferModes = true;
  const pollOldModes = scheduledTicks.shift()();
  await modePollStarted;
  const lastMode = modeButton(paged, "page-401.txt");
  lastMode.click();
  const fullText = [...paged.querySelectorAll('[role="option"]')].find((o) => o.textContent.trim() === "Full text");
  fullText.dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
  fullText.click();
  await tick();
  check(calls.some((c) => c[0] === "PUT" &&
    c[1] === "/api/workspaces/w1/library-context/page-400" && c[2].mode === "full_text"),
  "context mode remains savable for files beyond the first page");
  releaseModes();
  await pollOldModes;
  await tick();
  check(modeButton(paged, "page-401.txt") === lastMode && lastMode.textContent.includes("Full text"),
    "pre-save poll cannot repaint the saved mode or replace its control");

  console.log("workspace-library.test.js: " + n + " checks passed");
  process.exit(0);
})();
