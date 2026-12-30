// Node test for the Plugins page's two tabs on Settings > Plugins: the
// "Plugin store" tab (off state with its Turn on action and terms dialog, the
// active registry listing with each entry's installed state, Install and
// Update from a row, Refresh / Turn off, the terms-changed state, and the 501
// state of a build without a store), that the page reopens on the last picked
// tab, and the Downloaded tab's purge of a cached store package. It needs the
// jsdom package; without it the test prints "skipped" and passes.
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
const setTab = (id) => new vm.Script("pluginsLastTab = " + JSON.stringify(id) + ";").runInContext(ctx);

const TERMS = "The plugin store connects Falco to the official plugin registry.";
const offState = { active: false, enabled: false, terms_accepted: false, terms_version: "", current_terms_version: "2026-12-30", terms_text: TERMS };
const onState = Object.assign({}, offState, {
  active: true, enabled: true, terms_accepted: true, terms_version: "2026-12-30",
  plugins: [
    { id: "cal-one", name: "Calendar One", adapter: "calendar", latest: "1.1.0", author: "Test Author",
      installed: true, installed_version: "1.1.0", installed_origin: "bundled", update: false },
    { id: "voice-one", name: "Voice One", adapter: "voice", latest: "1.1.6", author: "Test Author",
      installed: false, installed_version: "", installed_origin: "", update: false },
    { id: "cal-two", name: "Calendar Two", adapter: "calendar", latest: "1.2.0", author: "Test Author",
      installed: true, installed_version: "1.0.0", installed_origin: "registry", update: true },
  ],
});
const staleState = Object.assign({}, offState, { enabled: true, terms_accepted: false, terms_version: "2000-01-01" });

let state = offState, storeStatus = 200;
const sent = [], confirms = [];
const NAMES = { "cal-one": "Calendar One", "voice-one": "Voice One", "cal-two": "Calendar Two" };
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (p === "/api/plugins" && m === "GET") return { ok: true, status: 200, data: { plugins: [
    { id: "cal-one", name: "Calendar One", adapter: "calendar", version: "1.1.0", purpose: "Does calendar things.",
      installed: true, enabled: true, official: true, protected: false, store_package: true,
      instances: 0, accounts: [], outdated: 0, settings: [], presets: [], permissions: [] },
  ] } };
  if (p === "/api/store" && m === "GET") return storeStatus === 200 ? { ok: true, status: 200, data: state } : { ok: false, status: storeStatus, data: { error: "no store" } };
  if (p === "/api/store/enable" && m === "POST") { state = onState; return { ok: true, status: 200, data: state }; }
  if (p === "/api/store/disable" && m === "POST") { state = offState; return { ok: true, status: 200, data: state }; }
  if (p === "/api/store/refresh" && m === "POST") return { ok: true, status: 200, data: state };
  if (p === "/api/store/download" && m === "POST") {
    return { ok: true, status: 200, data: { token: "tok1", review: {
      id: b.id, name: NAMES[b.id] || b.id, version: b.version, adapter: "calendar",
      purpose: "Does calendar things.", author: "Test Author", published: "2026-01-01",
      licence: "Apache-2.0", digest: "abc123", blocked: false, permissions: [], findings: [],
    } } };
  }
  if (p === "/api/store/install/tok1" && m === "POST") return { ok: true, status: 200, data: { id: "voice-one", version: "1.1.6" } };
  return { ok: true, status: 200, data: {} };
};
w.confirmDialog = async (title, body) => { confirms.push(title + "|" + (body || "")); return true; };

const tabBtn = (box, label) => [...box.querySelectorAll("button[role=tab]")].find((b) => b.textContent === label);
const openTab = async (box, label) => { const b = tabBtn(box, label); must(b, "tab missing: " + label); b.click(); await wait(); };
const storeCard = (box) => [...box.querySelectorAll(".card")].find((x) => x.querySelector("h3") && x.querySelector("h3").textContent === "Official registry") || null;
const storeTable = (box) => box.querySelector("table[aria-label='Registry plugins']");
const rowByName = (table, name) => [...table.querySelectorAll("tbody tr")].find((r) => r.textContent.includes(name));
// openMenu opens the row's menu when it is not open yet and lists its items.
const openMenu = async (row) => {
  const btn = row.querySelector("button[aria-label^='Actions for']");
  must(btn, "row menu button missing");
  if (btn.getAttribute("aria-expanded") !== "true") { btn.click(); await wait(); }
  return [...row.querySelectorAll("[role=menuitem]")];
};

