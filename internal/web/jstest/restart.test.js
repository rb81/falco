// Node test for the UI restart flow: the confirm dialog, the POST, the
// restarting view, the poll that reloads only when a NEW process answers
// (changed "started" time, or a 401 when an applied restore invalidated the
// session), the did-not-come-back fallback, and the Restart buttons on the
// staged-restore notice and the Advanced page, which also shows the running
// binary's version from GET /api/version. It needs the jsdom package;
// without it the test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only", url: "https://falco.test/" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-backup.js", "settings-advanced.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
const must = (c, msg) => { if (!c) { console.error("FAIL: " + msg); process.exit(1); } };
const wait = (ms) => new Promise((r) => setTimeout(r, ms || 20));
const freshBox = () => { const b = w.document.createElement("div"); w.document.body.append(b); return b; };

let confirmReturn = true, confirmTitle = "";
w.confirmDialog = async (title) => { confirmTitle = title; return confirmReturn; };
const sent = [];
const OLD = "2026-12-26T08:00:00Z", NEW = "2026-12-26T08:05:00Z";
let fetchMode = "changed", fetches = 0, reloads = 0;
w.reloadPage = () => { reloads++; };
w.api = async (m, p, b) => {
  sent.push(m + " " + p);
  if (m === "GET" && p === "/api/status") return { ok: true, status: 200, data: { started: OLD } };
  if (m === "POST" && p === "/api/restart") return { ok: true, status: 200, data: { restarting: true } };
  if (p === "/api/card-templates") return { ok: true, status: 200, data: { templates: [] } };
  if (p === "/api/version") return { ok: true, status: 200, data: { version: "1.2.3" } };
  if (p === "/api/settings/runtime") return { ok: false, status: 500, data: { error: "limits down" } };
  if (p === "/api/deletions/leftover") return { ok: true, status: 200, data: { chats: 0 } };
  return { ok: false, status: 404, data: { error: "not found" } };
};
w.fetch = async () => {
  fetches++;
  if (fetchMode === "down") throw new Error("connection refused");
  if (fetchMode === "unauthorized") return { status: 401, ok: false };
  if (fetchMode === "same") return { status: 200, ok: true, json: async () => ({ started: OLD }) };
  if (fetchMode === "drain" && fetches <= 2) return { status: 200, ok: true, json: async () => ({ started: OLD }) };
  return { status: 200, ok: true, json: async () => ({ started: NEW }) };
};
const posts = () => sent.filter((s) => s === "POST /api/restart").length;

(async () => {
  // The staged-restore notice carries a Restart now button that runs the flow.
  fetchMode = "changed"; fetches = 0; reloads = 0; sent.length = 0;
  const box1 = freshBox();
  box1.append(w.stagedNotice("falco-backup-once-1.falco-backup"));
  const restartNow = [...box1.querySelectorAll("button")].find((b) => b.textContent === "Restart now");
  must(restartNow, "staged notice has no Restart now button");
  restartNow.click();
  await wait(700);
  must(confirmTitle === "Restart Falco", "restart was not confirmed: " + confirmTitle);
  must(posts() === 1, "restart was not posted exactly once: " + sent.join(" | "));
  must(w.document.body.textContent.includes("Falco is restarting"), "the restarting view did not show: " + w.document.body.textContent);
  must(reloads === 1, "the page did not reload when the new process answered, reloads = " + reloads);

  // The Advanced page carries the same flow in its own card, next to the
  // running binary's version from GET /api/version.
  fetchMode = "changed"; fetches = 0; reloads = 0; sent.length = 0;
  const box2 = freshBox();
  await w.advancedTab(box2);
  must(/Version\s*1\.2\.3/.test(box2.textContent), "the Advanced page does not show the version: " + box2.textContent);
  const advBtn = [...box2.querySelectorAll("button")].find((b) => b.textContent === "Restart Falco");
  must(advBtn, "the Advanced page has no Restart Falco button: " + box2.textContent);
  advBtn.click();
  await wait(700);
  must(posts() === 1, "the Advanced restart was not posted exactly once: " + sent.join(" | "));
  must(reloads === 1, "the Advanced restart did not reload, reloads = " + reloads);

  // The poll ignores the OLD process while it drains: two answers with the old
  // started time must not reload; the changed time must.
  fetchMode = "drain"; fetches = 0; reloads = 0; sent.length = 0;
  await w.restartFalco("Because.", { pollMs: 5, deadlineMs: 2000 });
  must(fetches >= 3, "the poll gave up before the new process answered, fetches = " + fetches);
  must(reloads === 1, "the drain poll did not reload exactly once, reloads = " + reloads);

  // A 401 means the new process is up but the session did not survive (an
  // applied restore); the reload sends the owner to log in.
  fetchMode = "unauthorized"; fetches = 0; reloads = 0; sent.length = 0;
  await w.restartFalco("Because.", { pollMs: 5, deadlineMs: 2000 });
  must(reloads === 1, "the 401 path did not reload, reloads = " + reloads);

  // No new process within the deadline: the page says how to start Falco
  // again and never reloads.
  fetchMode = "down"; fetches = 0; reloads = 0; sent.length = 0;
  await w.restartFalco("Because.", { pollMs: 5, deadlineMs: 60 });
  must(reloads === 0, "the failed restart reloaded anyway");
  must(w.document.body.textContent.includes("did not come back"), "the fallback message did not show: " + w.document.body.textContent);
  must(w.document.body.textContent.includes("the way you usually do"), "the fallback does not say how to start Falco: " + w.document.body.textContent);

  // Cancelling the confirmation posts nothing.
  fetchMode = "changed"; fetches = 0; reloads = 0; sent.length = 0; confirmReturn = false;
  await w.restartFalco("Because.", { pollMs: 5, deadlineMs: 2000 });
  must(posts() === 0, "a cancelled restart was posted: " + sent.join(" | "));
  must(reloads === 0, "a cancelled restart reloaded");

  console.log("restart.test.js: passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
