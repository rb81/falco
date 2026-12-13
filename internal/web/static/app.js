// Falco web UI. Plain JavaScript, no libraries, no network access beyond this
// server. Every piece of text from the server is inserted with textContent
// (never innerHTML), so model, worker and tool output cannot inject markup.
"use strict";

const $ = (id) => document.getElementById(id);
const main = $("main");
let csrf = "";
let view = "";
let stopView = null; // cleanup function of the current view

// h builds an element: h("button", {class: "x", onclick: fn}, "text", child).
function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (v === true) el.setAttribute(k, "");
    else el.setAttribute(k, v);
  }
  for (const kid of kids.flat()) {
    if (kid === undefined || kid === null || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

// announce tells screen readers something happened.
function announce(text) {
  const a = $("announcer");
  a.textContent = "";
  setTimeout(() => { a.textContent = text; }, 50);
}

// banner shows or clears a page-wide error.
function banner(text) {
  const b = $("banner");
  b.hidden = !text;
  b.textContent = text || "";
}

// api calls the server and returns {ok, status, data}. Error bodies that are
// plain text are wrapped as {error}.
async function api(method, path, body) {
  const headers = { "X-Falco-Request": "1" };
  if (csrf) headers["X-Falco-CSRF"] = csrf;
  const opts = { method, headers, credentials: "same-origin" };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(path, opts);
  } catch (e) {
    return { ok: false, status: 0, data: { error: "Cannot reach the server." } };
  }
  let data = null;
  const text = await res.text();
  if (text) {
    try { data = JSON.parse(text); } catch (e) { data = { error: text.trim() }; }
  }
  if (res.status === 401 && !path.startsWith("/api/auth/")) {
    csrf = "";
    showAuth();
  }
  return { ok: res.ok, status: res.status, data: data || {} };
}

// field returns a labelled control with an optional hint.
let uid = 0;
function field(label, control, hint) {
  const id = "f" + (++uid);
  control.id = id;
  const wrap = h("div", {}, h("label", { for: id }, label), control);
  if (hint) {
    const hid = id + "h";
    wrap.append(h("p", { class: "hint", id: hid }, hint));
    control.setAttribute("aria-describedby", hid);
  }
  return wrap;
}

// check returns a labelled checkbox.
function check(label, checked) {
  const box = h("input", { type: "checkbox" });
  box.checked = !!checked;
  return { box, el: h("label", { class: "inline" }, box, label) };
}

// status shows a result message in a live region next to a form.
function statusEl() {
  return h("p", { role: "status", "aria-live": "polite", class: "hint" });
}

// setStatus writes a message with a state class.
function setStatus(el, text, cls) {
  el.textContent = text;
  el.className = "hint " + (cls || "");
}

// errMsg extracts a readable error.
function errMsg(r) {
  return (r.data && r.data.error) || "Request failed (" + r.status + ").";
}

// heading creates the focusable view heading.
function heading(text) {
  return h("h2", { tabindex: "-1", id: "view-heading" }, text);
}

// render swaps the main content and moves focus to the heading.
function render(...nodes) {
  main.replaceChildren(...nodes);
  const hd = $("view-heading");
  if (hd) hd.focus();
}

// ---- authentication ------------------------------------------------------

// showAuth shows setup or login depending on the server state.
async function showAuth() {
  if (stopView) { stopView(); stopView = null; }
  $("nav").hidden = true;
  const st = await api("GET", "/api/auth/state");
  if (!st.ok) { render(heading("Falco"), h("p", { class: "bad" }, errMsg(st))); return; }
  const setup = !!st.data.setup_required;
  const pw = h("input", { type: "password", autocomplete: setup ? "new-password" : "current-password", required: true, minlength: setup ? 15 : 1 });
  const pw2 = h("input", { type: "password", autocomplete: "new-password", required: true });
  const out = statusEl();
  const form = h("form", {},
    field(setup ? "Choose an administrator password" : "Password", pw, setup ? "At least 15 characters. A long passphrase works well. There is no recovery by email." : ""),
    setup ? field("Repeat the password", pw2) : null,
    h("div", { class: "row" }, h("button", { type: "submit", class: "primary" }, setup ? "Create account" : "Log in")),
    out);
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (setup && pw.value !== pw2.value) { setStatus(out, "The passwords do not match.", "bad"); pw2.focus(); return; }
    setStatus(out, "Working…");
    if (setup) {
      const r = await api("POST", "/api/auth/setup", { password: pw.value });
      if (!r.ok) { setStatus(out, errMsg(r), "bad"); return; }
    }
    const r = await api("POST", "/api/auth/login", { password: pw.value });
    pw.value = ""; pw2.value = "";
    if (!r.ok) { setStatus(out, errMsg(r), "bad"); return; }
    start();
  });
  render(heading(setup ? "Set up Falco" : "Log in"),
    setup ? h("p", {}, "Welcome. Create the single administrator password for this installation.") : null, form);
}

