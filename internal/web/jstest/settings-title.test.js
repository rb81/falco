// Node test for settings titles: the top bar says just "Settings" on every
// settings page (route() in app.js), the page head carries the tab's own title,
// and the window title names both. It needs the jsdom package; without it the
// test prints "skipped" and passes.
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
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><p id="view-title"></p><div id="top-actions"></div><div id="top-state"></div><div id="root"></div></body>', { runScripts: "outside-only" });
const w = dom.window;
const ctx = dom.getInternalVMContext();
const files = ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-agent.js", "settings-models.js", "settings-providers.js", "settings-workers.js", "settings-tools.js", "settings-accounts.js", "settings-reading.js", "settings-file-accounts.js", "settings-plugins.js", "settings-skills.js", "settings-memory.js", "settings-usage.js", "settings-updates.js", "settings-voice-model.js", "settings-voice-remote.js", "settings-voice.js", "settings-advanced.js", "settings-search.js", "settings-backup.js", "settings.js"];
for (const f of files) new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

// A failing API is enough: each tab shows its own error and the headings stay.
w.api = async () => ({ ok: false, status: 500, data: { error: "x" } });
w.fetch = async () => ({ ok: false, status: 500, json: async () => ({}), text: async () => "" });

(async () => {
  // app.js starts the whole shell when loaded, so check route() by its source:
  // every settings page gets the same fixed top bar title.
  const app = fs.readFileSync(path.join(dir, "app.js"), "utf8");
  check(/setTop\("Settings", \[h\("a", \{ class: "btn ghost settings-back-top"/.test(app), "route() sets the top bar to Settings with the narrow back link");
  check(/cleanup = await settingsView\(main, parts\[1\], parts\[2\]\)/.test(app), "route() hands the settings path parts to settingsView");
  check(/classList\.toggle\("settings-mode", id === "settings"\)/.test(app), "route() toggles the full-screen settings mode");
  w.document.getElementById("view-title").textContent = "Settings";
  const ev = (code) => new vm.Script(code).runInContext(ctx);
  const tabs = ev("settingsTabs([])").map((t) => [t.id, t.label]);
  check(tabs.length > 5, "settings has several tabs");
  for (const [id, label] of tabs) {
    const root = w.document.getElementById("root");
    await w.settingsView(root, id);
    check(w.document.getElementById("view-title").textContent === "Settings", id + ": top bar says Settings");
    check(root.querySelectorAll("h1").length === 1 && root.querySelector("h1").textContent === label, id + ": page head shows " + label);
    check(w.document.title === label + " · Settings · Falco", id + ": window title is " + w.document.title);
    check(root.querySelector(".settings-shell") && root.querySelector(".settings-rail") && root.querySelector(".settings-stage"), id + ": two-pane workspace shell");
    check(root.querySelector(".settings-back") && root.querySelector(".settings-back").getAttribute("href"), id + ": rail has a back link");
    check(!root.querySelector(".applied"), id + ": no blanket applied banner");
    const tech = root.querySelector(".technical-toggle");
    const tab = ev("settingsTabs([])").find((t) => t.id === id);
    check(!!tech === !!tab.raw, id + ": Technical toggle exactly on raw-backed tabs");
  }
  console.log("settings-title.test.js: " + n + " checks passed");
  process.exit(0);
})();
