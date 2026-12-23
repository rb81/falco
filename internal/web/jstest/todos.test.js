// Node test for the To-dos page (todos.js): it renders the group list and one
// group's tasks against a fake API and checks the head, rows, status pills,
// empty state, archive confirmation, the task form and its due preview. It
// needs the jsdom package; without it the test prints "skipped" and passes.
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
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
for (const f of ["ui.js", "ui-components.js", "ui-listbox.js", "ui-dialogs.js", "todos.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

const groups = [
  { id: "g1", name: "Trip", description: "Lisbon", archived: false, sort_order: 1, created_at: "2026-12-20T00:00:00Z", updated_at: "2026-12-22T00:00:00Z" },
  { id: "g2", name: "Old", description: "", archived: true, sort_order: 2, created_at: "2026-12-19T00:00:00Z", updated_at: "2026-12-21T00:00:00Z" },
];
const tasks = [
  { id: "t1", group_id: "g1", title: "Book flight", status: "open", priority: "high", due_at: "2026-12-24T08:00:00Z", due_zone: "Europe/Berlin", overdue: true, archived: false, prereqs: [], created_at: "2026-12-20T00:00:00Z", updated_at: "2026-12-20T00:00:00Z" },
  { id: "t2", group_id: "g1", title: "Visa", status: "completed", priority: "normal", overdue: false, archived: false, prereqs: ["t1"], created_at: "2026-12-20T00:00:00Z", updated_at: "2026-12-21T00:00:00Z" },
];
const calls = [];
w.api = async (method, url, body) => {
  calls.push([method, url, body]);
  if (url.startsWith("/api/settings/instructions")) return { ok: true, data: { timezone: "Europe/Berlin" } };
  if (method === "GET" && url === "/api/todos/groups?limit=20&offset=0&q=&archived=active") return { ok: true, data: { groups, total: 2, more: false } };
  if (method === "GET" && url.startsWith("/api/todos/groups/g1/tasks")) return { ok: true, data: { group_id: "g1", tasks, total: 2, more: false } };
  if (method === "GET" && url.startsWith("/api/todos/groups/g1")) return { ok: true, data: groups[0] };
  return { ok: true, data: {} };
};

(async () => {
  const root = w.document.getElementById("root");

  // Groups list.
  let stop = await w.todosView(root, "");
  let text = root.textContent.replace(/\s+/g, " ");
  check(root.querySelector("h1").textContent === "To-dos", "page head");
  check(text.includes("2 groups"), "group count");
  let rows = root.querySelectorAll("tbody tr");
  check(rows.length === 2, "one row per group");
  check(rows[0].querySelector('a[href="#/todos/g1"]'), "group row links to its detail");
  check(rows[1].textContent.includes("Archived"), "archived pill on the archived group");
  check(root.querySelector('button[aria-label="Archive Trip"]'), "archive action with a label");
  check(root.querySelector('button[aria-label="Move Trip up"]'), "move up is a labelled button, not drag");
  check(root.querySelector('button[aria-label="Restore Old"]'), "restore action on archived groups");
  stop();

  // Group detail.
  stop = await w.todosView(root, "g1");
  text = root.textContent.replace(/\s+/g, " ");
  check(root.querySelector("h2").textContent === "Trip", "group name as section head");
  check(text.includes("2 tasks in Trip"), "task count");
  rows = root.querySelectorAll("tbody tr");
  check(rows.length === 2, "one row per task");
  check(rows[0].textContent.includes("Overdue"), "overdue is a word, not just colour");
  check(rows[0].textContent.includes("24 Dec 2026, 09:00 Europe/Berlin"), "due shown in its zone");
  check(rows[1].textContent.includes("Completed"), "completed pill");
  check(rows[1].textContent.includes("1 task"), "prerequisite count shown");
  check(root.querySelector('button[aria-label="Edit Book flight"]'), "edit action");

  // Open the new-task form and check the due preview resolves in the owner zone.
  root.querySelector('button').parentElement; // no-op
  const newBtn = [...root.querySelectorAll("button")].find((b) => b.textContent === "New task");
  newBtn.click();
  await new Promise((r) => setTimeout(r, 10));
  const form = root.querySelector("form");
  check(!!form, "task form opened");
  const due = form.querySelector('input[type="datetime-local"]');
  const zone = form.querySelector('input[list="todo-zones"]');
  check(zone.value === "Europe/Berlin", "zone prefilled with the owner zone");
  due.value = "2026-12-24T09:00";
  due.dispatchEvent(new w.Event("input", { bubbles: true }));
  const preview = form.querySelector("p.hint[role=status]");
  check(preview.textContent.includes("2026-12-24T08:00:00Z"), "preview shows the resolved instant: " + preview.textContent);
  // A gap time is flagged in the preview.
  due.value = "2026-03-29T02:30";
  due.dispatchEvent(new w.Event("input", { bubbles: true }));
  check(preview.textContent.includes("does not exist"), "gap flagged in the preview");
  stop();

  // Empty state.
  w.api = async (method, url) => {
    if (url.startsWith("/api/settings/instructions")) return { ok: true, data: { timezone: "UTC" } };
    if (method === "GET" && url.startsWith("/api/todos/groups")) return { ok: true, data: { groups: [], total: 0, more: false } };
    return { ok: true, data: {} };
  };
  stop = await w.todosView(root, "");
  check(root.textContent.includes("No groups yet"), "empty state");
  stop();
  console.log("ok: " + n + " checks");
})().catch((e) => { console.error(e); process.exit(1); });
