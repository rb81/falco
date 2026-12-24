// Node test for the full-screen Settings workspace (settingsView in
// settings.js): the two-pane shell with its rail and back link, the quiet
// Technical toggle that swaps a raw-backed tab for its read-only JSON, and the
// page-head action slot a tab fills with its main action. It needs the jsdom
// package; without it the test prints "skipped" and passes (see
// voice-tab.test.js for FALCO_JSDOM).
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
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><p id="view-title"></p><div id="top-actions"></div><div id="top-state"></div><div id="root"></div></body>', { runScripts: "outside-only", pretendToBeVisual: true });
const w = dom.window;
const ctx = dom.getInternalVMContext();
const files = ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "ui-markdown.js", "settings-common.js", "settings-agent.js", "settings-models.js", "settings-providers.js", "settings-workers.js", "settings-tools.js", "settings-accounts.js", "settings-file-accounts.js", "settings-plugins.js", "settings-skills.js", "settings-memory.js", "settings-usage.js", "settings-updates.js", "settings-voice-model.js", "settings-voice-remote.js", "settings-voice.js", "settings-advanced.js", "settings-search.js", "settings.js"];
for (const f of files) new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

const usage = {
  total_cost_usd: 1.5,
  agent: { tool_calls: 3, models: [{ model: "m1", calls: 2, input_tokens: 100, output_tokens: 50, cost_usd: 0.5 }] },
  workers: [], workers_total: 0,
};
w.api = async (method, p) => {
  if (p === "/api/adapters") return { ok: true, status: 200, data: { adapters: [] } };
  if (p === "/api/updates") return { ok: true, status: 200, data: { updates: [] } };
  if (p === "/api/usage") return { ok: true, status: 200, data: usage };
  return { ok: false, status: 500, data: { error: "unexpected " + p } };
};

(async () => {
  const root = w.document.getElementById("root");
  const ev = (code) => new vm.Script(code).runInContext(ctx);

  // The shell: a rail with the back link and the tabs, and the content stage.
  await w.settingsView(root, "usage");
  const shell = root.querySelector(".settings-shell");
  check(shell, "settingsView renders the two-pane shell");
  const rail = shell.querySelector(".settings-rail");
  const stage = shell.querySelector(".settings-stage-wrap .settings-stage");
  check(rail && stage, "the shell has a navigation rail and a content stage");
  check(rail.querySelector(".tabs") && rail.querySelectorAll(".tab").length > 5, "the rail holds the tab list");
  const back = rail.querySelector(".settings-back");
  check(back && back.getAttribute("href") === "#/chat", "the back link returns to #/chat by default");
  check(stage.querySelector(".tabpanel") && stage.querySelector("h1").textContent === "Usage", "the stage holds the tab panel and its page head");
  check(!root.querySelector(".subtabs"), "no horizontal sub-tab strip is rendered");

  // The Technical toggle swaps the tab for its raw JSON and back.
  const tech = stage.querySelector(".technical-toggle");
  check(tech && tech.getAttribute("aria-pressed") === "false", "a raw-backed tab has a quiet Technical toggle");
  check(stage.textContent.includes("Overview"), "the tab content shows first");
  tech.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  await new Promise((ok) => setTimeout(ok, 20));
  check(tech.getAttribute("aria-pressed") === "true", "the toggle reports its pressed state");
  check(stage.textContent.includes("Raw data"), "the toggle shows the read-only raw JSON");
  check(stage.textContent.includes("Endpoint: /api/usage"), "the raw view names its endpoint");
  tech.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  await new Promise((ok) => setTimeout(ok, 20));
  check(tech.getAttribute("aria-pressed") === "false" && stage.textContent.includes("Overview"), "the toggle returns to the tab content");

  // A tab without raw data has no toggle.
  await w.settingsView(root, "advanced");
  check(!root.querySelector(".technical-toggle"), "a tab without raw data has no Technical toggle");

  // The page-head action slot: a tab places its main action there.
  await w.settingsView(root, "usage");
  ev("setSettingsHeadAction(h('a', { class: 'btn primary', href: '#/settings/providers/new' }, 'Add provider'))");
  const headAction = root.querySelector(".page-head .row a.btn.primary");
  check(headAction && headAction.textContent === "Add provider", "a tab's main action sits in the page head");

  console.log("settings-shell.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error("FAIL: " + (e && e.stack || e)); process.exit(1); });
