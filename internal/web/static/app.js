// Falco web UI: the entry script. It handles first-time setup and login, the
// shell (sidebar, top bar), hash-based routing between Chat, Tasks, the core
// pages (Review, Contacts, Library, Memory, Timers) and Settings, the background-activity pill
// and the approval pop-up. The notification bell is in notes.js, the chat in
// chat.js and the Tasks screen in tasks.js. Layout and feedback rules are in
// docs/design-language.md.
"use strict";

let leaveView = null; // cleanup for the screen currently shown

// NAV_GROUPS is the sidebar rail: destinations grouped under collapsible
// headers so the list stops growing endlessly. Log out is the last row of
// System, built in buildShell. The order inside a group is the order shown.
const NAV_GROUPS = [
  { id: "work", label: "Work", items: [
    { id: "tasks", label: "Tasks", icon: "tasks" },
    { id: "review", label: "Review", icon: "review" },
    { id: "timers", label: "Timers", icon: "timers" },
    { id: "todos", label: "To-dos", icon: "checks" },
  ] },
  { id: "knowledge", label: "Knowledge", items: [
    { id: "library", label: "Library", icon: "library" },
    { id: "files", label: "Files", icon: "folder" },
    { id: "memory", label: "Memory", icon: "archive" },
    { id: "contacts", label: "Contacts", icon: "contacts" },
  ] },
  { id: "system", label: "System", items: [
    { id: "settings", label: "Settings", icon: "sliders" },
  ] },
];

// railCollapsed remembers which rail groups the user collapsed; the choice is
// kept in localStorage so it survives reloads, and every group starts expanded.
const railCollapsed = new Set(JSON.parse(localStorage.getItem("falco.rail.collapsed") || "[]"));

// setRailGroup expands or collapses one rail group: the header's aria-expanded
// and chevron follow and the list hides with the hidden attribute, so collapsed
// links leave the tab order.
function setRailGroup(head, list, open) {
  head.setAttribute("aria-expanded", String(open));
  head.classList.toggle("collapsed", !open);
  list.hidden = !open;
  const id = head.dataset.group;
  if (open) railCollapsed.delete(id); else railCollapsed.add(id);
  try { localStorage.setItem("falco.rail.collapsed", JSON.stringify([...railCollapsed])); } catch (e) { /* private mode: the session keeps the choice */ }
}

// setTop fills the top bar: a title, optional action buttons and an optional status.
function setTop(title, actions, state) {
  $("view-title").textContent = title;
  fill($("top-actions"), actions || []);
  fill($("top-state"), state || null);
  if (title) document.title = title + " · Falco";
}

// ---- sidebar ---------------------------------------------------------------

// narrow is true below 860 px, where the sidebar is a drawer over the page.
const narrow = () => window.matchMedia && window.matchMedia("(max-width: 859px)").matches;

// setSide opens or closes the sidebar and keeps the toggle button's label
// honest. On wide screens the choice is remembered; the narrow drawer is not.
function setSide(open) {
  const app = $("app");
  if (narrow()) { app.classList.toggle("side-open", open); app.classList.remove("collapsed"); }
  else {
    app.classList.toggle("collapsed", !open); app.classList.remove("side-open");
    try { localStorage.setItem("falco.side", open ? "open" : "closed"); } catch (e) { /* storage is off: the choice just is not remembered */ }
  }
  const t = $("side-toggle");
  t.setAttribute("aria-expanded", String(open));
  t.setAttribute("aria-label", open ? "Hide sidebar" : "Show sidebar");
}

// sideWanted says whether the sidebar should start open: always closed as a
// drawer, otherwise as the user last left it.
function sideWanted() {
  if (narrow()) return false;
  try { return localStorage.getItem("falco.side") !== "closed"; } catch (e) { return true; }
}
const sideOpen = () => (narrow() ? $("app").classList.contains("side-open") : !$("app").classList.contains("collapsed"));

// ---- sign in -----------------------------------------------------------------

