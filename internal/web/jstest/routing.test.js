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
  check(/\["tasks", "settings", "review", "mailbox", "contacts", "library", "files", "memory", "timers", "todos", "workspaces"\]/.test(app), "route() knows every core page id");
  check(/cleanup = await pageView\(main, id, parts\[1\] \|\| "", parts\[2\] \|\| ""\)/.test(app), "route() passes parts[1] and parts[2] to pageView for the core pages");
  check(/cleanup = await todosView\(main, parts\[1\] \|\| "", parts\[2\] \|\| ""\)/.test(app), "route() passes parts[1] and parts[2] to todosView");
  check(/cleanup = await workspacePage\(main, parts\[1\] \|\| ""\)/.test(app), "route() passes parts[1] to workspacePage");
  check(/cleanup = await memoryView\(main, parts\[1\] \|\| "", parts\[2\] \|\| ""\)/.test(app), "route() passes parts[1] and parts[2] to memoryView");
  check(/cleanup = await tasksView\(main, parts\[1\] \|\| ""\)/.test(app), "route() passes parts[1] to tasksView");
  check(/if \(leaveView\) \{ leaveView\(\); leaveView = null; \}/.test(app) && /leaveView = cleanup;/.test(app), "route() still runs the previous view's cleanup and stores the new one");

  // The views dispatch on the segments the router hands them.
  const pages = fs.readFileSync(path.join(dir, "pages.js"), "utf8");
  check(/if \(id === "timers" && recordID\) return timerDetailPage\(root, recordID\);/.test(pages), "pageView opens the timer details page only for timers with an id");
  check(/if \(id === "timers" && recordID && sub === "edit"\) return scheduleEditPage\(root, recordID\);/.test(pages), "pageView opens the schedule edit page for timers with an edit segment");
  check(/if \(id === "contacts" && recordID === "new" && !sub\) return personFormPage\(root, null\);/.test(pages) &&
    /if \(id === "contacts" && recordID && sub === "edit"\) return personFormPage\(root, recordID\);/.test(pages), "pageView opens the contact form for new and edit");
  // Person ids are parsed as base-10 integers, so new and edit are safe segments.
  const contactsGo = fs.readFileSync(path.join(__dirname, "..", "contacts.go"), "utf8");
  check(/m\.HandleFunc\("GET \/api\/people\/\{id\}", s\.getPerson\)/.test(contactsGo), "the server serves one person for the edit page");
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

  // The contact form pages: #/contacts/new adds a person with a first
  // address, #/contacts/<id>/edit edits one, and both save back to the book.
  const calls = [];
  w.api = async (m, p, b) => {
    calls.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
    if (m === "GET" && p === "/api/people/5") return { ok: true, data: { id: 5, name: "Ada", group: "Friends", notes: "met at a conference", is_me: false, details: [] } };
    if (m === "POST" && p === "/api/people") return { ok: true, status: 201, data: { id: 6 } };
    if (m === "PUT" && p === "/api/people/5") return { ok: true, data: { id: 5 } };
    return { ok: false, status: 404, data: { error: "not mocked: " + m + " " + p } };
  };
  const wait = () => new Promise((r) => setTimeout(r, 20));
  const cmain = w.document.createElement("main");
  w.document.body.append(cmain);
  await w.pageView(cmain, "contacts", "new");
  check(cmain.querySelector(".page-head h1").textContent === "Add a person", "the add page titles itself");
  check(cmain.querySelector("a.back[href='#/contacts']"), "the add page links back to the book");
  const cinputs = [...cmain.querySelectorAll("form input")];
  cinputs[0].value = "Grace";
  cinputs[3].value = "grace@example.com";
  cmain.querySelector("form").dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  const post = calls.find((c) => c.startsWith("POST /api/people "));
  check(!!post && post.includes('"name":"Grace"') && post.includes("grace@example.com"), "adding posts the person with the first address: " + post);
  check(w.location.hash === "#/contacts", "adding returns to the book: " + w.location.hash);

  w.location.hash = "";
  const emain = w.document.createElement("main");
  w.document.body.append(emain);
  await w.pageView(emain, "contacts", "5", "edit");
  check(emain.querySelector(".page-head h1").textContent === "Edit person", "the edit page titles itself");
  check(emain.querySelector("a.back[href='#/contacts']"), "the edit page links back to the book");
  const einputs = [...emain.querySelectorAll("form input")];
  check(einputs[0].value === "Ada", "the edit form starts from the saved name");
  check(!emain.textContent.includes("First address"), "editing does not offer a first address");
  einputs[0].value = "Ada Lovelace";
  emain.querySelector("form").dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  const put = calls.find((c) => c.startsWith("PUT /api/people/5 "));
  check(!!put && put.includes('"name":"Ada Lovelace"'), "editing puts the changed name: " + put);
  console.log("routing.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e.stack || e); process.exit(1); });
