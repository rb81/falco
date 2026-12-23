// Falco web UI: in-app notifications. A bell in the top bar lists everything
// that has happened (a task finished, the agent replied, something failed).
// New ones appear in one small pop-up card for three seconds; several that
// arrive together are grouped in that card with back, forward and close
// controls. The bell panel lets you mark items read, delete them, and change
// which pop-ups you want. Clicking a row marks it read and follows its link.
// The server keeps the list; the pop-up choices are
// kept in this browser. Failures show as a notice inside the panel; bulk
// actions confirm with a toast.
"use strict";

const Notes = {
  items: [], unread: 0, known: null, timer: null, open: false, view: "list",
  err: "", loadError: "", sig: "", gearBtn: null, backBtn: null,
  group: [], at: 0, hide: null, hover: false,
  prefs: { popups: true, replies: true, tasks: true },

  // mount builds the bell button and its panel in the top bar, once.
  mount() {
    try { Object.assign(this.prefs, JSON.parse(localStorage.getItem("falco.notes") || "{}")); } catch (e) { /* keep the defaults */ }
    this.btn = h("button", { type: "button", class: "icon-btn bell", "aria-label": "Notifications", "aria-expanded": "false", "aria-controls": "note-panel" }, icon("bell"));
    this.badge = h("span", { class: "bell-badge", hidden: true });
    this.btn.append(this.badge);
    this.panel = h("div", { id: "note-panel", class: "note-panel", hidden: true, role: "region", "aria-label": "Notifications", tabindex: "-1" });
    this.btn.addEventListener("click", () => this.toggle(!this.open));
    // A dialog opened from the panel (for example "Delete all") is outside it,
    // so clicks and Escape inside such a dialog must not close the panel.
    document.addEventListener("keydown", (e) => { if (e.key === "Escape" && this.open && !document.querySelector("dialog[open]")) { this.toggle(false); this.btn.focus(); } });
    // The click path is fixed when the click starts. Testing e.target instead
    // would wrongly close the panel after a button inside it redrew the panel
    // or closed a dialog (that button is no longer in the page by then).
    document.addEventListener("click", (e) => {
      if (!this.open) return;
      const path = e.composedPath();
      if (!path.includes($("note-wrap")) && !path.some((el) => el.tagName === "DIALOG")) this.toggle(false);
    });
    $("note-wrap").replaceChildren(this.btn, this.panel);
  },

  // savePrefs remembers the pop-up choices in this browser. It throws when
  // the browser refuses to store them.
  savePrefs() { localStorage.setItem("falco.notes", JSON.stringify(this.prefs)); },

  // toggle opens or closes the panel (always starting on a fresh list).
  toggle(on) {
    this.open = on;
    this.view = "list";
    this.err = "";
    this.sig = "";
    this.panel.hidden = !on;
    this.btn.setAttribute("aria-expanded", String(on));
    if (on) { this.closePop(); this.draw(); }
  },

  // show switches the panel between the list and the settings, and puts the
  // keyboard focus on the button that leads back, since the one pressed is gone.
  show(view) {
    this.view = view;
    this.err = "";
    this.sig = "";
    this.draw();
    (view === "settings" ? this.backBtn : this.gearBtn).focus();
  },

  // refresh loads the list. Items not seen on an earlier load pop up; the
  // first load only sets the baseline, so old ones stay quiet. A failed load
  // is not swallowed: the panel shows an inline notice with Retry and the
  // last good list stays visible.
  async refresh() {
    const r = await api("GET", "/api/notifications");
    if (!r.ok) {
      this.loadError = errMsg(r);
      if (this.open) this.draw();
      return;
    }
    this.loadError = "";
    const list = r.data.notifications || [];
    const fresh = this.known ? list.filter((n) => !this.known.has(n.id) && !n.read && this.wanted(n)) : [];
    this.known = new Set(list.map((n) => n.id));
    this.items = list;
    this.unread = r.data.unread || 0;
    this.badge.hidden = this.unread === 0;
    this.badge.textContent = this.unread > 99 ? "99+" : String(this.unread);
    this.btn.setAttribute("aria-label", this.unread ? "Notifications, " + this.unread + " unread" : "Notifications");
    if (fresh.length && !this.open) this.pop(fresh.reverse()); // oldest first, so the newest is shown
    if (this.open) this.draw(); // draw skips the work when the list is unchanged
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

  // drawPop renders the card for the current group. A problem is marked with an
  // alert icon and the word "Problem" (hidden, for screen readers), not only
  // with the red edge. Previous and Next disable at the ends of the group.
  drawPop() {
    const n = this.group[this.at];
    if (!n) { this.closePop(); return; }
    const many = this.group.length > 1;
    const bad = n.kind === "task_failed" || n.kind === "reply_problem";
    const prev = iconButton("back", "Previous notification", () => this.step(-1), "mini");
    prev.disabled = this.at === 0;
    const next = iconButton("next", "Next notification", () => this.step(1), "mini");
    next.disabled = this.at === this.group.length - 1;
    const controls = h("span", { class: "pop-controls" },
      many ? [
        prev,
        h("span", { class: "pop-count", "aria-label": (this.at + 1) + " of " + this.group.length }, (this.at + 1) + "/" + this.group.length),
        next,
      ] : null,
      iconButton("x", many ? "Dismiss all" : "Dismiss", () => this.closePop(), "mini"));
    const text = [h("strong", {}, bad ? h("span", { class: "sr-only" }, "Problem: ") : null, n.title), n.body ? h("span", { class: "pop-body" }, n.body) : null];
    const card = h("div", { class: "pop" + (many ? " stacked" : "") + (bad ? " bad" : "") },
      bad ? icon("alert") : null,
      n.link ? h("a", { class: "pop-text", href: n.link, onclick: () => this.closePop() }, text) : h("div", { class: "pop-text" }, text),
      controls);
    card.addEventListener("mouseenter", () => { this.hover = true; clearTimeout(this.hide); });
    card.addEventListener("mouseleave", () => { this.hover = false; this.arm(); });
    card.addEventListener("focusin", () => { this.hover = true; clearTimeout(this.hide); });
    card.addEventListener("focusout", () => { this.hover = false; this.arm(); });
    $("note-pop").replaceChildren(card);
  },

  // ---- bell panel -------------------------------------------------------

  // act runs one change on the server, then reloads the list. A failure shows
  // as a notice in the panel; done, if given, is the toast for a success.
  async act(method, path, done) {
    const r = await api(method, path);
    this.err = r.ok ? "" : errMsg(r);
    if (r.ok && done) toast(done);
    await this.refresh();
    if (this.open) this.draw();
  },

  // clearAll deletes every notification, after asking, since that cannot be undone.
  async clearAll() {
    if (!this.items.length) return;
    if (!await confirmDialog("Delete all notifications?", "The whole list is removed for good.", "Delete all", true)) return;
    this.act("DELETE", "/api/notifications", "All notifications deleted.");
  },

  // draw renders the panel: the list, or the settings view. It skips the work
  // when nothing it shows has changed, so a refresh never replaces a button
  // while it is being pressed, and keeps focus inside the panel.
  draw() {
    const sig = this.view + "|" + this.err + "|" + this.loadError + "|" + this.items.map((n) => n.id + (n.read ? "r" : "u")).join(",");
    if (sig === this.sig) return;
    this.sig = sig;
    const had = this.panel.contains(document.activeElement);
    if (this.view === "settings") this.drawSettings(); else this.drawList();
    if (had && !this.panel.contains(document.activeElement)) this.panel.focus();
  },

  // problemNotice is the panel's inline error, or nothing.
  problemNotice() { return this.err ? h("p", { class: "notice bad", role: "alert" }, this.err) : null; },

  // loadNotice is the inline notice when the last load failed. The last good
  // list stays visible under it; Retry loads again.
  loadNotice() {
    if (!this.loadError) return null;
    const retry = button("Retry", async () => { retry.disabled = true; await this.refresh(); retry.disabled = false; }, "small");
    return h("div", { class: "notice bad", role: "alert" },
      h("div", {}, h("strong", {}, "Could not load notifications"), h("p", {}, this.loadError)),
      h("div", { class: "row" }, retry));
  },

  // drawList shows the notifications, unread first.
  drawList() {
    this.gearBtn = iconButton("gear", "Notification settings", () => this.show("settings"), "mini");
    const head = h("div", { class: "note-head" }, h("h2", {}, "Notifications"),
      h("span", { class: "note-tools" },
        iconButton("checks", "Mark all as read", () => this.act("POST", "/api/notifications/read-all", "All notifications marked as read."), "mini"),
        iconButton("trash", "Delete all", () => this.clearAll(), "mini"),
        this.gearBtn));
    const fresh = this.items.filter((n) => !n.read), older = this.items.filter((n) => n.read);
    const section = (label, list) => (list.length ? [h("h3", { class: "note-label" }, label), h("ul", { class: "note-list" }, list.map((n) => this.row(n)))] : []);
    // With no list loaded yet a failed load shows its notice alone, not a
    // contradicting empty state.
    const body = this.items.length ? [section("New", fresh), section("Earlier", older)]
      : (this.loadError ? [] : emptyState("bell", "Nothing yet", "Finished tasks and new replies will show up here."));
    fill(this.panel, head, this.problemNotice(), this.loadNotice(), body);
  },

  // setPref saves one pop-up choice. If the browser refuses to store it the
  // switch goes back and the panel says why.
  setPref(key, value) {
    const old = this.prefs[key];
    this.prefs[key] = value;
    try { this.savePrefs(); } catch (e) {
      this.prefs[key] = old;
      this.err = "This browser would not save the choice. Check that it allows Falco to store settings.";
      this.sig = "";
      this.draw();
      return false;
    }
    this.err = "";
    return true;
  },

  // drawSettings shows which pop-ups to display: one setting row per choice,
  // the switch on the right.
  drawSettings() {
    const pref = (key, label, hint) => settingRow(label, hint, switchEl(label, this.prefs[key], (v) => this.setPref(key, v), ["Off", "On"]).el);
    this.backBtn = iconButton("back", "Back to notifications", () => this.show("list"), "mini");
    fill(this.panel,
      h("div", { class: "note-head" }, h("div", { class: "row" }, this.backBtn, h("h2", {}, "Notification settings"))),
      this.problemNotice(),
      this.loadNotice(),
      h("div", { class: "note-prefs" },
        pref("popups", "Show pop-ups", "A small card in the corner when something new arrives."),
        pref("replies", "Agent replies", "Pop up when your agent answers a chat you are not looking at."),
        pref("tasks", "Task updates", "Pop up when a background task finishes or fails."),
        h("p", { class: "hint" }, "Pop-ups last three seconds. Everything still lands in the list. These choices are saved in this browser.")));
  },

  // row renders one notification: text on the left, small actions on the right.
  // The whole row is clickable: a click marks the notification read and, when
  // it has a link, follows it and closes the panel; the row's own links and
  // buttons keep their behaviour. An unread row carries a hidden "Unread" word
  // and a problem a "Problem" pill, so neither relies on colour alone.
  row(n) {
    const read = () => { if (!n.read) this.act("POST", "/api/notifications/" + n.id + "/read"); };
    const bad = n.kind === "task_failed" || n.kind === "reply_problem";
    const text = [h("strong", {}, n.read ? null : h("span", { class: "sr-only" }, "Unread: "), n.title), n.body ? h("span", { class: "note-body" }, n.body) : null,
      h("span", { class: "note-time" }, bad ? [pill("Problem", "bad"), " "] : null, relTime(n.created_at))];
    const main = n.link
      ? h("a", { class: "note-main", href: n.link }, text)
      : h("div", { class: "note-main" }, text);
    // forwarded keeps the click sent on to the link from being handled twice.
    let forwarded = false;
    return h("li", { class: "note-item" + (n.read ? "" : " unread") + (bad ? " bad" : ""), onclick: (e) => {
      if (forwarded || e.target.closest("button")) return; // the row's buttons act on their own
      read();
      if (!n.link) return;
      this.toggle(false);
      if (e.target.closest("a")) return; // the link itself navigates
      forwarded = true;
      main.click(); // a click anywhere else on the row follows the link too
      forwarded = false;
    } },
      h("span", { class: "note-dot", "aria-hidden": "true" }),
      main,
      h("span", { class: "note-acts" },
        n.read ? null : iconButton("check", "Mark as read", read, "mini"),
        iconButton("trash", "Delete", () => this.act("DELETE", "/api/notifications/" + n.id), "mini")));
  },

  // start begins polling; stop ends it (on sign-out).
  start() { this.refresh(); if (!this.timer) this.timer = setInterval(() => { if (!document.hidden) this.refresh(); }, 4000); },
  stop() { clearInterval(this.timer); this.timer = null; this.known = null; this.items = []; this.loadError = ""; this.closePop(); if (this.panel) this.toggle(false); },
};