// authBrand is the Falco mark and name shown at the top of the sign-in card.
function authBrand() {
  return h("div", { class: "brand big" }, h("span", { class: "brand-mark", "aria-hidden": "true" }), h("span", { class: "brand-name" }, "Falco"));
}

// showAuth shows the setup or login form depending on the server state. The
// form is the card itself, so the card's own gap spaces every field and the
// single full-width button ends it. Errors appear as an inline notice just
// above that button.
async function showAuth() {
  if (leaveView) { leaveView(); leaveView = null; }
  Convs.stop();
  Activity.stop();
  Notes.stop();
  csrf = "";
  $("app").hidden = true;
  $("skip").hidden = true;
  const box = $("auth");
  box.hidden = false;
  const st = await api("GET", "/api/auth/state");
  if (!st.ok) {
    box.replaceChildren(h("div", { class: "auth-card" }, authBrand(),
      h("p", { class: "notice bad", role: "alert" }, errMsg(st)),
      button("Try again", () => showAuth(), "primary wide-btn")));
    return;
  }
  const setup = !!st.data.setup_required;
  const pw = input("password", "", { autocomplete: setup ? "new-password" : "current-password", required: true, minlength: setup ? 15 : 1 });
  const pw2 = input("password", "", { autocomplete: "new-password", required: true });
  const go = h("button", { type: "submit", class: "btn primary wide-btn" }, setup ? "Create password and start" : "Log in");
  const form = h("form", { class: "auth-card" }, authBrand(),
    h("h1", {}, setup ? "Set up Falco" : "Welcome back"),
    h("p", { class: "lede" }, setup ? "Choose the password that protects this installation. It stays on this computer." : "Log in to continue."),
    field(setup ? "Choose a password" : "Password", pw, setup ? "At least 15 characters. Several words in a row work well. There is no email recovery, so keep it somewhere safe." : undefined),
    setup ? field("Repeat the password", pw2) : null, go);
  let problem = null;
  // showProblem puts one error notice above the button, replacing any earlier one.
  const showProblem = (text) => {
    if (problem) problem.remove();
    problem = h("p", { class: "notice bad", role: "alert" }, text);
    form.insertBefore(problem, go);
  };
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (problem) { problem.remove(); problem = null; }
    if (setup && pw.value !== pw2.value) { showProblem("The two passwords are different. Type them again."); pw2.focus(); return; }
    const r = await busy(go, "Please wait…", async () => {
      if (setup) { const s = await api("POST", "/api/auth/setup", { password: pw.value }); if (!s.ok) return s; }
      return api("POST", "/api/auth/login", { password: pw.value });
    });
    pw.value = ""; pw2.value = "";
    if (!r.ok) { showProblem(errMsg(r)); pw.focus(); return; }
    start();
  });
  box.replaceChildren(form);
  pw.focus();
}

// start loads the session token and opens the screen named in the address.
async function start() {
  const s = await api("GET", "/api/auth/session");
  if (!s.ok) { showAuth(); return; }
  csrf = s.data.csrf_token;
  $("auth").hidden = true;
  $("app").hidden = false;
  $("skip").hidden = false;
  setSide(sideWanted());
  const inst = await api("GET", "/api/instructions");
  if (inst.ok && inst.data.agent_name) agentName = inst.data.agent_name;
  await Convs.load();
  Convs.start();
  Activity.start();
  Notes.start();
  route();
}

