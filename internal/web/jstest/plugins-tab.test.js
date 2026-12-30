// Node test for Settings > Plugins: the plugin table (columns, pills, toolbar
// filters, which buttons show) and a plugin's own page (facts, accounts link
// to the adapter page, the Enabled switch with its confirmation, the Install
// button for an available plugin). It needs the jsdom package; without it the
// test prints "skipped" and passes.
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
  Object.assign({}, base, { id: "core", name: "Core one", adapter: "kind-a", installed: true, protected: true, enabled: true, origin: "bundled" }),
  Object.assign({}, base, { id: "opt", name: "Optional one", adapter: "kind-b", installed: true, enabled: false, outdated: 2, instances: 2, origin: "bundled",
    accounts: [{ id: "a1", name: "First", outdated: true }, { id: "a2", name: "Second", outdated: true }],
    permissions: [{ kind: "network", detail: "Connects to example.com.", risk: "low" }],
    settings: [{ name: "x", label: "Server", help: "The address to use." }], author: "Someone", author_url: "https://example.com/someone", licence: "MIT" }),
  Object.assign({}, base, { id: "avail", name: "Available one", adapter: "kind-b", installed: false }),
  Object.assign({}, base, { id: "ext", name: "Added one", adapter: "kind-b", installed: true, enabled: true, official: false, origin: "user" }),
  Object.assign({}, base, { id: "store", name: "Store one", adapter: "kind-b", installed: true, enabled: true, origin: "registry" }),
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
// pick chooses an option of one of the toolbar's selects by its label.
async function pick(box, label, option) {
  const btn = [...box.querySelectorAll("button[aria-label]")].find((b) => b.getAttribute("aria-label") === label);
  must(btn, "select missing: " + label);
  btn.click();
  await wait();
  const opt = [...box.querySelectorAll("[role=option]")].find((o) => o.textContent === option);
  must(opt, "option missing: " + option);
  opt.dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
  await wait();
}
(async () => {
  const box = w.document.getElementById("box");
  await w.pluginsTab(box);
  const rows = [...box.querySelectorAll("tbody tr")];
  must(box.querySelector("table").getAttribute("aria-label") === "Plugins", "table has no accessible name");
  must([...box.querySelectorAll("th")].map((t) => t.textContent.trim()).join("|") === "Plugin|Type|State|Status|Actions", "columns: " + box.querySelector("thead").textContent);
  must(rows.length === 5, "rows: " + rows.length);
  const [core, opt, avail, ext] = rows.map((r) => r.textContent);
  must(core.includes("Required") && core.includes("Enabled") && core.includes("Kind-a") && core.includes("version 1.0.0"), "core row: " + core);
  // The toolbar filters the loaded list: a search box, a state filter and a
  // type filter.
  const search = box.querySelector("input[type=search]");
  must(search && box.querySelector(".toolbar"), "toolbar with a search box missing");
  search.value = "optional";
  search.dispatchEvent(new w.Event("input", { bubbles: true }));
  must(box.querySelectorAll("tbody tr").length === 1, "search filters the rows");
  search.value = "";
  search.dispatchEvent(new w.Event("input", { bubbles: true }));
  await pick(box, "State", "Not installed");
  must(box.querySelectorAll("tbody tr").length === 1 && /Available one/.test(box.querySelector("tbody tr").textContent), "state filter shows only not-installed");
  await pick(box, "State", "All states");
  await pick(box, "Type", "Kind-a");
  must(box.querySelectorAll("tbody tr").length === 1 && /Core one/.test(box.querySelector("tbody tr").textContent), "type filter shows only that adapter");
  await pick(box, "Type", "All types");
  must(box.querySelectorAll("tbody tr").length === 5, "clearing the filters restores every row");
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
  must(opt.includes("Installed") && opt.includes("Disabled") && opt.includes("2 accounts need updates") && opt.includes("Kind-b"), "optional row: " + opt);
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

  // A plugin's own page: one overview card with the facts and the switch, a
  // permissions table, a flush accounts table whose rows open the account on
  // the adapter's page, and the settings reference when the plugin documents
  // its settings.
  sent.length = 0; confirms = [];
  await w.pluginPage(box, "opt");
  const t = box.textContent;
  must(t.includes("Optional one") && t.includes("Does a thing.") && t.includes("MIT") && t.includes("Someone"), "facts missing: " + t);
  must(t.includes("Ships with Falco"), "bundled source label missing: " + t);
  must(t.includes("Connects to example.com.") && t.includes("The address to use."), "permissions or help missing");
  must(t.includes("Settings reference"), "documented settings get a reference card");
  must([...box.querySelectorAll("a")].some((a) => a.getAttribute("href") === "#/settings/bees" && a.textContent === "Open Bees"), "no link to the adapter page");
  must([...box.querySelectorAll("a")].some((a) => a.getAttribute("href") === "#/settings/plugins"), "no back link");
  must(t.includes("First") && t.includes("Needs an update"), "accounts missing");
  // The status pills sit together in the card head.
  const head = box.querySelector(".card-head");
  must(head && /Installed/.test(head.textContent) && /Disabled/.test(head.textContent), "status pills missing from the card head");
  // An account row opens the account on the adapter's page.
  const accRow = [...box.querySelectorAll("tbody tr")].find((r) => /First/.test(r.textContent));
  must(accRow && accRow.classList.contains("clickable"), "account rows are not clickable");
  accRow.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  must(w.location.hash === "#/settings/bees/a1", "account row opens the account page: " + w.location.hash);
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

  // A required plugin has no switch and no remove button, and no settings
  // reference when it documents none; an unknown plugin says so.
  await w.pluginPage(box, "core");
  must(!box.querySelector("button[role=switch]") && !box.querySelector("button.danger") && box.textContent.includes("required"), "required page offers a switch or removal");
  must(!box.textContent.includes("Settings reference"), "undocumented settings get an empty reference card");
  await w.pluginPage(box, "zzz");
  must(box.textContent.includes("does not exist"), "unknown plugin is not named");

  // The source fact names where a plugin came from: the store for a
  // registry install, the user's own upload for a third-party one.
  await w.pluginPage(box, "store");
  must(box.textContent.includes("Plugin store"), "store source label missing: " + box.textContent);
  await w.pluginPage(box, "ext");
  must(box.textContent.includes("Added by you"), "user source label missing: " + box.textContent);

  // An available plugin gets a full page with an Install button, not a dead end.
  sent.length = 0;
  await w.pluginPage(box, "avail");
  const at = box.textContent;
  must(at.includes("Available one") && at.includes("Does a thing.") && /Version\s*1\.0\.0/.test(at), "available page lacks facts: " + at);
  // No origin field (older server): the official flag still labels it.
  must(at.includes("Ships with Falco"), "fallback source label missing: " + at);
  const install = [...box.querySelectorAll("button")].find((b) => b.textContent === "Install");
  must(install, "available page has no Install button");
  install.click();
  await wait();
  must(sent.includes("POST /api/plugins/avail/install"), "install not sent: " + sent);
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
