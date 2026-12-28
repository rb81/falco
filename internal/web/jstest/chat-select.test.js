// Node test for the sidebar's select mode (chat-list.js): no Chats/Select row,
// the right-click menu (Select chat, Move, Delete), a long press that starts
// select mode, Escape and Done, checkboxes named by chat title, Shift-click ranges, the
// per-workspace checkboxes (one group at a time, never everything), the bulk
// bar's Move (a list of places) and Delete calls with the right ids, the delete
// confirmation with its count, and Done. It needs the jsdom package; without it the test prints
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
const html = fs.readFileSync(path.join(dir, "index.html"), "utf8");
const scripts = [...html.matchAll(/<script src="\/([^"]+)"><\/script>/g)].map((m) => m[1]).filter((f, i, all) => i <= all.indexOf("chat-list.js"));
const dom = new JSDOM('<!doctype html><body><nav id="box"></nav><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { url: "http://localhost/", runScripts: "outside-only", pretendToBeVisual: true });
const w = dom.window;
const ctx = dom.getInternalVMContext();
for (const f of scripts) new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
// jsdom has no modal dialogs; open and close are enough here.
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
const ev = (code) => new vm.Script(code).runInContext(ctx);
ev("const Notes = { refresh() {} };");

let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const tick = () => new Promise((r) => setTimeout(r, 30));

const mk = (id, title, ws, at) => ({ id, title, workspace_id: ws, display: "idle", updated_at: at });
const chats = [
  mk("a", "Alpha", "w1", "2024-01-05T00:00:00Z"), mk("b", "Beta", "w1", "2024-01-04T00:00:00Z"),
  mk("c", "Gamma", null, "2024-01-03T00:00:00Z"), mk("d", "Delta", null, "2024-01-02T00:00:00Z"), mk("e", "Epsilon", null, "2024-01-01T00:00:00Z"),
];
const calls = [];
w.api = async (method, url, body) => {
  calls.push([method, url, body]);
  return { ok: true, status: 200, data: url === "/api/conversations" ? { conversations: chats } : url === "/api/workspaces" ? { workspaces: [{ id: "w1", name: "Work" }] } : {} };
};
let confirmed = null;
w.confirmDialog = async (title, text, label) => { confirmed = [title, text, label]; return true; };

(async () => {
  const box = w.document.getElementById("box");
  ev('Workspaces.list = [{ id: "w1", name: "Work" }]');
  ev("Convs").mount(box);
  ev("Convs").list = chats;
  ev("Convs").draw();
  const convs = ev("Convs");
  const bar = () => box.querySelector(".bulk-bar");
  const pt = (type, props) => new w.MouseEvent(type, Object.assign({ bubbles: true, cancelable: true }, props));
  check(!box.querySelector(".chats-head") && !/Select/.test(box.textContent) && !bar(), "normal mode: no Chats row, no Select button, no bar");
  check(box.querySelectorAll("a.conv").length === 5, "normal mode: chats are links");

  // Right-click opens a menu with the three actions; "Select chat" starts select mode with that chat ticked.
  const link = (id) => box.querySelector('a.conv[data-conv="' + id + '"]');
  const ctx = link("c").dispatchEvent(pt("contextmenu", { clientX: 10, clientY: 10 }));
  const menu = () => w.document.querySelector('[role="menu"]');
  check(ctx === false && menu() && [...menu().querySelectorAll('[role="menuitem"]')].map((b) => b.textContent).join("|") === "Select chat|Move to workspace…|Delete chat", "right-click opens the chat menu");
  w.document.dispatchEvent(pt("pointerdown", {}));
  check(!menu(), "a click elsewhere closes the menu");
  link("c").dispatchEvent(pt("contextmenu", { clientX: 10, clientY: 10 }));
  [...menu().querySelectorAll("button")].find((b) => b.textContent === "Select chat").click();
  check(convs.mode && [...convs.picked].join() === "c" && bar() && !menu(), "Select chat starts select mode with that chat picked");
  bar().dispatchEvent(new w.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  check(!convs.mode && !bar(), "Escape leaves select mode");

  // A long press (touch) starts select mode; a short one does not; the lift does not open the chat.
  const touch = (el) => Object.defineProperty(el, "pointerType", { value: "touch" });
  const press = (id) => { const e = new w.MouseEvent("pointerdown", { bubbles: true, clientX: 5, clientY: 5 }); touch(e); link(id).dispatchEvent(e); };
  press("d");
  link("d").dispatchEvent(pt("pointerup", {}));
  await new Promise((r) => setTimeout(r, 600));
  check(!convs.mode, "a short touch does not start select mode");
  press("d");
  await new Promise((r) => setTimeout(r, 600));
  check(convs.mode && [...convs.picked].join() === "d", "a long press starts select mode with that chat picked");
  const lift = pt("click", {});
  box.dispatchEvent(lift);
  check(lift.defaultPrevented, "the lift after a long press is swallowed");
  await new Promise((r) => setTimeout(r, 800));

  // Single-chat Delete from the menu confirms with "1 chat".
  convs.setMode(false);
  link("e").dispatchEvent(pt("contextmenu", { clientX: 10, clientY: 10 }));
  [...menu().querySelectorAll("button")].find((b) => b.textContent === "Delete chat").click();
  await tick(); await tick();
  check(confirmed && confirmed[0] === "Delete 1 chat?" && calls.some((c) => c[1] === "/api/conversations/bulk/delete" && c[2].ids.join() === "e"), "menu Delete confirms and deletes one chat");
  calls.length = 0;

  convs.startSelect("a");
  convs.setMode(false);
  convs.setMode(true);
  check(convs.mode && bar() && !box.querySelector("a.conv"), "select mode shows the bar");
  const boxes = () => [...box.querySelectorAll("input.conv-check:not(.group-check)")];
  check(boxes().length === 5 && !box.querySelector("a.conv"), "every chat has a checkbox and none is a link");
  check(boxes()[0].closest("label").textContent.includes("Alpha"), "a checkbox is named by its chat title");
  const btn = (label) => [...bar().querySelectorAll("button")].find((b) => b.textContent === label);
  check(btn("Move").disabled && btn("Delete").disabled, "actions are off with nothing picked");
  check(/Select chats/.test(bar().textContent) && btn("Done").className.includes("btn") && !btn("Done").className.includes("ghost"), "header says Select chats; Done is bordered (not ghost)");
  btn("Select all shown").click();
  check(convs.picked.size === 5 && btn("Delete 5") && btn("Clear selection") && /5 selected/.test(bar().textContent), "Select all picks every chat and Delete shows the count");
  btn("Clear selection").click();
  check(convs.picked.size === 0, "Clear selection empties the picks");
  const groupBox = (key) => box.querySelector('input.group-check[data-group="' + key + '"]');
  check(groupBox("w1") && /Select all 2 chats in Work/.test(groupBox("w1").getAttribute("aria-label")) && groupBox("none") && /Select all 3 chats/.test(groupBox("none").getAttribute("aria-label")), "each group has a labelled checkbox");

  // Click one, then Shift-click another to pick the range between them.
  const click = (id, shift) => { const b = boxes().find((x) => x.dataset.conv === id); b.dispatchEvent(new w.MouseEvent("click", { bubbles: true, cancelable: true, shiftKey: !!shift })); };
  click("c");
  check([...convs.picked].join() === "c" && /1 selected/.test(bar().textContent), "one chat picked");
  click("e", true);
  check([...convs.picked].sort().join() === "c,d,e", "Shift-click picks the range: " + [...convs.picked]);
  click("d");
  check([...convs.picked].sort().join() === "c,e", "plain click clears one chat");
  check(boxes().find((x) => x.dataset.conv === "c").checked && !boxes().find((x) => x.dataset.conv === "d").checked, "checkboxes follow the picks");

  // A group checkbox picks only that group's chats.
  convs.picked = new Set(); convs.sig = ""; convs.draw();
  groupBox("w1").click();
  check([...convs.picked].sort().join() === "a,b" && groupBox("w1").checked && !groupBox("none").checked, "the workspace checkbox picks only that workspace: " + [...convs.picked]);
  groupBox("none").click();
  check(convs.picked.size === 5, "both groups together pick everything");
  groupBox("w1").click();
  check([...convs.picked].sort().join() === "c,d,e" && !groupBox("w1").checked, "clicking a ticked group clears just that group");
  click("e");
  check(groupBox("none").indeterminate === true && !groupBox("none").checked, "a partly picked group shows half-ticked");

  convs.picked = new Set();
  // Ticking a collapsed group opens it so the picks are visible.
  ev("Workspaces.shut.add('w1')");
  convs.sig = ""; convs.draw();
  check(box.querySelector('[data-ws="w1"] ul').hidden, "group starts collapsed");
  groupBox("w1").click();
  check([...convs.picked].sort().join() === "a,b" && !ev("Workspaces.shut.has('w1')"), "ticking a collapsed group picks its chats and opens it");
  convs.picked = new Set(); convs.sig = ""; convs.draw();

  // Collapsing a group drops its picks so nothing hidden stays selected.
  convs.picked = new Set(["a", "c"]); convs.sig = ""; convs.draw();
  ev("Workspaces.toggle('w1')");
  check([...convs.picked].join() === "c", "collapsing a group drops its picks: " + [...convs.picked]);
  ev("Workspaces.toggle('w1')");
  convs.picked = new Set(); convs.sig = ""; convs.draw();

  // Move: choose "No workspace" in the dialog.
  convs.picked = new Set(["a", "b"]); convs.sig = ""; convs.draw();
  btn("Move").click();
  await tick();
  const dlg = w.document.querySelector("dialog");
  check(dlg && dlg.textContent.includes("Move 2 chats"), "move dialog names the count");
  const go = [...dlg.querySelectorAll("button")].find((b) => b.textContent === "Move");
  check(go.disabled, "Move stays off until a place is chosen");
  const places = [...dlg.querySelectorAll("label.dest")].map((l) => l.textContent);
  check(places.join("|") === "No workspace|Work" && !dlg.querySelector('[role="combobox"]'), "places are a list of radio rows, not a dropdown: " + places);
  const none = [...dlg.querySelectorAll("label.dest")].find((l) => l.textContent === "No workspace").querySelector("input");
  none.checked = true;
  none.dispatchEvent(new w.Event("change", { bubbles: true }));
  check(!go.disabled && none.closest("label").classList.contains("on"), "Move turns on after a choice");
  dlg.querySelector("form").dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await tick(); await tick();
  const mv = calls.find((c) => c[1] === "/api/conversations/bulk/move");
  check(mv && mv[0] === "POST" && mv[2].ids.join() === "a,b" && mv[2].workspace_id === null, "bulk move sends ids and a null workspace: " + JSON.stringify(mv));
  check(convs.picked.size === 0, "the selection clears after a move");

  // Delete asks first and states the count.
  convs.picked = new Set(["c", "d", "e"]); convs.sig = ""; convs.draw();
  btn("Delete 3").click();
  await tick(); await tick();
  check(confirmed && confirmed[0] === "Delete 3 chats?" && confirmed[2] === "Delete 3 chats", "confirmation states the count: " + JSON.stringify(confirmed));
  const del = calls.find((c) => c[1] === "/api/conversations/bulk/delete");
  check(del && del[2].ids.join() === "c,d,e", "bulk delete sends the picked ids");

  // Progress: a <progress> with text and Cancel; then failures with Retry.
  convs.job = { id: "j1", total: 3, pending: 2, done: 1, failed: 0, cancelled: false, failures: [] };
  convs.sig = ""; convs.draw();
  const pr = box.querySelector("progress");
  check(pr && pr.max === 3 && pr.value === 1 && /Deleting 1 of 3…/.test(box.textContent) && [...box.querySelectorAll("button")].some((b) => b.textContent === "Cancel"), "progress bar, text and Cancel while deleting");
  convs.job = null;
  calls.length = 0;
  convs.report = { id: "j1", total: 3, pending: 0, done: 2, failed: 1, cancelled: false, failures: [{ id: "d", error: "busy" }] };
  convs.sig = ""; convs.draw();
  const fail = box.querySelector(".notice.bad");
  check(fail && /Delta: busy/.test(fail.textContent), "failure notice lists the failed chat");
  [...fail.querySelectorAll("button")].find((b) => b.textContent === "Retry").click();
  await tick();
  const rt = calls.find((c) => c[1] === "/api/conversations/bulk/delete");
  check(rt && rt[2].ids.join() === "d", "Retry re-posts only the failed ids");
  convs.job = null; convs.report = null; convs.sig = ""; convs.draw();

  // A failed progress poll keeps the job, shows Retry and never reports success.
  const oldApi = w.api;
  let pollFail = true;
  const pollJob = { id: "j2", total: 2, pending: 2, done: 0, failed: 0, cancelled: false, failures: [] };
  w.api = async (method, url, body) => {
    if (url === "/api/deletions/j2") return pollFail
      ? { ok: false, status: 500, data: { error: "server down" } }
      : { ok: true, status: 200, data: Object.assign({}, pollJob, { pending: 0, done: 2 }) };
    return oldApi(method, url, body);
  };
  const toasts = () => [...w.document.querySelectorAll(".toast")].map((t) => t.textContent);
  convs.sig = "";
  const watching = convs.watch(pollJob);
  await new Promise((r) => setTimeout(r, 760));
  await watching;
  check(convs.job && convs.job.id === "j2" && /server down/.test(convs.jobError), "a failed poll keeps the job and its error");
  const pollNotice = box.querySelector(".notice.bad");
  check(pollNotice && /server down/.test(pollNotice.textContent) && [...pollNotice.querySelectorAll("button")].some((b) => b.textContent === "Retry"), "failed poll shows Retry");
  check(!toasts().some((t) => /Deleted/.test(t)), "a failed poll never reports success");
  pollFail = false;
  [...pollNotice.querySelectorAll("button")].find((b) => b.textContent === "Retry").click();
  await tick(); await tick();
  check(!convs.job && !convs.jobError && toasts().some((t) => /Deleted 2 chats/.test(t)), "Retry resumes the same job and reports success when done");

  // A failed resume check also shows Retry instead of failing silently.
  w.api = async (method, url) => url === "/api/deletions"
    ? { ok: false, status: 500, data: { error: "offline" } }
    : oldApi(method, url);
  convs.job = null; convs.sig = "";
  await convs.resume();
  const resumeNotice = box.querySelector(".notice.bad");
  check(convs.listError === "offline" && resumeNotice && /offline/.test(resumeNotice.textContent) &&
    [...resumeNotice.querySelectorAll("button")].some((b) => b.textContent === "Retry"), "failed resume offers Retry");
  w.api = oldApi;
  convs.listError = ""; convs.jobError = ""; convs.job = null; convs.report = null; convs.sig = ""; convs.draw();

  // A Back Office chat (a system-owned workspace) offers no move anywhere:
  // not in its menu, and not in a bulk move — replying in it is the only way
  // out of the workspace.
  ev('Workspaces.list = [{ id: "w1", name: "Work" }, { id: "w9", name: "Back Office", system: true }]');
  convs.list = chats.concat([mk("f", "Working chat", "w9", "2024-01-06T00:00:00Z")]);
  convs.setMode(false);
  link("f").dispatchEvent(pt("contextmenu", { clientX: 10, clientY: 10 }));
  check(menu() && [...menu().querySelectorAll('[role="menuitem"]')].map((b) => b.textContent).join("|") === "Select chat|Delete chat", "a Back Office chat's menu has no move action");
  w.document.dispatchEvent(pt("pointerdown", {}));
  convs.setMode(true);
  convs.picked = new Set(["f", "c"]); convs.sig = ""; convs.draw();
  calls.length = 0;
  btn("Move").click();
  await tick();
  const boDlg = w.document.querySelector("dialog");
  check(boDlg && boDlg.textContent.includes("Move 1 chat"), "the move dialog counts only the movable chats");
  const boPlaces = [...boDlg.querySelectorAll("label.dest")].map((l) => l.textContent);
  check(boPlaces.join("|") === "No workspace|Work", "the Back Office is not offered as a destination: " + boPlaces);
  const boNone = [...boDlg.querySelectorAll("label.dest")].find((l) => l.textContent === "No workspace").querySelector("input");
  boNone.checked = true;
  boNone.dispatchEvent(new w.Event("change", { bubbles: true }));
  boDlg.querySelector("form").dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await tick(); await tick();
  const boMv = calls.find((c) => c[1] === "/api/conversations/bulk/move");
  check(boMv && boMv[2].ids.join() === "c", "a bulk move leaves the Back Office chat out: " + JSON.stringify(boMv));
  check(toasts().some((t) => /Back Office chats were left out/.test(t)), "the user is told the Back Office chat stayed");
  await tick();

  // Done leaves the mode.
  btn("Done").click();
  check(!bar() && box.querySelectorAll("a.conv").length === 5 && convs.picked.size === 0, "Done returns to the normal list");
  console.log("chat-select.test.js: " + n + " checks passed");
  process.exit(0);
})();
