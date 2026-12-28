// Falco web UI: the chat screen. The sidebar chat list is in chat-list.js and
// small pure helpers (explain, pairSteps, shorten) are in chat-steps.js.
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

// chatView builds the chat screen for conversation convId ("" is a new, empty
// chat that is only created on the first message). It returns a cleanup function.
const TEXT_HINT = "Enter to send, Shift+Enter for a new line. Replies come from an AI model and can be wrong.";

async function chatView(root, convId) {
  const S = {
    id: convId, title: null, messages: [], pending: [], run: { state: "idle", outcome: "", error: "" }, live: "", liveThoughts: "", lastId: 0, alert: "",
    use: null, useTimer: 0, ctl: null, closed: false, stick: true, hasModel: true, editing: 0, queued: false, liveTimer: 0,
  };
  const cache = new Map(); // block key -> {el, sig, upd}
  // art knows this chat's generated media; a reply's marker is drawn only for known IDs.
  const art = artifactBook(convId, () => redraw());
  const mediaFor = (id, alt) => { const a = art.find(id); return a ? artifactEl(a, alt) : null; };
  // cards knows the stored items the agent pointed at (messages, files, contacts).
  const cards = refBook(() => redraw());
  const refFor = (type, id) => refEl(type, cards.find(type, id));
  // widgets knows the cards made in this chat; a card marker is drawn only for known IDs.
  const widgets = cardBook(convId, () => redraw());
  const cardFor = (id, label) => { const c = widgets.find(id); return c ? cardEl(c, label) : null; };

  // ---- structure ---------------------------------------------------------
  const heading = h("h1", { class: "sr-only" }); // the visible title is in the top bar
  const inner = h("div", { class: "thread-inner" });
  const thread = h("div", { class: "thread", role: "log", "aria-label": "Conversation", tabindex: "0" }, inner);
  const emptyEl = h("div", {});
  const pendEl = h("div", { class: "pend" });
  const liveThoughtsEl = h("article", { class: "msg msg-assistant live", hidden: true });
  const liveEl = h("article", { class: "msg msg-assistant live", hidden: true });
  const thinkEl = h("div", { class: "thinking", hidden: true, role: "status" }, h("span", { class: "typing", "aria-hidden": "true" }, h("span"), h("span"), h("span")), h("span", {}, "Working…"));
  // waitEl tells the user the agent is idle only because a background task is still working.
  const waitEl = h("a", { class: "thinking waiting", hidden: true, role: "status", href: "#/tasks" }, h("span", { class: "typing", "aria-hidden": "true" }, h("span"), h("span"), h("span")), h("span", {}));
  const tailEl = h("div", { class: "tail" }, pendEl, liveThoughtsEl, liveEl, thinkEl, waitEl);
  const jump = h("button", { type: "button", class: "jump", hidden: true, "aria-label": "Jump to latest message", onclick: () => scrollDown(true) }, icon("down"), "Latest");
  const notice = h("div", { class: "notice-slot" });
  const box = h("textarea", { class: "composer-input", rows: 1, maxlength: 8192, placeholder: "Message " + agentName, "aria-label": "Message" });
  const sendBtn = h("button", { type: "submit", class: "send", title: "Send (Enter)", "aria-label": "Send" }, icon("send"));
  const stopBtn = h("button", { type: "button", class: "stop", hidden: true, onclick: () => stop() }, icon("stop"), h("span", {}, "Stop"));
  // voice adds the speech controls (voice-chat.js); in voice mode the text box and send button are hidden.
  const voice = voiceUI({
    send: (text) => sendText(text, true), problem: (t) => problem(t), running: () => S.run.state === "running",
    setTextHidden: (hide) => { box.hidden = hide; sendBtn.hidden = hide; attachBtn.hidden = hide; },
    setHint: (text) => { hint.textContent = text || TEXT_HINT; },
  });
  const hint = h("p", { class: "hint composer-hint" }, TEXT_HINT);
  // Files waiting to be sent with the next message. draftId is a chat created
  // early so a file can be uploaded before the first message of a new chat.
  const files = [];
  let uploading = 0, draftId = null;
  const fileInput = h("input", { type: "file", multiple: true, hidden: true, accept: "image/png,image/jpeg,image/gif,image/webp,application/pdf,.pdf" });
  const attachBtn = h("button", { type: "button", class: "icon-btn", title: "Attach images or PDFs", "aria-label": "Attach files", onclick: () => fileInput.click() }, icon("clip"));
  const chipsEl = h("div", { class: "files composer-files", hidden: true });
  const form = h("form", { class: "dock-inner" }, notice, chipsEl,
    h("div", { class: "composer-box" }, attachBtn, fileInput, box, voice.bar, stopBtn, voice.toggle, sendBtn), hint);
  root.replaceChildren(h("div", { class: "chat" }, heading, thread, h("div", { class: "dock" }, jump, form)));
  inner.append(emptyEl, tailEl);

  // ---- top bar -----------------------------------------------------------
  let topSig = "";

  // drawTop fills the top bar: the chat's title, rename and delete buttons, the
  // run state and the context meter. It does nothing when nothing changed, so
  // the buttons keep keyboard focus.
  function drawTop() {
    const title = chatTitle();
    const ws = Workspaces.nameOf(S.id ? (Convs.list.find((c) => c.id === S.id) || {}).workspace_id : Workspaces.next);
    const meter = usageSummary(S.use);
    if (S.id && (S.pilotFor !== S.id || S.pilotState !== S.run.state)) { S.pilotFor = S.id; S.pilotState = S.run.state; loadPilot(); }
    const pilotOn = !!(S.pilot && S.pilot.enabled);
    const sig = title + "|" + ws + "|" + S.run.state + "|" + (meter ? meter.label : "") + "|" + pilotOn + "|" + (S.pilot ? S.pilot.reason : "");
    if (sig === topSig) return;
    topSig = sig;
    heading.textContent = title;
    setTop(title, S.id ? chatActions(pilotOn) : [],
      h("div", { class: "top-state-row" },
        ws ? h("span", { class: "pill top-workspace", title: ws }, ws) : null,
        S.run.state === "running" ? h("span", { class: "top-busy", title: "Working", role: "img", "aria-label": "Working" },
          ...Array.from({ length: 3 }, () => h("span", { class: "dot", "aria-hidden": "true" }))) :
          S.run.state === "uncertain" ? h("span", { class: "top-review", title: "Needs your review", role: "img", "aria-label": "Needs your review" },
            icon("alert")) : null,
        meter ? usageMeter(meter) : null));
  }

  // chatActions builds the chat's top-bar actions twice: as separate icon
  // buttons for wide screens and as one options menu for narrow ones (the
  // stylesheet shows one of the two), so the bar never wraps or overflows.
  // Autopilot is a button with a status dot; its words carry the state. A Back
  // Office chat gets no move action: it cannot be moved by hand, only
  // promoted by replying in it.
  function chatActions(pilotOn) {
    const move = async () => { if (await Workspaces.move(S.id)) drawTop(); };
    const pilotLabel = "Autopilot is " + (pilotOn ? "on" : "off") + ". Open autopilot settings";
    const pilotBtn = h("button", { type: "button", class: "icon-btn pilot" + (pilotOn ? " on" : ""), title: pilotLabel, "aria-label": pilotLabel, "aria-haspopup": "dialog", onclick: showPilot },
      icon("pilot"), h("span", { class: "pilot-dot", "aria-hidden": "true" }));
    const movable = !Workspaces.inSystem(S.id);
    return [
      h("span", { class: "top-inline" }, pilotBtn, movable ? iconButton("folder", "Move chat to a workspace", move) : null, iconButton("edit", "Rename chat", rename), iconButton("trash", "Delete chat", remove)),
      h("span", { class: "top-menu" }, menuButton("more", "Chat options", [
        ...(movable ? [{ label: "Move to a workspace", icon: "folder", onclick: move }] : []),
        { label: "Rename", icon: "edit", onclick: rename },
        { label: pilotOn ? "Autopilot: on" : "Autopilot: off", icon: "pilot", onclick: showPilot },
        { label: "Delete", icon: "trash", onclick: remove, danger: true },
      ])),
    ];
  }

  // loadPilot fetches this chat's autopilot settings and redraws the top bar.
  async function loadPilot() {
    const id = S.id;
    const r = await api("GET", "/api/conversations/" + id + "/autopilot");
    if (S.closed || id !== S.id || !r.ok) return;
    S.pilot = r.data;
    drawTop();
  }

  // showPilot opens the autopilot dialog: a switch, two optional budgets (empty
  // means no limit) and what has happened so far. Autopilot only keeps the
  // agent working; approvals and review gates stay with the user.
  function showPilot() {
    const p = S.pilot || {};
    const tokens = input("number", p.max_tokens || "", { min: "1", step: "1000", placeholder: "No limit" });
    const hours = input("number", p.max_hours || "", { min: "0.1", step: "0.5", placeholder: "No limit" });
    const sw = switchEl("Autopilot", !!p.enabled, null, ["Off", "On"]);
    const msg = h("div", { class: "notice-slot" });
    const save = async () => {
      const body = { enabled: sw.value };
      if (tokens.value) body.max_tokens = Math.round(Number(tokens.value));
      if (hours.value) body.max_hours = Number(hours.value);
      const r = await api("PUT", "/api/conversations/" + S.id + "/autopilot", body);
      if (!r.ok) { msg.replaceChildren(h("div", { class: "notice bad", role: "alert" }, (r.data && r.data.error) || "Could not save.")); return false; }
      S.pilot = r.data;
      topSig = "";
      drawTop();
      return true;
    };
    openDialog("Autopilot", (done) => h("div", { class: "dialog-body" },
      h("p", {}, "When the agent reaches a run limit, autopilot starts it again so a long task keeps going until it finishes, you press Stop, or a budget below is used up. It never approves anything for you."),
      settingRow("Keep working automatically", "Held mail, contact changes and tool approvals still wait for you.", sw.el),
      field("Token budget", tokens, "Stop after this many tokens, counting the agent and its workers from now. Empty for no limit."),
      field("Time budget (hours)", hours, "Stop after this long. Empty for no limit."),
      p.enabled ? h("p", { class: "hint" }, "Runs so far: " + (p.runs || 0) + ". Tokens used since it was turned on: " + fmtTokens(p.used_tokens || 0) + ".") : null,
      !p.enabled && p.reason ? h("div", { class: "notice info" }, h("span", {}, "Autopilot paused: " + p.reason)) : null,
      msg,
      dialogFoot(button("Cancel", () => done(null), "ghost"), button("Save", async () => { if (await save()) done(true); }, "primary"))));
  }

  // usageMeter is the small context-and-cost readout. It opens a plain
  // explanation of the figures, since they are estimates. The word "nearly
  // full" is added at 90% so the warning never depends on colour.
  function usageMeter(m) {
    const bar = h("span", {});
    const label = m.label + (m.level === "bad" ? " (nearly full)" : "");
    bar.style.width = (m.pct || 0) + "%"; // set through the style API; the CSP forbids style attributes
    return h("button", { type: "button", class: "meter meter-" + m.level, onclick: showUsage, title: label, "aria-label": "Usage: " + label + ". Open details" },
      h("span", { class: "meter-symbol", "aria-hidden": "true" }, icon(m.level === "bad" ? "alert" : "chart")),
      m.pct === null ? null : h("span", { class: "meter-bar", "aria-hidden": "true" }, bar),
      h("span", { class: "meter-text" }, label));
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
  // When the thread or its content changes size (a status line appears, a
  // notice above the composer opens), stay at the bottom so the last line is
  // never left behind the composer.
  if (typeof ResizeObserver === "function") {
    const keep = new ResizeObserver(() => scrollDown());
    keep.observe(thread);
    keep.observe(inner);
  }

  // ---- problems, rename and delete ---------------------------------------

  // problem shows a failure as an inline notice above the composer. It stays
  // until the user dismisses it or the next action works, so it is never missed.
  function problem(text) { S.alert = text; redraw(); }

  // chatTitle uses the stream's title even if the chat is missing from the sidebar.
  function chatTitle() {
    return (S.id && (S.title ?? Convs.titleOf(S.id))) || "New chat";
  }

  // rename asks for a new chat name and saves it.
  async function rename() {
    const current = chatTitle();
    const t = await promptDialog("Rename chat", "Chat name (leave empty to name it automatically)", current === "New chat" ? "" : current, 120);
    if (t === null) return;
    const r = await api("PUT", "/api/conversations/" + S.id, { title: t });
    if (!r.ok) { problem(errMsg(r)); return; }
    if (r.data.title) S.title = r.data.title;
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


  // copyBtn copies a message to the clipboard and shows a tick for a moment.
  function copyBtn(text) {
    const b = iconButton("copy", "Copy", async () => {
      try { await navigator.clipboard.writeText(text); b.replaceChildren(icon("check")); setTimeout(() => b.replaceChildren(icon("copy")), 1200); announce("Copied"); }
      catch (e) { problem("Copying is not available in this browser."); }
    });
    return b;
  }

  // listenBtn reads one message aloud with the chosen voice. While it speaks, the
  // button shows the moving bars and stops the speech when pressed again.
  function listenBtn(m) {
    const key = "msg" + m.id;
    const wave = speakerWave();
    const b = iconButton("speaker", "Read aloud", () => listen(m, key));
    const show = (state, k) => {
      const mine = k === key && state !== "idle";
      b.title = b.ariaLabel = mine ? "Stop reading" : "Read aloud";
      b.setAttribute("aria-label", b.title);
      b.replaceChildren(mine ? (state === "loading" ? icon("stop") : wave.el) : icon("speaker"));
      if (mine) wave.start(); else wave.stop();
    };
    Speaker.subscribe(show, b);
    show(Speaker.state, Speaker.key);
    return b;
  }

  // listen starts or stops reading a message aloud.
  async function listen(m, key) {
    if (Speaker.key === key && Speaker.busy()) { Speaker.stop(); return; }
    Speaker.stop();
    announce("Preparing to read aloud.");
    const why = await Speaker.load(key);
    if (why) { problem(why); return; }
    const r = await api("POST", "/api/voice/prepare", { text: m.content });
    if (!r.ok) { problem(errMsg(r)); return; }
    await Speaker.say(r.data.chunks || [], key, (e) => problem("Could not read the reply aloud: " + e.message));
  }

  // precedingUser finds the id of the user message that a reply answers.
  function precedingUser(id) {
    let found = 0;
    for (const m of S.messages) { if (m.id >= id) break; if (m.kind === "user") found = m.id; }
    return found;
  }

  // blockSig returns the cache key signature for one transcript block. Both
  // block builders and draw() use it so signatures can never drift apart.
  function blockSig(b, i, all, active) {
    if (b.kind === "steps") return "g" + b.msgs.length + ":" + b.msgs[b.msgs.length - 1].id + (active ? "r" : "");
    if (b.kind === "user") return "u" + b.m.id + ((b.m.attachments || []).length ? "f" : "") + (S.editing === b.m.id ? "e" : "");
    if (b.kind === "assistant") {
      const closing = !all[i + 1] || all[i + 1].kind === "user";
      return "a" + b.m.id + (b.m.thoughts ? "t" : "") + (closing ? "c" : "") + "m" + art.version + "r" + cards.version + "w" + widgets.version;
    }
    return "n" + b.m.id + "m" + art.version + "r" + cards.version + "w" + widgets.version;
  }

  // userBlock draws one of your messages, or its editor. The editor's buttons
  // sit right-aligned: Cancel (ghost), then Save (primary). A failed save shows
  // a notice inside the editor, beside the button that was pressed.
  function userBlock(b, i, all) {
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
      appendKids(el, [h("div", { class: "bubble" }, renderMarkdown(m.content)),
        (m.attachments || []).length ? h("div", { class: "files" }, m.attachments.map((f) => fileChip(f))) : null,
        h("div", { class: "actions" }, copyBtn(m.content),
          iconButton("edit", "Edit and resend", () => { S.editing = m.id; redraw(); }),
          iconButton("retry", "Retry from this message", () => retry(m.id)))]);
    }
    return { el, sig: blockSig(b, i, all, false) };
  }

  // thinkingEl is a collapsed "Thinking" note holding the agent's stored
  // thoughts, rendered as markdown. It is null when the server sent none
  // (the setting is off).
  function thinkingEl(text) {
    return text ? h("details", { class: "note" }, h("summary", {}, "Thinking"), h("div", { class: "thought-text" }, renderMarkdown(text))) : null;
  }

  // assistantBlock draws a reply. Only the closing reply of a turn gets buttons.
  function assistantBlock(b, i, all) {
    const m = b.m;
    const next = all[i + 1];
    const closing = !next || next.kind === "user";
    const el = h("article", { class: "msg msg-assistant", "data-id": m.id },
      thinkingEl(m.thoughts),
      renderMarkdown(m.content, mediaFor, refFor, cardFor),
      closing ? h("div", { class: "actions" }, copyBtn(m.content), listenBtn(m), iconButton("retry", "Try again", () => retry(precedingUser(m.id)))) : null);
    return { el, sig: blockSig(b, i, all, false) };
  }

  // noteMedia draws the media a finished task listed in its hand-off, for IDs the server knows.
  function noteMedia(content) {
    let ids = [];
    try { ids = (JSON.parse(content).artifacts || []).map((a) => a.id); } catch (e) { return null; }
    const found = ids.map((id) => art.find(String(id))).filter(Boolean);
    return found.length ? artifactList(found) : null;
  }

  // noteBlock draws a review note, an event notice or a finished background task's result.
  function noteBlock(b, i, all) {
    const m = b.m;
    const el = m.kind === "review"
      ? h("div", { class: "note" }, h("strong", {}, "Your review note: "), m.content)
      : m.kind === "event"
        ? h("details", { class: "note" }, h("summary", {}, "An event reached the agent"), h("p", { class: "who" }, "The notice (treated as data, not instructions)"), h("pre", {}, shorten(m.content, 2000)))
        : h("details", { class: "note" }, h("summary", {}, "A background task finished"), h("p", { class: "who" }, "Its result (treated as data, not instructions)"), h("pre", {}, shorten(pretty(m.content), 20000)), noteMedia(m.content));
    return { el, sig: blockSig(b, i, all, false) };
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
        row.append(h("div", { class: "step-detail" }, thinkingEl(s.call && s.call.thoughts), h("details", { class: "tech" }, h("summary", {}, "Technical details (" + name + ")"),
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
      el, sig: blockSig(b, 0, [], active),
      upd(nb, nsig, nact) { cur = nb; act = nact; paint(); return nsig; },
    };
  }

  // build makes the element and signature for a block.
  function build(b, i, all, active) {
    if (b.kind === "user") return userBlock(b, i, all);
    if (b.kind === "assistant") return assistantBlock(b, i, all);
    if (b.kind === "steps") return stepsBlock(b, active);
    return noteBlock(b, i, all);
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
        const probe = blockSig(b, i, bl, active);
        if (probe !== c.sig) {
          if (c.upd) c.sig = c.upd(b, probe, active);
          else { const n = build(b, i, bl, active); c.el.replaceWith(n.el); c.el = n.el; c.sig = n.sig; }
        }
      }
      seen.add(b.key);
      const want = (cursor || emptyEl).nextSibling;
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
    const sig = S.pending.map((p) => p.id + ":" + p.content.length + ":" + (p.attachments || []).length).join(",");
    if (sig === pendSig) return;
    pendSig = sig;
    fill(pendEl, S.pending.map((p) => h("article", { class: "msg msg-user pending" },
      h("div", { class: "bubble" }, renderMarkdown(p.content || "(resending)")),
      (p.attachments || []).length ? h("div", { class: "files" }, p.attachments.map((f) => fileChip(f))) : null,
      h("div", { class: "pending-note" }, "Waiting to be read"))));
  }

  // drawLive shows the reply as it is written. It stays until the stored reply
  // arrives, so text never blinks out in between. Streaming thoughts appear
  // above the reply text while the model is reasoning.
  let liveText = null;
  let liveThoughtsText = null;
  function drawLive(bl, running) {
    const hasThoughts = !!S.liveThoughts;
    liveThoughtsEl.hidden = !hasThoughts;
    if (hasThoughts && S.liveThoughts !== liveThoughtsText) {
      liveThoughtsText = S.liveThoughts;
      liveThoughtsEl.replaceChildren(
        h("details", { class: "note", open: true }, h("summary", {}, "Thinking"), h("div", { class: "thought-text" }, renderMarkdown(S.liveThoughts))));
    } else if (!hasThoughts) liveThoughtsText = null;
    const has = !!S.live;
    liveEl.hidden = !has;
    if (has && S.live !== liveText) {
      liveText = S.live;
      liveEl.replaceChildren(h("div", { class: "live-text" + (running ? " streaming" : "") }, renderMarkdown(S.live)));
    } else if (!has) liveText = null;
    const last = bl[bl.length - 1];
    thinkEl.hidden = !(running && !has && !hasThoughts && !(last && last.kind === "steps"));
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
    const canContinue = S.run.outcome === "limit_reached" || e.limit ||
      (S.run.outcome === "failed" && Workspaces.inSystem(S.id));
    const actions = h("div", { class: "row end" },
      lastUserId() ? button("Try again", () => retryLast(), "small") : null,
      canContinue ? button("Continue", continueRun, "small primary") : null);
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
    S.live = ""; S.liveThoughts = ""; S.editing = 0;
    S.pending = [{ id: r.data.id, content: content || "", opt: true }];
    S.run = { state: "running", outcome: "", error: "" };
    S.stick = true;
    redraw();
    return "";
  }

  // ---- stream events -------------------------------------------------------
  function handle(name, data) {
    if (name === "title") {
      S.title = data;
    } else if (name === "messages") {
      if (data.some((m) => m.kind === "user")) S.pending = S.pending.filter((p) => !p.opt);
      let firstUser = false;
      for (const m of data) {
        if (m.id <= S.lastId) continue;
        if (m.kind === "assistant" || m.kind === "call") { S.live = ""; S.liveThoughts = ""; }
        if (m.kind === "user" && !S.messages.some((x) => x.kind === "user")) firstUser = true;
        S.messages.push(m);
        S.lastId = m.id;
      }
      if (firstUser) Convs.load(); else Convs.touch();
      loadUsage();
    } else if (name === "pending") {
      S.pending = data;
    } else if (name === "status") {
      S.run = { state: data.state, outcome: data.outcome, error: data.error || "" };
      voice.runState(data.state);
      if (data.state !== "running") { S.live = ""; S.liveThoughts = ""; Convs.load(); loadUsage(); markSeen(S.id); }
    } else if (name === "snapshot") {
      const lastA = [...S.messages].reverse().find((m) => m.kind === "assistant");
      if (!(lastA && lastA.content === data.text && S.run.state !== "running")) S.live = data.text;
    } else if (name === "thoughts") {
      S.liveThoughts = data.text;
    } else if (name === "speech") {
      // The server wraps the speech JSON in the event's text field.
      let body = null;
      try { body = JSON.parse(data.text); } catch (e) { /* an unreadable speech event is skipped */ }
      voice.speech(body);
      return;
    } else if (name === "turn_end") {
      // Keep the text on screen until its stored message arrives; drop it only if none does.
      const t = S.live;
      const tt = S.liveThoughts;
      clearTimeout(S.liveTimer);
      S.liveTimer = setTimeout(() => {
        if (S.live === t) { S.live = ""; }
        if (S.liveThoughts === tt) { S.liveThoughts = ""; }
        redraw();
      }, 2500);
    } else if (name === "error") {
      S.run.error = data.text; S.live = ""; S.liveThoughts = "";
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

  // ---- attachments ---------------------------------------------------------
  // fileChip draws one attached file: a small preview for an image, or the
  // page count for a PDF. Sent files have no remove button; a sent file whose
  // original is retained also gets a Save to Library control, which copies its
  // bytes into the Library only when the user asks (nothing is kept
  // automatically).
  function fileChip(f, onRemove) {
    const label = f.kind === "pdf" ? f.name + (f.pages ? " · " + f.pages + (f.pages === 1 ? " page" : " pages") : "") : f.name;
    return h("span", { class: "file-chip" },
      f.kind === "image" ? h("img", { src: "/api/attachments/" + f.id, alt: "", width: 24, height: 24 }) : icon("clip"),
      h("span", { class: "file-name" }, label),
      f.provenance === "processed" ? h("span", { class: "hint" }, "Processed image; original not retained") : null,
      f.provenance === "processed" ? h("a", { class: "btn small", href: "/api/attachments/" + f.id + "?download=1", download: "processed-" + f.name, "aria-label": "Download processed image " + f.name }, "Download processed image") : null,
      f.provenance === "unavailable" ? h("span", { class: "hint" }, "Original not retained") : null,
      f.kind === "pdf" && f.text_available === false ? h("span", { class: "hint" }, "Extracted text unavailable") : null,
      f.provenance === "original" && f.kind === "pdf" ? h("a", { class: "btn small", href: "/api/attachments/" + f.id + "/content?view=1", target: "_blank", rel: "noopener noreferrer" }, "View") : null,
      f.provenance === "original" ? h("a", { class: "btn small", href: "/api/attachments/" + f.id + "/content", download: f.name, "aria-label": "Download " + f.name }, "Download") : null,
      !onRemove && f.provenance === "original" ? iconButton("bookmark", "Save to Library", () => saveToLibrary("/api/attachments/" + f.id + "/library", f.name), "mini") : null,
      onRemove ? iconButton("x", "Remove " + f.name, onRemove, "mini") : null);
  }

  // drawFiles shows the files waiting for the next message.
  function drawFiles() {
    chipsEl.hidden = !files.length && !uploading;
    fill(chipsEl, files.map((f) => fileChip(f, () => removeFile(f))).concat(uploading ? [h("span", { class: "file-chip", role: "status" }, "Reading " + uploading + (uploading === 1 ? " file…" : " files…"))] : []));
  }

  // removeFile drops a file that was not sent and deletes it on the server.
  async function removeFile(f) {
    files.splice(files.indexOf(f), 1);
    drawFiles();
    const cid = S.id || draftId;
    if (cid) await api("DELETE", "/api/conversations/" + cid + "/attachments/" + f.id);
  }

  // ensureChat returns the chat to upload into, creating one early for a new chat.
  async function ensureChat() {
    if (S.id) return S.id;
    if (draftId) return draftId;
    const wid = Workspaces.next;
    const c = await api("POST", "/api/conversations", wid ? { workspace_id: wid } : undefined);
    if (!c.ok) { problem(errMsg(c)); return null; }
    draftId = c.data.id;
    Workspaces.takeNext();
    return draftId;
  }

  // addFiles uploads the chosen files one at a time. Each failure shows as a notice.
  async function addFiles(list) {
    const picked = Array.from(list);
    if (!picked.length) return;
    if (files.length + picked.length > 8) { problem("You can attach up to 8 files to one message."); return; }
    const cid = await ensureChat();
    if (!cid) return;
    for (const file of picked) {
      if (file.size > 20 * 1024 * 1024) { problem(file.name + " is over 20 MiB."); continue; }
      uploading++; drawFiles();
      const r = await api("POST", "/api/conversations/" + cid + "/attachments?name=" + encodeURIComponent(file.name), file, "application/octet-stream");
      uploading--;
      if (r.ok) files.push(r.data); else problem(errMsg(r));
      drawFiles();
    }
  }
  fileInput.addEventListener("change", () => { addFiles(fileInput.files); fileInput.value = ""; });
  form.addEventListener("dragover", (e) => { if (e.dataTransfer && Array.from(e.dataTransfer.types).includes("Files")) e.preventDefault(); });
  form.addEventListener("drop", (e) => { if (e.dataTransfer && e.dataTransfer.files.length) { e.preventDefault(); addFiles(e.dataTransfer.files); } });

  // ---- sending and stopping ------------------------------------------------
  // sendText sends a message (creating the chat on the first one). spoken marks a
  // message that came from voice mode, which asks the agent for a spoken reply. A failure
  // shows as a notice above the composer and keeps the typed text.
  async function sendText(text, spoken) {
    if (!text.trim() && !files.length) return false;
    if (uploading) { problem("Wait for the files to finish reading."); return false; }
    if (!S.hasModel) { location.hash = "#/settings/models"; return false; }
    const id = await ensureChat();
    if (!id) return false;
    const sent = files.slice();
    sendBtn.disabled = true;
    const r = await api("POST", "/api/conversations/" + id + "/messages", { content: text, voice: !!spoken || voice.active(), attachments: sent.map((f) => f.id) });
    sendBtn.disabled = false;
    if (!r.ok) { problem(errMsg(r)); return false; }
    files.length = 0; draftId = null; drawFiles();
    S.alert = "";
    if (!S.id) { await Convs.load(); location.hash = "#/chat/" + id; return true; }
    S.pending.push({ id: r.data.id, content: text, opt: true, attachments: sent });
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

  // continueRun restarts this chat without sending its draft as a user message.
  async function continueRun(e) {
    const trigger = e.currentTarget;
    trigger.disabled = true;
    const r = await api("POST", "/api/conversations/" + S.id + "/continue");
    if (!r.ok) { trigger.disabled = false; problem(errMsg(r)); }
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
  voice.restore();
  return () => { Activity.listeners.delete(drawWait); Activity.listeners.delete(drawTop); S.closed = true; voice.destroy(); if (S.ctl) S.ctl.abort(); clearTimeout(S.liveTimer); clearTimeout(S.useTimer); setTop("", [], null); };
}