(async () => {
  const box = w.document.getElementById("box");

  // The page opens on the Downloaded tab; the store tab is not built yet.
  await w.pluginsTab(box);
  must(box.querySelector("table[aria-label='Plugins']"), "downloaded table missing on first open");
  must(!storeCard(box), "store card shown before the store tab was opened");
  must(tabBtn(box, "Downloaded") && tabBtn(box, "Plugin store"), "tab buttons missing");

  // The store tab while off: the Official registry card shows Off and a Turn
  // on store action, and no listing table.
  await openTab(box, "Plugin store");
  let card = storeCard(box);
  must(card, "store card missing when off");
  must(/Off/.test(card.textContent), "off pill missing: " + card.textContent);
  const turnOn = [...card.querySelectorAll("button")].find((b) => b.textContent === "Turn on store");
  must(turnOn, "Turn on store button missing");
  must(!card.querySelector("table"), "off card should not list plugins");

  // Turn on asks with the terms text and posts the current terms version.
  turnOn.click();
  await wait();
  must(confirms.length === 1 && confirms[0].includes(TERMS), "terms dialog did not show the terms text: " + confirms[0]);
  must(sent.includes('POST /api/store/enable {"terms_version":"2026-12-30"}'), "enable did not post the current terms version: " + sent.join("; "));

  // Active: the listing table shows the registry plugins with their installed
  // state, plus Refresh and Turn off actions.
  await wait();
  card = storeCard(box);
  must(card && /On/.test(card.textContent), "on pill missing after enable");
  let table = storeTable(box);
  must(table, "registry table missing when on");
  let rows = [...table.querySelectorAll("tbody tr")];
  must(rows.length === 3, "listing rows: " + rows.length);

  // An installed plugin at the listed version is recognized as Installed, not
  // offered as a new install; its menu only opens its details.
  const r1 = rowByName(table, "Calendar One");
  must(/Installed/.test(r1.textContent) && !/Update available|Not installed/.test(r1.textContent), "installed row state: " + r1.textContent);
  must(/version 1\.1\.0/.test(r1.textContent) && !/installed 1\.1\.0/.test(r1.textContent), "installed row sub: " + r1.textContent);
  must((await openMenu(r1)).map((x) => x.textContent).join() === "Open details", "installed row menu");

  // A plugin that is not installed shows Not installed and offers Install.
  const r2 = rowByName(table, "Voice One");
  must(/Not installed/.test(r2.textContent), "not-installed row state: " + r2.textContent);
  must((await openMenu(r2)).map((x) => x.textContent).join() === "Install", "not-installed row menu");

  // A plugin with a newer listing shows Update available, names both versions,
  // and offers Update next to Open details.
  const r3 = rowByName(table, "Calendar Two");
  must(/Update available/.test(r3.textContent), "update row state: " + r3.textContent);
  must(/version 1\.2\.0 · installed 1\.0\.0/.test(r3.textContent), "update row sub: " + r3.textContent);
  must((await openMenu(r3)).map((x) => x.textContent).join() === "Update,Open details", "update row menu");

  const refresh = [...card.querySelectorAll("button")].find((b) => b.textContent === "Refresh");
  must(refresh, "Refresh button missing");
  refresh.click();
  await wait();
  must(sent.includes("POST /api/store/refresh {}"), "refresh did not post: " + sent.join("; "));

  // Install from a listing row: the row menu's Install downloads and reviews
  // the package, opens the review page, and its Install confirms against the
  // store endpoint.
  table = storeTable(box);
  const installItem = (await openMenu(rowByName(table, "Voice One"))).find((x) => x.textContent === "Install");
  must(installItem, "Install menu item missing");
  installItem.click();
  await wait();
  must(sent.includes('POST /api/store/download {"id":"voice-one","version":"1.1.6"}'), "download not sent: " + sent.join("; "));
  must(w.location.hash === "#/settings/plugins/store-review", "review page not opened: " + w.location.hash);
  await w.pluginPage(box, "store-review");
  must(/Review Voice One/.test(box.textContent), "review page did not render");
  must(/Official plugin registry/.test(box.textContent), "store source fact missing");
  const confirmBtn = [...box.querySelectorAll("button")].find((b) => b.textContent === "Install");
  must(confirmBtn, "review Install button missing");
  confirmBtn.click();
  await wait();
  must(sent.includes("POST /api/store/install/tok1"), "install confirm not sent: " + sent.join("; "));
  must(w.location.hash === "#/settings/plugins", "did not return to the plugins page: " + w.location.hash);

  // The page reopens on the last picked tab: the store tab, already rendered
  // when pluginsTab resolves, without clicking the tab again.
  await w.pluginsTab(box);
  card = storeCard(box);
  must(card && /On/.test(card.textContent), "store tab not restored as the initial tab");

  // Update from a listing row downloads the listed version for review.
  table = storeTable(box);
  const updateItem = (await openMenu(rowByName(table, "Calendar Two"))).find((x) => x.textContent === "Update");
  must(updateItem, "Update menu item missing");
  updateItem.click();
  await wait();
  must(sent.includes('POST /api/store/download {"id":"cal-two","version":"1.2.0"}'), "update download not sent: " + sent.join("; "));
  must(w.location.hash === "#/settings/plugins/store-review", "update review page not opened: " + w.location.hash);
  w.location.hash = "#/settings/plugins";
  new vm.Script("stagedUpload = null;").runInContext(ctx);

  // Turn off asks first, then posts disable and returns to the off state.
  await w.pluginsTab(box);
  const turnOff = [...storeCard(box).querySelectorAll("button")].find((b) => b.textContent === "Turn off");
  must(turnOff, "Turn off button missing");
  turnOff.click();
  await wait();
  must(confirms.some((c) => c.startsWith("Turn off the plugin store?")), "turn off did not ask first");
  must(sent.includes("POST /api/store/disable {}"), "disable did not post: " + sent.join("; "));
  await wait();
  must(/Off/.test(storeCard(box).textContent), "card did not return to off");

  // Terms changed: enabled but not accepted shows the warning and Review terms.
  state = staleState;
  await w.pluginsTab(box);
  card = storeCard(box);
  must(card && /Terms changed/.test(card.textContent), "terms-changed pill missing: " + (card && card.textContent));
  must(card.querySelector(".notice.warn"), "terms-changed notice missing");
  must([...card.querySelectorAll("button")].some((b) => b.textContent === "Review terms"), "Review terms button missing");

  // A build without a store (501) shows an unavailable notice in the store tab.
  state = offState;
  storeStatus = 501;
  await w.pluginsTab(box);
  must(/Plugin store unavailable/.test(box.textContent), "501 state missing: " + box.textContent);
  must(!storeCard(box), "store card shown although the API answered 501");

  // The Downloaded tab keeps its own actions: a plugin with a cached store
  // package offers Uninstall and Delete; Delete purges the downloaded package.
  storeStatus = 200;
  state = onState;
  setTab("downloaded");
  await w.pluginsTab(box);
  const pluginsTable = box.querySelector("table[aria-label='Plugins']");
  must(pluginsTable, "plugins table missing");
  const prow = rowByName(pluginsTable, "Calendar One");
  const items = (await openMenu(prow)).map((x) => x.textContent);
  must(items.join() === "Open details,Uninstall,Delete", "store package menu: " + items.join());
  (await openMenu(prow)).find((x) => x.textContent === "Delete").click();
  await wait();
  must(confirms.some((c) => c.startsWith("Delete Calendar One?")), "delete did not ask first: " + confirms.join("; "));
  must(sent.includes("DELETE /api/plugins/cal-one?purge=1"), "purge delete not sent: " + sent.join("; "));

  console.log("store-card tests passed");
})().catch((e) => { console.error("FAIL: " + e.message); process.exit(1); });
