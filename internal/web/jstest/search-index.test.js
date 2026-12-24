// This test checks search-index consent, incomplete coverage messages, the
// per-source piece breakdown (including the built-in help files), the three
// card order, that the provider save button submits its form (the button used
// to sit outside it and did nothing), and that polling never wipes typed input.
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
const wait = (ms) => new Promise((r) => setTimeout(r, ms || 20));
w.confirmDialog = async () => true;
(async () => {
  const puts = [];
  w.api = async (m, p, b) => {
    if (m === "PUT") { puts.push({ p, b }); return { ok: true, data: state }; }
    if (p === "/api/embeddings/provider/test") return { ok: true, data: { dims: 1, latency_ms: 5, chunks: 3, seconds: 60 } };
    if (p === "/api/embeddings/providers") return { ok: true, data: [{ id: "p1", name: "Main" }] };
    if (p === "/api/embeddings/providers/p1/models") return { ok: true, data: ["m1"] };
    return { ok: true, data: p === "/api/embeddings" || p === "/api/embeddings/retry" ? state : [] };
  };
  const box = w.document.querySelector("main");
  const stop = await w.searchTab(box);
  await wait();
  const text = box.textContent;
  if (!text.includes("Consent must be renewed") || !text.includes("Chat messages") ||
      !text.includes("chat turn could not be indexed") || !text.includes("Retry failed")) {
    throw new Error("consent or incomplete coverage is not shown");
  }
  // The page reads top to bottom in three parts: Search by meaning (with only
  // the active mode's controls inside), Index status with the per-source
  // breakdown, and Performance.
  const titles = [...box.querySelectorAll(".card h3")].map((h) => h.textContent);
  if (titles.join("|") !== "Search by meaning|Index status|Performance") {
    throw new Error("the cards are out of order: " + titles.join("|"));
  }
  // The mode select shows the saved mode, and the provider's own controls sit
  // inside the one card.
  const modeBtn = [...box.querySelectorAll("button[aria-label]")].find((b) => b.getAttribute("aria-label") === "Where embeddings run");
  if (!modeBtn || !/Inference provider/.test(modeBtn.textContent)) throw new Error("the mode select does not show the saved mode");
  if (!/Text is sent to p1 \(m1\)/.test(text)) throw new Error("the active provider is not named");
  // Directions point at the Providers page, with a link (they used to say
  // "under Inference", a tab that does not exist).
  const provLink = [...box.querySelectorAll("a")].find((a) => a.getAttribute("href") === "#/settings/providers");
  if (!provLink || !/Providers/.test(text)) throw new Error("directions do not link to the Providers page");
  // The provider save button submits its form: test, agree, save (the button
  // used to sit outside the form and clicking it did nothing).
  const form = box.querySelector('form[aria-label="Search by meaning"]');
  const testBtn = [...form.querySelectorAll("button")].find((b) => b.textContent === "Test");
  testBtn.click();
  await wait();
  const agree = form.querySelector("input[type=checkbox]");
  agree.checked = true;
  agree.dispatchEvent(new w.Event("change", { bubbles: true }));
  const saveBtn = [...form.querySelectorAll("button")].find((b) => b.textContent === "Save changes");
  if (!saveBtn || saveBtn.disabled) throw new Error("the provider save button stays disabled after a passed test and agreement");
  saveBtn.click();
  await wait();
  if (!puts.some((x) => x.p === "/api/embeddings" && x.b && x.b.provider === "inference" && x.b.choice && x.b.choice.consent === true)) {
    throw new Error("clicking the provider save button did not submit the form: " + JSON.stringify(puts));
  }
  // The per-source breakdown is a neat table under its own section head.
  const piecesHead = [...box.querySelectorAll(".section-head h2")].find((h) => h.textContent === "Pieces by source");
  const piecesTable = box.querySelector("table[aria-label='Pieces by source']");
  if (!piecesHead || !piecesTable) {
    throw new Error("the per-source breakdown has no section head or table");
  }
  const ptext = piecesTable.textContent;
  const pheads = [...piecesTable.querySelectorAll("th")].map((th) => th.textContent);
  if (!ptext.includes("Built-in help files") || !ptext.includes("1 of 3") ||
      !ptext.includes("Library files") || !ptext.includes("2 of 2") ||
      pheads.join("|") !== "Source|Embedded|Waiting") {
    throw new Error("the per-source piece breakdown is not shown: " + pheads.join("|") + " / " + ptext);
  }
  const speedInput = [...box.querySelectorAll("input[type=number]")][0];
  speedInput.value = "4";
  // Trigger a refresh via a fake polling cycle by clicking Retry failed.
  const retryBtn = [...box.querySelectorAll("button")].find((b) => b.textContent === "Retry failed");
  retryBtn.click();
  await wait();
  if ([...box.querySelectorAll("input[type=number]")][0] !== speedInput || speedInput.value !== "4") {
    throw new Error("speedCard input was replaced or wiped during refresh");
  }
  if (typeof stop === "function") stop();

  // With the model on this computer chosen, the same three parts show, the
  // local controls inside the first card, and the pieces table directly under
  // the Index status card, gaining a Failed column only when a row needs it.
  const local = Object.assign({}, state, { provider: "local", provider_consent_valid: false, engine_supported: true, engine_ready: true,
    pieces_by_kind: [{ kind: "help", total: 3, done: 1, pending: 0, skipped: 0, failed: 2 },
      { kind: "library", total: 2, done: 2, pending: 0, skipped: 0, failed: 0 }] });
  w.api = async (_m, p) => ({ ok: true, data: p === "/api/embeddings" ? local : [] });
  const box2 = w.document.createElement("div");
  w.document.body.append(box2);
  const stop2 = await w.searchTab(box2);
  await wait();
  const titles2 = [...box2.querySelectorAll(".card h3")].map((h) => h.textContent);
  if (titles2.join("|") !== "Search by meaning|Index status|Performance") {
    throw new Error("the local cards are out of order: " + titles2.join("|"));
  }
  const text2 = box2.textContent;
  if (!/Vector size/.test(text2) || !/Ready/.test(text2)) throw new Error("the local mode does not show its model, vector size and download state");
  const modeBtn2 = [...box2.querySelectorAll("button[aria-label]")].find((b) => b.getAttribute("aria-label") === "Where embeddings run");
  if (!modeBtn2 || !/This computer/.test(modeBtn2.textContent)) throw new Error("the mode select does not show the local mode");
  const table2 = box2.querySelector("table[aria-label='Pieces by source']");
  const pheads2 = table2 ? [...table2.querySelectorAll("th")].map((th) => th.textContent) : [];
  if (pheads2.join("|") !== "Source|Embedded|Failed") {
    throw new Error("the conditional pieces columns are wrong: " + pheads2.join("|"));
  }
  const piecesHead2 = [...box2.querySelectorAll(".section-head h2")].find((h) => h.textContent === "Pieces by source");
  const piecesSec = piecesHead2 && piecesHead2.closest("section");
  if (!piecesSec || !piecesSec.previousElementSibling || !piecesSec.previousElementSibling.querySelector("h3") ||
      piecesSec.previousElementSibling.querySelector("h3").textContent !== "Index status") {
    throw new Error("the pieces table does not sit directly under the Index status card");
  }
  if (typeof stop2 === "function") stop2();
  console.log("ok: consent, coverage, per-source pieces, card order, form submit, and preserved inputs");
  process.exit(0);
})().catch((err) => { console.error(err); process.exit(1); });
