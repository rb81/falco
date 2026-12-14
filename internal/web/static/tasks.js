// Falco web UI: the Tasks screen. A task is a piece of background work the
// agent hands to a worker. The list is a plain table (chat name, task number,
// status, start time). Opening a task shows its brief and result first, with
// the step-by-step activity and the technical data in separate tabs.
"use strict";

// Plain words for each task status, and the light colour that goes with it.
const TASK_WORDS = {
  queued: ["busy", "Waiting to start"], running: ["busy", "Working"], completed: ["ok", "Done"],
  failed: ["bad", "Failed"], limit_reached: ["warn", "Stopped at its limit"], stopped: ["warn", "Stopped"],
};
// Plain explanations for why a task ended early.
const TASK_REASONS = {
  tool_limit: "It used all the steps it was allowed.", time_limit: "It ran out of time.", loop_guard: "It started repeating itself, so it was stopped.",
  context_limit: "It collected more than it could keep track of.", output_limit: "Its answer was too long.", execution_error: "Something went wrong while it worked.",
  interrupted: "Falco was restarted while it was working.",
};

// taskStatus returns the status light for a task status and a stop flag.
function taskStatus(status, stopping) {
  const w = TASK_WORDS[status] || ["off", status];
  return statusLight(w[0], w[1] + (stopping ? " (stopping)" : ""));
}

// startedAt formats a task's start time for people.
function startedAt(iso) {
  const d = new Date(iso);
  return isNaN(d) ? "" : d.toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
}

// chatName is the name shown for the chat a task came from.
const chatName = (t) => t.chat_title || "Untitled chat";

// tasksView shows the task list, or one task when id is given.
async function tasksView(root, id) {
  return id ? taskDetail(root, id) : taskList(root);
}

