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
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "library.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

const files = [
  { id: "f1", name: "report.pdf", format: "pdf", status: "ready", size: 2048, workspace_id: "", chunks: 4, embedded: 2, created_at: "2024-01-01T00:00:00Z" },
  { id: "f2", name: "bad.docx", format: "docx", status: "failed", reason: "Password protected", size: 100, workspace_id: "w1", created_at: "2024-01-01T00:00:00Z" },
];
const calls = [];
let list = files;
w.Workspaces = { list: [{ id: "w1", name: "Work" }], nameOf: (id) => (id === "w1" ? "Work" : "") };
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
  check(/2\.1 KiB|2 KiB/.test(text) && text.includes("of 1 GiB used"), "usage card says used of quota");
  check(text.includes("2 files"), "file count");
  const rows = root.querySelectorAll("tbody tr");
  check(rows.length === 2, "one row per file");
  check(rows[0].textContent.includes("Ready") && rows[0].textContent.includes("PDF"), "status and type shown");
  check(rows[0].querySelector('[title^="Preparing search"]'), "partial search preparation is shown");
  check(rows[1].textContent.includes("Failed"), "failed status shown");
  check(root.textContent.includes("bad.docx: Password protected"), "failure reason shown in a notice");
  check(rows[0].querySelector('button[aria-label="Delete report.pdf"]') && rows[0].querySelector('button[aria-label="Read report.pdf again"]'), "row actions are labelled");
  check(root.querySelector(".dropzone") && root.querySelector('input[type="file"]'), "drop zone and file picker exist");
  check(root.querySelector('[role="search"]'), "search form exists");

  // The workspace choice is saved with the existing endpoint.
  const sel = rows[0].querySelector('button[role="combobox"]');
  sel.click();
  const opt = [...root.querySelectorAll('[role="option"]')].find((o) => o.textContent === "Work");
  opt.dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
  opt.click();
  await new Promise((r) => setTimeout(r, 20));
  check(calls.some((c) => c[0] === "PUT" && c[1] === "/api/library/f1" && c[2].workspace_id === "w1"), "moving a file calls the tag endpoint: " + JSON.stringify(calls.filter((c) => c[0] === "PUT")));

  list = [];
  const root2 = w.document.createElement("div");
  w.document.body.append(root2);
  (await w.libraryView(root2))();
  check(root2.querySelector(".empty-state"), "empty state when there are no files");
  console.log("library.test.js: " + n + " checks passed");
})();