// start loads the session token and opens the first view.
async function start() {
  const s = await api("GET", "/api/auth/session");
  if (!s.ok) { showAuth(); return; }
  csrf = s.data.csrf_token;
  $("nav").hidden = false;
  show("chat");
}

// ---- navigation ----------------------------------------------------------

const views = { chat: chatView, tasks: tasksView, models: modelsView, settings: settingsView, tools: toolsView };

// show switches the active view.
function show(name) {
  if (stopView) { stopView(); stopView = null; }
  view = name;
  banner("");
  for (const b of document.querySelectorAll("#nav button[data-view]")) {
    if (b.dataset.view === name) b.setAttribute("aria-current", "page"); else b.removeAttribute("aria-current");
  }
  views[name]();
}

// ---- chat ----------------------------------------------------------------

// chatView shows the conversation list, transcript and message form.
async function chatView() {
  const list = await api("GET", "/api/conversations");
  if (!list.ok) { render(heading("Chat"), h("p", { class: "bad" }, errMsg(list))); return; }
  let convs = list.data.conversations;
  let current = localStorage.getItem("falco.conv") || "";
  if (!convs.some((c) => c.id === current)) current = convs.length ? convs[0].id : "";

  const select = h("select", {});
  const log = h("div", { id: "transcript", role: "log", "aria-label": "Conversation", tabindex: "0" });
  const live = h("div", { class: "msg assistant", hidden: true, "aria-live": "off" });
  const state = h("p", { class: "hint", role: "status" });
  const resolveBox = h("div", {});
  const box = h("textarea", { rows: 3, maxlength: 8192, required: true });
  const out = statusEl();
  let ctl = null;
  let lastId = 0;
  let closed = false;

  // fillSelect lists conversations.
  const fillSelect = () => {
    select.replaceChildren(...convs.map((c, i) => h("option", { value: c.id }, "Conversation " + (convs.length - i) + " — " + new Date(c.created_at).toLocaleString())));
    select.value = current;
  };
  fillSelect();

  // addMessage appends one message to the transcript.
  const addMessage = (m) => {
    const who = m.kind === "user" ? "You" : m.kind === "assistant" ? "Falco" : m.kind === "worker_completion" ? "Worker result (untrusted)" : m.kind === "call" ? "Action: " + (m.name || "") : m.kind === "tool" ? "Action result (untrusted)" : m.kind === "review" ? "Review note" : m.kind;
    log.append(h("div", { class: "msg " + m.kind, "data-id": m.id }, h("div", { class: "who" }, who), h("pre", {}, m.content)));
    lastId = Math.max(lastId, m.id);
    log.scrollTop = log.scrollHeight;
  };
  // setPending shows messages the assistant has not read yet.
  const setPending = (items) => {
    for (const el of log.querySelectorAll(".pending")) el.remove();
    for (const p of items) log.append(h("div", { class: "msg user pending" }, h("div", { class: "who" }, "You (waiting to be read)"), h("pre", {}, p.content)));
  };
  // setState shows the run state and, when needed, the review form.
  const setState = (s) => {
    const text = { running: "Falco is working. You can send another message at any time; it will be read at the next step.", uncertain: "A previous action may or may not have happened and needs your review.", idle: "Ready." }[s.state] || s.state;
    state.textContent = text + (s.error ? " Error: " + s.error : "");
    state.className = "hint " + (s.error ? "bad" : "");
    resolveBox.replaceChildren();
    if (s.state === "uncertain") {
      const note = h("input", { type: "text", maxlength: 2000, required: true });
      const f = h("form", {}, field("What did you check? (saved with the conversation)", note), h("div", { class: "row" }, h("button", { type: "submit" }, "Mark as reviewed and continue")));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        const r = await api("POST", "/api/conversations/" + current + "/resolve", { note: note.value });
        if (!r.ok) banner(errMsg(r)); else announce("Conversation unlocked.");
      });
      resolveBox.append(f);
    }
  };
  // snapshot shows partial text while the model is still writing.
  const snapshot = (t) => { live.hidden = false; live.replaceChildren(h("div", { class: "who" }, "Falco (writing…)"), h("pre", {}, t)); log.append(live); log.scrollTop = log.scrollHeight; };

  // handle processes one stream event.
  const handle = (name, data) => {
    if (name === "messages") {
      live.hidden = true;
      const wasAssistant = data.some((m) => m.kind === "assistant");
      data.forEach(addMessage);
      if (wasAssistant) announce("Falco replied: " + data.filter((m) => m.kind === "assistant").pop().content.slice(0, 200));
      log.append(live);
    } else if (name === "pending") setPending(data);
    else if (name === "status") setState(data);
    else if (name === "snapshot") snapshot(data.text);
    else if (name === "turn_end") live.hidden = true;
    else if (name === "error") setState({ state: "idle", error: data.text });
  };

  // connect opens the event stream with fetch because EventSource cannot send the required headers.
  const connect = async () => {
    let delay = 1000;
    while (!closed && current) {
      ctl = new AbortController();
      try {
        const res = await fetch("/api/conversations/" + current + "/stream?after=" + lastId, {
          headers: { "X-Falco-Request": "1" }, credentials: "same-origin", signal: ctl.signal });
        if (res.status === 401) { showAuth(); return; }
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
            if (data) { try { handle(name, JSON.parse(data)); } catch (e) { /* ignore a malformed event */ } }
          }
        }
      } catch (e) {
        if (closed) return;
      }
      await new Promise((r) => setTimeout(r, delay));
      delay = Math.min(delay * 2, 15000);
    }
  };

  // open switches to a conversation and (re)starts the stream.
  const open = () => {
    if (ctl) ctl.abort();
    log.replaceChildren(live); live.hidden = true; lastId = 0; state.textContent = "";
    if (current) { localStorage.setItem("falco.conv", current); connect(); }
  };
  select.addEventListener("change", () => { current = select.value; open(); });

  const send = async () => {
    if (!current) {
      const c = await api("POST", "/api/conversations");
      if (!c.ok) { setStatus(out, errMsg(c), "bad"); return; }
      current = c.data.id; convs.unshift({ id: current, created_at: new Date().toISOString() }); fillSelect(); open();
    }
    const text = box.value;
    const r = await api("POST", "/api/conversations/" + current + "/messages", { content: text });
    if (!r.ok) { setStatus(out, errMsg(r), "bad"); return; }
    box.value = ""; setStatus(out, "Sent.", "ok"); box.focus();
  };
  const form = h("form", {}, field("Message", box, "Press Ctrl+Enter to send. Messages sent while Falco is working are read at its next step."),
    h("div", { class: "row" }, h("button", { type: "submit", class: "primary" }, "Send"), out));
  form.addEventListener("submit", (e) => { e.preventDefault(); send(); });
  box.addEventListener("keydown", (e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); send(); } });
  const newBtn = h("button", { type: "button", onclick: async () => {
    const c = await api("POST", "/api/conversations");
    if (!c.ok) { banner(errMsg(c)); return; }
    current = c.data.id; convs.unshift({ id: current, created_at: new Date().toISOString() }); fillSelect(); open(); box.focus();
  } }, "New conversation");

  render(heading("Chat"), h("div", { class: "row" }, field("Conversation", select), newBtn), log, state, resolveBox, form);
  stopView = () => { closed = true; if (ctl) ctl.abort(); };
  open();
}

