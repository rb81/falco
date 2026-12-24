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
  must(core.includes("Required") && core.includes("Enabled") && core.includes("Kind-a · version 1.0.0"), "core row: " + core);
  // Every row opens the plugin's own page by click or Enter, like the other
  // settings tables, and its Actions cell holds one menu and nothing else:
  // Open details first for an installed plugin, then Install, or Uninstall /
  // Delete last and confirmed.
  const menuBtn = (r) => r.querySelector("button[aria-haspopup=menu]");
  must(rows.every((r) => r.classList.contains("clickable") && r.getAttribute("tabindex") === "0"), "every row is clickable and keyboard-operable");
  must(rows.every((r) => menuBtn(r) && r.querySelectorAll("button").length === 1), "every row has one menu button and no other buttons");
  // menuItems opens the row's menu when it is not open yet and lists its items.
  const menuItems = (r) => {
    const b = menuBtn(r);
    if (b.getAttribute("aria-expanded") !== "true") b.click();
    return [...r.querySelectorAll("[role=menuitem]")].map((x) => x.textContent);
  };
  must(menuItems(rows[0]).join() === "Open details", "required plugin's menu holds Open details only, no removal");
  must(opt.includes("Installed") && opt.includes("Disabled") && opt.includes("2 accounts need updates"), "optional row: " + opt);
  must(menuBtn(rows[1]).getAttribute("aria-label") === "Actions for Optional one", "optional row menu is labelled");
  must(menuItems(rows[1]).join() === "Open details,Uninstall", "official installed needs Open details and Uninstall");
  must(avail.includes("Not installed") && !avail.includes("Enabled") && !avail.includes("Disabled"), "available row: " + avail);
  must(menuItems(rows[2]).join() === "Install", "available needs Install only, in the menu");
  must(ext.includes("third party") && menuItems(rows[3]).join() === "Open details,Delete", "third party needs Open details and Delete in the menu");
  // Clicking a row (on a cell, not its menu button) opens the plugin's page.
  rows[1].querySelector("td").click();
  must(w.location.hash === "#/settings/plugins/opt", "row click goes to the plugin page: " + w.location.hash);
  // The menu button keeps its own activation and does not navigate.
  menuBtn(rows[1]).click();
  must(w.location.hash === "#/settings/plugins/opt", "the menu button does not navigate: " + w.location.hash);
  // Enter on a focused row opens the page too.
  rows[3].dispatchEvent(new w.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  must(w.location.hash === "#/settings/plugins/ext", "Enter on a row goes to the plugin page: " + w.location.hash);
  // The menu's Open details item goes to the same page.
  [...rows[1].querySelectorAll("[role=menuitem]")].find((x) => x.textContent === "Open details").click();
  must(w.location.hash === "#/settings/plugins/opt", "Open details goes to the plugin page: " + w.location.hash);
  // Uninstall runs from the menu, confirmed.
  menuItems(rows[1]);
  [...rows[1].querySelectorAll("[role=menuitem]")].find((x) => x.textContent === "Uninstall").click();
  await wait();
  must(confirms[0] === "Uninstall Optional one?" && sent.includes("DELETE /api/plugins/opt"), "uninstall not confirmed and sent: " + sent);

  // A plugin's own page.
  sent.length = 0; confirms = [];
  await w.pluginPage(box, "opt");
  const t = box.textContent;
  must(t.includes("Optional one") && t.includes("Does a thing.") && t.includes("MIT") && t.includes("Someone"), "facts missing: " + t);
  must(t.includes("Connects to example.com.") && t.includes("The address to use."), "permissions or help missing");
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
  must(box.textContent.includes("Available one is not installed") && box.querySelector("a").getAttribute("href") === "#/settings/plugins", "not-installed page names the plugin");
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
