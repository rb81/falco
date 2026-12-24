// Falco web UI: the Tasks screen. A task is a piece of background work the
// agent hands to a worker. The list is a table (chat name, task number,
// brief, status, start time) under one search toolbar. The search covers task
// details and, when ticked, the text of finished answers, and shows both as
// one merged list. Opening a task shows its brief and result first, with the
// step-by-step activity and the technical data in separate tabs. Components
// and spacing follow docs/design-language.md.
"use strict";

// Plain words for each task status, and the pill colour that goes with it.
const TASK_WORDS = {
  queued: ["info", "Waiting to start"], running: ["info", "Working"], completed: ["ok", "Done"],
  failed: ["bad", "Failed"], limit_reached: ["warn", "Stopped at its limit"], stopped: ["warn", "Stopped"],
};
// Plain explanations for why a task ended early.
const TASK_REASONS = {
  tool_limit: "It used all the steps it was allowed.", time_limit: "It ran out of time.", loop_guard: "It started repeating itself, so it was stopped.",
  context_limit: "It collected more than it could keep track of.", output_limit: "Its answer was too long.", execution_error: "Something went wrong while it worked.",
  interrupted: "Falco was restarted while it was working.",
};

// reasonNotice writes the warn notice for a task that ended early: the plain
// reason sentence and, for a task that failed or hit a limit, the most
// specific detail its lifecycle events recorded (the last entry that carries
// one). A detail that only repeats the reason key is left out, because the
// sentence already says it in plain words.
function reasonNotice(w) {
  const sentence = TASK_REASONS[w.reason];
  if (w.status !== "failed" && w.status !== "limit_reached") return sentence;
  let detail = "";
  for (let i = w.events.length - 1; i >= 0; i--) {
    if (w.events[i].detail) { detail = w.events[i].detail; break; }
  }
  return detail && !Object.hasOwn(TASK_REASONS, detail) ? sentence + " " + detail : sentence;
}

// taskStatus returns the status pill for a task status and a stop flag.
function taskStatus(status, stopping) {
  const w = TASK_WORDS[status] || ["", "Unknown"];
  return pill(w[1] + (stopping ? " (stopping)" : ""), w[0]);
}

// startedAt formats a task's start time for people.
function startedAt(iso) {
  const d = new Date(iso);
  return isNaN(d) ? "" : d.toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
}

// chatName is the name shown for the chat a task came from.
const chatName = (t) => t.chat_title || "Untitled chat";

// factList draws key-value data as a .facts list. pairs is [[key, value], ...].
function factList(pairs) {
  return h("dl", { class: "facts" }, pairs.map(([k, v]) => [h("dt", {}, k), h("dd", {}, v)]));
}

// resultSize writes a stored result's size in plain words.
function resultSize(info) {
  const kb = info.bytes / 1024;
  const size = kb >= 1024 ? (kb / 1024).toFixed(1).replace(".0", "") + " MB" : kb >= 1 ? Math.round(kb) + " KB" : info.bytes + " bytes";
  return size + " in " + info.chunk_count + (info.chunk_count === 1 ? " part" : " parts");
}

// showCardError puts a failure notice at the top of a card's body, creating
// the body if the card has none. An empty text clears the notice.
function showCardError(el, text) {
  let body = el.querySelector(".card-body");
  if (!body) {
    if (!text) return;
    body = h("div", { class: "card-body" });
    el.querySelector(".card-head").after(body);
  }
  const old = body.querySelector(":scope > .notice");
  if (old) old.remove();
  if (text) body.prepend(h("p", { class: "notice bad", role: "alert" }, text));
}

// TASK_PAGE is how many tasks one page of the task list shows.
const TASK_PAGE = 20;

// tasksView shows the task list, or one task when id is given.
async function tasksView(root, id) {
  return id ? taskDetail(root, id) : taskList(root);
}

