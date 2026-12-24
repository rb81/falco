// Node test that renders the Plugins tab and the Providers and Worker
// presets sections in jsdom and checks their shapes: plugins and providers are
// cards with facts and actions, worker presets are two tables (built-in and
// own) whose rows open the preset's page. It needs the jsdom package; without
// it the test prints "skipped" and passes (see voice-tab.test.js for FALCO_JSDOM).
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
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-updates.js", "settings-models.js", "settings-providers.js", "settings-workers.js", "settings-plugins.js", "pages.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
new vm.Script("let settingsRefreshTabs = async () => {};").runInContext(ctx); // settings.js owns it
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const text = (el) => el.textContent.replace(/\s+/g, " ");
const btns = (c) => [...c.querySelectorAll("button")].map((b) => b.textContent);

const plugins = [
  { id: "a", name: "Alpha", adapter: "voice", version: "1.0.0", protected: true, official: true, installed: true, purpose: "A long purpose sentence that a table cell would have cut off, shown in full here.", outdated: 2 },
  { id: "b", name: "Beta", adapter: "calendar", version: "2.0.0", protected: false, official: true, installed: false, purpose: "Beta purpose." },
  { id: "c", name: "Gamma", adapter: "mcp", author: "Ada", author_url: "https://example.com/ada", version: "1.1.0", protected: false, installed: true, purpose: "Gamma purpose." },
];
const models = {
  providers: [
    { id: "p1", name: "Main", enabled: true, settings: { base_url: "https://api.example.com/v1" }, configured_secrets: ["key"], deletable: true, update: { version: "1.6.1", current: "1.3.0", adds: [] } },
    { id: "p2", name: "Local", enabled: false, settings: {}, configured_secrets: [], deletable: false },
  ],
  worker_models: [{ name: "general", mode: "agent", built_in: true, notes: "General-purpose worker." }, { name: "fast", model: "m-1", mode: "one-shot", capabilities: [], model_outputs: ["image"] }],
  roles: {},
};
w.api = async (m, p) => ({ ok: true, status: 200, data: p === "/api/plugins" ? { plugins } : models });