// taskList draws the table of tasks and keeps it fresh while it is open.
async function taskList(root) {
  const box = h("div", {});
  root.replaceChildren(h("div", { class: "page" },
    h("p", { class: "lede" }, "When a job is too big for one reply, such as research, your agent sends a worker to do it in the background. Every worker's job shows up here."),
    box,
    h("details", { class: "fold" }, h("summary", {}, "Search what workers found"), searchCard())));

  // load fetches the tasks and redraws the table.
  async function load() {
    const r = await api("GET", "/api/workers");
    if (!r.ok) { box.replaceChildren(h("p", { class: "notice bad" }, errMsg(r))); return; }
    if (!r.data.workers.length) {
      box.replaceChildren(h("div", { class: "empty small" }, h("h2", {}, "No tasks yet"), h("p", {}, "Ask for something big in a chat, like researching a topic, and the task will appear here.")));
      return;
    }
    const rows = r.data.workers.map((t) => {
      const open = () => { location.hash = "#/tasks/" + t.id; };
      const tr = h("tr", { class: "task-row", onclick: open },
        h("td", { class: "col-chat" }, h("a", { href: "#/tasks/" + t.id, onclick: (e) => e.stopPropagation() }, chatName(t))),
        h("td", { class: "col-num" }, "#" + t.number),
        h("td", { class: "col-status" }, taskStatus(t.status, t.stop_requested)),
        h("td", { class: "col-when" }, startedAt(t.created_at)));
      return tr;
    });
    box.replaceChildren(h("div", { class: "table-wrap" }, h("table", { class: "table" },
      h("thead", {}, h("tr", {}, h("th", { scope: "col" }, "Chat"), h("th", { scope: "col" }, "Task"), h("th", { scope: "col" }, "Status"), h("th", { scope: "col" }, "Started"))),
      h("tbody", {}, rows))));
  }
  await load();
  const timer = setInterval(() => { if (!document.hidden) load(); }, 5000);
  return () => clearInterval(timer);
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
    if (!r.ok) { page.replaceChildren(backLink(), h("p", { class: "notice bad" }, errMsg(r))); return; }
    const w = r.data;
    const sig = w.status + ":" + (w.stop_requested ? "s" : "") + ":" + (w.summary || "").length;
    if (sig === shown) return;
    shown = sig;
    const active = w.status === "queued" || w.status === "running";
    const head = h("header", { class: "task-head" },
      h("h2", { id: "task-title", tabindex: "-1", class: "task-title" }, chatName(w)),
      h("div", { class: "row" }, h("span", { class: "task-num" }, "Task #" + w.number), taskStatus(w.status, w.stop_requested), h("span", { class: "hint" }, "Started " + startedAt(w.created_at))));
    page.replaceChildren(backLink(), head, subTabs([
      { id: "overview", label: "Overview", build: (b) => overviewTab(b, w, id, active, () => { shown = ""; draw(); }) },
      { id: "activity", label: "Activity", build: (b) => activityTab(b, id, active) },
      { id: "technical", label: "Technical", build: (b) => technicalTab(b, w, id) },
    ], "Task sections"));
    if (first) $("task-title").focus();
    loadMeter(head);
  }

  // loadMeter adds this worker's own context and cost to the header.
  async function loadMeter(head) {
    const u = await api("GET", "/api/workers/" + id + "/usage");
    const m = u.ok ? usageSummary(u.data) : null;
    if (m && head.isConnected) head.append(h("p", { class: "hint task-usage" }, "This worker: " + m.label));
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
  box.append(card("The brief", "What the worker was asked to do.", h("p", { class: "brief" }, w.goal),
    w.instructions ? h("details", { class: "fold" }, h("summary", {}, "Extra instructions"), h("p", { class: "brief" }, w.instructions)) : null));

  if (active) box.append(card("Working on it", "The worker is busy in the background. This page updates by itself.",
    h("div", { class: "row" }, button("Stop this task", async (e) => {
      const s = await busy(e.currentTarget, "Stopping…", () => api("POST", "/api/workers/" + id + "/stop"));
      if (s.ok) { toast("Stop requested."); refresh(); } else toast(errMsg(s), "bad");
    }, "danger small")), contextForm(id)));

  if (w.status === "limit_reached" || (w.status === "failed" && w.reason === "interrupted")) box.append(card("Give it more room",
    w.one_shot ? "This worker makes a single request, with no tools, and it did not finish in time. Trying again sends the same request with a longer time limit. Your agent is told when it finishes."
      : "The worker stopped before it finished, but its notes are kept. Continuing starts it again with a summary of what it already did and a higher limit. Your agent is told when it finishes.",
    h("div", { class: "row" }, button(w.one_shot ? "Try again with more time" : "Continue with more room", async (e) => {
      const s = await busy(e.currentTarget, "Continuing…", () => api("POST", "/api/workers/" + id + "/resume", {}));
      if (s.ok) { toast("Back to work."); refresh(); } else toast(errMsg(s), "bad");
    }, "primary small"))));

  const body = [];
  if (w.summary) body.push(h("p", {}, w.summary));
  if (w.reason && TASK_REASONS[w.reason]) body.push(h("p", { class: "notice warn" }, TASK_REASONS[w.reason]));
  if (w.result) {
    const info = w.result.info;
    if (w.result.inline !== undefined) body.push(resultText(w.result.inline));
    else body.push(h("p", { class: "hint" }, "The full answer is long. Read it a piece at a time:"), chunkReader(info.id));
  }
  if (!active && !body.length) body.push(h("p", { class: "hint" }, "This task finished without leaving an answer."));
  if (body.length) box.append(card("What it found", null, ...body));
  if (!active) box.append(card("Add context", null, h("p", { class: "hint" }, "This task is over, so it cannot take new notes. Ask your agent in the chat to start a new one if you want more.")));
}

// resultText shows a result as readable text. Data that looks like JSON is
// shown as code so it is not mistaken for prose.
function resultText(text) {
  const t = String(text).trim();
  if (t[0] === "{" || t[0] === "[") return codeBlock(pretty(t), "json");
  return renderMarkdown(t);
}

// contextForm lets the user send a note to a running task, with a plain
// explanation of what happens to it.
function contextForm(id) {
  const note = textarea("", 3, { maxlength: 4096, "aria-label": "Note for this task", placeholder: "For example: focus on free options only" });
  const send = h("button", { type: "submit", class: "btn small primary" }, "Send note");
  const form = h("form", { class: "stack context" }, h("h4", {}, "Add context"), note,
    h("div", { class: "row end" }, send),
    h("details", { class: "fold" }, h("summary", {}, "How does this work?"),
      h("ul", { class: "plain" },
        h("li", {}, "Your note is saved and handed to the worker the next time it starts a new step."),
        h("li", {}, "It will not interrupt something the worker is in the middle of, so the effect may take a moment."),
        h("li", {}, "The worker treats it as extra guidance. It still follows its original brief and its limits."),
        h("li", {}, "Each note is delivered once. Add another note any time to steer it further."))));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const g = await busy(send, "Sending…", () => api("POST", "/api/workers/" + id + "/guidance", { text: note.value }));
    if (g.ok) { note.value = ""; toast("Note sent. The worker will read it before its next step."); } else toast(errMsg(g), "bad");
  });
  return form;
}

