// Falco web UI: in-app notifications. A bell in the top bar lists everything
// that has happened (a task finished, the agent replied, something failed).
// New ones appear in one small pop-up card for three seconds; several that
// arrive together are grouped in that card with back, forward and close
// controls. The bell panel lets you mark items read, delete them, and change
// which pop-ups you want. The server keeps the list; the pop-up choices are
// kept in this browser.
"use strict";

const Notes = {
  items: [], unread: 0, known: null, timer: null, open: false, view: "list",
  group: [], at: 0, hide: null, hover: false,
  prefs: { popups: true, replies: true, tasks: true },

  // mount builds the bell button and its panel in the top bar, once.
  mount() {
    try { Object.assign(this.prefs, JSON.parse(localStorage.getItem("falco.notes") || "{}")); } catch (e) { /* keep the defaults */ }
    this.btn = h("button", { type: "button", class: "icon-btn bell", "aria-label": "Notifications", "aria-expanded": "false", "aria-controls": "note-panel" }, icon("bell"));
    this.badge = h("span", { class: "bell-badge", hidden: true });
    this.btn.append(this.badge);
    this.panel = h("div", { id: "note-panel", class: "note-panel", hidden: true, role: "region", "aria-label": "Notifications" });
    this.btn.addEventListener("click", () => this.toggle(!this.open));
    document.addEventListener("keydown", (e) => { if (e.key === "Escape" && this.open) { this.toggle(false); this.btn.focus(); } });
    document.addEventListener("click", (e) => { if (this.open && !$("note-wrap").contains(e.target)) this.toggle(false); });
    $("note-wrap").replaceChildren(this.btn, this.panel);
  },

  // savePrefs remembers the pop-up choices in this browser.
  savePrefs() { localStorage.setItem("falco.notes", JSON.stringify(this.prefs)); },

  // toggle opens or closes the panel (always starting on the list).
  toggle(on) {
    this.open = on;
    this.view = "list";
    this.panel.hidden = !on;
    this.btn.setAttribute("aria-expanded", String(on));
    if (on) { this.closePop(); this.draw(); }
  },

  // refresh loads the list. Items not seen on an earlier load pop up; the
  // first load only sets the baseline, so old ones stay quiet.
  async refresh() {
    const r = await api("GET", "/api/notifications");
    if (!r.ok) return;
    const list = r.data.notifications || [];
    const fresh = this.known ? list.filter((n) => !this.known.has(n.id) && !n.read && this.wanted(n)) : [];
    this.known = new Set(list.map((n) => n.id));
    this.items = list;
    this.unread = r.data.unread || 0;
    this.badge.hidden = this.unread === 0;
    this.badge.textContent = this.unread > 99 ? "99+" : String(this.unread);
    this.btn.setAttribute("aria-label", this.unread ? "Notifications, " + this.unread + " unread" : "Notifications");
    if (fresh.length && !this.open) this.pop(fresh.reverse()); // oldest first, so the newest is shown
    if (this.open) this.draw();
  },

  // wanted is false for pop-ups the user switched off, and for a reply to the
  // chat on screen (the user is already reading it).
  wanted(n) {
    const reply = n.kind === "reply" || n.kind === "reply_problem";
    if (!this.prefs.popups || (reply && !this.prefs.replies) || (!reply && !this.prefs.tasks)) return false;
    return !(reply && n.conversation_id && n.conversation_id === Convs.current && !document.hidden);
  },

  // ---- pop-up card ------------------------------------------------------

  // pop adds notifications to the pop-up group and shows the newest.
  pop(list) {
    this.group.push(...list);
    this.at = this.group.length - 1;
    this.drawPop();
    this.arm();
  },

  // arm (re)starts the three-second hide timer; hovering or focusing the card holds it.
  arm() {
    clearTimeout(this.hide);
    if (!this.hover) this.hide = setTimeout(() => this.closePop(), 3000);
  },

  // closePop hides the card and forgets the group.
  closePop() {
    clearTimeout(this.hide);
    this.group = [];
    this.hover = false;
    $("note-pop").replaceChildren();
  },

  // step moves back or forward inside the group.
  step(by) {
    this.at = Math.min(this.group.length - 1, Math.max(0, this.at + by));
    this.drawPop();
    this.arm();
  },

  // drawPop renders the card for the current group.
  drawPop() {
    const n = this.group[this.at];
    if (!n) { this.closePop(); return; }
    const many = this.group.length > 1;
    const bad = n.kind === "task_failed" || n.kind === "reply_problem";
    const controls = h("span", { class: "pop-controls" },
      many ? [
        iconButton("back", "Previous notification", () => this.step(-1), "mini"),
        h("span", { class: "pop-count", "aria-label": (this.at + 1) + " of " + this.group.length }, (this.at + 1) + "/" + this.group.length),
        iconButton("next", "Next notification", () => this.step(1), "mini"),
      ] : null,
      iconButton("x", many ? "Dismiss all" : "Dismiss", () => this.closePop(), "mini"));
    const text = [h("strong", {}, n.title), n.body ? h("span", { class: "pop-body" }, n.body) : null];
    const card = h("div", { class: "pop" + (many ? " stacked" : "") + (bad ? " bad" : ""), role: "status" },
      h("span", { class: "pop-dot", "aria-hidden": "true" }),
      n.link ? h("a", { class: "pop-text", href: n.link, onclick: () => this.closePop() }, text) : h("div", { class: "pop-text" }, text),
      controls);
    card.addEventListener("mouseenter", () => { this.hover = true; clearTimeout(this.hide); });
    card.addEventListener("mouseleave", () => { this.hover = false; this.arm(); });
    card.addEventListener("focusin", () => { this.hover = true; clearTimeout(this.hide); });
    card.addEventListener("focusout", () => { this.hover = false; this.arm(); });
    $("note-pop").replaceChildren(card);
  },

  // ---- bell panel -------------------------------------------------------

  // act runs one change on the server, then reloads the list.
  async act(method, path) {
    const r = await api(method, path);
    if (!r.ok) toast(errMsg(r), "bad");
    await this.refresh();
  },

  // draw renders the panel: the list, or the settings view.
  draw() {
    if (this.view === "settings") { this.drawSettings(); return; }
    const head = h("div", { class: "note-head" }, h("strong", {}, "Notifications"),
      h("span", { class: "note-tools" },
        iconButton("checks", "Mark all as read", () => this.act("POST", "/api/notifications/read-all"), "mini"),
        iconButton("trash", "Delete all", () => this.act("DELETE", "/api/notifications"), "mini"),
        iconButton("gear", "Notification settings", () => { this.view = "settings"; this.draw(); }, "mini")));
    const fresh = this.items.filter((n) => !n.read), older = this.items.filter((n) => n.read);
    const section = (label, list) => (list.length ? [h("h3", { class: "note-label" }, label), h("ul", { class: "note-list" }, list.map((n) => this.row(n)))] : []);
    const body = this.items.length ? [section("New", fresh), section("Earlier", older)]
      : h("p", { class: "hint note-empty" }, "Nothing yet. Finished tasks and new replies will show up here.");
    fill(this.panel, head, body);
  },

  // drawSettings shows which pop-ups to display.
  drawSettings() {
    const pref = (key, label) => switchEl(label, this.prefs[key], (v) => { this.prefs[key] = v; this.savePrefs(); }).el;
    fill(this.panel,
      h("div", { class: "note-head" }, iconButton("back", "Back to notifications", () => { this.view = "list"; this.draw(); }, "mini"), h("strong", {}, "Notification settings")),
      h("div", { class: "note-prefs" },
        pref("popups", "Show pop-ups"),
        pref("replies", "Agent replies"),
        pref("tasks", "Task updates"),
        h("p", { class: "hint" }, "Pop-ups last three seconds. Everything still lands in this list. These choices are saved in this browser.")));
  },

  // row renders one notification: text on the left, small actions on the right.
  row(n) {
    const read = () => this.act("POST", "/api/notifications/" + n.id + "/read");
    const text = [h("strong", {}, n.title), n.body ? h("span", { class: "note-body" }, n.body) : null, h("span", { class: "note-time" }, relTime(n.created_at))];
    const main = n.link
      ? h("a", { class: "note-main", href: n.link, onclick: () => { read(); this.toggle(false); } }, text)
      : h("div", { class: "note-main" }, text);
    const bad = n.kind === "task_failed" || n.kind === "reply_problem";
    return h("li", { class: "note-item" + (n.read ? "" : " unread") + (bad ? " bad" : "") },
      h("span", { class: "note-dot", "aria-hidden": "true" }),
      main,
      h("span", { class: "note-acts" },
        n.read ? null : iconButton("check", "Mark as read", read, "mini"),
        iconButton("trash", "Delete", () => this.act("DELETE", "/api/notifications/" + n.id), "mini")));
  },

  // start begins polling; stop ends it (on sign-out).
  start() { this.refresh(); if (!this.timer) this.timer = setInterval(() => { if (!document.hidden) this.refresh(); }, 4000); },
  stop() { clearInterval(this.timer); this.timer = null; this.known = null; this.items = []; this.closePop(); if (this.panel) this.toggle(false); },
};
