// Falco web UI: the entry script. It handles first-time setup and login, the
// shell (sidebar, top bar), hash-based routing between Chat, Tasks and
// Settings, and the Tasks screen (background work the agent has started).
"use strict";

let leaveView = null; // cleanup for the screen currently shown

const NAV = [
  { id: "tasks", label: "Tasks", icon: "tasks" },
  { id: "settings", label: "Settings", icon: "sliders" },
];

// setTop fills the top bar: a title, optional action buttons and an optional status.
function setTop(title, actions, state) {
  $("view-title").textContent = title;
  fill($("top-actions"), actions || []);
  fill($("top-state"), state || null);
  if (title) document.title = title + " · Falco";
}

// ---- sidebar ---------------------------------------------------------------

const narrow = () => window.matchMedia && window.matchMedia("(max-width: 859px)").matches;

// setSide opens or closes the sidebar and keeps the toggle button's label honest.
function setSide(open) {
  const app = $("app");
  if (narrow()) { app.classList.toggle("side-open", open); app.classList.remove("collapsed"); }
  else { app.classList.toggle("collapsed", !open); app.classList.remove("side-open"); localStorage.setItem("falco.side", open ? "open" : "closed"); }
  const t = $("side-toggle");
  t.setAttribute("aria-expanded", String(open));
  t.setAttribute("aria-label", open ? "Hide sidebar" : "Show sidebar");
}
const sideOpen = () => (narrow() ? $("app").classList.contains("side-open") : !$("app").classList.contains("collapsed"));

// ---- sign in -----------------------------------------------------------------

// showAuth shows the setup or login form depending on the server state.
async function showAuth() {
  if (leaveView) { leaveView(); leaveView = null; }
  Convs.stop();
  csrf = "";
  $("app").hidden = true;
  const box = $("auth");
  box.hidden = false;
  const brand = h("div", { class: "brand big" }, h("span", { class: "brand-mark", "aria-hidden": "true" }), h("span", { class: "brand-name" }, "Falco"));
  const st = await api("GET", "/api/auth/state");
  if (!st.ok) { box.replaceChildren(h("div", { class: "auth-card" }, brand, h("p", { class: "notice bad", role: "alert" }, errMsg(st)))); return; }
  const setup = !!st.data.setup_required;
  const pw = input("password", "", { autocomplete: setup ? "new-password" : "current-password", required: true, minlength: setup ? 15 : 1 });
  const pw2 = input("password", "", { autocomplete: "new-password", required: true });
  const out = h("div", { "aria-live": "polite" });
  const go = h("button", { type: "submit", class: "btn primary wide-btn" }, setup ? "Create password and start" : "Log in");
  const form = h("form", { class: "stack" },
    field(setup ? "Choose a password" : "Password", pw, setup ? "At least 15 characters. Several words in a row work well. There is no email recovery, so keep it somewhere safe." : undefined),
    setup ? field("Repeat the password", pw2) : null, out, go);
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (setup && pw.value !== pw2.value) { out.replaceChildren(h("p", { class: "notice bad" }, "The two passwords are different. Type them again.")); pw2.focus(); return; }
    const r = await busy(go, "Please wait…", async () => {
      if (setup) { const s = await api("POST", "/api/auth/setup", { password: pw.value }); if (!s.ok) return s; }
      return api("POST", "/api/auth/login", { password: pw.value });
    });
    pw.value = ""; pw2.value = "";
    if (!r.ok) { out.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    start();
  });
  box.replaceChildren(h("div", { class: "auth-card" }, brand,
    h("h1", {}, setup ? "Set up Falco" : "Welcome back"),
    h("p", { class: "lede" }, setup ? "Choose the password that protects this installation. It stays on this computer." : "Log in to continue."), form));
  pw.focus();
}

// start loads the session token and opens the screen named in the address.
async function start() {
  const s = await api("GET", "/api/auth/session");
  if (!s.ok) { showAuth(); return; }
  csrf = s.data.csrf_token;
  $("auth").hidden = true;
  $("app").hidden = false;
  setSide(narrow() ? false : localStorage.getItem("falco.side") !== "closed");
  const inst = await api("GET", "/api/instructions");
  if (inst.ok && inst.data.agent_name) agentName = inst.data.agent_name;
  await Convs.load();
  Convs.start();
  route();
}

