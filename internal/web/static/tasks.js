// Falco web UI: the Tasks screen. A task is a piece of background work the
// agent hands to a worker. The list is a table (chat name, task number,
// brief, status, start time) under a search bar and status filter, with a
// card to search what finished workers found.
// Opening a task shows its brief and result first, with the step-by-step
// activity and the technical data in separate tabs. Components and spacing
// follow docs/design-language.md.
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

// taskStatus returns the status pill for a task status and a stop flag.
function taskStatus(status, stopping) {
  const w = TASK_WORDS[status] || ["", status];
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

// tasksView shows the task list, or one task when id is given.
async function tasksView(root, id) {
  return id ? taskDetail(root, id) : taskList(root);
}

// taskList draws the search bar and the table of tasks, and keeps the table
// fresh while it is open. The search and the status filter are answered by the
// server, so they cover every task and not only the ones on screen.
async function taskList(root) {
  const box = h("div", {});
  let status = "";
  let shown = ""; // what the table currently shows, so an unchanged refresh leaves it alone
  let extra = []; // tasks added by "Load more", kept until the search or filter changes
  let lastQuery = "";
  let extraMore = false; // whether the server has still more after the extra pages
  const q = input("search", "", { maxlength: 100, placeholder: "Search by chat, brief or task number" });
  const filter = select([
    { value: "", label: "All tasks" }, { value: "active", label: "Working or waiting" },
    { value: "done", label: "Done" }, { value: "problem", label: "Stopped or failed" },
  ], "", (v) => { status = v; load(); }, "Show");
  const bar = h("div", { class: "toolbar", role: "search" },
    h("div", { class: "field grow" }, h("label", { for: "task-search" }, "Search tasks"), q),
    h("div", { class: "field" }, h("span", { class: "label", id: "task-filter-label" }, "Show"), filter.el));
  q.id = "task-search";
  root.replaceChildren(h("div", { class: "page" },
    pageHead("Tasks", "When a job is too big for one reply, such as research, your agent sends a worker to do it in the background. Every worker's job shows up here."),
    bar, box,
    searchCard()));

  // load fetches the matching tasks and redraws the table when something changed.
  async function load() {
    const words = q.value.trim();
    if (words + "|" + status !== lastQuery) { extra = []; lastQuery = words + "|" + status; }
    const r = await api("GET", "/api/workers?q=" + encodeURIComponent(words) + "&status=" + encodeURIComponent(status));
    if (!r.ok) { shown = ""; box.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    const first = r.data.workers;
    const list = first.concat(extra.filter((t) => !first.some((f) => f.id === t.id)));
    const more = extra.length ? extraMore : !!r.data.more;
    const sig = JSON.stringify([words, status, more, list.map((t) => [t.id, t.number, t.status, t.stop_requested, t.chat_title, t.created_at])]);
    if (sig === shown) return;
    shown = sig;
    if (!list.length) {
      const narrowed = words || status;
      box.replaceChildren(h("div", { class: "table-wrap" }, narrowed
        ? emptyState("tasks", "No tasks match", "Try other words, or show all tasks.")
        : emptyState("tasks", "No tasks yet", "Ask for something big in a chat, like researching a topic, and the task will appear here.")));
      return;
    }
    const table = dataTable([
      { label: "Chat", cls: "main", cell: (t) => h("a", { href: "#/tasks/" + t.id }, chatName(t)) },
      { label: "Task", cls: "num", cell: (t) => "#" + t.number },
      { label: "Brief", cls: "text", cell: (t) => t.brief },
      { label: "Status", cell: (t) => taskStatus(t.status, t.stop_requested) },
      { label: "Started", cls: "muted", cell: (t) => startedAt(t.created_at) },
    ], list, { onOpen: (t) => { location.hash = "#/tasks/" + t.id; }, caption: "Tasks" });
    const btn = h("button", { type: "button", class: "btn", hidden: !more }, "Load more");
    btn.addEventListener("click", () => busy(btn, "Loading…", async () => {
      const n = await api("GET", "/api/workers?q=" + encodeURIComponent(words) + "&status=" + encodeURIComponent(status) + "&offset=" + list.length);
      if (!n.ok) { toast(errMsg(n), "bad"); return; }
      extra = list.slice(first.length).concat(n.data.workers);
      extraMore = !!n.data.more;
      shown = "";
      await load();
    }));
    box.replaceChildren(table, h("div", { class: "toolbar" }, btn));
  }
  // Typing searches after a short pause, so each key press does not hit the server.
  let pause = null;
  q.addEventListener("input", () => { clearTimeout(pause); pause = setTimeout(load, 250); });
  await load();
  const timer = setInterval(() => { if (!document.hidden) load(); }, 5000);
  return () => { clearInterval(timer); clearTimeout(pause); };
}

// taskDetail shows one task. The page is rebuilt when the task's status
// changes, so a finished task shows its result without a reload.
async function taskDetail(root, id) {
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  let shown = "";
  let timer = null;

  // draw loads the task and builds the page when something has changed.
  async function draw(first) {
    const r = await api("GET", "/api/workers/" + id);
    if (!r.ok) { page.replaceChildren(backLink(), h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    const w = r.data;
    const sig = w.status + ":" + (w.stop_requested ? "s" : "") + ":" + (w.summary || "").length;
    if (sig === shown) return;
    shown = sig;
    const active = w.status === "queued" || w.status === "running";
    const head = pageHead("#" + w.number + " " + chatName(w), "Started " + startedAt(w.created_at), taskStatus(w.status, w.stop_requested));
    const title = head.querySelector("h1");
    title.id = "task-title";
    title.tabIndex = -1;
    page.replaceChildren(backLink(), head, subTabs([
      { id: "overview", label: "Overview", build: (b) => overviewTab(b, w, id, active, () => { shown = ""; draw(); }) },
      { id: "activity", label: "Activity", build: (b) => activityTab(b, id, active) },
      { id: "technical", label: "Technical", build: (b) => technicalTab(b, w, id) },
    ], "Task sections"));
    if (first) title.focus();
    loadMeter(head, w);
  }

  // loadMeter adds this worker's own context and cost to the head's one-line lede.
  async function loadMeter(head, w) {
    const u = await api("GET", "/api/workers/" + id + "/usage");
    const m = u.ok ? usageSummary(u.data) : null;
    const lede = head.querySelector(".lede");
    if (m && lede && head.isConnected) lede.textContent = "Started " + startedAt(w.created_at) + " · This worker: " + m.label;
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
      status: taskStatus(w.status, w.stop_requested),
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
  if (w.summary) body.push(h("p", {}, w.summary));
  if (w.reason && TASK_REASONS[w.reason]) body.push(h("p", { class: "notice warn" }, TASK_REASONS[w.reason]));
  if (w.result) {
    const info = w.result.info;
    if (w.result.inline !== undefined) body.push(resultText(w.result.inline));
    else body.push(h("p", { class: "hint" }, "The full answer is long. Read it a piece at a time:"), chunkReader(info.id));
  }
  const media = artifactList(w.artifacts);
  if (media) body.push(media);
  if (!active && !body.length) body.push(h("p", { class: "hint" }, "This task finished without leaving an answer."));
  if (body.length) cards.push(card({ title: "What it found", body }));
  if (!active) cards.push(card({ title: "Add context", body: h("p", { class: "hint" }, "This task is over, so it cannot take new notes. Ask your agent in the chat to start a new one if you want more.") }));
  box.append(h("div", { class: "stack" }, cards));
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
  const more = button("Show more", () => load(), "small");
  more.hidden = true;
  let after = 0;
  const el = card({
    title: "What the worker did", hint: "A short log of its steps. The raw data is in the Technical tab.",
    body: [list, none],
    foot: [more, button("Refresh", () => load(), "small")],
  });
  box.append(el);

  // load fetches the next page of log entries and adds the friendly ones.
  async function load() {
    const l = await api("GET", "/api/workers/" + id + "/logs?after=" + after + "&limit=50");
    if (!l.ok) { showCardError(el, errMsg(l)); return; }
    showCardError(el, "");
    for (const e of l.data.entries) {
      const line = activityLine(e);
      if (line) list.append(h("li", { class: "activity-row" }, h("span", { class: "dot", "aria-hidden": "true" }), h("span", {}, line)));
    }
    after = l.data.next_after || after;
    more.hidden = !l.data.more;
    none.hidden = list.children.length > 0;
  }
  load();
}

// activityLine turns one log entry into a friendly sentence, or null to skip
// entries (like raw tool results) that only matter to power users.
function activityLine(e) {
  if (e.kind === "tool_call") return toolLabel(e.name, true);
  if (e.kind === "tool_error") return "A step did not work out: " + toolLabel(e.name, true).toLowerCase();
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
  if (w.result) facts.push(["Result ID", w.result.info.id], ["Result size", w.result.info.bytes + " bytes in " + w.result.info.chunk_count + " part(s)"]);
  const cards = [
    card({ title: "Details", body: factList(facts) }),
    card({ title: "Lifecycle events", body: w.events.length ? factList(w.events.map((e) => [new Date(e.at).toLocaleTimeString(), e.status + (e.detail ? " · " + e.detail : "")])) : h("p", { class: "hint" }, "No events recorded.") }),
  ];

  const logs = h("ol", { class: "log" });
  const none = h("p", { class: "hint" }, w.one_shot
    ? "Nothing to show. A one-shot worker makes no tool calls, so there are no steps to log. Its answer is in the stored result and the task summary."
    : "Nothing recorded yet. Steps appear here as the worker makes tool calls.");
  const more = button("Load more", () => loadLogs(), "small");
  const rawCard = card({ title: "Raw call log", hint: "Every request and result, exactly as recorded.", body: [logs, none], foot: more });
  const foot = rawCard.querySelector(".card-foot");
  foot.hidden = true;
  let after = 0;
  // loadLogs adds the next page of raw log entries.
  async function loadLogs() {
    const l = await api("GET", "/api/workers/" + id + "/logs?after=" + after);
    if (!l.ok) { showCardError(rawCard, errMsg(l)); return; }
    showCardError(rawCard, "");
    for (const e of l.data.entries) {
      const text = pretty(e.detail) + (e.truncated ? " […]" : "");
      logs.append(h("li", { class: "log-row" }, h("div", { class: "who" }, e.kind + (e.name ? " · " + e.name : "")), codeBlock(text, /^\s*[{[]/.test(text) ? "json" : "text")));
    }
    after = l.data.next_after || after;
    foot.hidden = !l.data.more;
    none.hidden = logs.children.length > 0;
  }
  cards.push(rawCard);
  if (w.result && w.result.inline !== undefined) {
    const text = pretty(w.result.inline);
    cards.push(card({ title: "Stored result", body: codeBlock(text, /^\s*[{[]/.test(text) ? "json" : "text") }));
  }
  box.append(h("div", { class: "stack" }, cards));
  loadLogs();
}

// chunkReader pages through a large result a few parts at a time.
function chunkReader(rid) {
  const box = h("div", { class: "stack" });
  let next = 1;
  const btn = button("Read the answer", async () => {
    const c = await api("GET", "/api/results/" + rid + "/chunks?start=" + next + "&count=3");
    if (!c.ok) { box.append(h("p", { class: "notice bad", role: "alert" }, errMsg(c))); return; }
    for (const ch of c.data.chunks) box.append(h("h4", {}, "Part " + ch.number + " of " + c.data.info.chunk_count), resultText(ch.text));
    if (c.data.next_chunk) { next = c.data.next_chunk; btn.textContent = "Read more"; } else btn.hidden = true;
  }, "small");
  return h("div", { class: "stack" }, box, h("div", { class: "row" }, btn));
}

// searchCard searches the text of stored task results. The field is in the
// body and the Search button in the foot (tied to the form by its form attribute).
function searchCard() {
  const fid = nextId("search");
  const q = input("search", "", { maxlength: 200, required: true, placeholder: "Words to look for" });
  const hits = h("div", { "aria-live": "polite", hidden: true });
  const form = h("form", { id: fid, role: "search" }, field("Search results", q));
  const go = h("button", { type: "submit", form: fid, class: "btn primary" }, "Search");
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const r = await busy(go, "Searching…", () => api("GET", "/api/results/search?q=" + encodeURIComponent(q.value)));
    hits.hidden = false;
    if (!r.ok) { hits.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    hits.hidden = false;
    hits.replaceChildren(r.data.hits.length
      ? factList(r.data.hits.map((x) => ["Result " + x.result_id + ", part " + x.chunk, x.excerpt]))
      : h("p", { class: "hint" }, "No matches."));
  });
  return card({ title: "Search what workers found", hint: "Look for words in what finished tasks found.", body: [form, hits], foot: go });
}
