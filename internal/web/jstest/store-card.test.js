// Node test for the plugin store card on Settings > Plugins: the off state
// with its Turn on action and terms dialog, the active state with the registry
// listing and Refresh / Turn off, the terms-changed state, and that a build
// without a store (501) shows no card. It needs the jsdom package; without it
// the test prints "skipped" and passes.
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

const TERMS = "The plugin store connects Falco to the official plugin registry.";
const offState = { active: false, enabled: false, terms_accepted: false, terms_version: "", current_terms_version: "2026-12-30", terms_text: TERMS };
const onState = Object.assign({}, offState, {
  active: true, enabled: true, terms_accepted: true, terms_version: "2026-12-30",
  plugins: [
    { id: "cal-one", name: "Calendar One", adapter: "calendar", latest: "1.1.0", author: "Test Author" },
    { id: "voice-one", name: "Voice One", adapter: "voice", latest: "1.1.6", author: "Test Author" },
  ],
});
const staleState = Object.assign({}, offState, { enabled: true, terms_accepted: false, terms_version: "2000-01-01" });

let state = offState, storeStatus = 200;
const sent = [], confirms = [];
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
      id: "cal-one", name: "Calendar One", version: "1.1.0", adapter: "calendar",
      purpose: "Does calendar things.", author: "Test Author", published: "2026-01-01",
      licence: "Apache-2.0", digest: "abc123", blocked: false, permissions: [], findings: [],
    } } };
  }
  if (p === "/api/store/install/tok1" && m === "POST") return { ok: true, status: 200, data: { id: "cal-one", version: "1.1.0" } };
  return { ok: true, status: 200, data: {} };
};
w.confirmDialog = async (title, body) => { confirms.push(title + "|" + (body || "")); return true; };

const cardTitle = (box) => {
  const c = [...box.querySelectorAll(".card")].find((x) => x.querySelector("h3") && x.querySelector("h3").textContent === "Plugin store");
  return c || null;
};

(async () => {
  const box = w.document.getElementById("box");

  // Off by default: the card shows Off and a Turn on store action, and no
  // listing table.
  await w.pluginsTab(box);
  await wait();
  let card = cardTitle(box);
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

  // Active: the listing table shows the registry plugins, with Refresh and
  // Turn off actions.
  await wait();
  card = cardTitle(box);
  must(card && /On/.test(card.textContent), "on pill missing after enable");
  const rows = [...card.querySelectorAll("tbody tr")];
  must(rows.length === 2, "listing rows: " + rows.length);
  must(/Calendar One/.test(rows[0].textContent) && /1\.1\.0/.test(rows[0].textContent), "first row: " + rows[0].textContent);
  must(/Voice/.test(rows[1].textContent), "adapter word missing: " + rows[1].textContent);
  const refresh = [...card.querySelectorAll("button")].find((b) => b.textContent === "Refresh");
  must(refresh, "Refresh button missing");
  refresh.click();
  await wait();
  must(sent.includes("POST /api/store/refresh {}"), "refresh did not post: " + sent.join("; "));

  // Install from a listing row: the row menu's Install downloads and reviews
  // the package, opens the review page, and its Install confirms against the
  // store endpoint.
  const row = cardTitle(box).querySelector("tbody tr");
  const rowMenu = row.querySelector("button[aria-label^='Actions for']");
  must(rowMenu, "row menu button missing");
  rowMenu.click();
  await wait();
  const installItem = [...row.querySelectorAll("[role=menuitem]")].find((x) => x.textContent === "Install");
  must(installItem, "Install menu item missing");
  installItem.click();
  await wait();
  must(sent.includes('POST /api/store/download {"id":"cal-one","version":"1.1.0"}'), "download not sent: " + sent.join("; "));
  must(w.location.hash === "#/settings/plugins/store-review", "review page not opened: " + w.location.hash);
  await w.pluginPage(box, "store-review");
  must(/Review Calendar One/.test(box.textContent), "review page did not render");
  must(/Official plugin registry/.test(box.textContent), "store source fact missing");
  const confirmBtn = [...box.querySelectorAll("button")].find((b) => b.textContent === "Install");
  must(confirmBtn, "review Install button missing");
  confirmBtn.click();
  await wait();
  must(sent.includes("POST /api/store/install/tok1"), "install confirm not sent: " + sent.join("; "));
  must(w.location.hash === "#/settings/plugins", "did not return to the plugins page: " + w.location.hash);

  // Re-render the tab (the router would) before the turn-off checks.
  await w.pluginsTab(box);
  await wait();
  card = cardTitle(box);
  must(card && /On/.test(card.textContent), "card missing after install flow");

  // Turn off asks first, then posts disable and returns to the off state.
  const turnOff = [...cardTitle(box).querySelectorAll("button")].find((b) => b.textContent === "Turn off");
  must(turnOff, "Turn off button missing");
  turnOff.click();
  await wait();
  must(confirms.some((c) => c.startsWith("Turn off the plugin store?")), "turn off did not ask first");
  must(sent.includes("POST /api/store/disable {}"), "disable did not post: " + sent.join("; "));
  await wait();
  must(/Off/.test(cardTitle(box).textContent), "card did not return to off");

  // Terms changed: enabled but not accepted shows the warning and Review terms.
  state = staleState;
  await w.pluginsTab(box);
  await wait();
  card = cardTitle(box);
  must(card && /Terms changed/.test(card.textContent), "terms-changed pill missing: " + (card && card.textContent));
  must(card.querySelector(".notice.warn"), "terms-changed notice missing");
  must([...card.querySelectorAll("button")].some((b) => b.textContent === "Review terms"), "Review terms button missing");

  // A plugin with a cached store package offers Uninstall and Delete; Delete
  // purges the downloaded package.
  state = onState;
  await w.pluginsTab(box);
  await wait();
  const pluginsTable = [...box.querySelectorAll("table")].find((t) => t.getAttribute("aria-label") === "Plugins");
  must(pluginsTable, "plugins table missing");
  const prow = pluginsTable.querySelector("tbody tr");
  const pmenu = prow.querySelector("button[aria-label^='Actions for']");
  must(pmenu, "plugin row menu missing");
  pmenu.click();
  await wait();
  const items = [...prow.querySelectorAll("[role=menuitem]")].map((x) => x.textContent);
  must(items.join() === "Open details,Uninstall,Delete", "store package menu: " + items.join());
  [...prow.querySelectorAll("[role=menuitem]")].find((x) => x.textContent === "Delete").click();
  await wait();
  must(confirms.some((c) => c.startsWith("Delete Calendar One?")), "delete did not ask first: " + confirms.join("; "));
  must(sent.includes("DELETE /api/plugins/cal-one?purge=1"), "purge delete not sent: " + sent.join("; "));

  // A build without a store (501) shows no card at all.
  state = offState;
  storeStatus = 501;
  await w.pluginsTab(box);
  await wait();
  must(!cardTitle(box), "store card shown although the API answered 501");

  console.log("store-card tests passed");
})().catch((e) => { console.error("FAIL: " + e.message); process.exit(1); });
