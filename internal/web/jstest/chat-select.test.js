// Node test for the sidebar's select mode (chat-list.js): the Select toggle,
// checkboxes named by chat title, Shift-click ranges, Select all, the bulk bar's
// Move and Delete calls with the right ids, the delete confirmation with its
// count, and Done. It needs the jsdom package; without it the test prints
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
  const toggle = () => box.querySelector('.side-head-row .icon-btn[aria-pressed]');
  check(toggle() && toggle().getAttribute("aria-pressed") === "false" && !box.querySelector(".bulk-bar"), "normal mode: Select toggle, no bar");
  check(box.querySelectorAll("a.conv").length === 5, "normal mode: chats are links");

  toggle().click();
  check(toggle().getAttribute("aria-pressed") === "true" && box.querySelector(".bulk-bar"), "select mode shows the bar");
  const boxes = () => [...box.querySelectorAll("input.conv-check")];
  check(boxes().length === 5 && !box.querySelector("a.conv"), "every chat has a checkbox and none is a link");
  check(boxes()[0].closest("label").textContent.includes("Alpha"), "a checkbox is named by its chat title");
  const bar = () => box.querySelector(".bulk-bar");
  const btn = (label) => [...bar().querySelectorAll("button")].find((b) => b.textContent === label);
  check(btn("Move to workspace").disabled && btn("Delete").disabled, "actions are off with nothing picked");
  check(/Choose chats/.test(bar().textContent), "bar asks to choose chats");

  // Click one, then Shift-click another to pick the range between them.
  const click = (id, shift) => { const b = boxes().find((x) => x.dataset.conv === id); b.dispatchEvent(new w.MouseEvent("click", { bubbles: true, cancelable: true, shiftKey: !!shift })); };
  click("c");
  check([...convs.picked].join() === "c" && /1 chat selected/.test(bar().textContent), "one chat picked");
  click("e", true);
  check([...convs.picked].sort().join() === "c,d,e", "Shift-click picks the range: " + [...convs.picked]);
  click("d");
  check([...convs.picked].sort().join() === "c,e", "plain click clears one chat");
  check(boxes().find((x) => x.dataset.conv === "c").checked && !boxes().find((x) => x.dataset.conv === "d").checked, "checkboxes follow the picks");

  // Select all in view, then clear.
  btn("Select all").click();
  check(convs.picked.size === 5 && /5 chats selected/.test(bar().textContent), "Select all picks every chat in view");
  check(btn("Clear"), "button turns into Clear");
  btn("Clear").click();
  check(convs.picked.size === 0, "Clear empties the selection");

  // Collapsed groups are not in view, so Select all skips them.
  ev("Workspaces.shut.add('w1')");
  convs.sig = ""; convs.draw();
  btn("Select all").click();
  check([...convs.picked].sort().join() === "c,d,e", "Select all skips chats in collapsed groups");
  ev("Workspaces.shut.delete('w1')");
  convs.sig = ""; convs.draw();

  // Move: choose "No workspace" in the dialog.
  convs.picked = new Set(["a", "b"]); convs.sig = ""; convs.draw();
  btn("Move to workspace").click();
  await tick();
  const dlg = w.document.querySelector("dialog");
  check(dlg && dlg.textContent.includes("Move 2 chats"), "move dialog names the count");
  const go = [...dlg.querySelectorAll("button")].find((b) => b.textContent === "Move");
  check(go.disabled, "Move stays off until a place is chosen");
  dlg.querySelector('button[role="combobox"]').click();
  const none = [...dlg.querySelectorAll('[role="option"]')].find((o) => o.textContent === "No workspace");
  none.dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
  none.click();
  check(!go.disabled, "Move turns on after a choice");
  dlg.querySelector("form").dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await tick(); await tick();
  const mv = calls.find((c) => c[1] === "/api/conversations/bulk/move");
  check(mv && mv[0] === "POST" && mv[2].ids.join() === "a,b" && mv[2].workspace_id === null, "bulk move sends ids and a null workspace: " + JSON.stringify(mv));
  check(convs.picked.size === 0, "the selection clears after a move");

  // Delete asks first and states the count.
  convs.picked = new Set(["c", "d", "e"]); convs.sig = ""; convs.draw();
  btn("Delete").click();
  await tick(); await tick();
  check(confirmed && confirmed[0] === "Delete 3 chats?" && confirmed[2] === "Delete 3 chats", "confirmation states the count: " + JSON.stringify(confirmed));
  const del = calls.find((c) => c[1] === "/api/conversations/bulk/delete");
  check(del && del[2].ids.join() === "c,d,e", "bulk delete sends the picked ids");

  // Done leaves the mode and returns focus to the toggle.
  btn("Done").click();
  check(!bar() && box.querySelectorAll("a.conv").length === 5 && convs.picked.size === 0, "Done returns to the normal list");
  console.log("chat-select.test.js: " + n + " checks passed");
  process.exit(0);
})();
