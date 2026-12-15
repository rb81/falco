// Falco web UI: the chat screen and the chat list in the sidebar.
//
// The transcript is drawn by a small keyed renderer: every message or group of
// tool steps has a stable key, is created once, and is only touched again when
// its own data changes. Events from the server only change state and ask for a
// redraw; redraws are batched into one per animation frame. This keeps long
// tool runs (hundreds of steps) smooth and stops text from flickering or
// disappearing while a reply streams in.
//
// The stream is read with fetch because EventSource cannot send the headers
// the API requires.
"use strict";

let agentName = "Falco"; // display name of the assistant; updated from settings

// later runs a function on the next frame (or soon after, where there are no frames).
const later = (fn) => (window.requestAnimationFrame ? window.requestAnimationFrame(fn) : setTimeout(fn, 16));

// markSeen tells the server the user has read this chat, which clears its
// "new reply" icon and its reply notifications. It is safe to call often.
async function markSeen(id) {
  if (!id) return;
  await api("POST", "/api/conversations/" + id + "/seen");
  Convs.load();
  Notes.refresh();
}

// ---- chat list (sidebar) ---------------------------------------------------

// CONV_STATES maps a chat's display state (from the server) to its icon class
// and a plain label. The icon sits left of the title: a pulsing blue dot while
// the agent answers, a spinning ring while workers are busy, an amber dot when
// the chat needs a decision, a green dot for a new reply and a red one for a
// problem. Idle chats show a quiet outline.
const CONV_STATES = {
  working: ["working", "The agent is working"],
  background: ["background", "Workers are busy on this chat"],
  needs_you: ["needs", "Needs your review"],
  attention: ["attention", "New reply to read"],
  idle: ["idle", "Nothing new"],
};

// convIcon builds the status icon for one chat in the list.
function convIcon(c) {
  let key = c.display || "idle";
  if (key === "attention" && c.outcome === "failed") key = "problem";
  const [cls, label] = key === "problem" ? ["problem", "Something went wrong"] : (CONV_STATES[key] || CONV_STATES.idle);
  return h("span", { class: "conv-icon conv-" + cls, role: "img", "aria-label": label, title: label });
}

const Convs = {
  list: [], current: "", box: null, timer: null, sig: "",

  // mount puts the list into the sidebar element and starts light polling.
  mount(box) { this.box = box; },

  // load fetches the list again and redraws it.
  async load() {
    const r = await api("GET", "/api/conversations");
    if (!r.ok) return false;
    this.list = r.data.conversations || [];
    this.draw();
    return true;
  },

  // titleOf is the display name of a chat.
  titleOf(id) {
    const c = this.list.find((x) => x.id === id);
    return c && c.title ? c.title : "New chat";
  },

  // setCurrent marks which chat is open.
  setCurrent(id) { this.current = id || ""; this.draw(); },

  // draw renders the sidebar list. It skips the work when nothing visible
  // changed and keeps keyboard focus on the same chat link, so the regular
  // refresh never makes the focus jump away.
  draw() {
    if (!this.box) return;
    const sig = this.current + "|" + JSON.stringify(this.list.map((c) => [c.id, c.title, c.display, c.outcome]));
    if (sig === this.sig) return;
    this.sig = sig;
    const focused = document.activeElement;
    const keep = focused && this.box.contains(focused) ? focused.getAttribute("href") : null;
    if (!this.list.length) { fill(this.box, h("p", { class: "conv-empty" }, "Your chats will appear here.")); return; }
    fill(this.box, h("h2", { class: "side-label" }, "Recent"), h("ul", { class: "conv-list" }, this.list.map((c) => h("li", {},
      h("a", { class: "conv" + (c.id === this.current ? " current" : ""), href: "#/chat/" + c.id, "aria-current": c.id === this.current ? "page" : null },
        convIcon(c),
        h("span", { class: "conv-title" }, c.title || "New chat"))))));
    if (keep) [...this.box.querySelectorAll("a")].find((a) => a.getAttribute("href") === keep)?.focus();
  },

  // start begins refreshing the list every few seconds while the page is visible.
  start() { this.stop(); this.timer = setInterval(() => { if (!document.hidden) this.load(); }, 8000); },
  stop() { if (this.timer) clearInterval(this.timer); this.timer = null; this.sig = ""; },
};

// ---- explaining problems ---------------------------------------------------

