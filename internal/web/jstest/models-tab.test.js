// Node test for Settings > Models: the single page-level empty state when no
// provider is enabled (breakage B10: three identical "No provider yet" cards),
// the role cards with their explanations in help tooltips, and the context
// size box reporting a failed save inline instead of a toast alone. It needs
// the jsdom package; without it the test prints "skipped" and passes (see
// voice-tab.test.js for FALCO_JSDOM).
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (e) { console.log("skipped: jsdom is not installed"); process.exit(0); }

const dir = path.join(__dirname, "..", "static");
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext();
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-models.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const text = (el) => el.textContent.replace(/\s+/g, " ");
const wait = (ms) => new Promise((r) => setTimeout(r, ms || 25));
const box = () => { const b = w.document.createElement("div"); w.document.body.append(b); return b; };

const provider = { id: "p1", name: "Main", enabled: true, settings: { base_url: "https://api.example.com/v1" } };
let models = { providers: [], roles: {}, worker_models: [] };
let infoReply = { matched: true, matched_id: "m1", context_length: 128000, features: { tools: true } };
let windowReply = null; // when set, model-info answers with this window object
let putWindowReply = { ok: false, status: 500, data: { error: "cannot save size" } };
w.api = async (m, p, b) => {
  if (p === "/api/models") return { ok: true, status: 200, data: models };
  if (m === "POST" && p.endsWith("/list-models")) return { ok: true, status: 200, data: { models: [{ id: "m1" }] } };
  if (m === "GET" && p.startsWith("/api/model-info")) {
    return { ok: true, status: 200, data: windowReply ? Object.assign({}, infoReply, { window: windowReply }) : infoReply };
  }
  if (m === "PUT" && p === "/api/models/context-window") return putWindowReply;
  return { ok: true, status: 200, data: {} };
};

(async () => {
  // B10: with no enabled provider the page shows ONE empty state, not one per role.
  models = { providers: [Object.assign({}, provider, { enabled: false })], roles: {}, worker_models: [] };
  const b1 = box();
  await w.modelsTab(b1);
  check(b1.querySelectorAll(".card").length === 1, "no provider renders exactly one card, not one per role");
  check(/No provider yet/.test(text(b1)) && !/Chat model/.test(text(b1)), "the empty state replaces the role cards");
  const cta = [...b1.querySelectorAll("a")].find((a) => a.textContent === "Open Providers");
  check(cta && cta.getAttribute("href") === "#/settings/providers" && cta.className.includes("primary"), "the empty state carries the Open Providers primary call to action");

  // With a provider: three role cards, explanations in help tooltips.
  models = { providers: [provider], roles: { orchestrator: { instance_id: "p1", model: "m1", stream: true } }, worker_models: [] };
  const b2 = box();
  await w.modelsTab(b2);
  const cards = [...b2.querySelectorAll(".card")];
  check(cards.length === 3 && /Chat model/.test(text(cards[0])) && /Background task model/.test(text(cards[1])) && /Guardian model/.test(text(cards[2])),
    "three role cards with a provider: " + cards.map((c) => text(c.querySelector("h3"))));
  check(cards.every((c) => c.querySelector(".card-head .help-tip-btn")), "every role card carries its explanation as a help tooltip");
  check(b2.querySelectorAll(".field-head .help-tip-btn").length >= 3, "the Model field of each picker has a help tooltip");
  const streamRows = [...b2.querySelectorAll(".setting")].filter((d) => /Stream replies/.test(text(d)));
  check(streamRows.length === 3 && streamRows.every((d) => d.querySelector(".help-tip-btn")), "each Stream replies row carries a help tooltip");

  // The context size box reports a failed save inline (never a toast alone).
  windowReply = { source: "unknown", tokens: 8192, candidates: [] };
  const b3 = box();
  await w.modelsTab(b3);
  await wait(700); // the facts lookup debounces for 500 ms
  const saveBtn = [...b3.querySelectorAll("button")].find((b) => b.textContent === "Save" && b.closest(".field-row"));
  check(!!saveBtn, "the unknown context size offers the size box");
  check(/could not find this model's context size/.test(text(b3)), "the unknown size warns inline");
  saveBtn.click();
  await wait(30);
  const alert3 = b3.querySelector('[role="alert"]');
  check(alert3 && /cannot save size/.test(text(alert3)), "a failed context-size save shows an inline notice: " + (alert3 && text(alert3)));

  console.log("models-tab.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
