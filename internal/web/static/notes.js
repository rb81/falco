// Falco web UI: in-app notifications. A bell in the top bar lists everything
// that has happened (a task finished, the agent replied, something failed).
// A new notification pops up for three seconds, then hides. In the bell panel
// each one can be marked read or deleted, or all at once. The server keeps the
// list, so it survives a reload.
"use strict";

const Notes = {
  items: [], unread: 0, known: null, timer: null, open: false,

  // mount builds the bell button and its panel in the top bar, once.
  mount() {
    this.btn = h("button", { type: "button", class: "icon-btn bell", "aria-label": "Notifications", "aria-expanded": "false", "aria-controls": "note-panel" }, icon("bell"));
    this.badge = h("span", { class: "bell-badge", hidden: true });
    this.panel = h("div", { id: "note-panel", class: "note-panel", hidden: true, role: "region", "aria-label": "Notifications" });
    this.btn.append(this.badge);
    this.btn.addEventListener("click", () => this.toggle(!this.open));
    document.addEventListener("keydown", (e) => { if (e.key === "Escape" && this.open) { this.toggle(false); this.btn.focus(); } });
    document.addEventListener("click", (e) => { if (this.open && !$("note-wrap").contains(e.target)) this.toggle(false); });
    $("note-wrap").replaceChildren(this.btn, this.panel);
  },

  // toggle opens or closes the panel.
  toggle(on) {
    this.open = on;
    this.panel.hidden = !on;
    this.btn.setAttribute("aria-expanded", String(on));
    if (on) this.draw();
  },

  // refresh loads the list. New items (ones not seen on an earlier load) pop
  // up briefly; the first load only sets the baseline so old ones stay quiet.
  async refresh() {
    const r = await api("GET", "/api/notifications");
    if (!r.ok) return;
    const list = r.data.notifications || [];
    const ids = new Set(list.map((n) => n.id));
    if (this.known) for (const n of list) if (!this.known.has(n.id) && !n.read && !this.viewing(n)) this.pop(n);
    this.known = ids;
    this.items = list;
    this.unread = r.data.unread || 0;
    this.badge.hidden = this.unread === 0;
    this.badge.textContent = this.unread > 99 ? "99+" : String(this.unread);
    this.btn.setAttribute("aria-label", this.unread ? "Notifications, " + this.unread + " unread" : "Notifications");
    if (this.open) this.draw();
  },

  // viewing is true for a reply to the chat that is open on screen; the user
  // is already reading it, so it should not pop up.
  viewing(n) { return (n.kind === "reply" || n.kind === "reply_problem") && n.conversation_id && n.conversation_id === Convs.current && !document.hidden; },

  // pop shows one notification for three seconds. Clicking it opens its page.
  pop(n) {
    const link = n.link ? h("a", { href: n.link }, "Open") : null;
    const t = h("div", { class: "toast note-toast note-" + n.kind }, h("strong", {}, n.title), n.body ? h("span", {}, n.body) : null, link);
    $("toasts").append(t);
    setTimeout(() => t.remove(), 3000);
  },

  // act runs one change on the server, then reloads the list.
  async act(method, path) {
    const r = await api(method, path);
    if (!r.ok) toast(errMsg(r), "bad");
    await this.refresh();
  },

  // draw renders the panel contents.
  draw() {
    const head = h("div", { class: "note-head" }, h("strong", {}, "Notifications"),
      h("span", { class: "row" },
        button("Mark all read", () => this.act("POST", "/api/notifications/read-all"), "small ghost"),
        button("Delete all", () => this.act("DELETE", "/api/notifications"), "small ghost danger")));
    const body = this.items.length
      ? h("ul", { class: "note-list" }, this.items.map((n) => this.row(n)))
      : h("p", { class: "hint note-empty" }, "Nothing yet. You will hear about finished tasks and new replies here.");
    fill(this.panel, head, body);
  },

  // row renders one notification with its actions.
  row(n) {
    const go = () => { this.act("POST", "/api/notifications/" + n.id + "/read"); this.toggle(false); };
    const main = n.link
      ? h("a", { class: "note-main", href: n.link, onclick: go }, h("strong", {}, n.title), n.body ? h("span", { class: "hint" }, n.body) : null)
      : h("div", { class: "note-main" }, h("strong", {}, n.title), n.body ? h("span", { class: "hint" }, n.body) : null);
    return h("li", { class: "note-item" + (n.read ? "" : " unread") },
      h("span", { class: "note-dot", "aria-hidden": "true" }),
      main,
      h("span", { class: "note-meta hint" }, relTime(n.created_at)),
      n.read ? null : button("Mark read", () => this.act("POST", "/api/notifications/" + n.id + "/read"), "small ghost"),
      button("Delete", () => this.act("DELETE", "/api/notifications/" + n.id), "small ghost danger"));
  },

  // start begins polling; stop ends it (on sign-out).
  start() { this.refresh(); if (!this.timer) this.timer = setInterval(() => { if (!document.hidden) this.refresh(); }, 4000); },
  stop() { clearInterval(this.timer); this.timer = null; this.known = null; this.items = []; if (this.panel) this.toggle(false); },
};
