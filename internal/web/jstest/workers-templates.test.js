// Node test for Settings > Workers (the two preset tables and a preset's own
// page) and Settings > Advanced > Card templates (moved from the Skills tab).
// It checks the alphabetical sections with their count badges and one menu per
// row, the preset page (built-in read-only, the edit form's save and remove
// round-trips with the media locks and the save-anyway path, the not-found and
// no-provider notices, and that a preset named "new" stays reachable), the
// templates section (fold closed by default, delete through the menu with a
// confirmation, a failed delete shown inline, and a failed fetch that leaves
// the other sections alone), and that the Skills tab never fetches card
// templates. It needs the jsdom package; without it the test prints "skipped"
// and passes (see voice-tab.test.js for FALCO_JSDOM).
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
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-models.js", "settings-workers.js", "settings-advanced.js", "settings-skills.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const text = (el) => el.textContent.replace(/\s+/g, " ");
const wait = (ms) => new Promise((r) => setTimeout(r, ms || 25));
const toastEls = () => [...w.document.querySelectorAll(".toast")];
const toasts = () => toastEls().map((t) => text(t));
// newToasts lists the toasts that appeared since the before snapshot of
// elements (toasts live in two containers, so document order is not
// chronological, and the same words can appear twice).
const newToasts = (before) => toastEls().filter((t) => !before.includes(t)).map((t) => text(t));
const box = () => { const b = w.document.createElement("div"); w.document.body.append(b); return b; };
const menuItems = (root) => [...root.querySelectorAll('[role="menuitem"]')].map((b) => text(b));

// ---- fixtures and the api stub ------------------------------------------------
const provider = { id: "p1", name: "Main", enabled: true, settings: { base_url: "https://api.example.com/v1" } };
const builtIn = { name: "general", built_in: true, mode: "agent", capabilities: ["text"], inputs: [], notes: "General-purpose worker." };
const ownPreset = (name, extra) => Object.assign({ name, instance_id: "p1", model: "m-1", stream: true, mode: "agent", capabilities: ["text"], inputs: [], structured: "auto", notes: "", sort_order: 0, model_outputs: ["text"] }, extra);
let models = { providers: [provider], worker_models: [builtIn], roles: {} };
let calls = [], handler = null;
w.api = async (m, p, b) => {
  calls.push(m + " " + p + (b !== undefined ? " " + JSON.stringify(b) : ""));
  if (handler) { const r = handler(m, p, b); if (r) return r; }
  if (p === "/api/models") return { ok: true, status: 200, data: models };
  return { ok: true, status: 200, data: {} };
};
const called = (s) => calls.some((c) => c.startsWith(s));
let confirmTitle = null;
w.confirmDialog = async (title) => { confirmTitle = title; return true; };