// explain turns a server error into a title, plain advice and whether the
// problem is a limit (where "Continue" makes sense).
function explain(text) {
  const t = (text || "").toLowerCase();
  if (t.includes("limit")) {
    return { title: "This reply hit a safety limit", limit: true,
      body: "It stopped before it finished, but your chat is safe. Choose Continue to let it carry on, or raise the limits under Settings, Advanced." };
  }
  if (t.includes("timeout") || t.includes("deadline")) {
    return { title: "The model took too long to answer", body: "Nothing was lost. Try again, or pick a faster model under Settings, Models." };
  }
  return { title: "This reply failed", body: "Try again. If it keeps happening, check your model and tools under Settings." };
}

const OUTCOME_NOTES = {
  stopped: "You stopped this reply.",
  interrupted: "This reply was interrupted, for example by a restart. You can retry it.",
};

// ---- chat screen -----------------------------------------------------------

// chatView builds the chat screen for conversation convId ("" is a new, empty
// chat that is only created on the first message). It returns a cleanup function.
async function chatView(root, convId) {
  const S = {
    id: convId, messages: [], pending: [], run: { state: "idle", outcome: "", error: "" }, live: "", lastId: 0, alert: "",
    use: null, useTimer: 0, ctl: null, closed: false, stick: true, hasModel: true, editing: 0, queued: false, liveTimer: 0,
  };
  const cache = new Map(); // block key -> {el, sig, upd}

  // ---- structure ---------------------------------------------------------
  const heading = h("h1", { class: "sr-only" }); // the visible title is in the top bar
  const inner = h("div", { class: "thread-inner" });
  const thread = h("div", { class: "thread", role: "log", "aria-label": "Conversation", tabindex: "0" }, inner);
  const emptyEl = h("div", {});
  const pendEl = h("div", { class: "pend" });
  const liveEl = h("article", { class: "msg msg-assistant live", hidden: true });
  const thinkEl = h("div", { class: "thinking", hidden: true, role: "status" }, h("span", { class: "typing", "aria-hidden": "true" }, h("span"), h("span"), h("span")), h("span", {}, "Working…"));
  // waitEl tells the user the agent is idle only because a background task is still working.
  const waitEl = h("a", { class: "thinking waiting", hidden: true, role: "status", href: "#/tasks" }, h("span", { class: "typing", "aria-hidden": "true" }, h("span"), h("span"), h("span")), h("span", {}));
  const tailEl = h("div", { class: "tail" }, pendEl, liveEl, thinkEl, waitEl);
  const jump = h("button", { type: "button", class: "jump", hidden: true, "aria-label": "Jump to latest message", onclick: () => scrollDown(true) }, icon("down"), "Latest");
  const notice = h("div", { class: "notice-slot" });
  const box = h("textarea", { class: "composer-input", rows: 1, maxlength: 8192, placeholder: "Message " + agentName, "aria-label": "Message" });
  const sendBtn = h("button", { type: "submit", class: "send", title: "Send (Enter)", "aria-label": "Send" }, icon("send"));
  const stopBtn = h("button", { type: "button", class: "stop", hidden: true, onclick: () => stop() }, icon("stop"), h("span", {}, "Stop"));
  const form = h("form", { class: "dock-inner" }, notice,
    h("div", { class: "composer-box" }, box, stopBtn, sendBtn),
    h("p", { class: "hint composer-hint" }, "Enter to send, Shift+Enter for a new line. Replies come from an AI model and can be wrong."));
  root.replaceChildren(h("div", { class: "chat" }, heading, thread, jump, h("div", { class: "dock" }, form)));
  inner.append(emptyEl, tailEl);

  // ---- top bar -----------------------------------------------------------
  let topSig = "";

  // drawTop fills the top bar: the chat's title, rename and delete buttons, the
  // run state and the context meter. It does nothing when nothing changed, so
  // the buttons keep keyboard focus.
  function drawTop() {
    const title = S.id ? Convs.titleOf(S.id) : "New chat";
    const meter = usageSummary(S.use);
    const bg = Activity.byChat[S.id] || 0;
    const sig = title + "|" + S.run.state + "|" + bg + "|" + (meter ? meter.label : "");
    if (sig === topSig) return;
    topSig = sig;
    heading.textContent = title;
    const actions = S.id ? [iconButton("edit", "Rename chat", rename), iconButton("trash", "Delete chat", remove)] : [];
    setTop(title, actions,
      h("div", { class: "top-state-row" },
        S.run.state === "running" ? statusLight("busy", "Working") : bg ? statusLight("busy", bg === 1 ? "Worker busy" : bg + " workers busy") : S.run.state === "uncertain" ? statusLight("warn", "Needs your review") : null,
        meter ? usageMeter(meter) : null));
  }

  // usageMeter is the small context-and-cost readout. It opens a plain
  // explanation of the figures, since they are estimates. The word "nearly
  // full" is added at 90% so the warning never depends on colour.
  function usageMeter(m) {
    const bar = h("span", {});
    bar.style.width = (m.pct || 0) + "%"; // set through the style API; the CSP forbids style attributes
    return h("button", { type: "button", class: "meter meter-" + m.level, onclick: showUsage, "aria-label": "Usage: " + m.label + ". Open details" },
      m.pct === null ? null : h("span", { class: "meter-bar", "aria-hidden": "true" }, bar),
      h("span", {}, m.label + (m.level === "bad" ? " (nearly full)" : "")));
  }

  // showUsage explains the figures: one table row per model, then what each
  // model can do and cost.
  function showUsage() {
    const u = S.use;
    if (!u) return;
    const table = dataTable([
      { label: "Model", cls: "main", cell: (x) => x.model },
      { label: "In", cls: "num", cell: (x) => fmtTokens(x.input_tokens) },
      { label: "Out", cls: "num", cell: (x) => fmtTokens(x.output_tokens) },
      { label: "Calls", cls: "num", cell: (x) => String(x.calls) },
      { label: "Cost", cls: "num", cell: (x) => (x.cost_usd !== null && x.cost_usd !== undefined ? "about " + fmtMoney(x.cost_usd) : "no price") },
    ], u.models, { caption: "Usage by model" });
    openDialog("Usage in this chat", (done) => h("div", { class: "dialog-body" },
      h("p", {}, "Agent context: " + fmtTokens(u.context_used) + (u.context_limit ? " of " + fmtTokens(u.context_limit) + " tokens used by the agent's last request." : " tokens used by the agent's last request. The model's size is unknown.")),
      h("p", {}, "Cost covers the agent and every worker in this chat."),
      table,
      h("ul", { class: "report hint" }, u.models.map((x) => h("li", {}, x.model + ": " + modelFacts(x)))),
      h("p", { class: "hint" }, "Token counts come from your model provider. Sizes and prices come from a public model list, matched by name, so treat costs as estimates. Each worker's own context and cost are on its task page."),
      dialogFoot(button("Close", () => done(null), "primary"))));
  }

  // loadUsage fetches the figures, at most once every 1.5 seconds.
  function loadUsage() {
    if (!S.id || S.closed) return;
    clearTimeout(S.useTimer);
    S.useTimer = setTimeout(async () => {
      const r = await api("GET", "/api/conversations/" + S.id + "/usage");
      if (S.closed || !r.ok) return;
      S.use = r.data;
      drawTop();
    }, 1500);
  }

  // ---- scrolling ---------------------------------------------------------
  const nearBottom = () => thread.scrollHeight - thread.scrollTop - thread.clientHeight < 80;
  function scrollDown(force) {
    if (force) S.stick = true;
    if (S.stick) thread.scrollTop = thread.scrollHeight;
    jump.hidden = nearBottom();
  }
  thread.addEventListener("scroll", () => { S.stick = nearBottom(); jump.hidden = S.stick; });

  // ---- problems, rename and delete ---------------------------------------

  // problem shows a failure as an inline notice above the composer. It stays
  // until the user dismisses it or the next action works, so it is never missed.
  function problem(text) { S.alert = text; redraw(); }

  // rename asks for a new chat name and saves it.
  async function rename() {
    const t = await promptDialog("Rename chat", "Chat name (leave empty to name it automatically)", Convs.titleOf(S.id) === "New chat" ? "" : Convs.titleOf(S.id), 120);
    if (t === null) return;
    const r = await api("PUT", "/api/conversations/" + S.id, { title: t });
    if (!r.ok) { problem(errMsg(r)); return; }
    S.alert = "";
    await Convs.load(); drawTop();
    toast("Chat renamed.");
  }

  // remove deletes this chat after asking, then returns to a new chat.
  async function remove() {
    if (!await confirmDialog("Delete this chat?", "Its messages are deleted for good. A reply in progress is stopped.", "Delete", true)) return;
    const r = await api("DELETE", "/api/conversations/" + S.id);
    if (!r.ok) { problem(errMsg(r)); return; }
    toast("Chat deleted.");
    await Convs.load();
    location.hash = "#/chat";
  }

  // ---- building blocks -----------------------------------------------------

  // blocks groups the stored messages into things to draw: one block per
  // message, except that neighbouring tool calls and results share one group.
  function blocks() {
    const out = [];
    for (const m of S.messages) {
      const last = out[out.length - 1];
      if (m.kind === "call" || m.kind === "tool") {
        if (last && last.kind === "steps") last.msgs.push(m); else out.push({ key: "g" + m.id, kind: "steps", msgs: [m] });
      } else out.push({ key: "m" + m.id, kind: m.kind, m });
    }
    return out;
  }

  // pairSteps matches each tool result to the earliest call still waiting for
  // one. Tools run one at a time, so results arrive in the order of the calls.
  function pairSteps(msgs) {
    const steps = [], waiting = [];
    for (const m of msgs) {
      if (m.kind === "call") { const s = { call: m, result: null }; steps.push(s); waiting.push(s); }
      else if (waiting.length) waiting.shift().result = m;
      else steps.push({ call: null, result: m });
    }
    return steps;
  }

  // shorten cuts very long text for display; the full result stays stored.
  const shorten = (s, n) => (s.length > n ? s.slice(0, n) + "\n… (" + (s.length - n).toLocaleString() + " more characters not shown)" : s);

  // copyBtn copies a message to the clipboard and shows a tick for a moment.
  function copyBtn(text) {
    const b = iconButton("copy", "Copy", async () => {
      try { await navigator.clipboard.writeText(text); b.replaceChildren(icon("check")); setTimeout(() => b.replaceChildren(icon("copy")), 1200); announce("Copied"); }
      catch (e) { problem("Copying is not available in this browser."); }
    });
    return b;
  }

  // precedingUser finds the id of the user message that a reply answers.
  function precedingUser(id) {
    let found = 0;
    for (const m of S.messages) { if (m.id >= id) break; if (m.kind === "user") found = m.id; }
    return found;
  }

  // userBlock draws one of your messages, or its editor. The editor's buttons
  // sit right-aligned: Cancel (ghost), then Save (primary). A failed save shows
  // a notice inside the editor, beside the button that was pressed.
  function userBlock(b) {
    const m = b.m;
    const el = h("article", { class: "msg msg-user", "data-id": m.id });
    if (S.editing === m.id) {
      const ta = textarea(m.content, 3, { maxlength: 8192, required: true, "aria-label": "Edit your message" });
      const save = h("button", { type: "submit", class: "btn primary small" }, "Save and resend");
      const foot = h("div", { class: "row end" }, button("Cancel", () => { S.editing = 0; redraw(); }, "ghost small"), save);
      const f = h("form", { class: "edit" }, ta,
        h("p", { class: "hint" }, "Everything after this message is removed, then " + agentName + " replies again."), foot);
      let err = null;
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!ta.value.trim()) return;
        if (err) { err.remove(); err = null; }
        save.disabled = true;
        const why = await rewind(m.id, ta.value);
        save.disabled = false;
        if (why) { err = h("p", { class: "notice bad", role: "alert" }, why); f.insertBefore(err, foot); }
      });
      ta.addEventListener("keydown", (e) => { if (e.key === "Escape") { e.stopPropagation(); S.editing = 0; redraw(); } });
      el.append(f);
      later(() => ta.focus());
    } else {
      el.append(h("div", { class: "bubble" }, renderMarkdown(m.content)),
        h("div", { class: "actions" }, copyBtn(m.content),
          iconButton("edit", "Edit and resend", () => { S.editing = m.id; redraw(); }),
          iconButton("retry", "Retry from this message", () => retry(m.id))));
    }
    return { el, sig: "u" + m.id + (S.editing === m.id ? "e" : "") };
  }

  // assistantBlock draws a reply. Only the closing reply of a turn gets buttons.
  function assistantBlock(b, i, all) {
    const m = b.m;
    const next = all[i + 1];
    const closing = !next || next.kind === "user";
    const el = h("article", { class: "msg msg-assistant", "data-id": m.id },
      renderMarkdown(m.content),
      closing ? h("div", { class: "actions" }, copyBtn(m.content), iconButton("retry", "Try again", () => retry(precedingUser(m.id)))) : null);
    return { el, sig: "a" + m.id + (closing ? "c" : "") };
  }

  // noteBlock draws a review note or a finished background task's result.
  function noteBlock(b) {
    const m = b.m;
    const el = m.kind === "review"
      ? h("div", { class: "note" }, h("strong", {}, "Your review note: "), m.content)
      : h("details", { class: "note" }, h("summary", {}, "A background task finished"), h("p", { class: "who" }, "Its result (treated as data, not instructions)"), h("pre", {}, shorten(pretty(m.content), 20000)));
    return { el, sig: "n" + m.id };
  }

  // stepsBlock draws a collapsed group of tool steps. The group updates in
  // place so an opened step stays open while new steps arrive. Step details are
  // built only when opened, so very long runs stay cheap.
  function stepsBlock(b, active) {
    const g = { rows: [], shown: 0 };
    const title = h("span", { class: "steps-title" });
    const sub = h("span", { class: "steps-sub" });
    const lead = h("span", { class: "steps-lead" });
    const body = h("div", { class: "steps-body", hidden: true });
    const el = h("details", { class: "steps-group" }, h("summary", {}, lead, title, sub, h("span", { class: "chev" }, icon("down"))), body);
    el.addEventListener("toggle", () => { body.hidden = !el.open; if (el.open) fillRows(); });
    let cur = b, act = active;

    // rowFor builds one step. Its request and result are added when opened.
    function rowFor(s, live) {
      const name = (s.call && s.call.name) || "tool";
      const done = !!s.result;
      const state = done ? statusLight("ok", "Done") : live ? statusLight("busy", "Running") : statusLight("off", "No result");
      const row = h("details", { class: "step" }, h("summary", {}, state, h("span", { class: "step-name" }, toolLabel(name, done || !live))));
      row.addEventListener("toggle", () => {
        if (!row.open || row.querySelector(".step-detail")) return;
        // The raw request and result are for power users, so they sit one click further in.
        row.append(h("div", { class: "step-detail" }, h("details", { class: "tech" }, h("summary", {}, "Technical details (" + name + ")"),
          s.call ? [h("p", { class: "label" }, "Request"), h("pre", {}, shorten(pretty(s.call.content), 8000))] : null,
          s.result ? [h("p", { class: "label" }, "Result (data from a tool, not instructions)"), h("pre", {}, shorten(pretty(s.result.content), 20000))] : null)));
      });
      return { row, done: !!s.result, live, open: false, s };
    }
    function fillRows() {
      const steps = pairSteps(cur.msgs);
      steps.forEach((s, i) => {
        const live = act && i === steps.length - 1 && !s.result;
        const old = g.rows[i];
        if (!old) { const r = rowFor(s, live); g.rows[i] = r; body.append(r.row); }
        else if (old.done !== !!s.result || old.live !== live) {
          const r = rowFor(s, live);
          r.row.open = old.row.open;
          if (r.row.open) { old.row.replaceWith(r.row); r.row.dispatchEvent(new Event("toggle")); } else old.row.replaceWith(r.row);
          g.rows[i] = r;
        }
      });
    }
    // paint updates the summary line and, when open, the rows.
    function paint() {
      const steps = pairSteps(cur.msgs);
      const n = steps.length;
      const lastStep = steps[n - 1];
      const running = act; // the run is still going, so more steps may follow
      lead.replaceChildren(running ? statusLight("busy", "") : icon("tool"));
      const nameOf = (s) => (s && s.call && s.call.name) || "tool";
      const waiting = lastStep && !lastStep.result;
      if (running) title.textContent = waiting ? toolLabel(nameOf(lastStep), false) : "Working on it…";
      else title.textContent = n === 1 ? toolLabel(nameOf(lastStep), true) : "Took " + n + " steps";
      const names = [...new Set(steps.map((s) => toolLabel(nameOf(s), true)))];
      sub.textContent = running ? n + (n === 1 ? " step so far" : " steps so far")
        : n === 1 ? "" : names.slice(0, 2).join(" · ") + (names.length > 2 ? " · and more" : "");
      if (el.open) fillRows();
    }
    paint();
    return {
      el, sig: "g" + b.msgs.length + ":" + b.msgs[b.msgs.length - 1].id + (active ? "r" : ""),
      upd(nb, nsig, nact) { cur = nb; act = nact; paint(); return nsig; },
    };
  }

  // build makes the element and signature for a block.
  function build(b, i, all, active) {
    if (b.kind === "user") return userBlock(b);
    if (b.kind === "assistant") return assistantBlock(b, i, all);
    if (b.kind === "steps") return stepsBlock(b, active);
    return noteBlock(b);
  }

  // ---- drawing -----------------------------------------------------------
  function redraw() {
    if (S.queued) return;
    S.queued = true;
    later(() => { S.queued = false; if (!S.closed) draw(); });
  }

  // draw brings the page in line with the state, touching only what changed.
  function draw() {
    const running = S.run.state === "running";
    const bl = blocks();
    const seen = new Set();
    let cursor = null;
    bl.forEach((b, i) => {
      const active = running && i === bl.length - 1;
      let c = cache.get(b.key);
      if (!c) { c = build(b, i, bl, active); cache.set(b.key, c); }
      else {
        const probe = b.kind === "steps" ? "g" + b.msgs.length + ":" + b.msgs[b.msgs.length - 1].id + (active ? "r" : "")
          : b.kind === "user" ? "u" + b.m.id + (S.editing === b.m.id ? "e" : "")
          : b.kind === "assistant" ? "a" + b.m.id + ((!bl[i + 1] || bl[i + 1].kind === "user") ? "c" : "")
          : "n" + b.m.id;
        if (probe !== c.sig) {
          if (c.upd) c.sig = c.upd(b, probe, active);
          else { const n = build(b, i, bl, active); c.el.replaceWith(n.el); c.el = n.el; c.sig = n.sig; }
        }
      }
      seen.add(b.key);
      const want = cursor ? cursor.nextSibling : inner.firstChild.nextSibling; // emptyEl stays first
      if (c.el !== want) inner.insertBefore(c.el, want);
      cursor = c.el;
    });
    for (const [k, c] of cache) if (!seen.has(k)) { c.el.remove(); cache.delete(k); }
    if (tailEl.previousSibling !== cursor && cursor) inner.insertBefore(tailEl, cursor.nextSibling);

    drawEmpty(bl);
    drawPending();
    drawLive(bl, running);
    drawState(running);
    scrollDown();
  }

  // drawEmpty shows the welcome view for a chat with nothing in it.
  let emptyShown = null;
  function drawEmpty(bl) {
    const want = !bl.length && !S.pending.length && !S.live && S.run.state !== "running";
    if (want === emptyShown) return;
    emptyShown = want;
    if (!want) { emptyEl.replaceChildren(); return; }
    if (!S.hasModel) {
      fill(emptyEl, h("div", { class: "empty" }, h("h2", {}, "Connect a model to begin"),
        h("p", {}, agentName + " needs a model provider before it can reply. It takes about a minute."),
        h("div", { class: "chips" }, h("a", { class: "btn primary", href: "#/settings/models" }, "Set up a model"))));
      return;
    }
    const ideas = ["Summarise today's top technology news", "Help me plan my week", "Explain what tools you can use"];
    fill(emptyEl, h("div", { class: "empty" }, h("h2", {}, "How can I help?"),
      h("p", {}, "Ask a question or give " + agentName + " a task. Long jobs run in the background; you can follow them under Tasks."),
      h("div", { class: "chips" }, ideas.map((t) => h("button", { type: "button", class: "chip", onclick: () => { box.value = t; autosize(); box.focus(); } }, t)))));
  }

  // drawPending shows your messages that the agent has not read yet.
  let pendSig = "";
  function drawPending() {
    const sig = S.pending.map((p) => p.id + ":" + p.content.length).join(",");
    if (sig === pendSig) return;
    pendSig = sig;
    fill(pendEl, S.pending.map((p) => h("article", { class: "msg msg-user pending" },
      h("div", { class: "bubble" }, renderMarkdown(p.content || "(resending)")),
      h("div", { class: "pending-note" }, "Waiting to be read"))));
  }

  // drawLive shows the reply as it is written. It stays until the stored reply
  // arrives, so text never blinks out in between.
  let liveText = null;
  function drawLive(bl, running) {
    const has = !!S.live;
    liveEl.hidden = !has;
    if (has && S.live !== liveText) {
      liveText = S.live;
      liveEl.replaceChildren(h("div", { class: "live-text" + (running ? " streaming" : "") }, renderMarkdown(S.live)));
    } else if (!has) liveText = null;
    const last = bl[bl.length - 1];
    thinkEl.hidden = !(running && !has && !(last && last.kind === "steps"));
    drawWait();
  }

  // drawWait shows a note when this chat has background tasks still running
  // and the agent itself has nothing to do until they report back.
  function drawWait() {
    const n = S.run.state === "running" ? 0 : (Activity.byChat[S.id] || 0);
    waitEl.hidden = n === 0;
    if (n) waitEl.lastChild.textContent = (n === 1 ? "A worker is still on the job" : n + " workers are still on the job") + ". Your agent will pick the conversation back up when they report in.";
  }
  Activity.listeners.add(drawWait);
  Activity.listeners.add(drawTop);

  // drawState updates the top bar, the stop button and the notices above the
  // composer. The notices are rebuilt only when something changed, so text
  // typed into the review form is never lost to a refresh.
  let noticeSig = "";
  function drawState(running) {
    stopBtn.hidden = !running;
    drawTop();
    const o = S.run.outcome;
    const sig = [S.run.state, o, S.run.error, lastUserId(), S.alert].join("|");
    if (sig === noticeSig) return;
    noticeSig = sig;
    notice.replaceChildren();
    if (S.run.state === "uncertain") notice.append(reviewForm());
    else if (running) { /* a reply is in progress: no notice */ }
    else if (S.run.error || o === "limit_reached" || o === "failed") notice.append(problemNotice(S.run.error));
    else if (OUTCOME_NOTES[o] && lastUserId()) notice.append(h("div", { class: "notice info" }, h("span", {}, OUTCOME_NOTES[o]),
      h("div", { class: "row end" }, button("Retry", () => retryLast(), "small"))));
    if (S.alert) notice.append(h("div", { class: "notice bad", role: "alert" }, h("span", {}, S.alert),
      h("div", { class: "row end" }, button("Dismiss", () => { S.alert = ""; redraw(); }, "small ghost"))));
  }

  // problemNotice says what went wrong, in plain words, and offers a way
  // forward. Its buttons are small and right-aligned inside the notice.
  function problemNotice(text) {
    const e = explain(text);
    const actions = h("div", { class: "row end" },
      lastUserId() ? button("Try again", () => retryLast(), "small") : null,
      e.limit ? button("Continue", () => sendText("Please continue."), "small primary") : null);
    return h("div", { class: "notice bad", role: "alert" }, h("div", {}, h("strong", {}, e.title), h("p", {}, e.body),
      text ? h("details", { class: "hint" }, h("summary", {}, "Technical detail"), h("pre", {}, text)) : null), actions);
  }

  // lastUserId is the id of your latest message, or 0 when there is none.
  function lastUserId() { for (let i = S.messages.length - 1; i >= 0; i--) if (S.messages[i].kind === "user") return S.messages[i].id; return 0; }

  // retry sends the chat back to one of your messages; a failure shows as a notice.
  async function retry(id) { const why = await rewind(id, ""); if (why) problem(why); }
  function retryLast() { return retry(lastUserId()); }

  // reviewForm lets you confirm you checked an action that may or may not have
  // happened: say what you found, then mark it reviewed. The text, the field
  // and the button each have their own place, and a failure shows below them.
  function reviewForm() {
    const note = input("text", "", { maxlength: 2000, required: true, "aria-label": "What you found", placeholder: "For example: I checked and it did not happen" });
    const mark = h("button", { type: "submit", class: "btn small primary" }, "Mark as reviewed");
    const foot = h("div", { class: "row end" }, mark);
    const f = h("form", { class: "notice warn" }, h("div", { class: "grow stack" },
      h("div", {}, h("strong", {}, "An action may or may not have happened"), h("p", {}, "The last tool call did not report back. Check it yourself, write down what you found, then continue.")),
      note, foot));
    let err = null;
    f.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (err) { err.remove(); err = null; }
      const r = await busy(mark, "Saving…", () => api("POST", "/api/conversations/" + S.id + "/resolve", { note: note.value }));
      if (!r.ok) { err = h("p", { class: "notice bad", role: "alert" }, errMsg(r)); foot.before(err); return; }
      toast("Marked as reviewed. Chat unlocked.");
    });
    return f;
  }

  // ---- retry and edit ------------------------------------------------------
  // rewind cuts the chat back to one of your messages and sends it again. It
  // returns "" when it worked, otherwise the reason it did not.
  async function rewind(id, content) {
    if (!id) return "There is no message to retry.";
    const body = { from: id };
    if (content) body.content = content;
    const r = await api("POST", "/api/conversations/" + S.id + "/rewind", body);
    if (!r.ok) return errMsg(r);
    S.alert = "";
    S.messages = S.messages.filter((m) => m.id < id);
    S.lastId = S.messages.length ? S.messages[S.messages.length - 1].id : 0;
    S.live = ""; S.editing = 0;
    S.pending = [{ id: r.data.id, content: content || "", opt: true }];
    S.run = { state: "running", outcome: "", error: "" };
    S.stick = true;
    redraw();
    return "";
  }

  // ---- stream events -------------------------------------------------------
  function handle(name, data) {
    if (name === "messages") {
      if (data.some((m) => m.kind === "user")) S.pending = S.pending.filter((p) => !p.opt);
      let firstUser = false;
      for (const m of data) {
        if (m.id <= S.lastId) continue;
        if (m.kind === "assistant" || m.kind === "call") S.live = "";
        if (m.kind === "user" && !S.messages.some((x) => x.kind === "user")) firstUser = true;
        S.messages.push(m);
        S.lastId = m.id;
      }
      if (firstUser) Convs.load();
      loadUsage();
    } else if (name === "pending") {
      S.pending = data;
    } else if (name === "status") {
      S.run = { state: data.state, outcome: data.outcome, error: data.error || "" };
      if (data.state !== "running") { S.live = ""; Convs.load(); loadUsage(); markSeen(S.id); }
    } else if (name === "snapshot") {
      const lastA = [...S.messages].reverse().find((m) => m.kind === "assistant");
      if (!(lastA && lastA.content === data.text && S.run.state !== "running")) S.live = data.text;
    } else if (name === "turn_end") {
      // Keep the text on screen until its stored message arrives; drop it only if none does.
      const t = S.live;
      clearTimeout(S.liveTimer);
      S.liveTimer = setTimeout(() => { if (S.live === t) { S.live = ""; redraw(); } }, 2500);
    } else if (name === "error") {
      S.run.error = data.text; S.live = "";
    }
    redraw();
  }

  // connect opens the event stream and reconnects with a growing delay.
  async function connect() {
    let delay = 1000;
    while (!S.closed && S.id) {
      S.ctl = new AbortController();
      try {
        const res = await fetch("/api/conversations/" + S.id + "/stream?after=" + S.lastId, {
          headers: { "X-Falco-Request": "1" }, credentials: "same-origin", signal: S.ctl.signal });
        if (res.status === 401) { onUnauthorized(); return; }
        if (res.status === 404) { location.hash = "#/chat"; Convs.load(); return; }
        if (!res.ok) throw new Error("stream " + res.status);
        delay = 1000;
        const reader = res.body.getReader();
        const dec = new TextDecoder();
        let buf = "";
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          buf += dec.decode(value, { stream: true });
          let i;
          while ((i = buf.indexOf("\n\n")) >= 0) {
            const block = buf.slice(0, i); buf = buf.slice(i + 2);
            let name = "message", data = "";
            for (const line of block.split("\n")) {
              if (line.startsWith("event: ")) name = line.slice(7);
              else if (line.startsWith("data: ")) data += line.slice(6);
            }
            if (data && !S.closed) { try { handle(name, JSON.parse(data)); } catch (e) { /* a malformed event is skipped */ } }
          }
        }
      } catch (e) {
        if (S.closed) return;
      }
      await new Promise((r) => setTimeout(r, delay));
      delay = Math.min(delay * 2, 15000);
    }
  }

  // ---- sending and stopping ------------------------------------------------
  // sendText sends a message (creating the chat on the first one). A failure
  // shows as a notice above the composer and keeps the typed text.
  async function sendText(text) {
    if (!text.trim()) return false;
    if (!S.hasModel) { location.hash = "#/settings/models"; return false; }
    let id = S.id;
    if (!id) {
      const c = await api("POST", "/api/conversations");
      if (!c.ok) { problem(errMsg(c)); return false; }
      id = c.data.id;
    }
    sendBtn.disabled = true;
    const r = await api("POST", "/api/conversations/" + id + "/messages", { content: text });
    sendBtn.disabled = false;
    if (!r.ok) { problem(errMsg(r)); return false; }
    S.alert = "";
    if (!S.id) { await Convs.load(); location.hash = "#/chat/" + id; return true; }
    S.pending.push({ id: r.data.id, content: text, opt: true });
    S.run = { state: "running", outcome: "", error: "" };
    S.stick = true;
    redraw();
    return true;
  }

  // send takes the text from the composer and clears it once it is sent.
  async function send() {
    const text = box.value;
    if (await sendText(text)) { box.value = ""; autosize(); box.focus(); }
  }

  // stop asks the server to end the reply in progress.
  async function stop() {
    stopBtn.disabled = true;
    const r = await api("POST", "/api/conversations/" + S.id + "/stop");
    stopBtn.disabled = false;
    if (!r.ok) problem(errMsg(r)); else announce("Stopping.");
  }

  // autosize grows the composer with its text, up to a limit.
  function autosize() { box.style.height = "auto"; box.style.height = Math.min(box.scrollHeight, 220) + "px"; }
  form.addEventListener("submit", (e) => { e.preventDefault(); send(); });
  box.addEventListener("input", autosize);
  box.addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(); } });

  // ---- start ---------------------------------------------------------------
  Convs.setCurrent(S.id);
  if (S.id) { localStorage.setItem("falco.conv", S.id); markSeen(S.id); }
  drawTop();
  draw();
  const models = await api("GET", "/api/models");
  S.hasModel = models.ok ? !!(models.data.roles && models.data.roles.orchestrator) : true;
  emptyShown = null;
  redraw();
  if (S.id) connect();
  else box.focus();
  return () => { Activity.listeners.delete(drawWait); Activity.listeners.delete(drawTop); S.closed = true; if (S.ctl) S.ctl.abort(); clearTimeout(S.liveTimer); clearTimeout(S.useTimer); setTop("", [], null); };
}