// route shows the screen for the current #/path and highlights the nav item.
async function route() {
  if ($("app").hidden) return;
  const parts = (location.hash.replace(/^#\/?/, "") || "chat").split("/");
  const id = parts[0] === "tasks" || parts[0] === "settings" ? parts[0] : "chat";
  if (leaveView) { leaveView(); leaveView = null; }
  for (const a of $("rail-links").querySelectorAll("a")) {
    const on = a.dataset.id === id;
    a.classList.toggle("current", on);
    if (on) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  }
  if (narrow()) setSide(false);
  const main = $("main");
  main.className = "main view-" + id;
  main.scrollTop = 0;
  const token = {};
  route.token = token;
  let cleanup;
  if (id === "chat") cleanup = await chatView(main, parts[1] || "");
  else {
    Convs.setCurrent("");
    if (id === "tasks") { setTop("Tasks", [], null); cleanup = await tasksView(main); }
    else { setTop("Settings", [], null); cleanup = await settingsView(main, parts[1]); }
  }
  if (route.token !== token) { if (cleanup) cleanup(); return; } // a newer navigation won
  leaveView = cleanup;
}

// buildShell fills the sidebar controls once.
function buildShell() {
  $("rail-links").replaceChildren(...NAV.map((n) => h("li", {}, h("a", { href: "#/" + n.id, "data-id": n.id, class: "rail-link" }, icon(n.icon), h("span", {}, n.label)))));
  const out = $("logout");
  out.replaceChildren(icon("out"), h("span", {}, "Log out"));
  out.addEventListener("click", async () => { await api("POST", "/api/auth/logout"); showAuth(); });
  const nc = $("new-chat");
  nc.replaceChildren(icon("plus"), h("span", {}, "New chat"));
  nc.addEventListener("click", () => { if (location.hash === "#/chat" || location.hash === "") route(); else location.hash = "#/chat"; });
  $("side-toggle").replaceChildren(icon("menu"));
  $("side-toggle").addEventListener("click", () => setSide(!sideOpen()));
  $("scrim").addEventListener("click", () => setSide(false));
  $("side").addEventListener("keydown", (e) => { if (e.key === "Escape" && narrow()) { setSide(false); $("side-toggle").focus(); } });
  Convs.mount($("side-convs"));
}

// ---- Tasks screen --------------------------------------------------------------

const TASK_LIGHT = { queued: "busy", running: "busy", completed: "ok", failed: "bad", stopped: "warn" };

// tasksView lists background tasks; picking one shows its steps, log and result.
async function tasksView(root) {
  const list = h("div", { class: "task-list" });
  const detail = h("div", { class: "task-detail" });
  let open = "";
  let timer = null;
  const results = searchCard();
  root.replaceChildren(h("div", { class: "page" },
    h("p", { class: "lede" }, "When a job is too big for one reply, such as research, the agent hands it to a background task. You can follow, guide or stop each task here."),
    h("div", { class: "tasks" }, list, detail), results));

  // load refreshes the task list.
  async function load() {
    const r = await api("GET", "/api/workers");
    if (!r.ok) { list.replaceChildren(h("p", { class: "notice bad" }, errMsg(r))); return; }
    if (!r.data.workers.length) { list.replaceChildren(h("div", { class: "empty small" }, h("h2", {}, "No tasks yet"), h("p", {}, "Ask for something big in a chat, for example researching a topic, and the task will appear here."))); return; }
    list.replaceChildren(h("ul", { class: "items" }, r.data.workers.map((w) => h("li", {},
      h("button", { type: "button", class: "task" + (w.id === open ? " current" : ""), onclick: () => show(w.id) },
        h("span", { class: "task-goal" }, w.goal), h("span", { class: "task-meta" }, statusLight(TASK_LIGHT[w.status] || "off", w.status + (w.stop_requested ? " (stopping)" : "")), h("span", { class: "hint" }, relTime(w.updated_at))))))));
  }

  // show loads one task's details.
  async function show(id) {
    open = id;
    load();
    const r = await api("GET", "/api/workers/" + id);
    if (!r.ok) { detail.replaceChildren(h("p", { class: "notice bad" }, errMsg(r))); return; }
    const w = r.data;
    const active = w.status === "queued" || w.status === "running";
    const guide = textarea("", 2, { maxlength: 4096, "aria-label": "Guidance for this task", placeholder: "Tell the task something new" });
    const send = h("button", { type: "submit", class: "btn small primary" }, "Send guidance");
    const gform = h("form", { class: "stack" }, guide, h("p", { class: "hint" }, "The task reads your note before its next step. It does not interrupt a step already running."), h("div", { class: "row end" }, send));
    gform.addEventListener("submit", async (e) => {
      e.preventDefault();
      const g = await busy(send, "Sending…", () => api("POST", "/api/workers/" + id + "/guidance", { text: guide.value }));
      if (g.ok) { guide.value = ""; toast("Guidance sent."); } else toast(errMsg(g), "bad");
    });
    const stop = button("Stop task", async () => {
      const s = await api("POST", "/api/workers/" + id + "/stop");
      if (s.ok) { toast("Stop requested."); show(id); } else toast(errMsg(s), "bad");
    }, "danger small");
    const logs = h("ol", { class: "log" });
    const more = button("Load more", () => loadLogs(), "small ghost");
    more.hidden = true;
    let after = 0;
    async function loadLogs() {
      const l = await api("GET", "/api/workers/" + id + "/logs?after=" + after);
      if (!l.ok) { toast(errMsg(l), "bad"); return; }
      for (const e of l.data.entries) logs.append(h("li", { class: "log-row" }, h("div", { class: "who" }, e.kind + (e.name ? " · " + e.name : "")), h("pre", {}, pretty(e.detail) + (e.truncated ? " […]" : ""))));
      after = l.data.next_after || after;
      more.hidden = !l.data.more;
    }
    const res = h("div", {});
    if (w.result) {
      const info = w.result.info;
      res.append(h("h4", {}, "Result"), h("p", { class: "hint" }, info.chunk_count + " part(s), " + info.bytes + " bytes" + (info.incomplete ? ", incomplete" : "") + (info.truncated ? ", cut short" : "") + "."));
      if (w.result.inline !== undefined) res.append(h("pre", { class: "code-plain" }, pretty(w.result.inline))); else res.append(chunkReader(info.id));
    }
    detail.replaceChildren(h("section", { class: "card", "aria-labelledby": "task-title" },
      h("h3", { id: "task-title", tabindex: "-1" }, w.goal),
      h("div", { class: "row" }, statusLight(TASK_LIGHT[w.status] || "off", w.status + (w.reason ? " (" + w.reason + ")" : "")), h("span", { class: "hint" }, (w.model || "default model") + " · up to " + w.max_tool_calls + " tool calls, " + w.max_seconds + " s")),
      w.summary ? h("p", {}, w.summary) : null,
      active ? h("div", { class: "row" }, stop) : null, active ? gform : null, res,
      h("details", { class: "fold" }, h("summary", {}, "Progress"), h("ul", { class: "steps" }, w.events.map((e) => h("li", {}, new Date(e.at).toLocaleTimeString() + " · " + e.status + (e.detail ? " · " + e.detail : ""))))),
      h("details", { class: "fold" }, h("summary", {}, "Call log"), logs, more)));
    detail.querySelector("details:last-of-type").addEventListener("toggle", (e) => { if (e.target.open && !after) loadLogs(); }, { once: true });
    $("task-title").focus();
  }

  // chunkReader pages through a large result a few parts at a time.
  function chunkReader(rid) {
    const box = h("div", {});
    const btn = button("Read result", async () => {
      const c = await api("GET", "/api/results/" + rid + "/chunks?start=" + next + "&count=3");
      if (!c.ok) { toast(errMsg(c), "bad"); return; }
      for (const ch of c.data.chunks) box.append(h("h5", {}, "Part " + ch.number + " of " + c.data.info.chunk_count), h("pre", { class: "code-plain" }, pretty(ch.text)));
      if (c.data.next_chunk) { next = c.data.next_chunk; btn.textContent = "Read more"; } else btn.hidden = true;
    }, "small");
    let next = 1;
    return h("div", {}, btn, box);
  }

  await load();
  timer = setInterval(() => { if (!document.hidden) load(); }, 5000);
  return () => clearInterval(timer);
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
  return card("Search stored results", "Look for words in the results that finished tasks produced.", form, hits);
}

// ---- boot ---------------------------------------------------------------------
onUnauthorized = showAuth;
buildShell();
window.addEventListener("hashchange", route);
start();