// route shows the screen for the current #/path and highlights the nav item.
// lastAppHash remembers the last non-settings address, so the Settings
// workspace's back link returns to where the user came from.
let lastAppHash = "#/chat";
async function route() {
  if ($("app").hidden) return;
  if (location.hash.replace(/^#\/?/, "").split("/")[0] === "chat" && location.hash.split("/")[2]) Workspaces.takeNext();
  // Each address part is URL-decoded: record ids may contain characters that
  // encodeURIComponent escapes (a skill id such as "help/style-pdf"), and the
  // detail pages compare the decoded id with the stored one.
  const parts = (location.hash.replace(/^#\/?/, "") || "chat").split("/").map((p) => {
    try { return decodeURIComponent(p); } catch (e) { return p; }
  });
  const id = ["tasks", "settings", "review", "contacts", "library", "files", "memory", "timers", "todos"].includes(parts[0]) ? parts[0] : "chat";
  if (id !== "settings") lastAppHash = location.hash || "#/chat";
  // Settings opens full-screen: the chat sidebar hides while it is open,
  // without changing the user's saved sidebar state.
  $("app").classList.toggle("settings-mode", id === "settings");
  Activity.refresh();
  if (leaveView) { leaveView(); leaveView = null; }
  for (const a of $("rail-links").querySelectorAll("a")) {
    const on = a.dataset.id === id;
    a.classList.toggle("current", on);
    if (on) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  }
  // A route inside a collapsed group opens that group, so the current
  // destination is never hidden.
  const current = $("rail-links").querySelector("a.current");
  const currentList = current && current.closest("ul.rail-links");
  if (currentList && currentList.hidden) {
    const head = document.querySelector('.rail-group-head[data-group="' + currentList.dataset.group + '"]');
    if (head) setRailGroup(head, currentList, true);
  }
  if (narrow()) setSide(false);
  const main = $("main");
  main.className = "main view-" + id;
  main.scrollTop = 0;
  const token = {};
  route.token = token;
  let cleanup;
  try {
    if (id === "chat") cleanup = await chatView(main, parts[1] || "");
    else {
      Convs.setCurrent("");
      if (id === "tasks") { setTop("Tasks", [], null); cleanup = await tasksView(main, parts[1] || ""); }
      else if (id === "library") { setTop("Library", [], null); cleanup = await libraryView(main); }
      else if (id === "files") { setTop("Files", [], null); cleanup = await filesView(main); }
      else if (id === "memory") { setTop("Memory", [], null); cleanup = await memoryView(main, parts[1] || ""); }
      else if (id === "todos") { setTop("To-dos", [], null); cleanup = await todosView(main, parts[1] || "", parts[2] || ""); }
      else if (PAGES[id]) { setTop(PAGES[id].title, [], null); cleanup = await pageView(main, id, parts[1] || ""); }
      else {
        // The top bar keeps just "Settings"; on narrow screens it also carries
        // the back link (the rail's own back link hides there, see app.css).
        setTop("Settings", [h("a", { class: "btn ghost settings-back-top", href: lastAppHash }, icon("back"), h("span", {}, "Back"))], null);
        cleanup = await settingsView(main, parts[1], parts[2]);
      }
    }
  } catch (e) {
    console.error(e);
    // A screen that fails to build must not leave a blank page: say so, with a way out.
    if (route.token === token) main.replaceChildren(h("div", { class: "page" },
      h("p", { class: "notice bad", role: "alert" }, "This page could not be shown. Reload the page to try again.")));
    return;
  }
  if (route.token !== token) { if (cleanup) cleanup(); return; } // a newer navigation won
  leaveView = cleanup;
}

// buildShell fills the sidebar controls once.
function buildShell() {
  // The rail: one collapsible group per area, Log out last in System. The
  // wrapper keeps the id rail-links because the activity badges look links up
  // through it.
  $("rail-links").replaceChildren(...NAV_GROUPS.map((g) => {
    const listId = "rail-group-" + g.id;
    const head = h("button", { type: "button", class: "rail-group-head", "data-group": g.id,
      "aria-expanded": "true", "aria-controls": listId },
      h("span", {}, g.label), icon("down"));
    const items = g.items.map((n) => h("li", {}, h("a", { href: "#/" + n.id, "data-id": n.id, class: "rail-link" }, icon(n.icon), h("span", {}, n.label))));
    if (g.id === "system") {
      const out = h("button", { type: "button", id: "logout", class: "rail-link rail-out" });
      out.replaceChildren(icon("out"), h("span", {}, "Log out"));
      out.addEventListener("click", async () => { await api("POST", "/api/auth/logout"); showAuth(); });
      items.push(h("li", {}, out));
    }
    const list = h("ul", { id: listId, class: "rail-links", "data-group": g.id }, ...items);
    head.addEventListener("click", () => setRailGroup(head, list, head.getAttribute("aria-expanded") !== "true"));
    if (railCollapsed.has(g.id)) setRailGroup(head, list, false);
    return h("div", { class: "rail-group" }, head, list);
  }));
  const nc = $("new-chat");
  nc.replaceChildren(icon("plus"), h("span", {}, "New chat"));
  nc.addEventListener("click", () => { Workspaces.takeNext(); if (location.hash === "#/chat" || location.hash === "") route(); else location.hash = "#/chat"; });
  $("side-toggle").replaceChildren(icon("menu"));
  $("side-toggle").addEventListener("click", () => { setSide(!sideOpen()); if (narrow() && sideOpen()) setTimeout(() => $("new-chat").focus(), 50); });
  $("scrim").addEventListener("click", () => setSide(false));
  $("side").addEventListener("keydown", (e) => {
    if (!narrow() || !sideOpen()) return;
    if (e.key === "Escape") { setSide(false); $("side-toggle").focus(); return; }
    if (e.key !== "Tab") return;
    // Keep keyboard focus inside the open mobile drawer instead of letting Tab
    // escape behind the scrim.
    const focusable = [...$("side").querySelectorAll('a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])')]
      .filter((el) => !el.hidden && !el.closest("[hidden]"));
    if (!focusable.length) return;
    const first = focusable[0], last = focusable[focusable.length - 1];
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  });
  // Crossing the 860 px line switches between drawer and fixed sidebar, so reset to that mode's default.
  if (window.matchMedia) window.matchMedia("(max-width: 859px)").addEventListener("change", () => { if (!$("app").hidden) setSide(sideWanted()); });
  Convs.mount($("side-convs"));
  Notes.mount();
}

// ---- background activity ------------------------------------------------------

// navCount is the small number at the right of a sidebar link. Its unit is
// read out by screen readers; steady is for counts that wait for the user
// rather than ones that are still moving.
function navCount(n, unit, steady) {
  return h("span", { class: "nav-count" + (steady ? " steady" : "") }, String(n), h("span", { class: "sr-only" }, " " + unit));
}

// Held messages already shown in the approval dialog, so "Decide later" is
// respected until a new request arrives.
const offeredApprovals = new Set();
const offeredChanges = new Set();
const offeredDeletions = new Set();
const offeredInvites = new Set();
let askingApproval = false;

// offerApprovals opens a dialog over whatever page is showing when a message is
// waiting for approval (a send to someone not yet approved, or an edit or delete
// of a contact, a Library file deletion, or an event with new attendees, that the agent asked for). It does not stack
// on another open dialog. Undecided requests stay on the Review page and in the
// sidebar count.
async function offerApprovals() {
  if (askingApproval || document.hidden || document.querySelector("dialog[open]")) return;
  askingApproval = true;
  try {
    const [r, cr, lr, ir] = await Promise.all([api("GET", "/api/channel-messages?status=held"), api("GET", "/api/contact-changes?status=pending"), api("GET", "/api/library-deletions?status=pending"), api("GET", "/api/calendar-invites")]);
    const fresh = r.ok ? (r.data.messages || []).filter((m) => !offeredApprovals.has(m.id)) : [];
    const freshChanges = cr.ok ? (cr.data.changes || []).filter((c) => !offeredChanges.has(c.id)) : [];
    const freshDeletions = lr.ok ? (lr.data.requests || []).filter((d) => !offeredDeletions.has(d.id)) : [];
    const freshInvites = ir.ok ? (ir.data.invites || []).filter((a) => !offeredInvites.has(a.id)) : [];
    if (!(fresh.length + freshChanges.length + freshDeletions.length + freshInvites.length) || document.querySelector("dialog[open]")) return;
    fresh.forEach((m) => offeredApprovals.add(m.id));
    freshChanges.forEach((c) => offeredChanges.add(c.id));
    freshDeletions.forEach((d) => offeredDeletions.add(d.id));
    freshInvites.forEach((a) => offeredInvites.add(a.id));
    await openDialog("Approval needed", (close) => {
      const list = h("div", { class: "stack" });
      const decided = (el) => (ok) => { if (!ok) return; document.dispatchEvent(new Event("review-changed")); el.remove(); if (!list.children.length) close(true); };
      fresh.forEach((m) => { const el = heldCard(m, (ok) => decided(el)(ok)); list.append(el); });
      freshChanges.forEach((c) => { const el = contactChangeCard(c, (ok) => decided(el)(ok)); list.append(el); });
      freshDeletions.forEach((d) => { const el = libraryDeleteCard(d, (ok) => decided(el)(ok)); list.append(el); });
      freshInvites.forEach((a) => { const el = calendarInviteCard(a, (ok) => decided(el)(ok)); list.append(el); });
      return h("div", { class: "dialog-body" },
        h("p", { class: "hint" }, "Your agent is asking for your approval. Nothing is sent or changed until you approve."), list,
        dialogFoot(button("Decide later", () => close(null), "ghost")));
    }, true);
  } finally {
    askingApproval = false;
  }
}

// Activity watches for tasks that are running and shows a small pulsing pill
// in the top bar and a count on the Tasks link, on every screen. Chat reads the
// per-chat counts to show that the agent is waiting on a worker.
const Activity = {
  total: 0, byChat: {}, timer: null, listeners: new Set(),

  // refresh asks the server how many tasks are active and updates the badges.
  async refresh() {
    const r = await api("GET", "/api/status");
    if (!r.ok) return;
    const before = JSON.stringify(this.byChat);
    this.total = r.data.active_tasks || 0;
    this.byChat = r.data.active_by_chat || {};
    const pill = $("bg-pill");
    pill.hidden = this.total === 0;
    pill.replaceChildren(statusLight("busy", this.total === 1 ? "1 task working" : this.total + " tasks working"));
    const link = document.querySelector('#rail-links a[data-id="tasks"]');
    if (link) {
      link.querySelector(".nav-count")?.remove();
      if (this.total) link.append(navCount(this.total, "running", false));
    }
    const rv = r.data.review || {};
    const waiting = (rv.held || 0) + (rv.quarantined || 0);
    const rl = document.querySelector('#rail-links a[data-id="review"]');
    if (rl) {
      rl.querySelector(".nav-count")?.remove();
      if (waiting) rl.append(navCount(waiting, "waiting for review", true));
    }
    const cl = document.querySelector('#rail-links a[data-id="contacts"]');
    if (cl) {
      cl.querySelector(".nav-count")?.remove();
      if (rv.contact_changes) cl.append(navCount(rv.contact_changes, "contact changes waiting", true));
    }
    const ll = document.querySelector('#rail-links a[data-id="library"]');
    if (ll) {
      ll.querySelector(".nav-count")?.remove();
      if (rv.library_deletes) ll.append(navCount(rv.library_deletes, "file changes waiting", true));
    }
    if (rv.held || rv.contact_changes || rv.library_deletes || rv.calendar_invites) offerApprovals();
    if (before !== JSON.stringify(this.byChat)) Convs.load(); // a chat's worker icon changed
    this.listeners.forEach((f) => f());
  },

  // start begins polling; it is safe to call more than once.
  start() {
    if (this.timer) return;
    this.refresh();
    this.timer = setInterval(() => { if (!document.hidden) this.refresh(); }, 4000);
  },

  // stop ends polling (on sign-out).
  stop() { clearInterval(this.timer); this.timer = null; this.total = 0; this.byChat = {}; },
};

// ---- boot ---------------------------------------------------------------------
onUnauthorized = showAuth;
buildShell();
window.addEventListener("hashchange", route);
start();