// ---- tasks ---------------------------------------------------------------

// tasksView lists workers and shows details, logs and results.
async function tasksView() {
  const listBox = h("div", {});
  const detail = h("div", { "aria-live": "off" });
  const refresh = h("button", { type: "button" }, "Refresh");
  let timer = null;

  // load fills the worker table.
  const load = async () => {
    const r = await api("GET", "/api/workers");
    if (!r.ok) { listBox.replaceChildren(h("p", { class: "bad" }, errMsg(r))); return; }
    if (listBox.contains(document.activeElement) && listBox.querySelector("table")) return;
    if (!r.data.workers.length) { listBox.replaceChildren(h("p", {}, "No tasks yet. Ask Falco in the chat to start one.")); return; }
    const rows = r.data.workers.map((w) => h("tr", {},
      h("td", {}, w.goal), h("td", {}, h("span", { class: "tag " + (w.status === "completed" ? "ok" : w.status === "failed" ? "bad" : "") }, w.status + (w.stop_requested ? " (stopping)" : ""))),
      h("td", {}, new Date(w.updated_at).toLocaleString()),
      h("td", {}, h("button", { type: "button", onclick: () => openWorker(w.id) }, "Open", h("span", { class: "sr-only" }, " task " + w.goal.slice(0, 40))))));
    listBox.replaceChildren(h("table", {}, h("caption", { class: "sr-only" }, "Tasks"),
      h("thead", {}, h("tr", {}, h("th", { scope: "col" }, "Goal"), h("th", { scope: "col" }, "Status"), h("th", { scope: "col" }, "Updated"), h("th", { scope: "col" }, "Details"))), h("tbody", {}, rows)));
  };

  // openWorker shows one worker's state, controls, logs and result.
  const openWorker = async (id) => {
    const r = await api("GET", "/api/workers/" + id);
    if (!r.ok) { detail.replaceChildren(h("p", { class: "bad" }, errMsg(r))); return; }
    const w = r.data;
    const active = w.status === "queued" || w.status === "running";
    const out = statusEl();
    const guide = h("textarea", { rows: 2, maxlength: 4096, required: true });
    const gform = h("form", {}, field("Guidance for this task", guide, "The task reads this at its next step. A model request already in progress is not changed."),
      h("div", { class: "row" }, h("button", { type: "submit" }, "Send guidance"), out));
    gform.addEventListener("submit", async (e) => {
      e.preventDefault();
      const g = await api("POST", "/api/workers/" + id + "/guidance", { text: guide.value });
      if (g.ok) { guide.value = ""; setStatus(out, "Guidance queued.", "ok"); } else setStatus(out, errMsg(g), "bad");
    });
    const stop = h("button", { type: "button", class: "danger", onclick: async () => {
      const s = await api("POST", "/api/workers/" + id + "/stop");
      if (s.ok) { announce("Stop requested."); openWorker(id); } else banner(errMsg(s));
    } }, "Stop task");
    const logs = h("ol", { class: "log" });
    const more = h("button", { type: "button" }, "Load more log entries");
    let after = 0;
    const loadLogs = async () => {
      const l = await api("GET", "/api/workers/" + id + "/logs?after=" + after);
      if (!l.ok) { banner(errMsg(l)); return; }
      for (const e of l.data.entries) logs.append(h("li", { class: "msg" }, h("div", { class: "who" }, e.kind + (e.name ? " · " + e.name : "")), h("pre", {}, e.detail + (e.truncated ? " […]" : ""))));
      after = l.data.next_after || after; more.hidden = !l.data.more;
    };
    more.addEventListener("click", loadLogs);
    const res = h("div", {});
    if (w.result) {
      const info = w.result.info;
      res.append(h("h4", {}, "Result"), h("p", {}, info.chunk_count + " chunk(s), " + info.bytes + " bytes" + (info.incomplete ? ", incomplete" : "") + (info.truncated ? ", truncated" : "") + "."));
      if (w.result.inline !== undefined) res.append(h("pre", { class: "code" }, w.result.inline));
      else res.append(chunkReader(info.id));
    }
    detail.replaceChildren(h("section", { class: "card", "aria-labelledby": "wd" },
      h("h3", { id: "wd", tabindex: "-1" }, "Task: " + w.goal),
      h("p", {}, "Status: ", h("strong", {}, w.status + (w.reason ? " (" + w.reason + ")" : "")), " · model: " + (w.model || "default") + " · limits: " + w.max_tool_calls + " tool calls, " + w.max_seconds + " s"),
      w.summary ? h("p", {}, "Summary: " + w.summary) : null,
      active ? h("div", { class: "row" }, stop) : null,
      active ? gform : null,
      h("h4", {}, "Events"), h("ul", {}, w.events.map((e) => h("li", {}, new Date(e.at).toLocaleTimeString() + " · " + e.status + (e.detail ? " · " + e.detail : "")))),
      res, h("h4", {}, "Call log"), logs, more));
    $("wd").focus();
    loadLogs();
  };

  // chunkReader pages through a large result a few chunks at a time.
  const chunkReader = (rid) => {
    const box = h("div", {});
    const btn = h("button", { type: "button" }, "Read result");
    let next = 1;
    btn.addEventListener("click", async () => {
      const c = await api("GET", "/api/results/" + rid + "/chunks?start=" + next + "&count=3");
      if (!c.ok) { banner(errMsg(c)); return; }
      for (const ch of c.data.chunks) box.append(h("h5", {}, "Chunk " + ch.number + " of " + c.data.info.chunk_count), h("pre", { class: "code" }, ch.text));
      if (c.data.next_chunk) { next = c.data.next_chunk; btn.textContent = "Read next chunks"; } else btn.hidden = true;
    });
    return h("div", {}, btn, box);
  };

  // search form for results
  const q = h("input", { type: "search", maxlength: 200, required: true });
  const hits = h("div", { "aria-live": "polite" });
  const sform = h("form", { role: "search" }, field("Search stored results", q), h("div", { class: "row" }, h("button", { type: "submit" }, "Search")));
  sform.addEventListener("submit", async (e) => {
    e.preventDefault();
    const r = await api("GET", "/api/results/search?q=" + encodeURIComponent(q.value));
    if (!r.ok) { hits.replaceChildren(h("p", { class: "bad" }, errMsg(r))); return; }
    hits.replaceChildren(r.data.hits.length ? h("ul", {}, r.data.hits.map((x) => h("li", {}, h("strong", {}, "Result " + x.result_id + ", chunk " + x.chunk + ": "), x.excerpt))) : h("p", {}, "No matches."));
  });

  refresh.addEventListener("click", () => { load(); announce("Refreshed."); });
  render(heading("Tasks"), h("div", { class: "row" }, refresh), listBox, detail, h("section", { class: "card" }, sform, hits));
  await load();
  timer = setInterval(load, 4000);
  stopView = () => clearInterval(timer);
}

