// Falco web UI: the chat screen. It lists conversations, shows the live
// transcript (streamed over fetch, because EventSource cannot send the headers
// the API requires) and offers stop, retry, edit and resend on messages.
"use strict";

let agentName = "Falco"; // display name of the assistant; updated from settings

const RUN_NOTES = {
  limit_reached: "Stopped: it reached its limit for one reply. You can ask it to continue.",
  stopped: "Stopped.",
  interrupted: "The last run was interrupted. You can retry.",
};

// chatView builds the chat screen into root and returns a cleanup function.
async function chatView(root) {
  const S = {
    convs: [], current: "", messages: [], pending: [], run: { state: "idle", outcome: "", error: "" },
    live: "", gen: 0, ctl: null, lastId: 0, closed: false, stick: true, hasModel: true,
  };

  // ---- structure ---------------------------------------------------------
  const listEl = h("ul", { class: "conv-list" });
  const drawer = h("aside", { class: "convs", "aria-label": "Conversations" },
    h("div", { class: "convs-head" }, h("h2", {}, "Chats"), button("New chat", () => newChat(), "ghost small")),
    listEl);
  const scrim = h("div", { class: "scrim", onclick: () => closeDrawer() });
  const titleEl = h("h2", { class: "pane-title" }, "New chat");
  const stateEl = h("div", { class: "pane-state" });
  const renameBtn = iconButton("edit", "Rename chat", () => rename());
  const deleteBtn = iconButton("trash", "Delete chat", () => remove());
  const thread = h("div", { class: "thread", role: "log", "aria-label": "Conversation", tabindex: "0" });
  const inner = h("div", { class: "thread-inner" });
  thread.append(inner);
  const jump = h("button", { type: "button", class: "jump", hidden: true, onclick: () => scrollDown(true) }, icon("down"), "Latest");
  const notice = h("div", { class: "notice-slot" });
  const box = h("textarea", { class: "composer-input", rows: 1, maxlength: 8192, placeholder: "Message " + agentName + "…", "aria-label": "Message" });
  const sendBtn = h("button", { type: "submit", class: "send", title: "Send (Enter)", "aria-label": "Send" }, icon("send"));
  const stopBtn = h("button", { type: "button", class: "stop", title: "Stop", "aria-label": "Stop the reply", hidden: true, onclick: () => stop() }, icon("stop"), h("span", {}, "Stop"));
  const form = h("form", { class: "composer" }, h("div", { class: "composer-box" }, box, stopBtn, sendBtn),
    h("p", { class: "hint composer-hint" }, "Enter to send, Shift+Enter for a new line. You can send more while it works."));
  const pane = h("section", { class: "pane", "aria-label": "Chat" },
    h("header", { class: "pane-head" },
      h("button", { type: "button", class: "icon-btn only-narrow", "aria-label": "Show chats", onclick: () => openDrawer() }, icon("menu")),
      titleEl, stateEl, renameBtn, deleteBtn),
    h("div", { class: "thread-wrap" }, thread, jump), notice, form);
  const wrap = h("div", { class: "chat" }, drawer, scrim, pane);
  root.replaceChildren(wrap);

  // ---- drawer (small screens) -------------------------------------------
  function openDrawer() { wrap.classList.add("drawer-open"); const first = listEl.querySelector("button"); if (first) first.focus(); }
  function closeDrawer() { wrap.classList.remove("drawer-open"); }
  wrap.addEventListener("keydown", (e) => { if (e.key === "Escape") closeDrawer(); });

  // ---- scrolling ---------------------------------------------------------
  const nearBottom = () => thread.scrollHeight - thread.scrollTop - thread.clientHeight < 80;
  function scrollDown(force) {
    if (force || S.stick) thread.scrollTop = thread.scrollHeight;
    jump.hidden = nearBottom();
  }
  thread.addEventListener("scroll", () => { S.stick = nearBottom(); jump.hidden = S.stick; });

  // ---- conversation list -------------------------------------------------
  async function loadConvs() {
    const r = await api("GET", "/api/conversations");
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    S.convs = r.data.conversations;
    drawList();
    const cur = S.convs.find((c) => c.id === S.current);
    titleEl.textContent = cur && cur.title ? cur.title : "New chat";
  }
  function drawList() {
    if (!S.convs.length) { listEl.replaceChildren(h("li", { class: "conv-empty" }, "No chats yet.")); return; }
    listEl.replaceChildren(...S.convs.map((c) => h("li", {},
      h("button", { type: "button", class: "conv" + (c.id === S.current ? " current" : ""), "aria-current": c.id === S.current ? "true" : null, onclick: () => { select(c.id); closeDrawer(); } },
        h("span", { class: "conv-title" }, c.title || "New chat"),
        h("span", { class: "conv-meta" }, c.state === "running" ? statusLight("busy", "Working") : relTime(c.created_at))))));
  }
  async function newChat() {
    const r = await api("POST", "/api/conversations");
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    S.convs.unshift({ id: r.data.id, created_at: new Date().toISOString(), title: "", state: "idle" });
    select(r.data.id);
    closeDrawer();
    box.focus();
  }
  async function rename() {
    if (!S.current) return;
    const cur = S.convs.find((c) => c.id === S.current);
    const t = await promptDialog("Rename chat", "Chat name (leave empty for automatic)", cur ? cur.title : "", 120);
    if (t === null) return;
    const r = await api("PUT", "/api/conversations/" + S.current, { title: t });
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    loadConvs();
  }
  async function remove() {
    if (!S.current) return;
    if (!await confirmDialog("Delete this chat?", "The messages are removed for good. A reply in progress is stopped.", "Delete", true)) return;
    const gone = S.current;
    const r = await api("DELETE", "/api/conversations/" + gone);
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    S.convs = S.convs.filter((c) => c.id !== gone);
    select(S.convs.length ? S.convs[0].id : "");
    drawList();
    toast("Chat deleted.");
  }

  // ---- opening a conversation ----------------------------------------------
  function select(id) {
    S.current = id;
    S.gen++;
    if (S.ctl) S.ctl.abort();
    S.messages = []; S.pending = []; S.live = ""; S.lastId = 0; S.stick = true;
    S.run = { state: "idle", outcome: "", error: "" };
    if (id) localStorage.setItem("falco.conv", id); else localStorage.removeItem("falco.conv");
    renderAll();
    drawList();
    const cur = S.convs.find((c) => c.id === id);
    titleEl.textContent = cur && cur.title ? cur.title : "New chat";
    renameBtn.hidden = deleteBtn.hidden = !id;
    if (id) connect(S.gen);
  }

  // ---- rendering the transcript ------------------------------------------
  function renderAll() {
    inner.replaceChildren();
    if (!S.messages.length && !S.pending.length && !S.live) inner.append(emptyState());
    for (const m of S.messages) inner.append(messageEl(m));
    drawTail();
    drawState();
    scrollDown(true);
  }

  // emptyState welcomes the user and, if no model is set up, explains the next step.
  function emptyState() {
    if (!S.hasModel) {
      return h("div", { class: "empty" }, h("h2", {}, "Choose a model to begin"),
        h("p", {}, agentName + " needs a model provider before it can reply. It takes about a minute."),
        h("a", { class: "btn primary", href: "#/settings/models" }, "Set up a model"));
    }
    const ideas = ["Summarise the latest news about open-source AI", "Help me plan my week", "Explain how this project works"];
    return h("div", { class: "empty" }, h("h2", {}, "How can I help?"),
      h("p", {}, "Ask a question, or give " + agentName + " a task. Longer jobs are handed to background tasks you can follow on the Tasks page."),
      h("div", { class: "chips" }, ideas.map((t) => h("button", { type: "button", class: "chip", onclick: () => { box.value = t; autosize(); box.focus(); } }, t))));
  }

  // messageEl renders one stored message.
  function messageEl(m) {
    const el = h("article", { class: "msg msg-" + m.kind, "data-id": m.id });
    if (m.kind === "user") {
      el.append(h("div", { class: "bubble" }, h("p", { class: "plain" }, m.content)), userActions(m, el));
    } else if (m.kind === "assistant") {
      el.append(h("div", { class: "avatar", "aria-hidden": "true" }, agentName.slice(0, 1).toUpperCase()),
        h("div", { class: "body" }, h("div", { class: "who" }, agentName), renderMarkdown(m.content), assistantActions(m)));
    } else if (m.kind === "call") {
      el.className = "msg msg-activity";
      el.append(h("details", { class: "activity" }, h("summary", {}, icon("tool"), h("span", {}, "Used ", h("strong", {}, m.name || "a tool")), h("span", { class: "act-state", "aria-live": "off" }, " …")),
        h("div", { class: "act-body" }, h("p", { class: "label" }, "Request"), h("pre", {}, m.content))));
    } else if (m.kind === "tool") {
      attachResult(m, el);
    } else if (m.kind === "worker_completion") {
      el.append(h("details", { class: "note" }, h("summary", {}, "A background task finished"), h("p", { class: "label" }, "Result (untrusted data)"), h("pre", {}, m.content)));
    } else if (m.kind === "review") {
      el.append(h("div", { class: "note" }, h("strong", {}, "Your review note: "), m.content));
    }
    return el;
  }

  // attachResult puts a tool result inside the matching "Used …" row.
  function attachResult(m, fallback) {
    const rows = inner.querySelectorAll(".msg-activity");
    const row = [...rows].reverse().find((r) => !r.dataset.done);
    if (!row) { fallback.className = "msg msg-activity"; fallback.append(h("details", { class: "activity" }, h("summary", {}, icon("tool"), "Tool result"), h("pre", {}, m.content))); return; }
    row.dataset.done = "1";
    row.querySelector(".act-state").textContent = " ✓";
    row.querySelector(".act-body").append(h("p", { class: "label" }, "Result (untrusted data)"), h("pre", {}, m.content));
    fallback.hidden = true;
  }

  // copyBtn copies text and confirms with a short label change.
  function copyBtn(text) {
    const b = iconButton("copy", "Copy", async () => {
      try { await navigator.clipboard.writeText(text); b.replaceChildren(icon("check")); setTimeout(() => b.replaceChildren(icon("copy")), 1200); announce("Copied"); } catch (e) { toast("Copy is not available here.", "bad"); }
    });
    return b;
  }
  function userActions(m, el) {
    return h("div", { class: "actions" }, copyBtn(m.content), iconButton("edit", "Edit and resend", () => editMsg(m, el)), iconButton("retry", "Retry from this message", () => retryFrom(m.id)));
  }
  function assistantActions(m) {
    return h("div", { class: "actions" }, copyBtn(m.content), iconButton("retry", "Try again", () => retryFrom(precedingUser(m.id))));
  }
  function precedingUser(id) {
    let found = 0;
    for (const m of S.messages) { if (m.id >= id) break; if (m.kind === "user") found = m.id; }
    return found;
  }

  // editMsg swaps a user bubble for an editor; saving drops it and everything
  // after it, then sends the new text.
  function editMsg(m, el) {
    const ta = textarea(m.content, 3, { maxlength: 8192, "aria-label": "Edit your message" });
    const save = h("button", { type: "submit", class: "btn primary small" }, "Save and resend");
    const cancel = button("Cancel", () => { el.replaceWith(messageEl(m)); }, "ghost small");
    const f = h("form", { class: "edit" }, ta, h("div", { class: "row end" }, cancel, save),
      h("p", { class: "hint" }, "Everything after this message is removed, then " + agentName + " replies again."));
    f.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!ta.value.trim()) return;
      save.disabled = true;
      await rewind(m.id, ta.value);
      save.disabled = false;
    });
    ta.addEventListener("keydown", (e) => { if (e.key === "Escape") { e.stopPropagation(); cancel.click(); } });
    el.replaceChildren(f);
    ta.focus();
  }

  // retryFrom resends the chosen user message after removing what followed it.
  async function retryFrom(id) {
    if (!id) { toast("There is no message to retry.", "bad"); return; }
    await rewind(id, "");
  }

  // rewind asks the server to cut the chat back to a user message and resend.
  async function rewind(id, content) {
    const body = { from: id };
    if (content) body.content = content;
    const r = await api("POST", "/api/conversations/" + S.current + "/rewind", body);
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    S.messages = S.messages.filter((m) => m.id < id);
    S.live = ""; S.pending = [{ id: r.data.id, content: content || "", opt: true }];
    S.run = { state: "running", outcome: "", error: "" };
    S.stick = true;
    const last = S.messages.length ? S.messages[S.messages.length - 1].id : 0;
    S.lastId = last;
    renderAll();
  }

  // drawTail shows the waiting messages and the partly written reply.
  function drawTail() {
    for (const el of inner.querySelectorAll(".tail")) el.remove();
    for (const p of S.pending) {
      inner.append(h("article", { class: "msg msg-user tail pending" }, h("div", { class: "bubble" }, h("p", { class: "plain" }, p.content || "(resending)")),
        h("div", { class: "pending-note" }, "Waiting to be read")));
    }
    if (S.run.state === "running" || S.live) {
      const body = S.live ? renderMarkdown(S.live) : h("div", { class: "typing", "aria-label": agentName + " is working" }, h("span"), h("span"), h("span"));
      inner.append(h("article", { class: "msg msg-assistant tail live" }, h("div", { class: "avatar", "aria-hidden": "true" }, agentName.slice(0, 1).toUpperCase()),
        h("div", { class: "body" }, h("div", { class: "who" }, agentName), body)));
    }
  }

  // drawState updates the header status, the stop button and any notice.
  function drawState() {
    const running = S.run.state === "running";
    stopBtn.hidden = !running;
    fill(stateEl, running ? statusLight("busy", "Working") : S.run.state === "uncertain" ? statusLight("warn", "Needs review") : null);
    notice.replaceChildren();
    if (S.run.state === "uncertain") notice.append(reviewForm());
    else if (S.run.error) notice.append(errorNotice(S.run.error));
    else if (S.run.state === "idle" && RUN_NOTES[S.run.outcome]) notice.append(h("div", { class: "notice info" }, RUN_NOTES[S.run.outcome]));
  }

  // errorNotice explains a failed reply and offers a retry.
  function errorNotice(text) {
    const last = lastUserId();
    return h("div", { class: "notice bad", role: "alert" }, h("div", {}, h("strong", {}, "That didn't work. "), text),
      last ? button("Try again", () => retryFrom(last), "small") : null);
  }
  function lastUserId() { for (let i = S.messages.length - 1; i >= 0; i--) if (S.messages[i].kind === "user") return S.messages[i].id; return 0; }

  // reviewForm lets the user confirm they checked an action that may or may not have happened.
  function reviewForm() {
    const note = input("text", "", { maxlength: 2000, required: true, placeholder: "For example: I checked and it did not happen" });
    const f = h("form", { class: "notice warn" }, h("div", {}, h("strong", {}, "An action may or may not have happened. "), "Check it yourself, note what you found, then continue."),
      note, h("button", { type: "submit", class: "btn small" }, "Mark as reviewed"));
    f.addEventListener("submit", async (e) => {
      e.preventDefault();
      const r = await api("POST", "/api/conversations/" + S.current + "/resolve", { note: note.value });
      if (!r.ok) toast(errMsg(r), "bad"); else announce("Chat unlocked.");
    });
    return f;
  }

  // ---- stream events -----------------------------------------------------
  function handle(name, data) {
    if (name === "messages") {
      S.live = "";
      if (data.some((m) => m.kind === "user")) S.pending = S.pending.filter((p) => !p.opt);
      let firstUser = false;
      for (const m of data) {
        if (m.id <= S.lastId) continue;
        S.messages.push(m);
        S.lastId = m.id;
        if (m.kind === "user" && S.messages.filter((x) => x.kind === "user").length === 1) firstUser = true;
        const emptyEl = inner.querySelector(".empty");
        if (emptyEl) emptyEl.remove();
        const tail = inner.querySelector(".tail");
        const el = messageEl(m);
        if (tail) tail.before(el); else inner.append(el);
      }
      drawTail();
      if (firstUser) loadConvs();
      const reply = data.filter((m) => m.kind === "assistant").pop();
      if (reply) announce(agentName + " replied.");
      scrollDown();
    } else if (name === "pending") {
      S.pending = data;
      drawTail(); scrollDown();
    } else if (name === "status") {
      S.run = { state: data.state, outcome: data.outcome, error: data.error || "" };
      if (data.state !== "running") S.live = "";
      drawState(); drawTail(); drawList();
      if (data.state !== "running") loadConvs();
    } else if (name === "snapshot") {
      S.live = data.text;
      drawTail(); scrollDown();
    } else if (name === "turn_end") {
      S.live = ""; drawTail();
    } else if (name === "error") {
      S.run.error = data.text; S.live = "";
      drawState(); drawTail();
    }
  }

  // connect opens the event stream and reconnects with a growing delay.
  async function connect(gen) {
    let delay = 1000;
    while (!S.closed && S.gen === gen && S.current) {
      S.ctl = new AbortController();
      try {
        const res = await fetch("/api/conversations/" + S.current + "/stream?after=" + S.lastId, {
          headers: { "X-Falco-Request": "1" }, credentials: "same-origin", signal: S.ctl.signal });
        if (res.status === 401) { onUnauthorized(); return; }
        if (res.status === 404) { select(""); loadConvs(); return; }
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
            if (data && S.gen === gen) { try { handle(name, JSON.parse(data)); } catch (e) { /* a malformed event is skipped */ } }
          }
        }
      } catch (e) {
        if (S.closed || S.gen !== gen) return;
      }
      await new Promise((r) => setTimeout(r, delay));
      delay = Math.min(delay * 2, 15000);
    }
  }

  // ---- sending and stopping ----------------------------------------------
  async function send() {
    const text = box.value.trim();
    if (!text) return;
    if (!S.hasModel) { location.hash = "#/settings/models"; return; }
    if (!S.current) {
      const c = await api("POST", "/api/conversations");
      if (!c.ok) { toast(errMsg(c), "bad"); return; }
      S.convs.unshift({ id: c.data.id, created_at: new Date().toISOString(), title: "", state: "idle" });
      select(c.data.id);
    }
    sendBtn.disabled = true;
    const r = await api("POST", "/api/conversations/" + S.current + "/messages", { content: text });
    sendBtn.disabled = false;
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    box.value = ""; autosize();
    S.pending.push({ id: r.data.id, content: text, opt: true });
    S.run.error = "";
    S.stick = true;
    drawTail(); drawState(); scrollDown(true);
    box.focus();
  }
  async function stop() {
    stopBtn.disabled = true;
    const r = await api("POST", "/api/conversations/" + S.current + "/stop");
    stopBtn.disabled = false;
    if (!r.ok) toast(errMsg(r), "bad"); else announce("Stopping.");
  }
  function autosize() { box.style.height = "auto"; box.style.height = Math.min(box.scrollHeight, 220) + "px"; }
  form.addEventListener("submit", (e) => { e.preventDefault(); send(); });
  box.addEventListener("input", autosize);
  box.addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(); } });

  // ---- start ---------------------------------------------------------------
  const models = await api("GET", "/api/models");
  S.hasModel = models.ok ? !!(models.data.roles && models.data.roles.orchestrator) : true;
  await loadConvs();
  let want = localStorage.getItem("falco.conv") || "";
  if (!S.convs.some((c) => c.id === want)) want = S.convs.length ? S.convs[0].id : "";
  select(want);
  const poll = setInterval(() => { if (!document.hidden) loadConvs(); }, 10000);
  return () => { S.closed = true; S.gen++; if (S.ctl) S.ctl.abort(); clearInterval(poll); };
}