// taskList draws the one search toolbar and the list under it, and keeps the
// list fresh while it is open. Everything is answered by the server, so the
// search covers every task and answer, not only what is on screen. With no
// words typed the page browses all tasks, paged; a search shows the first
// matches of each ticked kind — task details, finished answers or both — as
// one merged list under the toolbar.
async function taskList(root) {
  const box = h("div", {});
  let status = "";
  let shown = ""; // what the list currently shows, so an unchanged refresh leaves it alone
  let page = 0; // the page shown while browsing; a new search goes back to the first
  let lastKey = "";
  let loadSeq = 0; // ignores answers that arrive after a newer load started
  const pages = pagerBar((n) => { page = n; shown = ""; load(); });
  const q = input("search", "", { maxlength: 100, placeholder: "Search tasks and finished answers", id: "task-search" });
  const filter = select([
    { value: "", label: "All tasks" }, { value: "active", label: "Working or waiting" },
    { value: "done", label: "Done" }, { value: "problem", label: "Stopped or failed" },
  ], "", (v) => { status = v; load(); }, "Show");
  const inTasks = checkbox("Task details", true);
  const inAnswers = checkbox("Finished answers", true);
  const inclLabel = nextId("incl");
  // Two rows: the search and the status filter on the first, the include
  // choices under them, so the checkboxes never squeeze the search box.
  const bar = h("div", { class: "toolbar cols", role: "search" },
    h("div", { class: "toolbar-row" },
      h("div", { class: "grow" }, field("Search", q)),
      field("Show", filter.el)),
    h("div", { class: "toolbar-row" },
      h("div", { class: "field" },
        h("span", { class: "label", id: inclLabel }, "Include"),
        h("div", { class: "check-row", role: "group", "aria-labelledby": inclLabel }, inTasks.el, inAnswers.el))));
  root.replaceChildren(h("div", { class: "page" },
    pageHead("Tasks", "When a job is too big for one reply, your agent sends a worker to do it in the background; every worker's job shows up here."),
    bar, box));

  // resultInfo and taskOf remember one lookup per ID for as long as the list
  // is open, so answer hits are named in human words without repeat requests.
  // A failed lookup is forgotten, so the next refresh tries it again.
  const infoCache = new Map();
  const taskCache = new Map();
  function resultInfo(rid) {
    if (!infoCache.has(rid)) {
      const p = api("GET", "/api/results/" + rid).then((r) => {
        if (!r.ok) infoCache.delete(rid);
        return r.ok ? r.data : null;
      });
      infoCache.set(rid, p);
    }
    return infoCache.get(rid);
  }
  function taskOf(tid) {
    if (!taskCache.has(tid)) {
      const p = api("GET", "/api/workers/" + tid).then((r) => {
        if (!r.ok) taskCache.delete(tid);
        return r.ok ? r.data : null;
      });
      taskCache.set(tid, p);
    }
    return taskCache.get(tid);
  }

  // openAnswer shows one answer hit in a readable dialog: where it came from
  // in human words, the matching passage, and the stored answer read a piece
  // at a time from the match. The search API does not name the task a hit
  // belongs to, so the list looks it up through the result's metadata; a
  // dialog is used because the hit is one passage of a possibly long answer,
  // not a record with its own page.
  function openAnswer(row) {
    const named = row.number != null;
    openDialog(named ? "Answer from task #" + row.number : "Finished answer", (done) => h("div", { class: "dialog-body" },
      h("p", { class: "hint" }, named
        ? "Task #" + row.number + (row.chat ? " · " + row.chat : "")
        : "A finished answer" + (row.created ? " · saved " + startedAt(row.created) : "")),
      row.taskId ? h("div", { class: "row" }, button("Open the full task", () => { done(null); location.hash = "#/tasks/" + row.taskId; }, "small")) : null,
      h("p", { class: "hint" }, "The matching passage:"),
      h("p", {}, row.excerpt),
      h("p", { class: "hint" }, "Read the stored answer around the match:"),
      chunkReader(row.resultId, { start: row.chunk, label: "Read around the match" })), true);
  }

  // load fetches the matching tasks and, when ticked, the finished-answer
  // hits, and redraws the list when something changed.
  async function load() {
    const seq = ++loadSeq;
    const words = q.value.trim();
    const searching = words !== "";
    const wantTasks = !searching || inTasks.box.checked;
    const wantAnswers = searching && inAnswers.box.checked;
    const key = [words, status].join("|");
    if (key !== lastKey) { page = 0; lastKey = key; }
    const [tr, ar] = await Promise.all([
      wantTasks ? api("GET", "/api/workers?q=" + encodeURIComponent(words) + "&status=" + encodeURIComponent(status) + "&limit=" + TASK_PAGE + "&offset=" + (searching ? 0 : page * TASK_PAGE)) : null,
      wantAnswers ? api("GET", "/api/results/search?q=" + encodeURIComponent(words) + "&limit=10") : null,
    ]);
    if (seq !== loadSeq) return;
    if (tr && !tr.ok) {
      shown = "";
      fill(box, h("p", { class: "notice bad", role: "alert" }, errMsg(tr)),
        h("div", { class: "row" }, button("Retry", load, "small")));
      return;
    }
    const list = tr ? tr.data.workers : [];
    const total = tr ? tr.data.total || 0 : 0;
    if (!searching && !list.length && page > 0) { page = Math.max(Math.ceil(total / TASK_PAGE) - 1, 0); shown = ""; return load(); }
    const hits = ar && ar.ok ? ar.data.hits : [];
    const sig = JSON.stringify([key, page, inTasks.box.checked, inAnswers.box.checked, total,
      list.map((t) => [t.id, t.number, t.status, t.stop_requested, t.chat_title, t.created_at]),
      ar ? (ar.ok ? [hits.map((x) => [x.result_id, x.chunk, x.excerpt]), !!ar.data.more] : "error") : null]);
    if (sig === shown) return;

    // Name each answer hit in human words: its result's task, then that
    // task's number and chat. Both lookups are cached per ID above.
    const answers = await Promise.all(hits.map(async (x) => {
      const info = await resultInfo(x.result_id);
      const task = info && info.task_id ? await taskOf(info.task_id) : null;
      return {
        kind: "answer", resultId: x.result_id, chunk: x.chunk, excerpt: x.excerpt,
        taskId: info && info.task_id ? info.task_id : "",
        number: task ? task.number : null, chat: task ? task.chat_title || "Untitled chat" : "",
        status: task ? task.status : "", stop: task ? !!task.stop_requested : false,
        created: task ? task.created_at : info ? info.created_at : "",
      };
    }));
    if (seq !== loadSeq) return;
    shown = sig;
    const tasks = list.map((t) => ({ kind: "task", id: t.id, number: t.number, chat: chatName(t), brief: t.brief, status: t.status, stop: t.stop_requested, created: t.created_at }));
    const rows = tasks.concat(answers);
    const answerFailed = !!(ar && !ar.ok);
    const parts = [];
    if (answerFailed) {
      parts.push(h("p", { class: "notice bad", role: "alert" }, "Searching finished answers failed: " + errMsg(ar)),
        h("div", { class: "row" }, button("Retry", load, "small")));
    }
    if (rows.length) {
      // A line above the list says when a search shows only the first matches.
      const firsts = [];
      if (searching && wantTasks && total > tasks.length) firsts.push("the first " + tasks.length + " of " + total + " matching tasks");
      if (searching && wantAnswers && ar.ok && ar.data.more) firsts.push("the first " + answers.length + " matching answers");
      if (firsts.length) parts.push(h("p", { class: "hint" }, "Showing " + firsts.join(" and ") + ". Add more words to narrow the search."));
      const both = tasks.length > 0 && answers.length > 0;
      // The task's number and its chat's name are separate columns: the
      // number is a narrow numeric column, the name takes the main width.
      const cols = [
        { label: "Task", cls: "num", cell: (r) => (r.number != null ? "#" + r.number : "—") },
        { label: "Chat", cls: "main", cell: (r) => r.chat || (r.kind === "answer" ? "Finished answer" : "Untitled chat") },
        { label: both ? "Brief or match" : wantAnswers ? "Match" : "Brief", cls: "text", cell: (r) => (r.kind === "task" ? r.brief : r.excerpt) },
      ];
      if (both) cols.push({ label: "Found in", cell: (r) => pill(r.kind === "task" ? "Task details" : "Finished answer", r.kind === "task" ? "" : "info") });
      cols.push({ label: "Status", cell: (r) => taskStatus(r.status, r.stop) });
      cols.push({ label: "Started", cls: "muted", cell: (r) => startedAt(r.created) });
      const table = dataTable(cols, rows, {
        onOpen: (r) => { if (r.kind === "task") location.hash = "#/tasks/" + r.id; else openAnswer(r); },
        caption: searching ? "Search results" : "Tasks",
      });
      if (!searching) {
        const from = page * TASK_PAGE;
        pages.set(page, (from + 1) + "–" + (from + list.length) + " of " + total, from + list.length < total);
        table.append(pages.el);
      }
      parts.push(table);
    } else if (!answerFailed) {
      parts.push(searching
        ? emptyState("search", "Nothing matches", "Try other words, or tick more of what to include.")
        : status
          ? emptyState("tasks", "No tasks match", "Try another filter, or show all tasks.")
          : emptyState("tasks", "No tasks yet", "Ask for something big in a chat, like researching a topic, and the task will appear here."));
    }
    fill(box, parts);
  }
  // Typing searches after a short pause, so each key press does not hit the server.
  let pause = null;
  q.addEventListener("input", () => { clearTimeout(pause); pause = setTimeout(load, 250); });
  inTasks.box.addEventListener("change", load);
  inAnswers.box.addEventListener("change", load);
  await load();
  const timer = setInterval(() => { if (!document.hidden) load(); }, 5000);
  return () => { clearInterval(timer); clearTimeout(pause); };
}

