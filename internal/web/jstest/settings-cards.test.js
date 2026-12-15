// Node test that renders the Plugins tab and the Providers and Task model
// presets sections in jsdom and checks that each record is a card with its
// facts and actions, not a table row. It needs the jsdom package; without it
// the test prints "skipped" and passes (see voice-tab.test.js for FALCO_JSDOM).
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
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window;
const ctx = dom.getInternalVMContext();
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-updates.js", "settings-models.js", "settings-plugins.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const text = (el) => el.textContent.replace(/\s+/g, " ");
const btns = (c) => [...c.querySelectorAll("button")].map((b) => b.textContent);

const plugins = [
  { id: "a", name: "Alpha", adapter: "voice", version: "1.0.0", protected: true, installed: true, purpose: "A long purpose sentence that a table cell would have cut off, shown in full here.", outdated: 2 },
  { id: "b", name: "Beta", adapter: "calendar", version: "2.0.0", protected: false, installed: false, purpose: "Beta purpose." },
  { id: "c", name: "Gamma", adapter: "mcp", version: "1.1.0", protected: false, installed: true, purpose: "Gamma purpose." },
];
const models = {
  providers: [
    { id: "p1", name: "Main", enabled: true, settings: { base_url: "https://api.example.com/v1" }, configured_secrets: ["key"], deletable: true, update: { version: "1.6.1", current: "1.3.0", adds: [] } },
    { id: "p2", name: "Local", enabled: false, settings: {}, configured_secrets: [], deletable: false },
  ],
  worker_models: [{ name: "fast", model: "m-1", mode: "one-shot", capabilities: [], model_outputs: ["image"] }],
  roles: {},
};
w.api = async (m, p) => ({ ok: true, status: 200, data: p === "/api/plugins" ? { plugins } : models });

(async () => {
  const box = w.document.createElement("div");
  w.document.body.append(box);
  await w.pluginsTab(box);
  check(!box.querySelector("table") && box.querySelectorAll(".record").length === 3, "plugins are cards");
  const alpha = box.querySelectorAll(".record")[0];
  check(/long purpose sentence .* shown in full/.test(text(alpha)) && /2 accounts need updates/.test(text(alpha)) && btns(alpha).length === 0, "built-in plugin shows its full purpose and no install action");
  check(btns(box.querySelectorAll(".record")[1]).join() === "Install" && btns(box.querySelectorAll(".record")[2]).join() === "Uninstall", "install and uninstall actions");

  const mbox = w.document.createElement("div");
  w.document.body.append(mbox);
  await w.modelsTab(mbox);
  const cards = [...mbox.querySelectorAll(".record")];
  const main = cards.find((c) => /Main/.test(text(c)));
  check(main && /Endpoint: api\.example\.com/.test(text(main)) && /Update available/.test(text(main)) && ["Turn off", "Update", "Change key", "Remove"].every((t) => btns(main).includes(t)), "provider card has endpoint, update pill and four actions");
  const local = cards.find((c) => /Local/.test(text(c)));
  check(local && /Endpoint: not set/.test(text(local)) && /No key/.test(text(local)) && !btns(local).includes("Remove"), "provider without key or endpoint");
  const fast = cards.find((c) => /fast/.test(text(c)));
  check(fast && /Model: m-1/.test(text(fast)) && fast.querySelector(".notice.warn") && /images/.test(text(fast)), "preset card shows the model and the media warning");
  console.log("ok " + n + " checks");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
