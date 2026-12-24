// Node test for the To-dos page (todos.js): it renders the group list and one
// group's tasks against a fake API and checks the head, rows, status pills,
// the one "more" menu per row, the prereq readout on the sub line, the refresh
// policy, the empty state, the archive confirmation, the dialog forms with the
// due preview, and the bulk selection bar. It needs the jsdom package; without
// it the test prints "skipped" and passes.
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
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); this.remove(); };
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
  { id: "t1", group_id: "g1", title: "Book flight", status: "open", priority: "high", recurrence: "daily", due_at: "2026-12-24T08:00:00Z", due_zone: "Europe/Berlin", overdue: true, archived: false, prereqs: [], prereqs_done: 0, created_at: "2026-12-20T00:00:00Z", updated_at: "2026-12-20T00:00:00Z" },
  { id: "t2", group_id: "g1", title: "Visa", status: "completed", priority: "normal", overdue: false, archived: false, prereqs: ["t1"], prereqs_done: 0, created_at: "2026-12-20T00:00:00Z", updated_at: "2026-12-21T00:00:00Z" },
];
const calls = [];
w.api = async (method, url, body) => {
  calls.push([method, url, body]);
  if (url.startsWith("/api/instructions")) return { ok: true, data: { timezone: "Europe/Berlin" } };
  if (method === "GET" && url === "/api/todos/groups?limit=20&offset=0&q=&archived=active") return { ok: true, data: { groups, total: 2, more: false } };
  if (method === "GET" && url === "/api/todos/groups?limit=50&archived=active") return { ok: true, data: { groups: [groups[0]], total: 1, more: false } };
  if (method === "GET" && url.startsWith("/api/todos/groups/g1/tasks")) return { ok: true, data: { group_id: "g1", tasks, total: 2, more: false } };
  if (method === "GET" && url === "/api/todos/groups/g1") return { ok: true, data: groups[0] };
  if (method === "GET" && url === "/api/todos/groups/g2") return { ok: true, data: groups[1] };
  if (method === "GET" && url.startsWith("/api/todos/groups/g2/tasks")) return { ok: true, data: { group_id: "g2", tasks: [], total: 0, more: false } };
  return { ok: true, data: { done: (body && body.ids ? body.ids.length : 0), failed: [] } };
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
  check(root.querySelector('button[aria-label="Archive Trip"]'), "archive action is a labelled icon button");
  check(root.querySelector('button[aria-label="Move Trip up"]'), "move up is a labelled icon button, not drag");
  check(root.querySelector('button[aria-label="Restore Old"]'), "restore action on archived groups");
  check(root.querySelector('button[aria-label="Edit Trip"]'), "edit action");
  stop();

  // New group opens a dialog form (not an inline block above the list).
  stop = await w.todosView(root, "");
  const newGroupBtn = [...root.querySelectorAll("button")].find((b) => b.textContent === "New group");
  newGroupBtn.click();
  await new Promise((r) => setTimeout(r, 10));
  let dlg = w.document.querySelector("dialog");
  check(!!dlg && !!dlg.querySelector("form"), "group form opens in a dialog");
  check(dlg.querySelector('input[type="text"]').value === "", "empty name on create");
  dlg.querySelector("dialog .btn.ghost, dialog button").click(); // close
  await new Promise((r) => setTimeout(r, 10));
  stop();

  // Group detail.
  stop = await w.todosView(root, "g1");
  text = root.textContent.replace(/\s+/g, " ");
  check(root.querySelector("h1").textContent === "Trip", "group name as the page title");
  check(root.querySelector("a.back[href='#/todos']"), "back link above the head");
  check(root.querySelector(".page-head .lede").textContent === "Lisbon", "one-line lede from the group description");
  check(root.querySelector("h2").textContent === "Tasks", "task section head");
  check(!root.textContent.includes("null"), "active group head renders the text null");
  check(!text.includes("This group is archived"), "active group shows the archived notice");
  check(text.includes("2 tasks in Trip"), "task count");
  rows = root.querySelectorAll("tbody tr");
  check(rows.length === 2, "one row per task");
  check(rows[0].textContent.includes("Overdue"), "overdue is a word, not just colour");
  check(rows[0].textContent.includes("Open"), "overdue keeps the real status word");
  check(rows[0].textContent.includes("24 Dec 2026, 09:00"), "due shown as a human time");
  check(!rows[0].textContent.includes("Europe/Berlin"), "due cell drops the zone suffix");
  check(rows[0].textContent.includes("High"), "priority shown as a word");
  check(rows[0].textContent.includes("Repeats Daily"), "recurrence shown as a word");
  check(rows[1].textContent.includes("Completed"), "completed pill");
  check(rows[1].textContent.includes("Normal"), "normal priority shown as a word");
  check(rows[1].textContent.includes("0 of 1 done"), "prereq readout rides the sub line");
  check(rows[1].textContent.includes("Unmet"), "completed with unmet prereqs is not silent");
  check(!root.textContent.includes("Out of order") && !root.textContent.includes("Depends on"), "jargon labels are gone");
  check(rows[0].querySelector('input[type="checkbox"]'), "row has a selection checkbox");
  check(root.querySelector('thead input[type="checkbox"]'), "header has a select-all checkbox");
  // Row actions collapsed into one "more" menu per row.
  const moreBtn = root.querySelector('button[aria-label="Actions for Book flight"]');
  check(!!moreBtn && moreBtn.getAttribute("aria-haspopup") === "menu", "row actions collapsed into one more menu");
  moreBtn.click();
  await new Promise((r) => setTimeout(r, 10));
  const menu = rows[0].querySelector('[role="menu"]');
  check(!!menu && ["Move up", "Move down", "Edit", "Archive"].every((label) => menu.textContent.includes(label)), "the menu holds the row actions");
  moreBtn.click(); // close the menu again
  await new Promise((r) => setTimeout(r, 10));

  // Tick one row: the bulk bar appears with a count.
  rows[0].querySelector('input[type="checkbox"]').click();
  await new Promise((r) => setTimeout(r, 10));
  check(!root.textContent.includes("1 task selected") === false, "bulk bar shows the count");
  const selPanel = root.querySelector('[aria-label="Actions on the selected tasks"]');
  check(!!selPanel.querySelector(".bulk-top .bulk-count"), "the count sits in the panel header row");
  check(!![...selPanel.querySelectorAll(".bulk-top button")].find((b) => b.textContent === "Clear"), "Clear is a button in the header row");
  check(![...selPanel.querySelectorAll("button")].find((b) => b.textContent === "Restore"), "no Restore action for active tasks");
  const bulkCall = () => calls.find((c) => c[0] === "POST" && c[1] === "/api/todos/tasks/bulk");
  const archBtn = [...root.querySelectorAll("button")].find((b) => b.textContent === "Archive" && b.closest('[aria-label="Actions on the selected tasks"]'));
  check(!!archBtn, "bulk archive button appears");
  archBtn.click();
  await new Promise((r) => setTimeout(r, 10));
  const confirm = [...w.document.querySelectorAll("dialog button")].find((b) => b.textContent === "Archive");
  check(!!confirm, "bulk archive asks for confirmation");
  confirm.click();
  await new Promise((r) => setTimeout(r, 10));
  const bc = bulkCall();
  check(!!bc && bc[2].action === "archive" && bc[2].ids.includes("t1"), "bulk endpoint got the selected id: " + JSON.stringify(bc && bc[2]));

  // Refresh policy: an unchanged reload skips the redraw entirely.
  const tableBefore = root.querySelector("table");
  const searchInput = root.querySelector('input[type="search"]');
  searchInput.dispatchEvent(new w.Event("input", { bubbles: true }));
  await new Promise((r) => setTimeout(r, 400));
  check(root.querySelector("table") === tableBefore, "an unchanged reload skips the redraw");
  // A failed refresh keeps the last good rows and shows a notice with Retry.
  const goodApi = w.api;
  w.api = async (method, url, body) => {
    if (method === "GET" && url.startsWith("/api/todos/groups/g1/tasks?")) return { ok: false, status: 500, data: { error: "boom" } };
    return goodApi(method, url, body);
  };
  searchInput.value = "xyz";
  searchInput.dispatchEvent(new w.Event("input", { bubbles: true }));
  await new Promise((r) => setTimeout(r, 400));
  check(root.querySelectorAll("tbody tr").length === 2, "a failed refresh keeps the last good rows");
  check(!!root.querySelector(".notice.bad") && root.textContent.includes("Retry"), "a failed refresh shows a notice with Retry");
  w.api = goodApi;
  stop();

  // An archived group's head shows the archived notice once, and no "null"
  // text (native replaceChildren used to stringify the null child).
  stop = await w.todosView(root, "g2");
  text = root.textContent.replace(/\s+/g, " ");
  check(root.querySelector("h1").textContent === "Old", "archived group name as the page title");
  check(text.includes("This group is archived"), "archived notice missing from the head");
  check(!text.includes("null"), "archived group head renders the text null");
  check(text.includes("Restore group"), "archived group offers Restore in the head");
  stop();

  // Open the new-task dialog and check the due preview resolves in the owner zone.
  stop = await w.todosView(root, "g1");
  const newBtn = [...root.querySelectorAll("button")].find((b) => b.textContent === "New task");
  newBtn.click();
  await new Promise((r) => setTimeout(r, 20));
  dlg = w.document.querySelector("dialog");
  check(!!dlg && !!dlg.querySelector("form"), "task form opened in a dialog");
  const form = dlg.querySelector("form");
  const due = form.querySelector('input[type="datetime-local"]');
  const zone = form.querySelector(".combo-input");
  check(!!zone && zone.value === "Europe/Berlin", "zone prefilled with the owner zone");
  const groupSelect = form.querySelector(".select-btn[aria-label='Group']");
  check(!!groupSelect, "group selector present (move to group lives here)");
  const remindBtn = [...form.querySelectorAll(".select-btn")].find((b) => b.getAttribute("aria-label") === "Remind me");
  check(!!remindBtn, "reminder field present");
  const recurBtn = [...form.querySelectorAll(".select-btn")].find((b) => b.getAttribute("aria-label") === "Repeat");
  check(!!recurBtn, "recurrence field present");
  due.value = "2026-12-24T09:00";
  due.dispatchEvent(new w.Event("input", { bubbles: true }));
  const preview = form.querySelector("p.hint[role=status]");
  check(preview.textContent.includes("24 Dec 2026, 09:00"), "preview answers in the same human format as the rows: " + preview.textContent);
  // A gap time is flagged in the preview.
  due.value = "2026-03-29T02:30";
  due.dispatchEvent(new w.Event("input", { bubbles: true }));
  check(preview.textContent.includes("does not exist"), "gap flagged in the preview");
  // An unknown zone is named in the preview instead of throwing.
  zone.value = "Nowhere/Special";
  zone.dispatchEvent(new w.Event("input", { bubbles: true }));
  check(preview.textContent.includes("Unknown time zone"), "an invalid zone is named in the preview: " + preview.textContent);
  // The prereq picker lists the other active task of the group.
  await new Promise((r) => setTimeout(r, 20));
  check(form.textContent.includes("Prerequisites") && form.querySelector('input[aria-label="Prerequisite: Visa"]'), "prereq picker lists same-group tasks");
  dlg.querySelector(".btn.ghost").click(); // close
  await new Promise((r) => setTimeout(r, 10));
  stop();

  // Editing a task in an archived group: the group select keeps the current
  // group instead of showing "Choose…".
  const archivedGroup = { id: "g2", name: "Old", description: "", archived: true, updated_at: "2026-12-21T00:00:00Z" };
  const archivedTask = { id: "t3", group_id: "g2", title: "Old task", status: "open", priority: "normal", archived: false, prereqs: [], prereqs_done: 0, updated_at: "2026-12-20T00:00:00Z" };
  w.taskDialog(archivedTask, archivedGroup, [{ id: "g1", name: "Trip" }], "UTC");
  await new Promise((r) => setTimeout(r, 10));
  dlg = w.document.querySelector("dialog");
  const groupBtn = dlg && dlg.querySelector(".select-btn[aria-label='Group']");
  check(!!groupBtn && groupBtn.textContent.includes("Old"), "archived current group stays selectable: " + (groupBtn && groupBtn.textContent));
  dlg.querySelector(".btn.ghost").click(); // Cancel
  await new Promise((r) => setTimeout(r, 10));

  // Clearing the due time says that the reminder turns off with it.
  const remindTask = { id: "t4", group_id: "g1", title: "Called", status: "open", priority: "normal", due_at: "2026-12-24T08:00:00Z", due_zone: "Europe/Berlin", remind_before: 15, archived: false, prereqs: [], prereqs_done: 0, updated_at: "2026-12-20T00:00:00Z" };
  w.taskDialog(remindTask, groups[0], [groups[0]], "Europe/Berlin");
  await new Promise((r) => setTimeout(r, 10));
  dlg = w.document.querySelector("dialog");
  const form2 = dlg.querySelector("form");
  const due2 = form2.querySelector('input[type="datetime-local"]');
  check(due2.value === "2026-12-24T09:00", "edit form shows the due time in its zone");
  const remindBtn2 = [...form2.querySelectorAll(".select-btn")].find((b) => b.getAttribute("aria-label") === "Remind me");
  check(remindBtn2.textContent.includes("15 min before"), "reminder prefilled");
  due2.value = "";
  due2.dispatchEvent(new w.Event("input", { bubbles: true }));
  const preview2 = form2.querySelector("p.hint[role=status]");
  check(preview2.textContent.includes("reminder"), "clearing the due time says the reminder turns off: " + preview2.textContent);
  check(remindBtn2.textContent.includes("No reminder"), "the reminder control actually turned off");
  dlg.querySelector(".btn.ghost").click(); // Cancel
  await new Promise((r) => setTimeout(r, 10));

  // Empty state.
  w.api = async (method, url) => {
    if (url.startsWith("/api/instructions")) return { ok: true, data: { timezone: "UTC" } };
    if (method === "GET" && url.startsWith("/api/todos/groups")) return { ok: true, data: { groups: [], total: 0, more: false } };
    return { ok: true, data: {} };
  };
  stop = await w.todosView(root, "");
  check(root.textContent.includes("No groups yet"), "empty state");
  stop();
  console.log("ok: " + n + " checks");
})().catch((e) => { console.error(e); process.exit(1); });