// taskDetail shows one task. The page is rebuilt when the task's status
// changes, so a finished task shows its result without a reload. A rebuild
// keeps the reader's open tab and keyboard focus, so the self-updating page
// never yanks them back to the first tab.
async function taskDetail(root, id) {
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  let shown = "";
  let openTab = "";
  let timer = null;

  // draw loads the task and builds the page when something has changed.
  async function draw(first) {
    const [r, u] = await Promise.all([api("GET", "/api/workers/" + id), api("GET", "/api/workers/" + id + "/usage")]);
    if (!r.ok) { page.replaceChildren(backLink(), h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    const w = r.data;
    const meter = u.ok ? usageSummary(u.data) : null;
    const sig = w.status + ":" + (w.stop_requested ? "s" : "") + ":" + (w.summary || "").length + ":" + (w.result ? "r" : "") + ":" + ((w.artifacts || []).length);
    if (sig === shown) return;
    shown = sig;
    const hadFocus = !first && page.contains(document.activeElement) && document.activeElement !== document.body;
    const active = w.status === "queued" || w.status === "running";
    const lede = "Started " + startedAt(w.created_at) + (meter ? " · " + meter.label : "");
    const head = pageHead("#" + w.number + " " + chatName(w), lede, taskStatus(w.status, w.stop_requested));
    const title = head.querySelector("h1");
    title.id = "task-title";
    title.tabIndex = -1;
    page.replaceChildren(backLink(), head, subTabs([
      { id: "overview", label: "Overview", build: (b) => overviewTab(b, w, id, active, () => { shown = ""; draw(); }) },
      { id: "activity", label: "Activity", build: (b) => activityTab(b, id, active) },
      { id: "technical", label: "Technical", build: (b) => technicalTab(b, w, id) },
    ], "Task sections", { initial: openTab || undefined, onPick: (tid) => { openTab = tid; } }));
    if (first) title.focus();
    else if (hadFocus) { const cur = page.querySelector(".subtab.current"); if (cur) cur.focus(); }
  }

  // backLink goes back to the list of tasks.
  function backLink() { return h("a", { class: "back", href: "#/tasks" }, icon("back"), h("span", {}, "All tasks")); }

  await draw(true);
  timer = setInterval(() => { if (!document.hidden) draw(false); }, 4000);
  return () => clearInterval(timer);
}

// overviewTab shows the brief, the outcome and, for a running task, the
// controls to add context or stop it.
function overviewTab(box, w, id, active, refresh) {
  const cards = [];
  cards.push(card({
    title: "The brief", hint: "What the worker was asked to do.",
    body: [h("p", { class: "brief" }, w.goal),
      w.instructions ? h("details", { class: "fold" }, h("summary", {}, "Extra instructions"), h("p", { class: "brief" }, w.instructions)) : null],
  }));

  if (active) {
    const stop = card({
      title: "Working on it", hint: "The worker is busy in the background. This page updates by itself.",
      foot: [button("Stop this task", async (e) => {
        const s = await busy(e.currentTarget, "Stopping…", () => api("POST", "/api/workers/" + id + "/stop"));
        showCardError(stop, s.ok ? "" : errMsg(s));
        if (s.ok) { toast("Stop requested."); refresh(); }
      }, "ghost danger"), h("span", { class: "spacer" })],
    });
    cards.push(stop, contextCard(id));
  }

  if (w.status === "limit_reached" || (w.status === "failed" && w.reason === "interrupted")) {
    const more = card({
      title: "Give it more room",
      hint: w.one_shot ? "This worker makes a single request, with no tools, and it did not finish in time. Trying again sends the same request with a longer time limit. Your agent is told when it finishes."
        : "The worker stopped before it finished, but its notes are kept. Continuing starts it again with a summary of what it already did and a higher limit. Your agent is told when it finishes.",
      foot: button(w.one_shot ? "Try again with more time" : "Continue with more room", async (e) => {
        const s = await busy(e.currentTarget, "Continuing…", () => api("POST", "/api/workers/" + id + "/resume", {}));
        showCardError(more, s.ok ? "" : errMsg(s));
        if (s.ok) { toast("Back to work."); refresh(); }
      }, "primary"),
    });
    cards.push(more);
  }

  const body = [];
  const media = artifactList(w.artifacts);
  // clean drops lines that only point at stored media when the media itself
  // renders below, so raw references never contradict the rendered image.
  const clean = (text) => (media ? stripArtifactLines(text) : String(text));
  // The summary repeats the result, so it shows only when there is no result.
  if (w.summary && !w.result) {
    const summary = clean(w.summary);
    if (summary.trim()) body.push(h("p", {}, summary));
  }
  if (w.reason && TASK_REASONS[w.reason]) body.push(h("p", { class: "notice warn" }, reasonNotice(w)));
  if (w.result) {
    const info = w.result.info;
    if (w.result.inline !== undefined) {
      const text = clean(w.result.inline);
      if (text.trim()) body.push(resultText(text));
    } else {
      body.push(h("p", { class: "hint" }, "The full answer is long. Read it a piece at a time:"), chunkReader(info.id, { strip: !!media }));
    }
  }
  if (media) body.push(media);
  if (!active && !body.length) body.push(h("p", { class: "hint" }, "This task finished without leaving an answer."));
  if (body.length) cards.push(card({ title: "What it found", body }));
  box.append(h("div", { class: "stack" }, cards));
}

// stripArtifactLines removes lines that only point at stored media — a line
// that is nothing but an "![description](artifact:ID)" marker or an
// "artifact:ID (…)" reference, or that begins "Generated media" — from a
// text, so the words never contradict the media rendered below them. Prose
// that merely mentions an artifact reference keeps its line.
function stripArtifactLines(text) {
  return String(text).split("\n").filter((line) => {
    const t = line.trim();
    if (/^generated media/i.test(t)) return false;
    return !/^(?:!\[[^\]\n]*\]\(artifact:[0-9a-f]+\)|artifact:[0-9a-f]+(?:\s*\([^()\n]*\))?)\s*$/i.test(t);
  }).join("\n");
}

// resultText shows a result as readable text. Data that looks like JSON is
// shown as code so it is not mistaken for prose.
function resultText(text) {
  const t = String(text).trim();
  if (t[0] === "{" || t[0] === "[") return codeBlock(pretty(t), "json");
  return renderMarkdown(t);
}

// contextCard lets the user send a note to a running task, with a plain
// explanation of what happens to it. The note field is in the body and the
// Send button in the foot; the button belongs to the form through its form
// attribute, so it submits the form from outside it.
function contextCard(id) {
  const fid = nextId("ctx");
  const note = textarea("", 3, { maxlength: 4096, placeholder: "For example: focus on free options only" });
  const send = h("button", { type: "submit", form: fid, class: "btn primary" }, "Send note");
  const form = h("form", { id: fid }, field("Note for the worker", note));
  const el = card({
    title: "Add context", hint: "Steer the worker while it is busy.",
    body: [form, h("details", { class: "fold" }, h("summary", {}, "How does this work?"),
      h("ul", { class: "plain" },
        h("li", {}, "Your note is saved and handed to the worker the next time it starts a new step."),
        h("li", {}, "It will not interrupt something the worker is in the middle of, so the effect may take a moment."),
        h("li", {}, "The worker treats it as extra guidance. It still follows its original brief and its limits."),
        h("li", {}, "Each note is delivered once. Add another note any time to steer it further.")))],
    foot: send,
  });
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const g = await busy(send, "Sending…", () => api("POST", "/api/workers/" + id + "/guidance", { text: note.value }));
    showCardError(el, g.ok ? "" : errMsg(g));
    if (g.ok) { note.value = ""; toast("Note sent. The worker will read it before its next step."); }
  });
  return el;
}

