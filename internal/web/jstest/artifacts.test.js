// Node test for the artifact figure: an image has View, Save to Library and
// Download controls over it, the viewer opens a modal, and audio has Download
// and Save to Library actions. Saving posts to the server's save route and
// says what happened. It needs jsdom; without it the test prints "skipped"
// and passes (see voice-tab.test.js).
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
dom.window.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); }; // jsdom lacks it
const ctx = dom.getInternalVMContext();
for (const f of ["ui.js", "ui-components.js", "ui-dialogs.js", "artifacts.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
function check(ok, what) { if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const id = "0123456789abcdef0123456789abcdef";
const run = (code) => new vm.Script(code).runInContext(ctx);

const fig = run(`artifactEl({id:"${id}",kind:"image",mime:"image/png",size:1500000,alt:"A skyline"})`);
check(fig.querySelector(".artifact-frame .artifact-bar"), "controls sit in the image frame");
const dl = fig.querySelector("a[download]");
check(dl && dl.getAttribute("download") === "falco-01234567.png" && dl.getAttribute("href") === "/api/artifacts/" + id, "download link and file name");
check(!/Open/.test(fig.textContent), "no plain Open link");
check(fig.querySelector("button[aria-label='Save to Library']"), "image has a Save to Library control");
fig.querySelector("button[aria-label='View larger']").click();
const dlg = dom.window.document.querySelector("dialog");
check(dlg && dlg.querySelector("img.artifact-large"), "viewer modal shows the large image");
const au = run(`artifactEl({id:"${id}",kind:"audio",mime:"audio/mpeg",size:2048,alt:""})`);
check(au.querySelector("audio") && au.querySelector("a[download]"), "audio has a player and download");
check([...au.querySelectorAll("button")].some((b) => b.textContent === "Save to Library"), "audio has a Save to Library action");

// Saving posts to the server's save route and toasts the outcome.
(async () => {
  const calls = [];
  dom.window.fetch = async (url, opts) => {
    calls.push([url, opts && opts.method]);
    return { ok: true, status: 201, text: async () => JSON.stringify({ duplicate: false, file: { id: "f1" } }) };
  };
  fig.querySelector("button[aria-label='Save to Library']").click();
  await new Promise((r) => setTimeout(r, 20));
  check(calls.length === 1 && calls[0][0] === "/api/artifacts/" + id + "/library" && calls[0][1] === "POST", "save posts to the save route: " + JSON.stringify(calls));
  check(dom.window.document.querySelector("#toasts-polite .toast"), "save shows a toast");
  console.log("ok");
  process.exit(0);
})().catch((e) => { console.error("FAIL:", e && e.stack || e); process.exit(1); });