// ---- models --------------------------------------------------------------

// modelsView configures providers, roles and worker models.
async function modelsView() {
  const r = await api("GET", "/api/models");
  if (!r.ok) { render(heading("Models"), h("p", { class: "bad" }, errMsg(r))); return; }
  const d = r.data;
  const reload = () => modelsView();
  const providers = d.providers;

  // testResult renders a capability test outcome.
  const showTest = (el, data) => {
    const t = data && data.test;
    if (!t) { setStatus(el, (data && data.error) || "Failed.", "bad"); return; }
    el.className = "hint";
    el.replaceChildren(
      h("span", { class: t.text.passed ? "ok" : "bad" }, "Text: " + (t.text.passed ? "passed" : "failed — " + t.text.detail)), h("br"),
      h("span", { class: t.tool_call.passed ? "ok" : "bad" }, "Tool call: " + (t.tool_call.passed ? "passed" : "failed — " + t.tool_call.detail)));
  };

  // providerForm builds the add form.
  const pid = h("input", { type: "text", pattern: "[a-z0-9-]{1,40}", required: true });
  const pname = h("input", { type: "text", required: true, maxlength: 100 });
  const purl = h("input", { type: "url", required: true, placeholder: "https://openrouter.ai/api/v1" });
  const pkey = h("input", { type: "password", autocomplete: "off" });
  const http = check("Allow plain http:// (traffic is not encrypted)", false);
  const priv = check("Allow a local or private network address", false);
  const approve = check("I approve sending model requests (and the API key) to this address", false);
  const pout = statusEl();
  const pform = h("form", {}, field("Short id", pid, "Lowercase letters, digits and hyphens."), field("Name", pname),
    field("Base URL", purl, "Include the version path, for example https://openrouter.ai/api/v1. Any OpenAI-compatible server works."),
    field("API key", pkey, "Stored encrypted. It is never shown again."), http.el, h("br"), priv.el, h("br"), approve.el,
    h("div", { class: "row" }, h("button", { type: "submit", class: "primary" }, "Add provider"), pout));
  pform.addEventListener("submit", async (e) => {
    e.preventDefault();
    const x = await api("POST", "/api/providers", { id: pid.value, name: pname.value, base_url: purl.value, api_key: pkey.value,
      approve: approve.box.checked, allow_insecure_http: http.box.checked, allow_private_network: priv.box.checked });
    if (x.ok) { announce("Provider added."); reload(); } else setStatus(pout, errMsg(x), "bad");
  });

  // provider list with key change and delete
  const provList = providers.map((p) => {
    const key = h("input", { type: "password", autocomplete: "off" });
    const o = statusEl();
    const save = h("button", { type: "button", onclick: async () => {
      const x = await api("PUT", "/api/providers/" + p.id, { api_key: key.value });
      if (x.ok) { key.value = ""; setStatus(o, "Key saved.", "ok"); } else setStatus(o, errMsg(x), "bad");
    } }, "Replace API key");
    const del = h("button", { type: "button", class: "danger", onclick: async () => {
      if (!confirm("Delete provider " + p.name + "?")) return;
      const x = await api("DELETE", "/api/providers/" + p.id);
      if (x.ok) reload(); else setStatus(o, errMsg(x), "bad");
    } }, "Delete");
    return h("section", { class: "card", "aria-label": "Provider " + p.name },
      h("h4", {}, p.name, " ", h("span", { class: "tag" }, p.id)),
      h("p", {}, "Address: " + (p.settings.base_url || "") + " · API key: " + (p.configured_secrets.includes("api_key") ? "set" : "not set")),
      field("New API key (write-only)", key), h("div", { class: "row" }, save, del, o));
  });

  // modelPicker builds provider/model/stream controls with test and save.
  const picker = (title, current, saveUrl, extra) => {
    const sel = h("select", {}, providers.map((p) => h("option", { value: p.id }, p.name)));
    const model = h("input", { type: "text", maxlength: 256, required: true, list: "dl-" + (++uid) });
    const dl = h("datalist", { id: model.getAttribute("list") });
    const stream = check("Stream replies", current ? current.stream : true);
    if (current) { sel.value = current.instance_id; model.value = current.model; }
    const out = statusEl();
    const body = () => Object.assign({ instance_id: sel.value, model: model.value, stream: stream.box.checked }, extra ? extra() : {});
    const fillList = (models) => dl.replaceChildren(...models.slice(0, 500).map((m) => h("option", { value: m.id })));
    const btnList = h("button", { type: "button", onclick: async () => {
      const x = await api("POST", "/api/providers/" + sel.value + "/list-models");
      if (x.ok && !x.data.error) { fillList(x.data.models); setStatus(out, x.data.models.length + " models suggested.", "ok"); } else setStatus(out, (x.data && x.data.error) || errMsg(x), "warn");
    } }, "Suggest from provider");
    const btnCat = h("button", { type: "button", onclick: async () => {
      const x = await api("GET", "/api/catalog");
      if (x.ok) { fillList(x.data.models); setStatus(out, x.data.error || x.data.models.length + " OpenRouter models suggested.", x.data.error ? "warn" : "ok"); } else setStatus(out, errMsg(x), "bad");
    } }, "Suggest from OpenRouter");
    const btnTest = h("button", { type: "button", onclick: async () => {
      setStatus(out, "Testing…");
      const x = await api("POST", "/api/models/test", body());
      if (x.ok) showTest(out, x.data); else showTest(out, x.data);
    } }, "Test only");
    const btnSave = h("button", { type: "button", class: "primary", onclick: async () => {
      setStatus(out, "Testing and saving…");
      const x = await api("PUT", saveUrl(), body());
      if (x.ok) { announce(title + " saved."); showTest(out, x.data); out.prepend(h("strong", { class: "ok" }, "Saved. "), h("br")); }
      else showTest(out, x.data);
    } }, "Test and save");
    return h("div", {}, field("Provider", sel), field("Model", model, "Type a model name or use a suggestion. A model is saved only if it passes the text and tool-call tests."), dl, stream.el,
      h("div", { class: "row" }, btnList, btnCat, btnTest, btnSave), out);
  };

  const roleCard = (role, label) => h("section", { class: "card", "aria-label": label }, h("h4", {}, label),
    !d.roles[role] ? h("p", { class: "warn" }, "Not configured yet.") : null,
    providers.length ? picker(label, d.roles[role], () => "/api/roles/" + role) : h("p", {}, "Add a provider first."));

  // worker models
  const wmList = d.worker_models.map((wm) => h("section", { class: "card", "aria-label": "Worker model " + wm.name },
    h("h4", {}, wm.name), providers.length ? picker("Worker model " + wm.name, wm, () => "/api/worker-models/" + encodeURIComponent(wm.name)) : null,
    h("div", { class: "row" }, h("button", { type: "button", class: "danger", onclick: async () => {
      if (!confirm("Delete worker model " + wm.name + "?")) return;
      const x = await api("DELETE", "/api/worker-models/" + encodeURIComponent(wm.name)); if (x.ok) reload(); else banner(errMsg(x));
    } }, "Delete " + wm.name))));
  const wname = h("input", { type: "text", pattern: "[A-Za-z0-9._-]{1,64}", required: true });
  const addWM = providers.length ? h("section", { class: "card", "aria-label": "Add worker model" }, h("h4", {}, "Add a worker model"),
    field("Name the orchestrator will use", wname, "Letters, digits, dot, underscore, hyphen."),
    picker("Worker model", null, () => "/api/worker-models/" + encodeURIComponent(wname.value))) : null;

  render(heading("Models"),
    h("p", {}, "Falco talks to any OpenAI-compatible provider. Each choice is tested before it is saved; a failing choice never replaces a working one."),
    h("h3", {}, "Providers"), provList, h("details", {}, h("summary", {}, "Add a provider"), pform),
    h("h3", {}, "Roles"), roleCard("orchestrator", "Orchestrator (chat)"), roleCard("worker", "Default worker"),
    h("h3", {}, "Worker models"), h("p", { class: "hint" }, "Named choices the orchestrator can pick when it starts a task."), wmList, addWM);
}