// activityTab lists what the worker did in plain words, newest last.
function activityTab(box, id, active) {
  const list = h("ol", { class: "activity" });
  const none = h("p", { class: "hint" }, active ? "Nothing yet. The worker is just getting started." : "No steps were recorded.");
  const cursors = [0]; // where each page starts in the log
  const pages = pagerBar((n) => load(n));
  const el = card({
    title: "What the worker did", hint: "A short log of its steps. The raw data is in the Technical tab.",
    body: [list, none, pages.el],
    foot: [button("Refresh", () => load(current), "small")],
  });
  let current = 0;
  box.append(el);

  // load shows one page of log entries, keeping only the friendly ones.
  async function load(n) {
    const l = await api("GET", "/api/workers/" + id + "/logs?after=" + cursors[n] + "&limit=50");
    if (!l.ok) { showCardError(el, errMsg(l)); return; }
    showCardError(el, "");
    current = n;
    cursors[n + 1] = l.data.next_after || cursors[n];
    list.replaceChildren();
    for (const e of l.data.entries) {
      const line = activityLine(e);
      if (line) list.append(h("li", { class: "activity-row" }, h("span", { class: "dot", "aria-hidden": "true" }), h("span", {}, line)));
    }
    pages.set(n, "Page " + (n + 1), !!l.data.more);
    none.hidden = list.children.length > 0;
  }
  load(0);
}

