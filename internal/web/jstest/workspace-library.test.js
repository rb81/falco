// Node test for the Library files section of the workspace settings
// (Workspaces.libraryPanel in workspaces.js): it lists the workspace's files,
// uploads tagged with the workspace (and tells about duplicates), moves a global
// file in, shows tag chips, removes this workspace's tag from a shared file at
// once and from a file's last tag only after a delete-or-global choice, makes a
// file global, deletes one, and asks about orphaned files when the workspace is deleted. It needs the jsdom package; without it the test prints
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
const calls = [];
const ev = (code) => new vm.Script(code).runInContext(ctx);
ev('Workspaces.list = [{ id: "w1", name: "Work" }, { id: "w2", name: "Home" }]');
const shared = { id: "s1", name: "shared.pdf", format: "pdf", status: "ready", size: 10, global: false, workspaces: ["w1", "w2"], chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z" };
inWs.push(shared);
w.api = async (method, url, body) => {
  calls.push([method, url, body]);
  if (method === "GET") {
    const list = url.includes("workspace=global") ? inGlobal : inWs;
    return { ok: true, data: { files: list, files_matching: list.length, files_total: 2, max_file_bytes: 100 } };
  }
  if (method === "PUT") {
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
  check(el.querySelector("h3").textContent === "Library files", "section is titled");
  check(calls[0][1] === "/api/library?limit=200&workspace=w1", "lists only this workspace: " + calls[0][1]);
  const rows = el.querySelectorAll("tbody tr");
  check(rows.length === 2 && rows[0].textContent.includes("brief.pdf") && rows[0].textContent.includes("Ready"), "file rows with status");
  const chipText = (row) => [...row.querySelectorAll(".tag-chip")].map((c) => c.textContent).join("|");
  check(chipText(rows[0]) === "Work" && chipText(rows[1]) === "Work|Home", "tags are shown as chips: " + chipText(rows[1]));
  check(!el.querySelector('button[role="combobox"][aria-label^="Available to"]'), "no workspace picker per row");
  check(el.querySelector('input[type="file"]') && [...el.querySelectorAll("button")].some((b) => b.textContent === "Add files"), "add files control");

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
  check(el.querySelectorAll("tbody tr").length === 3, "moved file now listed");

  // Make a file global again.
  [...el.querySelectorAll("button")].find((b) => b.getAttribute("aria-label") === "Make brief.pdf global").click();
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

  // Delete a file outright.
  el.querySelector('button[aria-label="Delete spare.pdf"]').click();
  await tick();
  check(calls.some((c) => c[0] === "DELETE" && c[1] === "/api/library/s2"), "delete removes the file");

  // Removing a shared file's tag needs no choice.
  const removeBtn = (name) => [...el.querySelectorAll("button")].find((b) => b.getAttribute("aria-label") === "Remove " + name + " from this workspace");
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

  // Deleting the workspace: only files that belong to it alone need a choice.
  ev("globalThis.Convs = { load() {} }");
  let orphans = 2;
  const base = w.api;
  w.api = async (method, url, body) => {
    if (method === "GET" && url === "/api/workspaces/w1") return { ok: true, data: { id: "w1", name: "Work", instructions: "", library_files: orphans } };
    if (method === "DELETE" && url.startsWith("/api/workspaces/")) { calls.push([method, url, body]); return { ok: true, data: {} }; }
    return base(method, url, body);
  };
  const openDelete = async () => {
    ev('Workspaces.settings("w1")');
    await tick(); await tick();
    [...w.document.querySelectorAll("dialog button")].find((b) => b.textContent === "Delete workspace").click();
    await tick(); await tick();
  };
  await openDelete();
  let dlgs = [...w.document.querySelectorAll("dialog")];
  let ask = dlgs[dlgs.length - 1];
  check(ask.textContent.includes("2 Library files belong only to this workspace") && ask.textContent.includes("shared with other workspaces just leave"), "delete asks about the orphaned files: " + ask.textContent);
  [...ask.querySelectorAll("button")].find((b) => b.textContent === "Keep files as global").click();
  await tick(); await tick();
  check(calls.some((c) => c[0] === "DELETE" && c[1] === "/api/workspaces/w1?library=promote"), "promote choice is sent");
  [...w.document.querySelectorAll("dialog")].forEach((d) => d.remove());
  orphans = 0;
  let asked = "";
  w.confirmDialog = async (t) => { asked = t; return true; };
  calls.length = 0;
  await openDelete();
  check(asked === "Delete this workspace?" && calls.some((c) => c[0] === "DELETE" && c[1] === "/api/workspaces/w1"), "no orphaned files: plain confirm, no library choice");

  console.log("workspace-library.test.js: " + n + " checks passed");
  process.exit(0);
})();
