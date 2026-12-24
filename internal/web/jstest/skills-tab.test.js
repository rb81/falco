// Node test for Settings > Skills: the collection table whose rows open the
// skill's own page, the search toolbar that appears on a long list and filters
// without fetching, and the skill page (instructions rendered, preferences
// saved in place, a failed save shown inline, a missing skill explained). It
// needs the jsdom package; without it the test prints "skipped" and passes
// (see voice-tab.test.js for FALCO_JSDOM).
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
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "ui-markdown.js", "settings-common.js", "settings-skills.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const text = (el) => el.textContent.replace(/\s+/g, " ");
const wait = (ms) => new Promise((r) => setTimeout(r, ms || 25));
const box = () => { const b = w.document.createElement("div"); w.document.body.append(b); return b; };

const skill = (id, over) => Object.assign({ id, name: "Skill " + id, version: "1.0.0", preferences: "", core_text: "Do the thing.\n\n- first\n- second" }, over || {});
let skills = [skill("research", { name: "Research" }), skill("writing", { name: "Writing", preferences: "Prefer short sentences." })];
let calls = [];
let putReply = { ok: true, status: 200, data: {} };
w.api = async (m, p, b) => {
  calls.push(m + " " + p + (b !== undefined ? " " + JSON.stringify(b) : ""));
  if (p === "/api/skills" && m === "GET") return { ok: true, status: 200, data: { skills } };
  if (m === "PUT" && p.startsWith("/api/skills/")) return putReply;
  return { ok: false, status: 404, data: { error: "not mocked: " + m + " " + p } };
};

(async () => {
  // The list: one collection table, no outer card, rows open the skill page.
  const b1 = box();
  await w.skillsTab(b1);
  check(calls.join() === "GET /api/skills", "the list fetches only its own endpoint: " + calls);
  check(b1.querySelector("table") && !b1.querySelector(".card"), "the list is a bare collection table");
  check(!b1.querySelector(".toolbar"), "a short list shows no search toolbar");
  const rows = [...b1.querySelectorAll("tbody tr")];
  check(rows.length === 2 && /Research/.test(text(rows[0])) && /Customised/.test(text(rows[1])) && /Default/.test(text(rows[0])),
    "rows show name, version and the preferences pill: " + text(b1));
  check([...b1.querySelectorAll("thead th")].map((th) => th.textContent).join("|") === "Name|Version|Preferences|Actions",
    "the columns follow the collection standard");
  rows[0].dispatchEvent(new w.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  check(w.location.hash === "#/settings/skills/research", "Enter on a row opens the skill's page: " + w.location.hash);
  w.location.hash = "";
  rows[1].click();
  check(w.location.hash === "#/settings/skills/writing", "clicking a row opens the skill's page: " + w.location.hash);
  w.location.hash = "";

  // A long list gets a search toolbar that filters without fetching.
  skills = Array.from({ length: 8 }, (_, i) => skill("s" + i, { name: "Skill " + i }));
  calls = [];
  const b2 = box();
  await w.skillsTab(b2);
  check(b2.querySelector(".toolbar"), "a long list shows the search toolbar");
  check(calls.join() === "GET /api/skills", "the toolbar fetches nothing: " + calls);
  const q = b2.querySelector('input[type="search"]');
  q.value = "skill 3";
  q.dispatchEvent(new w.Event("input", { bubbles: true }));
  check(b2.querySelectorAll("tbody tr").length === 1 && /Skill 3/.test(text(b2.querySelector("tbody"))), "the search filters the loaded list");
  q.value = "zzz";
  q.dispatchEvent(new w.Event("input", { bubbles: true }));
  check(/No skills match/.test(text(b2)), "a search with no match says so");
  check(calls.join() === "GET /api/skills", "filtering never fetches: " + calls);

  // The skill page: back link, instructions rendered, preferences form.
  skills = [skill("research", { name: "Research", core_text: "Do the thing.\n\n- first\n- second" })];
  const b3 = box();
  await w.skillPage(b3, "research");
  check(w.document.title === "Research · Skills · Settings · Falco", "the page sets the window title: " + w.document.title);
  const back = b3.querySelector("a.back");
  check(back && back.getAttribute("href") === "#/settings/skills", "the page has a back link to the list");
  const md = b3.querySelector(".card .md");
  check(md && md.querySelectorAll("li").length === 2 && /Do the thing/.test(text(md)), "the instructions render as Markdown");
  const pref = b3.querySelector("textarea");
  check(pref && pref.value === "", "the preferences box starts with the saved (empty) text");
  pref.value = "Use primary sources.";
  calls = [];
  b3.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await wait(30);
  check(calls.some((c) => c === 'PUT /api/skills/research {"preferences":"Use primary sources."}'), "save puts the preferences: " + calls);
  check(/Saved/.test(text(w.document.querySelector(".toast"))) && w.location.hash === "", "a saved preference toasts and stays on the page");

  // A failed save shows inline, never as a toast alone.
  putReply = { ok: false, status: 500, data: { error: "cannot save" } };
  const b4 = box();
  await w.skillPage(b4, "research");
  b4.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await wait(30);
  const alert4 = b4.querySelector('[role="alert"]');
  check(alert4 && /cannot save/.test(text(alert4)), "a failed save shows an inline notice");
  putReply = { ok: true, status: 200, data: {} };

  // A missing skill says so, with the way back.
  const b5 = box();
  await w.skillPage(b5, "ghost");
  check(/This skill does not exist/.test(text(b5)) && b5.querySelector("a.back") && !b5.querySelector("form"),
    "a missing skill keeps the back link and shows no form");

  console.log("skills-tab.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
