// Falco web UI: the entry script. It handles first-time setup and login, the
// navigation rail, hash-based routing between Chat, Tasks and Settings, and
// the Tasks screen (background work the agent has started).
"use strict";

let leaveView = null; // cleanup for the screen currently shown

const NAV = [
  { id: "chat", label: "Chat", icon: "chat" },
  { id: "tasks", label: "Tasks", icon: "tasks" },
  { id: "settings", label: "Settings", icon: "sliders" },
];

// showAuth shows the setup or login form depending on the server state.
async function showAuth() {
  if (leaveView) { leaveView(); leaveView = null; }
  csrf = "";
  $("app").hidden = true;
  const box = $("auth");
  box.hidden = false;
  const st = await api("GET", "/api/auth/state");
  if (!st.ok) { box.replaceChildren(h("div", { class: "auth-card" }, h("h1", {}, "Falco"), h("p", { class: "notice bad", role: "alert" }, errMsg(st)))); return; }
  const setup = !!st.data.setup_required;
  const pw = input("password", "", { autocomplete: setup ? "new-password" : "current-password", required: true, minlength: setup ? 15 : 1 });
  const pw2 = input("password", "", { autocomplete: "new-password", required: true });
  const out = h("div", { "aria-live": "polite" });
  const go = h("button", { type: "submit", class: "btn primary wide-btn" }, setup ? "Create account" : "Log in");
  const form = h("form", { class: "stack" },
    field(setup ? "Choose a password" : "Password", pw, setup ? "At least 15 characters. A few words in a row work well. There is no email recovery." : null),
    setup ? field("Repeat the password", pw2) : null, out, go);
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (setup && pw.value !== pw2.value) { out.replaceChildren(h("p", { class: "notice bad" }, "The passwords do not match.")); pw2.focus(); return; }
    const r = await busy(go, "Please wait…", async () => {
      if (setup) { const s = await api("POST", "/api/auth/setup", { password: pw.value }); if (!s.ok) return s; }
      return api("POST", "/api/auth/login", { password: pw.value });
    });
    pw.value = ""; pw2.value = "";
    if (!r.ok) { out.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    start();
  });
  box.replaceChildren(h("div", { class: "auth-card" }, h("div", { class: "brand big" }, h("span", { class: "brand-mark", "aria-hidden": "true" }), h("span", { class: "brand-name" }, "Falco")),
    h("h1", {}, setup ? "Welcome" : "Welcome back"), h("p", { class: "lede" }, setup ? "Create the password that protects this installation." : "Log in to continue."), form));
  pw.focus();
}

// start loads the session token and opens the screen named in the address.
async function start() {
  const s = await api("GET", "/api/auth/session");
  if (!s.ok) { showAuth(); return; }
  csrf = s.data.csrf_token;
  $("auth").hidden = true;
  $("app").hidden = false;
  const inst = await api("GET", "/api/instructions");
  if (inst.ok && inst.data.agent_name) agentName = inst.data.agent_name;
  route();
}

// route shows the screen for the current #/path and highlights the nav item.
async function route() {
  if ($("app").hidden) return;
  const parts = (location.hash.replace(/^#\/?/, "") || "chat").split("/");
  const id = NAV.some((n) => n.id === parts[0]) ? parts[0] : "chat";
  if (leaveView) { leaveView(); leaveView = null; }
  for (const a of $("rail-links").querySelectorAll("a")) {
    const on = a.dataset.id === id;
    a.classList.toggle("current", on);
    if (on) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  }
  const main = $("main");
  main.className = "main view-" + id;
  document.title = NAV.find((n) => n.id === id).label + " · Falco";
  const token = {};
  route.token = token;
  let cleanup;
  if (id === "chat") cleanup = await chatView(main);
  else if (id === "tasks") cleanup = await tasksView(main);
  else cleanup = await settingsView(main, parts[1]);
  if (route.token !== token) { if (cleanup) cleanup(); return; } // a newer navigation won
  leaveView = cleanup;
}

// buildRail fills the navigation rail once.
function buildRail() {
  $("rail-links").replaceChildren(...NAV.map((n) => h("li", {}, h("a", { href: "#/" + n.id, "data-id": n.id, class: "rail-link" }, icon(n.icon), h("span", {}, n.label)))));
  const out = $("logout");
  out.replaceChildren(icon("out"), h("span", {}, "Log out"));
  out.addEventListener("click", async () => { await api("POST", "/api/auth/logout"); showAuth(); });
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
  root.replaceChildren(h("div", { class: "page" }, h("h1", { class: "page-title" }, "Tasks"),
    h("p", { class: "lede" }, "Longer jobs the agent runs in the background appear here."),
    h("div", { class: "tasks" }, list, detail), results));

  // load refreshes the task list.
  async function load() {
    const r = await api("GET", "/api/workers");
    if (!r.ok) { list.replaceChildren(h("p", { class: "notice bad" }, errMsg(r))); return; }
    if (!r.data.workers.length) { list.replaceChildren(h("div", { class: "empty small" }, h("h2", {}, "No tasks yet"), h("p", {}, "Ask in the chat for something big, such as research, and it will show up here."))); return; }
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
    const gform = h("form", { class: "stack" }, guide, h("p", { class: "hint" }, "The task reads this at its next step."), h("div", { class: "row end" }, send));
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
      for (const e of l.data.entries) logs.append(h("li", { class: "log-row" }, h("div", { class: "who" }, e.kind + (e.name ? " · " + e.name : "")), h("pre", {}, e.detail + (e.truncated ? " […]" : ""))));
      after = l.data.next_after || after;
      more.hidden = !l.data.more;
    }
    const res = h("div", {});
    if (w.result) {
      const info = w.result.info;
      res.append(h("h4", {}, "Result"), h("p", { class: "hint" }, info.chunk_count + " part(s), " + info.bytes + " bytes" + (info.incomplete ? ", incomplete" : "") + (info.truncated ? ", cut short" : "") + "."));
      if (w.result.inline !== undefined) res.append(h("pre", { class: "code-plain" }, w.result.inline)); else res.append(chunkReader(info.id));
    }
    detail.replaceChildren(h("section", { class: "card", "aria-labelledby": "task-title" },
      h("h3", { id: "task-title", tabindex: "-1" }, w.goal),
      h("div", { class: "row" }, statusLight(TASK_LIGHT[w.status] || "off", w.status + (w.reason ? " (" + w.reason + ")" : "")), h("span", { class: "hint" }, (w.model || "default model") + " · up to " + w.max_tool_calls + " tool calls, " + w.max_seconds + " s")),
      w.summary ? h("p", {}, w.summary) : null,
      active ? h("div", { class: "row" }, stop) : null, active ? gform : null, res,
      h("details", { class: "fold" }, h("summary", {}, "Steps"), h("ul", { class: "steps" }, w.events.map((e) => h("li", {}, new Date(e.at).toLocaleTimeString() + " · " + e.status + (e.detail ? " · " + e.detail : ""))))),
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
      for (const ch of c.data.chunks) box.append(h("h5", {}, "Part " + ch.number + " of " + c.data.info.chunk_count), h("pre", { class: "code-plain" }, ch.text));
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
  return card("Search stored results", "Find text in what finished tasks produced.", form, hits);
}

// ---- boot ---------------------------------------------------------------------
onUnauthorized = showAuth;
buildRail();
window.addEventListener("hashchange", route);
start();
