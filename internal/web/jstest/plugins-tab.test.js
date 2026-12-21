// Node test for Settings > Plugins: the plugin table (columns, pills, which
// buttons show) and a plugin's own page (facts, accounts link to the adapter
// page, the Enabled switch with its confirmation). It needs the jsdom package;
// without it the test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><div id="box"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-plugins.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
new vm.Script("let settingsRefreshTabs = async () => {};").runInContext(ctx); // settings.js owns it
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
const must = (c, msg) => { if (!c) { console.error("FAIL: " + msg); process.exit(1); } };
const wait = () => new Promise((r) => setTimeout(r, 20));
const base = { version: "1.0.0", purpose: "Does a thing.", instances: 0, outdated: 0, settings: [], permissions: [], accounts: [], official: true };
const plugins = [
  Object.assign({}, base, { id: "core", name: "Core one", adapter: "kind-a", installed: true, protected: true, enabled: true }),
  Object.assign({}, base, { id: "opt", name: "Optional one", adapter: "kind-b", installed: true, enabled: false, outdated: 2, instances: 2,
    accounts: [{ id: "a1", name: "First", outdated: true }, { id: "a2", name: "Second", outdated: true }],
    permissions: [{ kind: "network", detail: "Connects to example.com.", risk: "low" }],
    settings: [{ name: "x", label: "Server", help: "The address to use." }], author: "Someone", author_url: "https://example.com/someone", licence: "MIT" }),
  Object.assign({}, base, { id: "avail", name: "Available one", adapter: "kind-b", installed: false }),
  Object.assign({}, base, { id: "ext", name: "Added one", adapter: "kind-b", installed: true, enabled: true, official: false }),
];
const sent = [];
let confirms = [];
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (p === "/api/plugins" && m === "GET") return { ok: true, data: { plugins } };
  if (p === "/api/adapters") return { ok: true, data: { adapters: [{ id: "bees", adapter: "kind-b", title: "Bees", lede: "Connect bees here." }] } };
  return { ok: true, data: {} };
};
w.confirmDialog = async (title) => { confirms.push(title); return true; };
(async () => {
  const box = w.document.getElementById("box");
  await w.pluginsTab(box);
  const rows = [...box.querySelectorAll("tbody tr")];
  must(box.querySelector("table").getAttribute("aria-label") === "Plugins", "table has no accessible name");
  must([...box.querySelectorAll("th")].map((t) => t.textContent.trim()).join("|") === "Plugin|Installed|Status|Actions", "columns: " + box.querySelector("thead").textContent);
  must(rows.length === 4, "rows: " + rows.length);
  const [core, opt, avail, ext] = rows.map((r) => r.textContent);
  must(core.includes("Required") && core.includes("Enabled") && core.includes("kind-a · version 1.0.0"), "core row: " + core);
  must(!rows[0].querySelector("button") && rows[0].querySelector("a").textContent === "Edit", "required plugin has a remove button");
  must(opt.includes("Installed") && opt.includes("Disabled") && opt.includes("2 accounts need updates"), "optional row: " + opt);
  must(rows[1].querySelector("a").getAttribute("aria-label") === "Edit Optional one" && rows[1].querySelector("a").getAttribute("href") === "#/settings/plugins/opt", "edit link");
  must(rows[1].querySelector("button").textContent === "Uninstall", "official installed needs Uninstall");
  must(avail.includes("Not installed") && !avail.includes("Enabled") && !avail.includes("Disabled"), "available row: " + avail);
  must(!rows[2].querySelector("a") && rows[2].querySelector("button").textContent === "Install", "available needs Install only");
  must(ext.includes("third party") && rows[3].querySelector("button").textContent === "Delete", "third party needs Delete");
  rows[1].querySelector("button").click();
  await wait();
  must(confirms[0] === "Uninstall Optional one?" && sent.includes("DELETE /api/plugins/opt"), "uninstall not confirmed and sent: " + sent);

  // A plugin's own page.
  sent.length = 0; confirms = [];
  await w.pluginPage(box, "opt");
  const t = box.textContent;
  must(t.includes("Optional one") && t.includes("Does a thing.") && t.includes("MIT") && t.includes("Someone"), "facts missing: " + t);
  must(t.includes("Connects to example.com.") && t.includes("The address to use.") && t.includes("Connect bees here."), "permissions or help missing");
  must([...box.querySelectorAll("a")].some((a) => a.getAttribute("href") === "#/settings/bees" && a.textContent === "Open Bees"), "no link to the adapter page");
  must([...box.querySelectorAll("a")].some((a) => a.getAttribute("href") === "#/settings/plugins"), "no back link");
  must(t.includes("First") && t.includes("Needs an update"), "accounts missing");
  const by = [...box.querySelectorAll("a")].find((a) => a.textContent === "Someone");
  must(by && by.getAttribute("href") === "https://example.com/someone" && by.getAttribute("rel") === "noopener noreferrer", "maker is not linked safely");
  const sw = box.querySelector("button[role=switch]");
  must(sw.getAttribute("aria-checked") === "false", "switch should be off for a disabled plugin");
  sw.click();
  await wait();
  must(confirms[0] === "Turn on Optional one?" && sent.includes('PUT /api/plugins/opt/enabled {"enabled":true}'), "enable not confirmed and sent: " + sent);
  must(sw.getAttribute("aria-checked") === "true" && box.textContent.includes("Enabled"), "switch or status not updated");
  sw.click();
  await wait();
  must(confirms[1] === "Turn off Optional one?" && sent.includes('PUT /api/plugins/opt/enabled {"enabled":false}'), "disable not confirmed and sent");

  // A required plugin has no switch and no remove button; an unknown one says so.
  await w.pluginPage(box, "core");
  must(!box.querySelector("button[role=switch]") && !box.querySelector("button.danger") && box.textContent.includes("required"), "required page offers a switch or removal");
  await w.pluginPage(box, "avail");
  must(box.textContent.includes("not installed") && box.querySelector("a").getAttribute("href") === "#/settings/plugins", "not-installed page");
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
