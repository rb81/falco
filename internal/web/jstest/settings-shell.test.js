// Node test for the full-screen Settings workspace (settingsView in
// settings.js): the two-pane shell with its rail and back link, the quiet
// Technical toggle that swaps a raw-backed tab for its read-only JSON, the
// page-head action slot a tab fills with its main action, and the single
// error box a dead server leaves on a page (one box, one Retry, follow-up
// failures folded in as compact lines). It needs the jsdom package; without
// it the test prints "skipped" and passes (see voice-tab.test.js for
// FALCO_JSDOM).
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
const files = ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "ui-markdown.js", "settings-common.js", "settings-agent.js", "settings-models.js", "settings-providers.js", "settings-workers.js", "settings-tools.js", "settings-accounts.js", "settings-reading.js", "settings-file-accounts.js", "settings-plugins.js", "settings-skills.js", "settings-memory.js", "settings-usage.js", "settings-updates.js", "settings-voice-model.js", "settings-voice-remote.js", "settings-voice.js", "settings-advanced.js", "settings-search.js", "settings-backup.js", "settings.js"];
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

  // The update review page: #/settings/updates/<id> renders the review outside
  // the tab shell, updates through the upgrade endpoint and returns to where
  // it was opened from.
  const calls = [];
  w.api = async (method, p, b) => {
    calls.push(method + " " + p);
    if (p === "/api/adapters") return { ok: true, status: 200, data: { adapters: [] } };
    if (p === "/api/updates") return { ok: true, status: 200, data: { updates: [
      { id: "p1", name: "Main", update: { version: "1.6.1", current: "1.3.0", adds: ["read contacts"], blocked: "" } },
    ] } };
    if (method === "POST" && p === "/api/instances/p1/upgrade") return { ok: true, status: 200, data: {} };
    return { ok: false, status: 500, data: { error: "unexpected " + p } };
  };
  w.location.hash = "#/settings/providers";
  ev("openUpdateReview('p1')");
  check(w.location.hash === "#/settings/updates/p1", "openUpdateReview opens the review page: " + w.location.hash);
  const upRoot = w.document.createElement("div");
  w.document.body.append(upRoot);
  await w.settingsView(upRoot, "updates", "p1");
  check(!upRoot.querySelector(".settings-shell"), "the review page renders outside the tab shell");
  check(upRoot.querySelector(".page-head h1").textContent === "Update Main", "the review page titles the update");
  check(upRoot.querySelector("a.back").getAttribute("href") === "#/settings/providers", "the back link returns to where the review was opened");
  const utext = upRoot.textContent;
  check(utext.includes("1.3.0") && utext.includes("1.6.1") && utext.includes("read contacts"), "the review shows the version change and the new access: " + utext);
  await new Promise((ok) => setTimeout(ok, 20));
  check(w.document.activeElement.textContent === "Cancel", "new access focuses the way back, not Update");
  [...upRoot.querySelectorAll("button")].find((b) => b.textContent === "Update").click();
  await new Promise((ok) => setTimeout(ok, 20));
  check(calls.includes("POST /api/instances/p1/upgrade"), "Update calls the upgrade endpoint: " + calls);
  check(w.location.hash === "#/settings/providers", "a saved update returns to where the review was opened: " + w.location.hash);

  // An update that is no longer waiting says so instead of showing a form.
  w.api = async (method, p) => {
    if (p === "/api/updates") return { ok: true, status: 200, data: { updates: [] } };
    return { ok: false, status: 500, data: { error: "unexpected " + p } };
  };
  const goneRoot = w.document.createElement("div");
  w.document.body.append(goneRoot);
  await w.settingsView(goneRoot, "updates", "p1");
  check(goneRoot.textContent.includes("no longer waiting"), "a withdrawn update is explained: " + goneRoot.textContent);

  // A dead server shows ONE error box on a settings page (docs/design-language.md):
  // the tab's failed load and the updates check fold into the same box, the
  // box replaces the content below it (no half-rendered tab under it), and
  // Retry reloads the whole page without stacking a second box.
  w.api = async () => ({ ok: false, status: 0, data: { error: "Cannot reach the server." } });
  const deadRoot = w.document.createElement("div");
  w.document.body.append(deadRoot);
  await w.settingsView(deadRoot, "usage");
  let boxes = deadRoot.querySelectorAll(".notice.bad");
  check(boxes.length === 1, "a dead server stacks error boxes: " + boxes.length);
  check(/Could not load this page\./.test(deadRoot.textContent), "the box names the failed page: " + deadRoot.textContent);
  check(/Cannot reach the server\./.test(deadRoot.textContent), "the box carries the reason: " + deadRoot.textContent);
  check(!deadRoot.querySelector(".err-lines"), "a same-reason follow-up added a compact line");
  const deadBody = deadRoot.querySelector(".panel-body");
  check(deadBody && deadBody.hidden, "the tab content still shows under the error box");
  const deadRetry = [...deadRoot.querySelectorAll("button")].find((b) => b.textContent === "Retry");
  check(deadRetry, "the single box carries Retry");
  deadRetry.click();
  await new Promise((ok) => setTimeout(ok, 20));
  boxes = deadRoot.querySelectorAll(".notice.bad");
  check(boxes.length === 1, "Retry stacked a second box: " + boxes.length);
  check(deadBody.hidden, "Retry revealed the content while the server is still down");

  // The server comes back: Retry reloads the page, the box clears and the
  // tab content returns. (The box was re-rendered by the first Retry, so the
  // button is found again.)
  w.api = async (method, p) => {
    if (p === "/api/usage") return { ok: true, status: 200, data: usage };
    if (p === "/api/updates") return { ok: true, status: 200, data: { updates: [] } };
    return { ok: false, status: 500, data: { error: "unexpected " + p } };
  };
  [...deadRoot.querySelectorAll("button")].find((b) => b.textContent === "Retry").click();
  await new Promise((ok) => setTimeout(ok, 20));
  check(!deadRoot.querySelector(".notice.bad"), "the box did not clear after a successful Retry: " + deadRoot.textContent);
  check(!deadBody.hidden && /Overview/.test(deadBody.textContent), "the tab content did not return after Retry: " + deadBody.textContent);

  // A follow-up failure with a different reason folds into the same box as a
  // compact line, without its own Retry button.
  w.api = async (method, p) => (p === "/api/updates"
    ? { ok: false, status: 500, data: { error: "updates broke" } }
    : { ok: false, status: 0, data: { error: "Cannot reach the server." } });
  const diffRoot = w.document.createElement("div");
  w.document.body.append(diffRoot);
  await w.settingsView(diffRoot, "usage");
  boxes = diffRoot.querySelectorAll(".notice.bad");
  check(boxes.length === 1, "a different-reason failure stacked a second box: " + boxes.length);
  check(/Also could not load updates\./.test(diffRoot.textContent), "the different-reason failure is not a compact line: " + diffRoot.textContent);
  check([...diffRoot.querySelectorAll("button")].filter((b) => b.textContent === "Retry").length === 1, "the compact line grew its own Retry");
  check(diffRoot.querySelector(".panel-body").hidden, "the content shows under a boxed error");

  console.log("settings-shell.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error("FAIL: " + (e && e.stack || e)); process.exit(1); });
