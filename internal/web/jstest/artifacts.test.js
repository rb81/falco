// Node test for the artifact figure: an image has View and Download controls
// over it, the viewer opens a modal, and audio has a Download button. It needs
// jsdom; without it the test prints "skipped" and passes (see voice-tab.test.js).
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
const dom = new JSDOM("<!doctype html><body></body>", { runScripts: "outside-only" });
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
fig.querySelector("button[aria-label='View larger']").click();
const dlg = dom.window.document.querySelector("dialog");
check(dlg && dlg.querySelector("img.artifact-large"), "viewer modal shows the large image");
const au = run(`artifactEl({id:"${id}",kind:"audio",mime:"audio/mpeg",size:2048,alt:""})`);
check(au.querySelector("audio") && au.querySelector("a[download]"), "audio has a player and download");
console.log("ok");
