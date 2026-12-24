// Node test for the Tasks page (tasks.js): it renders the task list against a
// fake API and checks the one search toolbar with its include checkboxes, the
// merged task-and-answer result list, the human naming of answer hits through
// the result's task, the truncation hint, the answer dialog, the loadSeq race
// guard, and the detail page's "What it found" card (summary only without a
// result, artifact-marker lines stripped while prose survives, and the warn
// notice's rich detail versus a raw reason key). It needs the jsdom package;
// without it the test prints "skipped" and passes.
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
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><main></main></body>', { url: "http://localhost/", runScripts: "outside-only" });
const w = dom.window;
const ctx = dom.getInternalVMContext();
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "artifacts.js", "ui-markdown.js", "tasks.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms === undefined ? 10 : ms));
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
function button(text, root = w.document) { return [...root.querySelectorAll("button")].find((b) => b.textContent.trim() === text); }

const TASK_ID = "aaaabbbbccccdddd";
const RESULT_ID = "eeeeffff00001111";
const ART_ID = "0123456789abcdef0123456789abcdef";

// A task row as /api/workers lists it, and the same task as /api/workers/<id>
// returns it in full.
const listRow = (over) => Object.assign({ number: 7, id: TASK_ID, status: "completed", stop_requested: false, created_at: "2026-12-20T10:00:00Z", updated_at: "2026-12-20T10:05:00Z", chat_id: "c1", chat_title: "Trip planning", brief: "Research hotels in Lisbon" }, over);
const fullWorker = (over) => Object.assign({
  number: 7, chat_id: "c1", chat_title: "Trip planning", instructions: "", id: TASK_ID,
  goal: "Research hotels in Lisbon", model: "", status: "completed", reason: "",
  stop_requested: false, max_tool_calls: 10, max_seconds: 600, summary: "",
  result_id: "", created_at: "2026-12-20T10:00:00Z", updated_at: "2026-12-20T10:05:00Z",
  events: [], events_more: false, artifacts: [],
}, over);

// state feeds the fake API; tests reshape it between scenarios.
const state = {
  workers: [], total: 0, hits: [], more: false,
  results: {}, workersById: {}, chunks: {},
  failWorkers: false, failSearch: false, hangWorkers: null,
};
const calls = [];
w.api = async (method, url) => {
  calls.push(url);
  if (url.startsWith("/api/workers?")) {
    if (state.failWorkers) return { ok: false, data: { error: "could not list tasks" } };
    if (state.hangWorkers) await state.hangWorkers;
    const q = /[?&]q=([^&]*)/.exec(url);
    const words = q ? decodeURIComponent(q[1]) : "";
    const rows = words === "alpha" ? [listRow({ number: 1, brief: "Alpha brief" })]
      : words === "beta" ? [listRow({ number: 2, brief: "Beta brief" })]
      : state.workers;
    return { ok: true, data: { workers: rows, total: words === "alpha" || words === "beta" ? 1 : state.total, more: false } };
  }
  if (url.startsWith("/api/results/search")) {
    if (state.failSearch) return { ok: false, data: { error: "the search could not run; try simpler words" } };
    return { ok: true, data: { hits: state.hits, more: state.more, next_offset: 0 } };
  }
  let m = url.match(/^\/api\/results\/([^/?]+)\/chunks/);
  if (m) return { ok: true, data: { info: { id: m[1], chunk_count: 5, bytes: 100 }, chunks: state.chunks[m[1]] || [], next_chunk: 0 } };
  m = url.match(/^\/api\/results\/([^/?]+)$/);
  if (m) return state.results[m[1]] ? { ok: true, data: state.results[m[1]] } : { ok: false, data: { error: "not found" } };
  m = url.match(/^\/api\/workers\/([^/?]+)\/usage$/);
  if (m) return { ok: false, data: {} };
  m = url.match(/^\/api\/workers\/([^/?]+)$/);
  if (m) return state.workersById[m[1]] ? { ok: true, data: state.workersById[m[1]] } : { ok: false, data: { error: "not found" } };
  throw new Error("unexpected request " + method + " " + url);
};

