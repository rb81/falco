// Node test for the Web reading settings page: the scraper as one feature —
// the on/off switch saves through PUT /api/reading, approved addresses render
// with revoke, and a missing plugin shows the install pointer. It needs the
// jsdom package; without it the test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><main></main><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-reading.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const wait = () => new Promise((r) => setTimeout(r, 20));
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

const state = {
  plugin: { id: "scraper-test", name: "Web scraper", version: "1.0.0", enabled: true },
  grants: [
    { scope: "host", scheme: "https", host: "example.com", port: 443, path: "", query: "", created_at: "now" },
    { scope: "page", scheme: "https", host: "other.example", port: 8443, path: "/a", query: "x=1", created_at: "now" },
  ],
};
const calls = [];
let missing = false;
w.api = async (method, url, body) => {
  calls.push({ method, url, body });
  if (url === "/api/reading" && method === "GET") {
    return missing ? { ok: false, status: 404, data: { error: "not installed" } } : { ok: true, data: state };
  }
  if (url === "/api/reading" && method === "PUT") return { ok: true, data: { ...state.plugin, enabled: body.enabled } };
  if (url === "/api/reading/grants" && method === "DELETE") return { ok: true, status: 204, data: {} };
  return { ok: false, status: 404, data: { error: "not mocked: " + url } };
};
// Revoke asks for confirmation; approve it in the test.
w.confirmDialog = async () => true;

(async () => {
  const main = w.document.querySelector("main");
  await w.readingTab(main, {});
  await wait();
  let text = main.textContent.replace(/\s+/g, " ");

  // The plugin card shows the switch on, and no account language anywhere.
  const sw = main.querySelector("button[role=switch]");
  check(sw && sw.getAttribute("aria-checked") === "true", "switch not on: " + text);
  check(text.includes("Web scraper") && text.includes("1.0.0"), "plugin facts missing: " + text);
  check(!/account/i.test(text), "account wording leaked: " + text);

  // Both grants render with human labels.
  check(text.includes("Whole site") && text.includes("https://example.com — any page"), "host grant label: " + text);
  check(text.includes("This page") && text.includes("https://other.example:8443/a?x=1"), "page grant label: " + text);

  // The switch saves through PUT /api/reading.
  calls.length = 0;
  sw.click();
  await wait();
  const put = calls.find((c) => c.method === "PUT" && c.url === "/api/reading");
  check(put && put.body && put.body.enabled === false, "switch did not POST the new state: " + JSON.stringify(calls));

  // Revoke confirms and deletes the grant.
  calls.length = 0;
  const revoke = [...main.querySelectorAll("button")].find((b) => b.textContent.trim() === "Revoke");
  check(!!revoke, "no revoke button");
  revoke.click();
  await wait();
  await wait();
  const del = calls.find((c) => c.method === "DELETE" && c.url === "/api/reading/grants");
  check(del && del.body && del.body.scope === "host", "revoke did not DELETE the grant: " + JSON.stringify(calls));

  // A missing plugin shows the install pointer, not an error wall.
  missing = true;
  const main2 = w.document.createElement("main");
  w.document.body.append(main2);
  await w.readingTab(main2, {});
  await wait();
  const text2 = main2.textContent.replace(/\s+/g, " ");
  check(text2.includes("not installed") && main2.querySelector('a[href="#/settings/plugins"]'), "missing-plugin notice: " + text2);

  console.log("ok: " + n + " checks");
})().catch((e) => { console.error("FAIL: " + (e && e.stack || e)); process.exit(1); });
