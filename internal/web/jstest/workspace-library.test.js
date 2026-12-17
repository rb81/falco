// Node test for the Library files section of the workspace settings
// (Workspaces.libraryPanel in workspaces.js): it lists the workspace's files,
// uploads tagged with the workspace, moves a global file in, makes a file global
// and removes one. It needs the jsdom package; without it the test prints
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
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "library.js", "workspaces.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const tick = () => new Promise((r) => setTimeout(r, 20));

const mine = { id: "m1", name: "brief.pdf", format: "pdf", status: "ready", size: 10, workspace_id: "w1", chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z" };
const global = { id: "g1", name: "handbook.txt", format: "text", status: "ready", size: 10, workspace_id: "", chunks: 0, embedded: 0, created_at: "2024-01-01T00:00:00Z" };
let inWs = [mine], inGlobal = [global];
const calls = [];
const ev = (code) => new vm.Script(code).runInContext(ctx);
ev('Workspaces.list = [{ id: "w1", name: "Work" }]');
w.api = async (method, url, body) => {
  calls.push([method, url, body]);
  if (method === "GET") {
    const list = url.includes("workspace=global") ? inGlobal : inWs;
    return { ok: true, data: { files: list, files_matching: list.length, files_total: 2, max_file_bytes: 100 } };
  }
  if (method === "PUT") {
    const id = url.split("/").pop();
    if (body.workspace_id === "") { inGlobal = inGlobal.concat(inWs.filter((f) => f.id === id)); inWs = inWs.filter((f) => f.id !== id); }
    else { inWs = inWs.concat(inGlobal.filter((f) => f.id === id)); inGlobal = inGlobal.filter((f) => f.id !== id); }
  }
  if (method === "POST" && url.startsWith("/api/library?")) return { ok: true, data: { duplicate: false, file: mine } };
  return { ok: true, data: {} };
};
w.confirmDialog = async () => true;

(async () => {
  let count = -1;
  const el = ev("Workspaces").libraryPanel("w1", (c) => { count = c; });
  w.document.getElementById("root").append(el);
  await tick();
  check(el.querySelector("h3").textContent === "Library files", "section is titled");
  check(calls[0][1] === "/api/library?limit=200&workspace=w1", "lists only this workspace: " + calls[0][1]);
  check(count === 1, "reports the file count");
  const rows = el.querySelectorAll("tbody tr");
  check(rows.length === 1 && rows[0].textContent.includes("brief.pdf") && rows[0].textContent.includes("Ready"), "file row with status");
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
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/g1" && c[2].workspace_id === "w1"), "move here tags the file with the workspace");
  check(el.querySelectorAll("tbody tr").length === 2 && count === 2, "moved file now listed");

  // Make a file global again.
  [...el.querySelectorAll("button")].find((b) => b.getAttribute("aria-label") === "Make brief.pdf global").click();
  await tick();
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/m1" && c[2].workspace_id === ""), "make global clears the tag");
  check(!el.textContent.includes("brief.pdf") || el.querySelectorAll("tbody tr").length === 1, "file left the list");

  // Remove a file.
  el.querySelector('button[aria-label^="Delete "]').click();
  await tick();
  check(calls.some((c) => c[0] === "DELETE"), "remove deletes the file");
  console.log("workspace-library.test.js: " + n + " checks passed");
  process.exit(0);
})();