(async () => {
  const box = w.document.createElement("div");
  w.document.body.append(box);
  await w.pluginsTab(box);
  const pluginRows = box.querySelectorAll("tbody tr");
  check(box.querySelector("table") && pluginRows.length === 3, "plugins are a table");
  // Every row opens the plugin's page by click and holds one menu: Open
  // details first for an installed plugin, then Install, or Delete last.
  const labels = (r) => [...r.querySelectorAll("button")].map((b) => b.getAttribute("aria-label"));
  check(/2 accounts need updates/.test(text(pluginRows[0])) && labels(pluginRows[0]).join() === "Actions for Alpha", "required plugin shows its update signal and one menu");
  check(labels(pluginRows[1]).join() === "Actions for Beta", "not-installed row has one menu with Install");
  check(labels(pluginRows[2]).join() === "Actions for Gamma" && /third party/.test(text(pluginRows[2])), "third-party row has one menu with Open details and Delete");
  check([...pluginRows].every((r) => r.classList.contains("clickable")), "plugin rows open their page on click");

  // Upload review: an in-page screen at #/settings/plugins/upload. Blocked
  // packages offer no Install; others install or discard, and leaving the page
  // without deciding discards the staged upload.
  const calls = [];
  const review = { name: "Zed", version: "1.0.0", author: "Zoe", repo: "javascript:alert(1)", published: "2026-01-01", licence: "MIT", digest: "sha256:abcdef0123456789", replaces: "0.9.0",
    permissions: [{ kind: "Network", detail: "api.example.com", risk: "high" }, { kind: "Storage", detail: "own data", risk: "low" }],
    findings: [{ severity: "warn", text: "Warn text" }, { severity: "block", text: "Block text" }], blocked: false };
  w.api = async (m, p, b, t) => { calls.push([m, p, t]); return { ok: true, status: m === "DELETE" ? 204 : 200, data: {} }; };
  const tick = () => new Promise((r) => setTimeout(r, 0));
  const stage = () => new vm.Script("stagedUpload = { file: 'z.zip', token: 'tok', review: " + JSON.stringify(review) + " };").runInContext(ctx);
  const ubox = w.document.createElement("div");
  w.document.body.append(ubox);
  new vm.Script("stagedUpload = null;").runInContext(ctx);
  await w.pluginPage(ubox, "upload");
  check(/No plugin file is waiting/.test(text(ubox)), "the upload page without a staged file explains how to start");
  stage();
  let cleanup = await w.pluginPage(ubox, "upload");
  check(/Zoe/.test(text(ubox)) && /MIT/.test(text(ubox)) && /replaces the installed version 0\.9\.0/.test(text(ubox)) && /abcdef0123456789/.test(text(ubox)), "review shows facts, with the full fingerprint");
  check(!ubox.querySelector("a[href^='javascript']") && /Not a valid https link/.test(text(ubox)), "non-https repo is not linked");
  check(ubox.querySelector("table") && ubox.querySelectorAll("tr.risk-high").length === 1 && /Blocked/.test(text(ubox)) && /Warnings/.test(text(ubox)), "permissions table and findings");
  [...ubox.querySelectorAll("button")].find((b) => b.textContent === "Install").click();
  await tick(); await tick();
  check(calls.some((c) => c[1] === "/api/plugins/upload/tok/confirm") && !calls.some((c) => c[0] === "DELETE"), "install confirms and does not discard");
  check(w.location.hash === "#/settings/plugins", "install returns to the list: " + w.location.hash);
  calls.length = 0;
  stage();
  cleanup = await w.pluginPage(ubox, "upload");
  [...ubox.querySelectorAll("button")].find((b) => b.textContent === "Cancel").click();
  await tick(); await tick();
  check(calls.some((c) => c[0] === "DELETE" && c[1] === "/api/plugins/upload/tok"), "cancel discards the staged upload");
  calls.length = 0;
  stage();
  cleanup = await w.pluginPage(ubox, "upload");
  cleanup();
  await tick();
  check(calls.some((c) => c[0] === "DELETE" && c[1] === "/api/plugins/upload/tok"), "leaving the page discards the staged upload");
  review.blocked = true;
  stage();
  await w.pluginPage(ubox, "upload");
  check(btns(ubox).filter((t) => t === "Install").length === 0 && /blocked this plugin/.test(text(ubox)), "blocked review has no Install");
  review.blocked = false;
  new vm.Script("stagedUpload = null;").runInContext(ctx);
  w.location.hash = "";
  w.api = async (m, p) => ({ ok: true, status: 200, data: p === "/api/plugins" ? { plugins } : models });

  // Providers: one collection table whose rows open the provider's own page.
  const mbox = w.document.createElement("div");
  w.document.body.append(mbox);
  await w.providersTab(mbox);
  check(mbox.querySelector("table") && /Connected providers/.test(text(mbox)), "providers are a collection table under their section head");
  const prows = [...mbox.querySelectorAll("tbody tr")];
  check(prows.length === 2, "one row per provider");
  check(/Main/.test(text(prows[0])) && /https:\/\/api\.example\.com\/v1/.test(text(prows[0])) && /Saved/.test(text(prows[0])) &&
    /Enabled/.test(text(prows[0])) && /Update available/.test(text(prows[0])),
  "the row shows name, endpoint, key state and status pills: " + text(prows[0]));
  check(/Local/.test(text(prows[1])) && /Not set/.test(text(prows[1])) && /Off/.test(text(prows[1])), "the disabled provider without key or endpoint: " + text(prows[1]));
  check(!text(mbox).includes("fast") && !text(mbox).includes("general"), "worker presets are not on the Providers page");
  prows[0].click();
  check(w.location.hash === "#/settings/providers/p1", "clicking a row opens the provider's page: " + w.location.hash);
  w.location.hash = "";

  // The provider's own page edits name, address and key inline and saves them.
  const puts = [];
  w.api = async (m, p, b) => {
    if (m === "PUT" && p.startsWith("/api/providers/")) { puts.push({ p, b }); return { ok: true, status: 200, data: {} }; }
    return { ok: true, status: 200, data: p === "/api/plugins" ? { plugins } : models };
  };
  await w.providerPage(mbox, "p1");
  check(w.document.title === "Main · Providers · Settings · Falco", "the page sets the window title: " + w.document.title);
  const backLink = mbox.querySelector("a.back");
  check(backLink && backLink.getAttribute("href") === "#/settings/providers", "the page has a back link to the list");
  const nameInput = [...mbox.querySelectorAll("input")].find((i) => i.value === "Main");
  check(!!nameInput, "the name edits inline, starting from the saved name");
  const addrInput = mbox.querySelector('input[type="url"]');
  check(addrInput && addrInput.value === "https://api.example.com/v1", "the address edits inline: " + (addrInput && addrInput.value));
  check(mbox.querySelector("[role=switch]") && /Enabled/.test(text(mbox)), "the page carries the Enabled switch");
  check(/Saved\. Leave empty to keep it\./.test(text(mbox)), "the key field words the saved state: " + text(mbox));
  check([...mbox.querySelectorAll(".card-foot button")].map((b) => b.textContent).join(",") === "Remove,Update,Save changes",
    "the foot keeps Remove far left, then Update and Save changes: " + text(mbox.querySelector(".card-foot")));
  // Saving a changed name sends it; the trust box stays hidden while the
  // address is unchanged.
  nameInput.value = "Renamed";
  mbox.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await new Promise((r) => setTimeout(r, 25));
  check(puts.length === 1 && puts[0].p === "/api/providers/p1" && puts[0].b.name === "Renamed" && !("base_url" in puts[0].b),
    "saving sends the changed name only: " + JSON.stringify(puts));
  // A changed address needs the trust confirmation before it is sent.
  const addr2 = mbox.querySelector('input[type="url"]');
  addr2.value = "https://other.example.com/v1";
  addr2.dispatchEvent(new w.Event("input", { bubbles: true }));
  const trustBox1 = [...mbox.querySelectorAll(".check")].find((c) => /I trust other\.example\.com/.test(text(c)));
  check(!!trustBox1 && !trustBox1.hidden, "changing the address shows the trust confirmation");
  mbox.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await new Promise((r) => setTimeout(r, 25));
  check(puts.length === 1, "an untrusted address change is not sent: " + JSON.stringify(puts));
  check(/Please confirm you trust this address/.test(text(mbox)), "the missing trust confirmation is explained");
  w.api = async (m, p) => ({ ok: true, status: 200, data: p === "/api/plugins" ? { plugins } : models });
  const notes = w.document.createElement("div");
  notes.append(...w.noticeEls([{ id: "a", level: "warn", title: "T", text: "<b>x</b>", link: { label: "Go", href: "#/settings/models" } }, { id: "b", level: "info", title: "U", text: "u", link: { label: "Out", href: "https://example.org" } }]));
  check(notes.querySelectorAll(".notice").length === 2 && !notes.querySelector("b") && notes.querySelectorAll("a").length === 1, "notices are plain text and link only inside the app");
  const wbox = w.document.createElement("div");
  w.document.body.append(wbox);
  await w.workersTab(wbox);
  const wtables = [...wbox.querySelectorAll("table")];
  check(wtables.length === 2 && !wbox.querySelector(".card"), "worker presets are two tables, built-in and own");
  const builtRows = [...wtables[0].querySelectorAll("tbody tr")];
  const ownRows = [...wtables[1].querySelectorAll("tbody tr")];
  check(builtRows.length === 1 && /general/.test(text(builtRows[0])) && /The chat model/.test(text(builtRows[0])) &&
    /Built-in/.test(text(builtRows[0])) && /Default/.test(text(builtRows[0])), "the built-in row shows its name, model and Built-in and Default pills");
  check(ownRows.length === 1 && /fast/.test(text(ownRows[0])) && /m-1/.test(text(ownRows[0])) && /Can make images/.test(text(ownRows[0])),
    "the own row shows its name, model and the missed-media warning");
  check(wbox.querySelectorAll("button[aria-haspopup=menu]").length === 2 && /Add preset/.test(text(wbox)), "every row has one menu and the own section offers Add preset");
  ownRows[0].click();
  check(w.location.hash === "#/settings/workers/fast", "clicking a row opens the preset's page");
  let decided;
  const held = w.heldCard({
    id: 7, subject: "Report", body: "Please review", created_at: new Date().toISOString(),
    recipients: [{ identifier: "person@example.com" }],
    attachments: [{ source: "library", id: "file-1", name: "<img src=x>.pdf", size: 1234, mime: "application/pdf" }],
  }, (ok) => { decided = ok; });
  w.document.body.append(held);
  check(text(held).includes("<img src=x>.pdf") && !held.querySelector("img") &&
    /1,234 bytes; application\/pdf/.test(text(held)), "approval shows escaped exact filenames, byte counts and types");
  check(/changed or deleted source stops the send/.test(text(held)), "approval explains file-change failure");
  w.api = async () => ({ ok: false, status: 409, data: { error: "Attachment changed" } });
  const send = [...held.querySelectorAll("button")].find((b) => b.textContent === "Approve and send");
  send.focus();
  check(w.document.activeElement === send, "attachment approval uses a focusable native action");
  send.click();
  await tick();
  check(decided === false && held.querySelector('[role="alert"]') &&
    !send.disabled, "failed approval stays open, announces its error and reenables actions");
  const dcalls = [];
  w.api = async (m, p) => { dcalls.push(m + " " + p); return { ok: true, status: 204, data: {} }; };
  let said;
  const del = w.libraryDeleteCard({ id: 3, summary: 'Delete "<b>x</b>.txt" from the Library', created_at: new Date().toISOString() }, (ok) => { said = ok; });
  w.document.body.append(del);
  check(text(del).includes("<b>x</b>.txt") && !del.querySelector("b"), "library deletion shows the file name as text");
  [...del.querySelectorAll("button")].find((b) => b.textContent === "Delete the file").click();
  await tick();
  check(said === true && dcalls.join() === "POST /api/library-deletions/3/approve", "approving a library deletion calls the approve endpoint");
  [...del.querySelectorAll("button")].find((b) => b.textContent === "Keep the file").click();
  await tick();
  check(dcalls[1] === "POST /api/library-deletions/3/reject", "keeping the file calls the reject endpoint");
  const ed = w.libraryDeleteCard({ id: 4, kind: "edit", summary: "Replace the text of \"a.txt\" in the Library", preview: "<i>new</i> text", created_at: new Date().toISOString() }, (ok) => { said = ok; });
  w.document.body.append(ed);
  check(text(ed).includes("<i>new</i> text") && !ed.querySelector("i"), "library edit shows the proposed text as text");
  [...ed.querySelectorAll("button")].find((b) => b.textContent === "Apply the edit").click();
  await tick();
  check(dcalls[2] === "POST /api/library-deletions/4/approve", "applying an edit calls the approve endpoint");
  console.log("ok " + n + " checks");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