// activityTab lists what the worker did in plain words, newest last.
function activityTab(box, id, active) {
  const list = h("ol", { class: "activity" });
  const more = button("Show more", () => load(), "small ghost");
  more.hidden = true;
  let after = 0;
  box.append(card("What the worker did", "A short log of its steps. The raw data is in the Technical tab.", list, h("div", { class: "row" }, more, button("Refresh", () => load(), "small ghost"))));

  // load fetches the next page of log entries and adds the friendly ones.
  async function load() {
    const l = await api("GET", "/api/workers/" + id + "/logs?after=" + after + "&limit=50");
    if (!l.ok) { toast(errMsg(l), "bad"); return; }
    for (const e of l.data.entries) {
      const line = activityLine(e);
      if (line) list.append(h("li", { class: "activity-row" }, h("span", { class: "dot", "aria-hidden": "true" }), h("span", {}, line)));
    }
    after = l.data.next_after || after;
    more.hidden = !l.data.more;
    if (!list.children.length) list.append(h("li", { class: "hint" }, active ? "Nothing yet. The worker is just getting started." : "No steps were recorded."));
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
  box.append(card("Details", null, h("dl", { class: "facts" }, facts.map(([k, v]) => [h("dt", {}, k), h("dd", {}, v)]))));
  box.append(card("Lifecycle events", null, h("ul", { class: "steps" }, w.events.map((e) => h("li", {}, new Date(e.at).toLocaleTimeString() + " · " + e.status + (e.detail ? " · " + e.detail : ""))))));

  const logs = h("ol", { class: "log" });
  const more = button("Load more", () => loadLogs(), "small ghost");
  more.hidden = true;
  let after = 0;
  // loadLogs adds the next page of raw log entries.
  async function loadLogs() {
    const l = await api("GET", "/api/workers/" + id + "/logs?after=" + after);
    if (!l.ok) { toast(errMsg(l), "bad"); return; }
    for (const e of l.data.entries) logs.append(h("li", { class: "log-row" }, h("div", { class: "who" }, e.kind + (e.name ? " · " + e.name : "")), h("pre", {}, pretty(e.detail) + (e.truncated ? " […]" : ""))));
    after = l.data.next_after || after;
    more.hidden = !l.data.more;
    if (!logs.children.length) {
      logs.append(h("li", { class: "hint" }, w.one_shot
        ? "Nothing to show. A one-shot worker makes no tool calls, so there are no steps to log. Its answer is in the stored result and the task summary."
        : "Nothing recorded yet. Steps appear here as the worker makes tool calls."));
    }
  }
  const fold = h("details", { class: "fold" }, h("summary", {}, "Raw call log"), logs, more);
  fold.addEventListener("toggle", () => { if (fold.open && !after) loadLogs(); });
  box.append(card("Raw data", "Every request and result, exactly as recorded.", fold));
  if (w.result && w.result.inline !== undefined) box.append(card("Stored result", null, h("pre", { class: "code-plain" }, pretty(w.result.inline))));
}

// chunkReader pages through a large result a few parts at a time.
function chunkReader(rid) {
  const box = h("div", {});
  let next = 1;
  const btn = button("Read the answer", async () => {
    const c = await api("GET", "/api/results/" + rid + "/chunks?start=" + next + "&count=3");
    if (!c.ok) { toast(errMsg(c), "bad"); return; }
    for (const ch of c.data.chunks) box.append(h("h5", {}, "Part " + ch.number + " of " + c.data.info.chunk_count), resultText(ch.text));
    if (c.data.next_chunk) { next = c.data.next_chunk; btn.textContent = "Read more"; } else btn.hidden = true;
  }, "small");
  return h("div", {}, btn, box);
}

// searchCard searches the text of stored task results.
function searchCard() {
  const q = input("search", "", { maxlength: 200, required: true, placeholder: "Search results" });
  const hits = h("div", { "aria-live": "polite" });
  const form = h("form", { role: "search", class: "row grow" }, h("div", { class: "grow" }, q), h("button", { type: "submit", class: "btn" }, "Search"));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const r = await api("GET", "/api/results/search?q=" + encodeURIComponent(q.value));
    if (!r.ok) { hits.replaceChildren(h("p", { class: "notice bad" }, errMsg(r))); return; }
    hits.replaceChildren(r.data.hits.length ? h("ul", { class: "items" }, r.data.hits.map((x) => h("li", { class: "item" }, h("div", { class: "item-main" }, h("strong", {}, "Result " + x.result_id + ", part " + x.chunk), h("span", { class: "hint" }, x.excerpt))))) : h("p", { class: "hint" }, "No matches."));
  });
  return h("div", { class: "stack" }, h("p", { class: "hint" }, "Look for words in what finished tasks found."), form, hits);
}