// activityLine turns one log entry into a friendly sentence, or null to skip
// entries (like raw tool results) that only matter to power users.
function activityLine(e) {
  if (e.kind === "tool_call") return toolLabel(e.name, true);
  if (e.kind === "tool_error") return "A step did not work out: " + toolLabel(e.name, true);
  if (e.kind === "model_error") return "Hit a problem talking to its model";
  return null;
}

// technicalTab holds the data power users look for: identifiers, limits,
// lifecycle events, the raw call log and stored results.
function technicalTab(box, w, id) {
  const facts = [["Task ID", id], ["Status", w.status + (w.reason ? " (" + w.reason + ")" : "")], ["Model", w.model || "default"]];
  if (w.one_shot) facts.push(["Kind", "One-shot (a single reply, no tools)"]);
  else facts.push(["Tool-call limit", String(w.max_tool_calls)]);
  facts.push(["Time limit", w.max_seconds + " s"]);
  if (w.result) facts.push(["Result ID", w.result.info.id], ["Result size", resultSize(w.result.info)]);
  const cards = [
    card({ title: "Details", body: factList(facts) }),
    card({ title: "Lifecycle events", body: w.events.length ? factList(w.events.map((e) => [new Date(e.at).toLocaleTimeString(), e.status + (e.detail ? " · " + e.detail : "")])) : h("p", { class: "hint" }, "No events recorded.") }),
  ];

  const logs = h("ol", { class: "log" });
  const none = h("p", { class: "hint" }, w.one_shot
    ? "Nothing to show. A one-shot worker makes no tool calls, so there are no steps to log. Its answer is in the stored result and the task summary."
    : "Nothing recorded yet. Steps appear here as the worker makes tool calls.");
  const cursors = [0]; // where each page starts in the log
  const pages = pagerBar((n) => loadLogs(n));
  const rawCard = card({ title: "Raw call log", hint: "Every request and result, exactly as recorded.", body: [logs, none, pages.el] });
  // loadLogs shows one page of raw log entries.
  async function loadLogs(n) {
    const l = await api("GET", "/api/workers/" + id + "/logs?after=" + cursors[n]);
    if (!l.ok) { showCardError(rawCard, errMsg(l)); return; }
    showCardError(rawCard, "");
    cursors[n + 1] = l.data.next_after || cursors[n];
    logs.replaceChildren();
    for (const e of l.data.entries) {
      const text = pretty(e.detail) + (e.truncated ? " […]" : "");
      logs.append(h("li", { class: "log-row" }, h("div", { class: "who" }, e.kind + (e.name ? " · " + e.name : "")), codeBlock(text, /^\s*[{[]/.test(text) ? "json" : "text")));
    }
    pages.set(n, "Page " + (n + 1), !!l.data.more);
    none.hidden = logs.children.length > 0;
  }
  cards.push(rawCard);
  if (w.result && w.result.inline !== undefined) {
    const text = pretty(w.result.inline);
    cards.push(card({ title: "Stored result", body: codeBlock(text, /^\s*[{[]/.test(text) ? "json" : "text") }));
  }
  box.append(h("div", { class: "stack" }, cards));
  loadLogs(0);
}

// chunkReader pages through a large result a few parts at a time. opts.start
// is the first part to read (default 1), opts.strip drops media-marker lines
// from the text (used where the media itself renders below) and opts.label
// renames the read button.
function chunkReader(rid, opts) {
  opts = opts || {};
  const box = h("div", { class: "stack" });
  let next = opts.start || 1;
  const btn = button(opts.label || "Read the answer", async () => {
    const c = await busy(btn, "Reading…", () => api("GET", "/api/results/" + rid + "/chunks?start=" + next + "&count=3"));
    const old = box.querySelector(".notice");
    if (old) old.remove();
    if (!c.ok) { box.append(h("p", { class: "notice bad", role: "alert" }, errMsg(c))); return; }
    for (const ch of c.data.chunks) {
      const text = opts.strip ? stripArtifactLines(ch.text) : ch.text;
      if (text.trim()) box.append(h("h4", {}, "Part " + ch.number + " of " + c.data.info.chunk_count), resultText(text));
    }
    if (c.data.next_chunk) { next = c.data.next_chunk; btn.textContent = "Read more"; } else btn.hidden = true;
  }, "small");
  return h("div", { class: "stack" }, box, h("div", { class: "row" }, btn));
}
