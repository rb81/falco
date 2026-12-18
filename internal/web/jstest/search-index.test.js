// This test checks search-index consent and incomplete coverage messages.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><main></main></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-search.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const state = { enabled: true, paused: false, provider: "inference", provider_instance: "p1", provider_model: "m1",
  provider_consent_at: 1, provider_consent_valid: false, consent_text: "Accept chat text", consent_kinds: ["Chat messages"],
  models: [{ id: "local", name: "Local", dims: [1], present: true }], model: "local", dims: 1, threads: 2, reindex_threads: 2,
  engine: "ready", total: 0, done: 0, pending: 0, skipped: 0, failed: 0, chat_pending: 2, chat_failed: 1, chat_skipped: 0,
  source_pending: 0, source_failed: 0, source_truncated: 0, mail_indexed: 0, mail_total: 0 };
w.api = async (_m, p) => ({ ok: true, data: p === "/api/embeddings" ? state : [] });
(async () => {
  const box = w.document.querySelector("main");
  await w.searchTab(box);
  const text = box.textContent;
  if (!text.includes("Consent must be renewed") || !text.includes("Chat messages") ||
      !text.includes("Chat turns failed") || !text.includes("Retry failed")) {
    throw new Error("consent or incomplete coverage is not shown");
  }
  console.log("ok: consent and coverage shown");
  process.exit(0);
})().catch((err) => { console.error(err); process.exit(1); });