(async () => {
  // ---- Workers: two labelled alphabetical sections, count badges, one menu per row.
  models = { providers: [provider], worker_models: [ownPreset("zeta"), builtIn, ownPreset("Alpha"), ownPreset("fast")], roles: {} };
  const b1 = box();
  await w.workersTab(b1);
  const heads = [...b1.querySelectorAll(".section-head h2")].map((h) => text(h));
  check(heads.length === 2 && /^Built-in presets/.test(heads[0]) && /1 preset$/.test(heads[0]) && /^Your presets/.test(heads[1]) && /3 presets$/.test(heads[1]), "two labelled sections with count badges: " + heads);
  const tables = [...b1.querySelectorAll("table")];
  check(tables.length === 2, "two tables, built-in and own");
  const ownNames = [...tables[1].querySelectorAll("tbody tr")].map((r) => text(r.querySelector("td")));
  check(ownNames.join() === "Alpha,fast,zeta", "own presets are alphabetical: " + ownNames);
  const builtRow = tables[0].querySelector("tbody tr"), ownRow = tables[1].querySelector("tbody tr");
  check(/Built-in/.test(text(builtRow)) && !/Default/.test(text(builtRow)), "the built-in row is not the default when a user preset is first");
  check(/Default/.test(text(tables[1].querySelectorAll("tbody tr")[2])), "the first preset in the server's list is the default");
  check(b1.querySelectorAll("button[aria-haspopup=menu]").length === 4, "one menu per row");
  builtRow.querySelector("button[aria-haspopup=menu]").click();
  await wait(10);
  check(menuItems(builtRow).join() === "View details", "the built-in row menu only views: " + menuItems(builtRow));
  ownRow.querySelector("button[aria-haspopup=menu]").click();
  await wait(10);
  check(menuItems(ownRow).join() === "Edit preset,Remove preset", "the own row menu edits and removes, remove last: " + menuItems(ownRow));
  check(ownRow.querySelectorAll('[role="menuitem"]')[1].className.includes("danger"), "Remove is the danger item");

  // A failed remove from the list shows an inline notice as well as a toast.
  handler = (m) => (m === "DELETE" ? { ok: false, status: 500, data: { error: "cannot remove" } } : null);
  calls = [];
  ownRow.querySelectorAll('[role="menuitem"]')[1].click();
  await wait(30);
  check(confirmTitle === "Remove Alpha?", "remove asks first: " + confirmTitle);
  check(called("DELETE /api/worker-models/Alpha"), "remove calls the delete endpoint: " + calls);
  const alert1 = b1.querySelector('[role="alert"]');
  check(alert1 && /cannot remove/.test(text(alert1)) && toasts().some((t) => /cannot remove/.test(t)), "a failed remove shows an inline notice and a toast, not a toast alone");
  check(tables[1].querySelectorAll("tbody tr").length === 3 && !toasts().some((t) => /Preset removed/.test(t)), "a failed remove redraws nothing and reports no success");

  // The next successful remove clears the earlier error and redraws the list.
  handler = (m, p) => {
    if (m === "DELETE" && p.startsWith("/api/worker-models/")) {
      const name = decodeURIComponent(p.slice("/api/worker-models/".length));
      models.worker_models = models.worker_models.filter((x) => x.name !== name);
      return { ok: true, status: 200, data: {} };
    }
    return null;
  };
  const seen1 = toastEls();
  ownRow.querySelector("button[aria-haspopup=menu]").click();
  await wait(10);
  ownRow.querySelectorAll('[role="menuitem"]')[1].click();
  await wait(30);
  check(!b1.querySelector('[role="alert"]') && newToasts(seen1).some((t) => /Preset removed/.test(t)), "the next successful remove clears the earlier error");
  check([...b1.querySelectorAll("table")][1].querySelectorAll("tbody tr").length === 2, "the list redraws without the removed preset");
  handler = null;

  // ---- workerPage: the built-in preset is read-only.
  models = { providers: [provider], worker_models: [ownPreset("fast"), builtIn], roles: {} };
  const b2 = box();
  await w.workerPage(b2, "general");
  check(w.document.title === "general · Workers · Settings · Falco", "the page sets the window title: " + w.document.title);
  const back2 = b2.querySelector("a.back");
  check(back2 && back2.getAttribute("href") === "#/settings/workers", "the page has a back link to the list");
  check(/The chat model/.test(text(b2)) && /Built-in/.test(text(b2)) && !/Default/.test(text(b2)), "built-in facts without the Default pill");
  check(/cannot be edited or removed/.test(text(b2)), "the page says the preset is read-only");
  check(!b2.querySelector("form") && !b2.querySelector("button[aria-haspopup=menu]"), "no edit form and no menu on the built-in page");
  const add2 = [...b2.querySelectorAll("a")].find((a) => a.textContent === "Create custom preset");
  check(add2 && add2.getAttribute("href") === "#/settings/workers/new" && add2.closest(".card-foot"), "the page offers creating a preset of the same name in the card foot");

  // ---- workerPage: a missing preset says so, with a way back.
  const b3 = box();
  await w.workerPage(b3, "ghost");
  check(/This preset does not exist/.test(text(b3)) && b3.querySelector("a.back") && !b3.querySelector("form"), "the not-found notice keeps the back link and shows no form");

  // ---- workerPage: without an enabled provider the form is replaced by a notice with a link.
  models = { providers: [Object.assign({}, provider, { enabled: false })], worker_models: [builtIn], roles: {} };
  const b4 = box();
  await w.workerPage(b4, "new");
  check(/Add a provider under Providers first/.test(text(b4)) && !b4.querySelector("form"), "the no-provider notice replaces the form");
  const prov4 = [...b4.querySelectorAll("a")].find((a) => a.textContent === "Open Providers");
  check(prov4 && prov4.getAttribute("href") === "#/settings/providers", "the notice links to the Providers tab");

  // ---- workerPage: a preset named "new" wins over the add form, and without one "new" is the add form.
  models = { providers: [provider], worker_models: [ownPreset("new", { model: "m-9" }), builtIn], roles: {} };
  const b5 = box();
  await w.workerPage(b5, "new");
  const nm5 = b5.querySelector('input[placeholder="fast"]');
  check(nm5 && nm5.disabled && nm5.value === "new", "a preset named new stays reachable as its own edit page");
  check(text(b5.querySelector(".card-head h3")) === "new", "the page edits the preset named new, not the add form");
  models = { providers: [provider], worker_models: [builtIn], roles: {} };
  const b6 = box();
  await w.workerPage(b6, "new");
  const nm6 = b6.querySelector('input[placeholder="fast"]');
  check(nm6 && !nm6.disabled && nm6.value === "" && /New worker preset/.test(text(b6)), "without such a preset, new is the add form");

  // ---- workerPage: the edit form saves (test-then-save, media locks, save-anyway).
  models = { providers: [provider], worker_models: [ownPreset("fast"), builtIn], roles: {} };
  const putLog = [];
  let putReply = { ok: true, status: 200, data: { saved: true } };
  handler = (m, p, b) => (m === "PUT" && p.startsWith("/api/worker-models/") ? (putLog.push({ p, b }), putReply) : null);
  calls = [];
  const b7 = box();
  await w.workerPage(b7, "fast");
  const nm7 = b7.querySelector('input[placeholder="fast"]');
  check(nm7 && nm7.disabled && nm7.value === "fast", "the edit form keeps the name read-only");
  const submit = () => b7.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  submit();
  await wait(30);
  check(putLog.length === 1 && putLog[0].p === "/api/worker-models/fast", "save puts to the preset's endpoint: " + JSON.stringify(putLog));
  const first = putLog[0] && putLog[0].b;
  check(first && first.model === "m-1" && first.instance_id === "p1" && first.mode === "agent" && first.capabilities.join() === "text" &&
    !("skip_test" in first) && !("force" in first) && first.structured === "auto", "the save carries the form's values and no skip_test while the check is on: " + JSON.stringify(first));
  check(w.location.hash === "#/settings/workers" && toasts().some((t) => /Preset updated/.test(t)), "a saved preset returns to the list with a toast");

  // Ticking Images locks the mode and the check and forces one-shot + skip_test.
  const img = [...b7.querySelectorAll('input[type="checkbox"]')][1];
  img.checked = true;
  img.dispatchEvent(new w.Event("change", { bubbles: true }));
  await wait(10);
  check(/always one-shot and the model check is skipped/.test(text(b7)), "the media lock explains itself");
  const modeBtn = b7.querySelector('button[aria-label="How it works"]');
  const testSwitch = [...b7.querySelectorAll(".setting")].find((d) => /Test the model/.test(text(d))).querySelector("button[role=switch]");
  check(modeBtn.disabled && /One-shot/.test(text(modeBtn)) && testSwitch.disabled, "the media lock disables the mode and the check and forces one-shot");
  submit();
  await wait(30);
  const second = putLog[1] && putLog[1].b;
  check(putLog.length === 2 && second && second.mode === "one-shot" && second.skip_test === true && second.capabilities.join() === "text,image",
    "a media preset saves as one-shot with skip_test: " + JSON.stringify(second));

  // A failed check offers "Save without this check", which sends force.
  putReply = { ok: false, status: 400, data: { error: "The model check failed.", can_save_anyway: true } };
  submit();
  await wait(30);
  const anyway = [...b7.querySelectorAll("button")].find((b) => b.textContent === "Save without this check");
  const alert7 = b7.querySelector('[role="alert"]');
  check(anyway && !anyway.hidden && alert7 && /The model check failed/.test(text(alert7)), "a failed check shows the error inline and offers saving anyway");
  putReply = { ok: true, status: 200, data: { saved: true } };
  anyway.click();
  await wait(30);
  check(putLog.length === 4 && putLog[3].b.force === true && !("force" in putLog[2].b), "saving anyway sends force, the failed try did not: " + JSON.stringify(putLog.map((e) => e.b)));
  handler = null;

  // ---- workerPage: remove round-trips from the edit page, failed first.
  const delLog = [];
  let delReply = { ok: false, status: 500, data: { error: "still in use" } };
  handler = (m, p) => (m === "DELETE" && p.startsWith("/api/worker-models/") ? (delLog.push(p), delReply) : null);
  const b8 = box();
  await w.workerPage(b8, "fast");
  const removeBtn = b8.querySelector('button[aria-label="Remove fast"]');
  check(!!removeBtn && removeBtn.className.includes("ghost danger"), "the edit page offers Remove as a ghost danger button");
  const hashBefore = w.location.hash;
  removeBtn.click();
  await wait(30);
  check(confirmTitle === "Remove fast?" && delLog.join() === "/api/worker-models/fast", "remove asks and calls the delete endpoint: " + delLog);
  const alert8 = b8.querySelector('[role="alert"]');
  check(alert8 && /still in use/.test(text(alert8)) && w.location.hash === hashBefore, "a failed remove shows the error inline and stays on the page");
  delReply = { ok: true, status: 200, data: {} };
  const seen8 = toastEls();
  removeBtn.click();
  await wait(30);
  check(delLog.length === 2 && w.location.hash === "#/settings/workers" && newToasts(seen8).some((t) => /Preset removed/.test(t)), "a removed preset returns to the list with a toast");
  handler = null;

  // ---- Advanced: the card templates section.
  const limits = { max_concurrent_workers: 3, default_worker_tool_calls: 10, max_worker_tool_calls: 30, default_worker_seconds: 600, max_worker_seconds: 3600,
    max_orchestrator_tool_calls: 25, max_model_retries: 2, loop_threshold: 5, chunk_tokens: 2000, prune_trigger_percent: 80, prune_target_percent: 50 };
  let tplReply = { ok: true, status: 200, data: { templates: [
    { name: "Invoice", description: "Shows an invoice.", height: 400, fields: ["total", "currency"], updated_at: new Date(Date.now() - 3600e3).toISOString() },
    { name: "Weather", description: "", height: 300, fields: [], updated_at: "" },
  ] } };
  let limReply = { ok: true, status: 200, data: limits };
  const delTplLog = [];
  let delTplReply = { ok: true, status: 200, data: { ok: true } };
  handler = (m, p) => {
    if (p === "/api/card-templates") return tplReply;
    if (p === "/api/settings/runtime") return limReply;
    if (p === "/api/deletions/leftover") return { ok: true, status: 200, data: { chats: 0 } };
    if (m === "DELETE" && p.startsWith("/api/card-templates/")) { delTplLog.push(p); return delTplReply; }
    return null;
  };
  const b9 = box();
  await w.advancedTab(b9);
  const tplHead = [...b9.querySelectorAll(".section-head h2")].find((h) => /Card templates/.test(text(h)));
  check(tplHead && /2 templates/.test(text(tplHead)), "the templates section head carries a count badge: " + (tplHead && text(tplHead)));
  const tplSection = tplHead.closest(".section");
  let tplRows = [...tplSection.querySelectorAll("tbody tr")];
  check(tplRows.length === 2, "one row per template");
  const tplHeads = [...tplSection.querySelectorAll("th")].map((th) => th.textContent.trim());
  check(tplHeads.join("|") === "Name|Updated|Data fields|Actions", "the templates table columns: " + tplHeads.join("|"));
  check(/1 h ago/.test(text(tplRows[0])) && !/ago/.test(text(tplRows[1])), "the updated date shows only when the reply carries it");
  check(/Shows an invoice/.test(text(tplRows[0])) && /total, currency/.test(text(tplRows[0])) && /None listed/.test(text(tplRows[1])),
    "the row shows the description and the data fields the reply carries");

  // Delete goes through the row menu, confirmed, and redraws the list.
  tplRows[0].querySelector("button[aria-haspopup=menu]").click();
  await wait(10);
  check(menuItems(tplRows[0]).join() === "Delete template" && tplRows[0].querySelector('[role="menuitem"]').className.includes("danger"), "the template menu holds only Delete, as the danger item");
  tplRows[0].querySelector('[role="menuitem"]').click();
  await wait(30);
  check(confirmTitle === "Delete card template" && delTplLog.join() === "/api/card-templates/Invoice", "delete is confirmed and calls the endpoint: " + delTplLog);
  tplRows = [...tplSection.querySelectorAll("tbody tr")];
  check(tplRows.length === 1 && /Weather/.test(text(tplRows[0])) && /1 template/.test(text(tplHead)) && toasts().some((t) => /Template deleted/.test(t)),
    "a deleted template leaves the list and the count drops");

  // A failed delete shows the error inline in the section and keeps the list.
  delTplReply = { ok: false, status: 500, data: { error: "cannot delete" } };
  const seenToasts = toastEls();
  tplRows[0].querySelector("button[aria-haspopup=menu]").click();
  await wait(10);
  tplRows[0].querySelector('[role="menuitem"]').click();
  await wait(30);
  const freshToasts = newToasts(seenToasts);
  const alert9 = tplSection.querySelector('[role="alert"]');
  check(alert9 && /cannot delete/.test(text(alert9)) && freshToasts.some((t) => /cannot delete/.test(t)), "a failed delete shows an inline notice and a toast");
  check(tplSection.querySelectorAll("tbody tr").length === 1 && !freshToasts.some((t) => /Template deleted/.test(t)), "a failed delete keeps the list and reports no success");
  delTplReply = { ok: true, status: 200, data: { ok: true } };

  // The next successful delete clears the earlier error and shows the empty state.
  const seen9 = toastEls();
  tplRows = [...tplSection.querySelectorAll("tbody tr")];
  tplRows[0].querySelector("button[aria-haspopup=menu]").click();
  await wait(10);
  tplRows[0].querySelector('[role="menuitem"]').click();
  await wait(30);
  check(!tplSection.querySelector('[role="alert"]') && newToasts(seen9).some((t) => /Template deleted/.test(t)), "the next successful delete clears the earlier error");
  check(tplSection.querySelectorAll("tbody tr").length === 0 && /No card templates/.test(text(tplSection)) && tplHead.querySelector(".count").hidden, "deleting the last template shows the empty state and hides the count");

  // A failed templates fetch leaves the limits form and the clean-up card alone.
  tplReply = { ok: false, status: 500, data: { error: "templates down" } };
  const b10 = box();
  await w.advancedTab(b10);
  check(b10.querySelector("form") && /Tasks at the same time/.test(text(b10)) && /Data from deleted chats/.test(text(b10)), "a failed templates fetch leaves the limits form and the clean-up card");
  check(/Could not load the card templates/.test(text(b10)) && /templates down/.test(text(b10)), "the templates section shows its own error");

  // A failed limits fetch leaves the templates section alone.
  tplReply = { ok: true, status: 200, data: { templates: [{ name: "Invoice", description: "Shows an invoice.", height: 400, fields: ["total"], updated_at: "" }] } };
  limReply = { ok: false, status: 500, data: { error: "limits down" } };
  const b11 = box();
  await w.advancedTab(b11);
  check(/Could not load the safety limits/.test(text(b11)) && !b11.querySelector("form"), "a failed limits fetch shows its own error and no form");
  check(b11.querySelectorAll("button[aria-haspopup=menu]").length === 1 && /Invoice/.test(text(b11)) && /Data from deleted chats/.test(text(b11)),
    "the templates section and the clean-up card still render");
  handler = null;

  // ---- Skills: the tab never fetches card templates and still works.
  calls = [];
  handler = (m, p) => (p === "/api/skills" ? { ok: true, status: 200, data: { skills: [{ id: "s1", name: "Research", version: "1.0.0", preferences: "", core_text: "Do research." }] } } : null);
  const b12 = box();
  await w.skillsTab(b12);
  check(calls.join() === "GET /api/skills", "the Skills tab fetches only its own endpoint: " + calls);
  check(!calls.some((c) => c.includes("card-templates")), "the Skills tab never fetches card templates");
  check(b12.querySelector("table") && /Research/.test(text(b12)), "the Skills table still renders");
  handler = null;

  console.log("workers-templates.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