// ---- settings ------------------------------------------------------------

// settingsView edits runtime limits, instructions and skill preferences.
async function settingsView() {
  const [rt, ins, sk] = await Promise.all([api("GET", "/api/settings/runtime"), api("GET", "/api/instructions"), api("GET", "/api/skills")]);
  if (!rt.ok || !ins.ok || !sk.ok) { render(heading("Settings"), h("p", { class: "bad" }, errMsg(!rt.ok ? rt : !ins.ok ? ins : sk))); return; }
  const defs = [
    ["max_concurrent_workers", "Workers running at once", "1–64. Applies immediately."],
    ["max_orchestrator_tool_calls", "Orchestrator actions per reply", "Applies after restart."],
    ["default_worker_tool_calls", "Default tool calls per task", "Used when the orchestrator does not choose."],
    ["max_worker_tool_calls", "Most tool calls per task", ""],
    ["default_worker_seconds", "Default task time (seconds)", ""],
    ["max_worker_seconds", "Longest task time (seconds)", ""],
    ["max_model_retries", "Model retries", "0–10."],
    ["loop_threshold", "Repeated-call stop threshold", "2–100. Applies after restart."],
    ["chunk_tokens", "Result chunk size (tokens)", "100–32000. Applies after restart."],
    ["prune_trigger_percent", "Prune context at (% full)", "Applies after restart."],
    ["prune_target_percent", "Prune down to (% full)", "Must be below the trigger. Applies after restart."],
  ];
  const inputs = {};
  const grid = h("div", { class: "grid" }, defs.map(([k, label, hint]) => {
    inputs[k] = h("input", { type: "number", required: true, min: 0, step: 1 });
    inputs[k].value = rt.data[k];
    return field(label, inputs[k], hint);
  }));
  const rout = statusEl();
  const rform = h("form", {}, grid, h("div", { class: "row" }, h("button", { type: "submit", class: "primary" }, "Save limits"), rout));
  rform.addEventListener("submit", async (e) => {
    e.preventDefault();
    const body = {}; for (const [k] of defs) body[k] = Number(inputs[k].value);
    const x = await api("PUT", "/api/settings/runtime", body);
    if (x.ok) { setStatus(rout, "Saved.", "ok"); announce("Limits saved."); } else setStatus(rout, errMsg(x), "bad");
  });

  const pers = h("textarea", { rows: 5, maxlength: 16384 }); pers.value = ins.data.personality;
  const gen = h("textarea", { rows: 6, maxlength: 12288 }); gen.value = ins.data.general_instructions;
  const iout = statusEl();
  const iform = h("form", {}, field("Personality", pers, "How Falco should sound."), field("General instructions", gen, "Standing instructions, up to 12 KiB."),
    h("div", { class: "row" }, h("button", { type: "submit", class: "primary" }, "Save instructions"), iout));
  iform.addEventListener("submit", async (e) => {
    e.preventDefault();
    const x = await api("PUT", "/api/instructions", { personality: pers.value, general_instructions: gen.value });
    if (x.ok) { setStatus(iout, "Saved.", "ok"); announce("Instructions saved."); } else setStatus(iout, errMsg(x), "bad");
  });

  const skillCards = sk.data.skills.map((s) => {
    const t = h("textarea", { rows: 3, maxlength: 4096 }); t.value = s.preferences;
    const o = statusEl();
    const f = h("form", {}, field("Your preferences for this skill", t), h("div", { class: "row" }, h("button", { type: "submit" }, "Save"), o));
    f.addEventListener("submit", async (e) => {
      e.preventDefault();
      const x = await api("PUT", "/api/skills/" + encodeURIComponent(s.id), { preferences: t.value });
      if (x.ok) setStatus(o, "Saved.", "ok"); else setStatus(o, errMsg(x), "bad");
    });
    return h("details", { class: "card" }, h("summary", {}, s.id + " (version " + s.version + ")"),
      h("p", { class: "hint" }, "Built-in text (read-only):"), h("pre", { class: "code" }, s.core_text), f);
  });

  render(heading("Settings"), h("h3", {}, "Limits and context pruning"), rform, h("h3", {}, "Instructions"), iform,
    h("h3", {}, "Skills"), skillCards.length ? skillCards : h("p", {}, "No skills installed."));
}

