// Node test for Settings > Advanced > Data from deleted chats (leftoverCard in
// settings-advanced.js). It checks the count copy, that a failed progress check
// shows Retry and never reports success, and that Retry resumes the same job.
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
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window;
const ctx = dom.getInternalVMContext();
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-advanced.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const text = (el) => el.textContent.replace(/\s+/g, " ");
const toasts = () => [...w.document.querySelectorAll(".toast")].map((t) => text(t));

(async () => {
  let failing = true, remaining = 1;
  const job = { id: "j1", total: 1, pending: 1, done: 0, failed: 0, cancelled: false, failures: [] };
  const calls = [];
  w.api = async (method, url, body) => {
    calls.push(method + " " + url);
    if (method === "GET" && url === "/api/deletions/leftover") return { ok: true, status: 200, data: { chats: remaining } };
    if (method === "POST" && url === "/api/deletions/leftover") return { ok: true, status: 202, data: job };
    if (method === "GET" && url === "/api/deletions/j1") return failing
      ? { ok: false, status: 500, data: { error: "server down" } }
      : { ok: true, status: 200, data: Object.assign({}, job, { pending: 0, done: 1 }) };
    return { ok: true, status: 200, data: {} };
  };
  w.confirmDialog = async () => true;

  const card = await w.leftoverCard();
  w.document.body.append(card);
  check(/1 leftover item/.test(text(card)) && /Plugin records stay, unlinked/.test(text(card)), "leftover count explains plugin records");
  [...card.querySelectorAll("button")].find((b) => b.textContent === "Remove data from deleted chats").click();
  await wait(760);
  const notice = card.querySelector(".notice.bad");
  check(notice && /server down/.test(text(notice)) && [...notice.querySelectorAll("button")].some((b) => b.textContent === "Retry"), "failed poll shows the reason and Retry");
  check(!toasts().some((t) => /Removed/.test(t)), "a failed poll never reports success");

  failing = false;
  remaining = 0;
  [...notice.querySelectorAll("button")].find((b) => b.textContent === "Retry").click();
  await wait(60);
  check(toasts().some((t) => /Removed\./.test(t)) && /No data is left over/.test(text(card)), "Retry resumes the same job and reports success");
  check(calls.filter((c) => c === "POST /api/deletions/leftover").length === 1, "Retry does not start a second job");
  console.log("leftover-cleanup.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