// type runs one search the way the debounced input does.
async function type(root, words) {
  const q = root.querySelector("#task-search");
  q.value = words;
  q.dispatchEvent(new w.Event("input", { bubbles: true }));
  await wait(300); // the typing pause is 250 ms
}
function setInclude(root, label, on) {
  const box = [...root.querySelectorAll(".check input")].find((i) => i.closest("label").textContent.trim() === label);
  box.checked = on;
  box.dispatchEvent(new w.Event("change", { bubbles: true }));
}

(async () => {
  const root = w.document.querySelector("main");

  // --- The list: one toolbar, one search, labelled include checkboxes. ---
  state.workers = [listRow()];
  state.total = 1;
  state.workersById[TASK_ID] = fullWorker();
  state.results[RESULT_ID] = { id: RESULT_ID, task_id: TASK_ID, tool: "", created_at: "2026-12-20T10:05:00Z", bytes: 100, chunk_count: 5, incomplete: false, truncated: false };
  let stop = await w.tasksView(root, "");
  await wait();
  check(root.querySelectorAll(".toolbar").length === 1, "one toolbar on the page");
  check(root.querySelectorAll('input[type="search"]').length === 1, "one search box on the page");
  check(!root.textContent.includes("Search finished answers"), "the old separate search card is gone");
  const incl = [...root.querySelectorAll(".check")].map((l) => l.textContent.trim());
  check(incl.includes("Task details") && incl.includes("Finished answers"), "both include checkboxes are labelled");
  check([...root.querySelectorAll(".check input")].every((i) => i.checked && i.closest("label")), "both includes start ticked inside their labels");
  check(root.textContent.includes("#7") && root.textContent.includes("Trip planning"), "browsing shows the task row");
  check(!calls.some((u) => u.startsWith("/api/results/search")), "browsing does not search finished answers");

  // --- Merged search with both includes on. ---
  state.hits = [{ result_id: RESULT_ID, chunk: 2, excerpt: "Lisbon has many hills", truncated: false }];
  await type(root, "lisbon");
  let text = root.textContent.replace(/\s+/g, " ");
  const rows = [...root.querySelectorAll("tbody tr")];
  check(rows.length === 2, "merged search shows the task row and the answer row");
  check(text.includes("Research hotels in Lisbon") && text.includes("Lisbon has many hills"), "both the brief and the answer excerpt are listed");
  check(text.includes("Finished answer") && text.includes("Task details"), "the Found in pills name each kind in human words");
  check(!text.includes(TASK_ID) && !text.includes(RESULT_ID), "no raw task or result IDs in the list");
  check(calls.includes("/api/results/" + RESULT_ID) && calls.includes("/api/workers/" + TASK_ID), "the answer hit is named through its result's task");
  check(!text.includes("Showing the first"), "no truncation hint when everything fits");

  // The lookups are cached per ID: re-running the same search asks once.
  const before = calls.filter((u) => u === "/api/results/" + RESULT_ID).length;
  setInclude(root, "Finished answers", false);
  await wait();
  setInclude(root, "Finished answers", true);
  await wait();
  check(calls.filter((u) => u === "/api/results/" + RESULT_ID).length === before, "result lookups are cached per ID");

  // --- Each include alone. ---
  let mark = calls.length;
  setInclude(root, "Finished answers", false);
  await wait();
  check(root.querySelectorAll("tbody tr").length === 1 && root.textContent.includes("Research hotels in Lisbon"), "with only Task details ticked, just task rows show");
  check(!calls.slice(mark).some((u) => u.startsWith("/api/results/search")), "unticked Finished answers is not searched");
  mark = calls.length;
  setInclude(root, "Task details", false);
  setInclude(root, "Finished answers", true);
  await wait();
  text = root.textContent.replace(/\s+/g, " ");
  check(root.querySelectorAll("tbody tr").length === 1 && text.includes("Lisbon has many hills") && !text.includes("Research hotels in Lisbon"), "with only Finished answers ticked, just answer rows show");
  check(!calls.slice(mark).some((u) => u.startsWith("/api/workers?")), "unticked Task details is not searched");
  setInclude(root, "Task details", true);
  await wait();

  // --- The truncation hint stays honest. ---
  state.workers = Array.from({ length: 20 }, (_, i) => listRow({ number: 100 + i, id: "task" + i, brief: "Brief number " + i }));
  state.total = 25;
  state.hits = Array.from({ length: 10 }, (_, i) => ({ result_id: RESULT_ID, chunk: i + 1, excerpt: "hit number " + i, truncated: false }));
  state.more = true;
  await type(root, "lisbon");
  text = root.textContent.replace(/\s+/g, " ");
  check(text.includes("Showing the first 20 of 25 matching tasks and the first 10 matching answers. Add more words to narrow the search."), "the hint states both firsts and the way to narrow: " + text.match(/Showing[^.]*\./));
  state.workers = [listRow()];
  state.total = 1;
  state.hits = [{ result_id: RESULT_ID, chunk: 2, excerpt: "Lisbon has many hills", truncated: false }];
  state.more = false;
  await type(root, "lisbon");

  // --- An answer hit opens a readable dialog in human words. ---
  const answerRow = [...root.querySelectorAll("tbody tr")].find((tr) => tr.textContent.includes("Lisbon has many hills"));
  check(!!answerRow, "the answer row is there to open");
  answerRow.dispatchEvent(new w.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  await wait();
  let dlg = w.document.querySelector("dialog");
  check(!!dlg, "Enter on the answer row opens a dialog");
  check(dlg.querySelector("h2").textContent === "Answer from task #7", "the dialog title names the task in human words");
  check(dlg.textContent.includes("Trip planning") && dlg.textContent.includes("The matching passage:") && dlg.textContent.includes("Lisbon has many hills"), "the dialog shows the chat, the passage and the excerpt");
  check(!dlg.textContent.includes(RESULT_ID), "the dialog shows no raw result ID");
  state.chunks[RESULT_ID] = [{ number: 2, text: "Chunk two text." }];
  button("Read around the match", dlg).click();
  await wait();
  check(calls.includes("/api/results/" + RESULT_ID + "/chunks?start=2&count=3"), "the reader starts at the matching part");
  check(dlg.textContent.includes("Part 2 of 5") && dlg.textContent.includes("Chunk two text."), "the matching part is readable in the dialog");
  button("Open the full task", dlg).click();
  await wait();
  check(w.location.hash === "#/tasks/" + TASK_ID, "Open the full task navigates to the task page");
  check(!w.document.querySelector("dialog"), "the dialog closes when the task is opened");

  // --- A failed answer search says so inline, next to the task rows. ---
  state.failSearch = true;
  await type(root, "lisbon");
  text = root.textContent.replace(/\s+/g, " ");
  check(text.includes("Searching finished answers failed: the search could not run; try simpler words"), "a failed answer search shows an inline notice");
  check(!!button("Retry", root), "the failed answer search offers Retry");
  check(root.textContent.includes("Research hotels in Lisbon"), "task rows still show when the answer search fails");
  state.failSearch = false;
  await type(root, "lisbon");

  // --- loadSeq: a slow older load never overwrites a newer one. ---
  let release;
  state.hangWorkers = new Promise((r) => { release = r; });
  await type(root, "alpha"); // starts a load whose task list hangs
  state.hangWorkers = null;
  await type(root, "beta"); // a newer load answers at once
  text = root.textContent.replace(/\s+/g, " ");
  check(text.includes("Beta brief") && !text.includes("Alpha brief"), "the newer search wins while the older one is still in flight");
  release();
  await wait(50);
  text = root.textContent.replace(/\s+/g, " ");
  check(text.includes("Beta brief") && !text.includes("Alpha brief"), "the stale answer is dropped when it finally arrives");
  stop();

  // --- Detail page: the summary shows only when there is no result. ---
  const detail = async (worker) => {
    state.workersById[worker.id] = worker;
    const r = w.document.createElement("div");
    w.document.body.append(r);
    const stopDetail = await w.tasksView(r, worker.id);
    await wait();
    return { r, stopDetail };
  };
  let d = await detail(fullWorker({ id: "w-sum", number: 3, summary: "Short summary.", result: { info: { id: "r9", chunk_count: 1, bytes: 50 }, inline: "The full answer text." } }));
  check(d.r.textContent.includes("The full answer text."), "the result text shows on the overview");
  check(!d.r.textContent.includes("Short summary."), "the summary is not repeated above an existing result");
  d.stopDetail();
  d.r.remove();
  d = await detail(fullWorker({ id: "w-nosum", number: 4, summary: "Only the summary." }));
  check(d.r.textContent.includes("Only the summary."), "the summary shows when there is no result");
  d.stopDetail();
  d.r.remove();

  // --- Artifact marker lines are stripped; prose that mentions one stays. ---
  const marker = "![chart](artifact:" + ART_ID + ")";
  const prose = "The artifact:" + ART_ID + " reference above is drawn as an image below.";
  d = await detail(fullWorker({
    id: "w-art", number: 5,
    artifacts: [{ id: ART_ID, kind: "image", mime: "image/png", size: 2048, alt: "chart" }],
    result: { info: { id: "r7", chunk_count: 1, bytes: 90 }, inline: "Here is the chart.\n" + marker + "\n" + prose },
  }));
  text = d.r.textContent.replace(/\s+/g, " ");
  check(text.includes("Here is the chart."), "the result prose around the marker stays");
  check(!text.includes("![chart](artifact:"), "the marker line itself is stripped");
  check(text.includes(prose), "a prose sentence that mentions an artifact reference keeps its line");
  check(!!d.r.querySelector(".artifacts img"), "the media itself renders below the text");
  d.stopDetail();
  d.r.remove();

  // The same stripping applies to chunk-reader parts of a long result.
  state.chunks["r8"] = [{ number: 1, text: "Part one prose.\nartifact:" + ART_ID + " (image, image/png, 10 bytes)\nMore prose mentioning artifact:abc mid-sentence." }];
  d = await detail(fullWorker({
    id: "w-chunk", number: 6,
    artifacts: [{ id: ART_ID, kind: "image", mime: "image/png", size: 2048, alt: "chart" }],
    result: { info: { id: "r8", chunk_count: 5, bytes: 500 } },
  }));
  button("Read the answer", d.r).click();
  await wait();
  text = d.r.textContent.replace(/\s+/g, " ");
  check(text.includes("Part one prose."), "chunk prose stays readable");
  check(!text.includes("(image, image/png, 10 bytes)"), "a bare artifact reference line is stripped from a chunk");
  check(text.includes("More prose mentioning artifact:abc mid-sentence."), "prose mentioning an artifact mid-sentence survives stripping");
  d.stopDetail();
  d.r.remove();

  // The summary edge case: marker lines are stripped from it too.
  d = await detail(fullWorker({
    id: "w-sumart", number: 8, summary: "Summary line.\n" + marker,
    artifacts: [{ id: ART_ID, kind: "image", mime: "image/png", size: 2048, alt: "chart" }],
  }));
  text = d.r.textContent.replace(/\s+/g, " ");
  check(text.includes("Summary line.") && !text.includes("![chart](artifact:"), "marker lines are stripped from the summary as well");
  d.stopDetail();
  d.r.remove();

  // --- The warn notice: a rich event detail shows; a raw reason key does not. ---
  d = await detail(fullWorker({
    id: "w-rich", number: 9, status: "failed", reason: "execution_error",
    events: [{ at: "2026-12-20T10:00:00Z", status: "queued", detail: "created" }, { at: "2026-12-20T10:05:00Z", status: "failed", detail: "the model returned HTTP 500" }],
  }));
  let notice = d.r.querySelector(".notice.warn");
  check(!!notice && notice.textContent.includes("Something went wrong while it worked."), "the plain reason sentence shows");
  check(notice.textContent.includes("the model returned HTTP 500"), "a rich event detail is shown next to the sentence");
  d.stopDetail();
  d.r.remove();
  d = await detail(fullWorker({
    id: "w-enum", number: 10, status: "limit_reached", reason: "tool_limit",
    events: [{ at: "2026-12-20T10:00:00Z", status: "queued", detail: "created" }, { at: "2026-12-20T10:05:00Z", status: "limit_reached", detail: "tool_limit" }],
  }));
  notice = d.r.querySelector(".notice.warn");
  check(!!notice && notice.textContent.includes("It used all the steps it was allowed."), "the plain reason sentence shows for a limit");
  check(!notice.textContent.includes("tool_limit"), "a detail that is only the raw reason key stays out of the copy");
  d.stopDetail();
  d.r.remove();

  console.log("ok: " + n + " checks");
})().catch((e) => { console.error(e); process.exit(1); });
