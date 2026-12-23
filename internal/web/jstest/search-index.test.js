// This test checks search-index consent, incomplete coverage messages and the
// per-source piece breakdown (including the built-in help files).
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><main></main><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-search.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const state = { enabled: true, paused: false, provider: "inference", provider_instance: "p1", provider_model: "m1",
  provider_consent_at: 1, provider_consent_valid: false, consent_text: "Accept chat text", consent_kinds: ["Chat messages"],
  models: [{ id: "local", name: "Local", dims: [1], present: true }], model: "local", dims: 1, threads: 2, reindex_threads: 2,
  engine: "ready", total: 5, done: 3, pending: 2, skipped: 0, failed: 0, chat_pending: 2, chat_failed: 1, chat_skipped: 0,
  source_pending: 0, source_failed: 0, source_truncated: 0, mail_indexed: 0, mail_total: 0,
  pieces_by_kind: [{ kind: "help", total: 3, done: 1, pending: 2, skipped: 0, failed: 0 },
    { kind: "library", total: 2, done: 2, pending: 0, skipped: 0, failed: 0 }] };
w.api = async (_m, p) => ({ ok: true, data: p === "/api/embeddings" || p === "/api/embeddings/retry" ? state : [] });
(async () => {
  const box = w.document.querySelector("main");
  const stop = await w.searchTab(box);
  const text = box.textContent;
  if (!text.includes("Consent must be renewed") || !text.includes("Chat messages") ||
      !text.includes("chat turn could not be indexed") || !text.includes("Retry failed")) {
    throw new Error("consent or incomplete coverage is not shown");
  }
  if (!text.includes("Pieces by source") || !text.includes("Built-in help files") ||
      !text.includes("1 of 3 embedded") || !text.includes("2 waiting") ||
      !text.includes("Library files") || !text.includes("2 of 2 embedded")) {
    throw new Error("the per-source piece breakdown is not shown");
  }
  const speedInput = [...box.querySelectorAll("input[type=number]")][0];
  speedInput.value = "4";
  // Trigger a refresh via a fake polling cycle by clicking Retry failed.
  const retryBtn = [...box.querySelectorAll("button")].find((b) => b.textContent === "Retry failed");
  retryBtn.click();
  await new Promise((r) => setTimeout(r, 20));
  if ([...box.querySelectorAll("input[type=number]")][0] !== speedInput || speedInput.value !== "4") {
    throw new Error("speedCard input was replaced or wiped during refresh");
  }
  if (typeof stop === "function") stop();
  console.log("ok: consent, coverage, per-source pieces, and preserved inputs");
  process.exit(0);
})().catch((err) => { console.error(err); process.exit(1); });