// ---- tools (MCP) ---------------------------------------------------------

// toolsView manages MCP servers and per-tool approval. Tools are denied until approved.
async function toolsView() {
  const r = await api("GET", "/api/mcp");
  if (!r.ok) { render(heading("Tools"), h("p", { class: "bad" }, errMsg(r))); return; }
  const reload = () => toolsView();

  const serverCard = (s) => {
    const out = statusEl();
    const en = check("Switched on", s.enabled);
    en.box.addEventListener("change", async () => {
      const x = await api("PUT", "/api/mcp/servers/" + s.id, { enabled: en.box.checked });
      if (x.ok) announce(s.name + (en.box.checked ? " switched on." : " switched off.")); else { en.box.checked = !en.box.checked; setStatus(out, errMsg(x), "bad"); }
    });
    const key = h("input", { type: "password", autocomplete: "off" });
    const saveKey = h("button", { type: "button", onclick: async () => {
      const x = await api("PUT", "/api/mcp/servers/" + s.id, { api_key: key.value });
      if (x.ok) { key.value = ""; setStatus(out, "Key saved.", "ok"); } else setStatus(out, errMsg(x), "bad");
    } }, "Save API key");
    const clearKey = h("button", { type: "button", onclick: async () => {
      const x = await api("PUT", "/api/mcp/servers/" + s.id, { clear_api_key: true });
      if (x.ok) setStatus(out, "Key removed.", "ok"); else setStatus(out, errMsg(x), "bad");
    } }, "Remove API key");
    const tbody = h("tbody", {});
    const fillTools = (tools) => {
      tbody.replaceChildren(...tools.map((t) => {
        const btn = h("button", { type: "button", "aria-pressed": String(t.approved) });
        const label = () => { btn.textContent = t.approved ? "Approved — revoke" : "Denied — approve"; btn.className = t.approved ? "primary" : ""; btn.setAttribute("aria-pressed", String(t.approved)); };
        label();
        btn.addEventListener("click", async () => {
          const want = !t.approved;
          if (want && t.billable && !confirm("This tool may be billable at the provider and sends data to an external service. Approve it?")) return;
          if (want && !confirm("Approve " + t.name + "? Workers you give it to will be able to call it.")) return;
          const x = await api("PUT", "/api/mcp/servers/" + s.id + "/tools/" + encodeURIComponent(t.name), { approved: want, version: t.version });
          if (x.ok) { t.approved = want; label(); announce(t.name + (want ? " approved." : " revoked.")); } else setStatus(out, errMsg(x), "bad");
        });
        return h("tr", {}, h("th", { scope: "row" }, t.name, t.recommended ? h("span", { class: "tag" }, " recommended") : null, t.billable ? h("span", { class: "tag warn" }, " may be billable") : null),
          h("td", {}, t.description || "(no description)"), h("td", {}, btn));
      }));
    };
    fillTools(s.tools);
    const disc = h("button", { type: "button", onclick: async () => {
      setStatus(out, "Contacting the server…");
      const x = await api("POST", "/api/mcp/servers/" + s.id + "/discover");
      if (x.ok) { fillTools(x.data.tools); setStatus(out, x.data.tools.length + " tools found. New or changed tools are denied until you approve them." + (x.data.rejected.length ? " " + x.data.rejected.length + " skipped as invalid." : ""), "ok"); }
      else setStatus(out, errMsg(x), "bad");
    } }, "Discover tools");
    const del = s.builtin ? null : h("button", { type: "button", class: "danger", onclick: async () => {
      if (!confirm("Delete server " + s.name + " and its approvals?")) return;
      const x = await api("DELETE", "/api/mcp/servers/" + s.id); if (x.ok) reload(); else setStatus(out, errMsg(x), "bad");
    } }, "Delete server");
    return h("section", { class: "card", "aria-label": "Server " + s.name },
      h("h3", {}, s.name, " ", s.builtin ? h("span", { class: "tag" }, "built in") : null),
      h("p", {}, "Address: " + (s.settings.server_url || "") + (s.builtin ? " (fixed)" : "") + " · API key: " + (s.configured_secrets.includes("api_key") ? "set" : "not set")),
      en.el, field("API key (write-only; optional)", key, s.builtin ? "Without a key only the free search tools respond." : ""),
      h("div", { class: "row" }, saveKey, clearKey, disc, del), out,
      h("table", {}, h("caption", {}, "Tools. Every tool is denied until you approve it."),
        h("thead", {}, h("tr", {}, h("th", { scope: "col" }, "Tool"), h("th", { scope: "col" }, "Description (from the server, untrusted)"), h("th", { scope: "col" }, "Access"))), tbody));
  };

  const sid = h("input", { type: "text", pattern: "[a-z0-9-]{1,40}", required: true });
  const sname = h("input", { type: "text", required: true, maxlength: 100 });
  const surl = h("input", { type: "url", required: true });
  const skey = h("input", { type: "password", autocomplete: "off" });
  const http = check("Allow plain http:// (traffic is not encrypted)", false);
  const priv = check("Allow a local or private network address", false);
  const ok = check("I approve connecting to this address", false);
  const aout = statusEl();
  const aform = h("form", {}, field("Short id", sid), field("Name", sname), field("Server URL", surl), field("API key (optional)", skey), http.el, h("br"), priv.el, h("br"), ok.el,
    h("div", { class: "row" }, h("button", { type: "submit", class: "primary" }, "Add server"), aout));
  aform.addEventListener("submit", async (e) => {
    e.preventDefault();
    const x = await api("POST", "/api/mcp/servers", { id: sid.value, name: sname.value, server_url: surl.value, api_key: skey.value, approve: ok.box.checked,
      allow_insecure_http: http.box.checked, allow_private_network: priv.box.checked });
    if (x.ok) reload(); else setStatus(aout, errMsg(x), "bad");
  });
  render(heading("Tools"), h("p", {}, "External tools come from MCP servers. Nothing is usable until you approve that exact tool; if a server later changes a tool, the approval is withdrawn."),
    r.data.restart_required ? h("p", { role: "status", class: "bad" }, "Restart Falco to give workers the tools you approved or changed. Withdrawing an approval takes effect at once.") : null,
    r.data.servers.map(serverCard), h("details", {}, h("summary", {}, "Add an MCP server"), aform));
}

// ---- startup -------------------------------------------------------------

for (const b of document.querySelectorAll("#nav button[data-view]")) b.addEventListener("click", () => show(b.dataset.view));
$("logout").addEventListener("click", async () => { await api("POST", "/api/auth/logout"); csrf = ""; showAuth(); });
(async () => {
  const s = await api("GET", "/api/auth/session");
  if (s.ok) { csrf = s.data.csrf_token; $("nav").hidden = false; show("chat"); } else showAuth();
})();
