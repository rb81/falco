// Node test for the hash routing of the core pages: route() in app.js hands
// the path segments to the right view, and the views dispatch on those
// segments the way the router expects (#/review, #/contacts, #/timers,
// #/timers/<id>, #/todos, #/todos/<group>, #/todos/<group>/new,
// #/todos/<group>/<task>). app.js starts the whole shell when loaded, so the
// dispatch is checked by its source (the settings-title.test.js pattern) and
// the core pages are exercised directly. It needs the jsdom package; without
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
const dom = new JSDOM('<!doctype html><body><main></main><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window;
const ctx = dom.getInternalVMContext();
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "pages.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

(async () => {
  // route() dispatches the segments. app.js starts the shell on load, so
  // check its source, like settings-title.test.js does.
  const app = fs.readFileSync(path.join(dir, "app.js"), "utf8");
  check(/\["tasks", "settings", "review", "contacts", "library", "files", "memory", "timers", "todos"\]/.test(app), "route() knows every core page id");
  check(/cleanup = await pageView\(main, id, parts\[1\] \|\| ""\)/.test(app), "route() passes parts[1] to pageView for the core pages");
  check(/cleanup = await todosView\(main, parts\[1\] \|\| "", parts\[2\] \|\| ""\)/.test(app), "route() passes parts[1] and parts[2] to todosView");
  check(/cleanup = await memoryView\(main, parts\[1\] \|\| "", parts\[2\] \|\| ""\)/.test(app), "route() passes parts[1] and parts[2] to memoryView");
  check(/cleanup = await tasksView\(main, parts\[1\] \|\| ""\)/.test(app), "route() passes parts[1] to tasksView");
  check(/if \(leaveView\) \{ leaveView\(\); leaveView = null; \}/.test(app) && /leaveView = cleanup;/.test(app), "route() still runs the previous view's cleanup and stores the new one");

  // The views dispatch on the segments the router hands them.
  const pages = fs.readFileSync(path.join(dir, "pages.js"), "utf8");
  check(/if \(id === "timers" && recordID\) return timerDetailPage\(root, recordID\);/.test(pages), "pageView opens the timer details page only for timers with an id");
  const todos = fs.readFileSync(path.join(dir, "todos.js"), "utf8");
  check(/if \(groupID && taskID\) return taskFormPage\(root, groupID, taskID, ownerZone\);/.test(todos), "todosView opens the task form when both segments are set");
  check(/if \(groupID\) return groupDetailView\(root, groupID, ownerZone\);/.test(todos), "todosView opens the group page with one segment");
  check(/const editing = taskID !== "new";/.test(todos), "only the exact segment new means create");
  check(/if \(groupID === "new" && !taskID\) return groupFormPage\(root, null\);/.test(todos) &&
    /if \(groupID && taskID === "edit"\) return groupFormPage\(root, groupID\);/.test(todos), "todosView opens the group form for new and edit");
  // Server task and group ids are 32 hex characters (newID + checkID in
  // internal/todos), so no real id can ever equal the "new" segment.
  const todosGo = fs.readFileSync(path.join(__dirname, "..", "..", "todos", "todos.go"), "utf8");
  check(/hex\.EncodeToString\(b\[:\]\)/.test(todosGo) && /len\(id\) != 32/.test(todosGo), "server todo ids are 32 hex characters, never the segment new");
  // Memory ids are parsed as base-10 integers, so new and edit are safe segments.
  const memoryGo = fs.readFileSync(path.join(__dirname, "..", "memory.go"), "utf8");
  check(/strconv\.ParseInt\(r\.PathValue\("id"\), 10, 64\)/.test(memoryGo), "server memory ids are integers, never the segments new or edit");
  const memory = fs.readFileSync(path.join(dir, "settings-memory.js"), "utf8");
  check(/if \(id === "new" && !sub\) return memoryFormPage\(root, null\);/.test(memory) &&
    /if \(id && sub === "edit"\) return memoryFormPage\(root, id\);/.test(memory), "memoryView opens the memory form for new and edit");

  // The plain core pages still render through the now-async pageView with an
  // empty record id. A failing API is enough: each section fails on its own
  // and the page head must still be there.
  w.api = async () => ({ ok: false, status: 500, data: { error: "offline" } });
  const main = w.document.querySelector("main");
  for (const [id, title] of [["review", "Review"], ["contacts", "Contacts"], ["timers", "Timers"]]) {
    await w.pageView(main, id, "");
    check(main.querySelector("h1") && main.querySelector("h1").textContent === title, "#/" + id + " still renders its list page through pageView");
  }
  // #/timers/<id> with an id opens the details page instead of the list.
  await w.pageView(main, "timers", "42");
  check(!!main.querySelector("a.back[href='#/timers']"), "#/timers/<id> renders the details page with a back link");
  check(!!main.querySelector(".notice.bad") && main.textContent.includes("offline"), "#/timers/<id> says the fetch failed instead of showing the list");
  console.log("routing.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e.stack || e); process.exit(1); });
