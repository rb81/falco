// Falco web UI: the chat list in the sidebar, the "seen" marker and the
// helpers the chat screen shares with it. Right-clicking a chat (or pressing the
// Menu key on it) opens a menu to select, move or delete it. The list also has
// a select mode, started from that menu or by a long press on a chat: every chat
// gets a checkbox (Shift-click picks a range) and every workspace heading one
// (picks that workspace's chats), with a panel to select all shown, move the
// picked chats to a workspace or delete them in one go (with a progress bar and
// a Retry for failures). Done or Escape leaves the mode.
"use strict";

const LONG_PRESS_MS = 500; // how long a touch must stay down to start select mode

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
  list: [], current: "", box: null, timer: null, sig: "", jobError: "", listError: "",
  // Select mode: mode is on while chats can be picked, picked holds the chosen
  // chat ids, anchor is the last one clicked (the start of a Shift-click range)
  // and order is the chat ids as drawn, top to bottom, in groups that are open.
  mode: false, picked: new Set(), anchor: "", order: [],

  // mount puts the list into the sidebar element and wires the gestures that
  // work on any chat link: right-click / Menu key (context menu), a long press
  // (starts select mode) and Escape (leaves it).
  mount(box) {
    this.box = box;
    Workspaces.restore();
    const chatOf = (e) => e.target.closest && e.target.closest("a.conv[data-conv]");
    let press = null;
    const cancel = () => { clearTimeout(press && press.timer); press = null; };
    box.addEventListener("pointerdown", (e) => {
      const a = chatOf(e);
      if (!a || e.pointerType === "mouse" || e.button > 0) return;
      cancel();
      press = { x: e.clientX, y: e.clientY, timer: setTimeout(() => {
        press = null;
        this.held = true;
        setTimeout(() => { this.held = false; }, 700);
        if (navigator.vibrate) navigator.vibrate(10);
        this.startSelect(a.getAttribute("data-conv"));
      }, LONG_PRESS_MS) };
    });
    box.addEventListener("pointermove", (e) => { if (press && Math.hypot(e.clientX - press.x, e.clientY - press.y) > 10) cancel(); });
    for (const t of ["pointerup", "pointercancel", "pointerleave"]) box.addEventListener(t, cancel);
    // The lift after a long press must not open the chat, and phones that also
    // send a context-menu event after the press must not open the menu.
    box.addEventListener("click", (e) => { if (this.held) { e.preventDefault(); e.stopPropagation(); } }, true);
    box.addEventListener("contextmenu", (e) => {
      if (this.held) { e.preventDefault(); return; }
      const a = chatOf(e);
      if (!a) return;
      e.preventDefault();
      this.menu(a, e.clientX || e.clientY ? { x: e.clientX, y: e.clientY } : a);
    });
    box.addEventListener("keydown", (e) => { if (e.key === "Escape" && this.mode) { e.preventDefault(); this.setMode(false); } });
  },

  // menu opens the actions for one chat. at is where to put it (a point, or the
  // chat link when it was opened from the keyboard). A Back Office chat gets
  // no move action: it cannot be moved by hand, only promoted by replying.
  menu(link, at) {
    const id = link.getAttribute("data-conv");
    const items = [
      { label: "Select chat", icon: "checks", onclick: () => this.startSelect(id) },
    ];
    if (!Workspaces.inSystem(id)) {
      items.push({ label: "Move to workspace…", icon: "folder", onclick: () => this.moveChats([id]) });
    }
    items.push({ label: "Delete chat", icon: "trash", danger: true, onclick: () => this.deleteChats([id]) });
    contextMenu(at, "Chat actions", items, link);
  },

  // load fetches the list again and redraws it.
  async load() {
    const r = await api("GET", "/api/conversations");
    if (!r.ok) return false;
    this.list = r.data.conversations || [];
    await Workspaces.load();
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
    if (this.mode) for (const id of this.picked) if (!this.list.some((c) => c.id === id)) this.picked.delete(id);
    const sig = (this.job ? this.job.pending + "/" + this.job.total : "") + (this.jobError ? "e" + this.jobError : "") + (this.listError ? "l" + this.listError : "") + (this.report ? "r" + this.report.id : "") + Workspaces.sig() + "|" + this.current + "|" + this.mode + "|" + [...this.picked].join(",") + "|" + JSON.stringify(this.list.map((c) => [c.id, c.title, c.display, c.outcome, c.workspace_id, c.updated_at]));
    if (sig === this.sig) return;
    this.sig = sig;
    const focused = document.activeElement;
    const keyOf = (el) => el.getAttribute("data-conv") || el.getAttribute("data-group") || el.getAttribute("href");
    const keep = focused && this.box.contains(focused) ? keyOf(focused) : null;
    const chats = this.recent();
    const loose = chats.filter((c) => !c.workspace_id || !Workspaces.nameOf(c.workspace_id));
    this.order = Workspaces.list.filter((w) => !Workspaces.shut.has(w.id)).flatMap((w) => chats.filter((c) => c.workspace_id === w.id)).concat(loose).map((c) => c.id);
    // The chats outside any workspace sit under one "No workspace" heading,
    // named the same in the heading, the list's aria-label and the group
    // checkbox. The select-mode bar steps aside while a deletion job shows its
    // own panel, so two sticky bars never stack.
    const looseBox = this.groupBox("No workspace", loose, "");
    fill(this.box, this.progress(), (this.mode && !this.job) ? this.bar() : null, Workspaces.groups(chats, (c) => this.link(c), (w, list) => this.groupBox(w.name, list, w.id)),
      loose.length ? h("div", { class: "side-head-row loose-head" }, looseBox, h("h2", { class: "side-label" }, "No workspace")) : null,
      loose.length ? h("ul", { class: "conv-list", "aria-label": "No workspace" }, loose.map((c) => h("li", {}, this.link(c))))
        : (this.list.length ? null : h("div", { class: "empty-state" },
            icon("chat"),
            h("strong", {}, "No chats yet"),
            h("p", {}, "Your chats will appear here."),
            button("New chat", () => Workspaces.startChat(""), "primary"))));
    if (keep) [...this.box.querySelectorAll("a, input")].find((a) => keyOf(a) === keep)?.focus();
  },

  // groupBox is the checkbox that picks or clears every chat of one workspace
  // (or of the chats with no workspace) in select mode. It is half-ticked while
  // only some of them are picked. It is null outside select mode or for an empty group.
  groupBox(name, chats, wsId) {
    if (!this.mode || !chats.length) return null;
    const n = chats.filter((c) => this.picked.has(c.id)).length;
    const box = h("input", { type: "checkbox", class: "conv-check group-check", "data-group": wsId || "none", "aria-label": "Select all " + (chats.length === 1 ? "1 chat" : chats.length + " chats") + " in " + name });
    box.checked = n === chats.length;
    box.indeterminate = n > 0 && n < chats.length;
    box.addEventListener("click", () => this.chooseGroup(chats, box.checked, wsId));
    return box;
  },

  // startSelect turns select mode on with one chat already picked.
  startSelect(id) {
    this.setMode(true);
    this.picked.add(id);
    this.anchor = id;
    this.draw();
  },

  // setMode turns select mode on or off. Leaving it forgets the picks and puts
  // focus back on the open chat (or the first one).
  setMode(on) {
    this.mode = on;
    this.picked = new Set();
    this.anchor = "";
    this.sig = "";
    this.draw();
    if (on) this.box.querySelector(".bulk-bar")?.focus();
    else (this.box.querySelector("a.conv.current") || this.box.querySelector("a.conv"))?.focus();
  },

  // choose picks or clears one chat. With Shift held it applies the same choice
  // to every chat between the last one clicked and this one.
  choose(id, on, range) {
    let ids = [id];
    const a = this.order.indexOf(this.anchor), b = this.order.indexOf(id);
    if (range && a >= 0 && b >= 0) ids = this.order.slice(Math.min(a, b), Math.max(a, b) + 1);
    for (const x of ids) { if (on) this.picked.add(x); else this.picked.delete(x); }
    this.anchor = id;
    this.draw();
  },

  // chooseGroup picks or clears every chat of one group. A collapsed group is
  // opened first so what was picked can be seen.
  chooseGroup(chats, on, wsId) {
    for (const c of chats) { if (on) this.picked.add(c.id); else this.picked.delete(c.id); }
    this.anchor = "";
    if (on && wsId && Workspaces.shut.has(wsId)) { Workspaces.shut.delete(wsId); Workspaces.remember(); }
    this.draw();
  },

  // bar is the panel shown in select mode. Top row: a short count ("3
  // selected" or "Select chats") and a bordered Done button. Second row: a
  // Select all shown / Clear selection toggle for the chats on screen (the
  // open groups). Last row: Move and Delete (with the count) at full width.
  // Picking a whole workspace is also possible with its heading box.
  bar() {
    const n = this.picked.size;
    const all = this.order.length > 0 && this.order.every((id) => this.picked.has(id));
    const move = button("Move", () => this.moveChats([...this.picked]), "grow");
    const del = button(n ? "Delete " + n : "Delete", () => this.deleteChats([...this.picked]), "grow danger");
    move.disabled = del.disabled = n === 0;
    const toggle = button(all ? "Clear selection" : "Select all shown", () => this.chooseAll(!all), "small ghost", { disabled: this.order.length === 0 });
    return h("div", { class: "bulk-bar", role: "group", "aria-label": "Manage chats", tabindex: "-1" },
      h("div", { class: "bulk-top" },
        h("p", { class: "bulk-count", "aria-live": "polite" }, n === 0 ? "Select chats" : n + " selected"),
        button("Done", () => this.setMode(false), "small")),
      toggle,
      h("div", { class: "bulk-actions" }, move, del));
  },

  // chooseAll picks (or clears) every chat that is on screen, in open groups.
  chooseAll(on) {
    this.picked = on ? new Set(this.order) : new Set();
    this.anchor = "";
    this.draw();
  },

  // moveChats asks for a workspace and moves the given chats there. It is used
  // by the bar (the picked chats) and by the chat menu (one chat). Back Office
  // chats are left out of the batch by Workspaces.moveMany.
  async moveChats(ids) {
    if (!ids.length) return;
    if (await Workspaces.moveMany(ids)) { this.picked = new Set(); this.anchor = ""; this.sig = ""; await this.load(); }
  },

  // deleteChats confirms, with the count, then deletes the given chats. If the
  // open chat is among them the view returns to a new chat.
  async deleteChats(ids) {
    if (!ids.length) return;
    const noun = ids.length === 1 ? "1 chat" : ids.length + " chats";
    if (!await confirmDialog("Delete " + noun + "?", "The " + (ids.length === 1 ? "chat, its messages and its workers are" : "chats, their messages and their workers are") + " removed for good, and anything still running is stopped. Records kept by plugins, such as sent mail, stay. This cannot be undone.", "Delete " + noun, true)) return;
    const r = await api("POST", "/api/conversations/bulk/delete", { ids });
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    this.picked = new Set();
    this.anchor = "";
    if (ids.includes(this.current)) location.hash = "#/chat";
    this.watch(r.data);
  },

  // watch follows a deletion job: it shows the progress bar and polls the
  // server until nothing is pending. The job runs on the server, so it also
  // survives a reload: resume() picks it up again. If a status check fails it
  // keeps the job and shows an inline error with Retry (which resumes watching
  // the same job) instead of claiming success. If some chats failed, the
  // failures stay on screen (this.report) with a Retry button.
  async watch(job, immediate) {
    this.job = job;
    this.jobError = "";
    this.report = null;
    this.sig = "";
    while (this.job && this.job.id === job.id && this.job.pending > 0) {
      this.draw();
      if (!immediate) await new Promise((ok) => setTimeout(ok, 700));
      immediate = false;
      if (!this.job || this.job.id !== job.id) return;
      const r = await api("GET", "/api/deletions/" + job.id);
      if (!this.job || this.job.id !== job.id) return;
      if (!r.ok) {
        this.jobError = errMsg(r);
        this.sig = "";
        this.draw();
        return;
      }
      job = this.job = r.data;
    }
    const done = this.job;
    if (!done) return;
    this.job = null;
    this.jobError = "";
    this.sig = "";
    if (done.failures && done.failures.length) this.report = done;
    else if (done.failed) toast(done.failed + " of " + done.total + " chats could not be deleted.", "bad");
    else if (done.pending === 0 && !done.cancelled) toast(done.total === 1 ? "Deleted 1 chat." : "Deleted " + done.total + " chats.");
    await this.load();
  },

  // resume starts following a deletion job that is still running, for
  // example after the page was reloaded. A failed check shows a notice with
  // Retry rather than failing silently.
  async resume() {
    const r = await api("GET", "/api/deletions");
    if (!r.ok) {
      this.listError = errMsg(r);
      this.sig = "";
      this.draw();
      return;
    }
    this.listError = "";
    const jobs = r.data.jobs || r.data || [];
    const live = Array.isArray(jobs) ? jobs.find((j) => j.pending > 0) : null;
    if (live && !this.job) { this.watch(live); return; }
    this.sig = "";
    this.draw();
  },

  // progress is the panel shown while chats are being deleted ("Deleting n of
  // N…", a progress bar and Cancel), a notice with Retry when checking the
  // job fails, or, after a job with failures, a notice that lists the chats
  // that could not be deleted with Retry and Dismiss.
  progress() {
    const j = this.job;
    if (j && this.jobError) {
      const retry = button("Retry", () => { retry.disabled = true; this.jobError = ""; this.sig = ""; this.watch(j, true); }, "small", { "aria-label": "Retry checking deletion progress" });
      return h("div", { class: "notice bad bulk-fail", role: "alert" },
        h("div", {}, h("strong", {}, "Could not check the deletion progress"),
          h("p", {}, this.jobError + " The deletion is still running on the server.")),
        h("div", { class: "row" }, retry));
    }
    if (j) {
      const done = j.total - j.pending;
      const bar = h("progress", { max: String(j.total), value: String(done), "aria-label": "Deleting chats" });
      const cancel = button("Cancel", async () => { cancel.disabled = true; await api("POST", "/api/deletions/" + j.id + "/cancel"); }, "small");
      return h("div", { class: "bulk-bar", role: "status" }, h("p", { class: "bulk-count" }, "Deleting " + done + " of " + j.total + "…"), bar, cancel);
    }
    const failed = this.failedNotice();
    if (failed) return failed;
    if (!this.listError) return null;
    const retry = button("Retry", () => { retry.disabled = true; this.listError = ""; this.sig = ""; this.resume(); }, "small", { "aria-label": "Retry checking for deletions" });
    return h("div", { class: "notice bad bulk-fail", role: "alert" },
      h("div", {}, h("strong", {}, "Could not check for running deletions"), h("p", {}, this.listError)),
      h("div", { class: "row" }, retry));
  },

  // failedNotice lists the chats of the last job that could not be deleted.
  // Retry sends just those ids again as a new job.
  failedNotice() {
    const rep = this.report;
    if (!rep) return null;
    const ids = rep.failures.map((f) => f.id);
    const retry = button("Retry", async () => {
      retry.disabled = true;
      const r = await api("POST", "/api/conversations/bulk/delete", { ids });
      if (!r.ok) { toast(errMsg(r), "bad"); retry.disabled = false; return; }
      this.watch(r.data);
    }, "small");
    const dismiss = button("Dismiss", () => { this.report = null; this.sig = ""; this.draw(); }, "small ghost");
    return h("div", { class: "notice bad bulk-fail", role: "alert" },
      h("div", {}, h("strong", {}, ids.length === 1 ? "1 chat could not be deleted" : ids.length + " chats could not be deleted"),
        h("ul", {}, rep.failures.map((f) => h("li", {}, this.titleOf(f.id) + (f.error ? ": " + f.error : ""))))),
      h("div", { class: "row" }, retry, dismiss));
  },

  // recent returns the chats with the most recently active first, whatever
  // order the server sent them in. Equal times keep the server's order.
  recent() {
    const t = (c) => Date.parse(c.updated_at) || 0;
    return this.list.map((c, i) => [c, i]).sort((a, b) => t(b[0]) - t(a[0]) || a[1] - b[1]).map((x) => x[0]);
  },

  // touch refreshes the list soon after a chat had activity, so that chat
  // floats to the top of its list. Bursts of messages cause one refresh.
  touch() {
    if (this.touching) return;
    this.touching = setTimeout(() => { this.touching = null; this.load(); }, 1500);
  },

  // link builds the sidebar link for one chat.
  link(c) {
    if (this.mode) return this.pick(c);
    return h("a", { class: "conv" + (c.id === this.current ? " current" : ""), "data-conv": c.id, href: "#/chat/" + c.id, "aria-current": c.id === this.current ? "page" : null },
      convIcon(c), h("span", { class: "conv-title" }, c.title || "New chat"));
  },

  // pick builds the select-mode row for one chat: a checkbox named by the
  // chat's title, with its status icon. Shift-click picks a range.
  pick(c) {
    const on = this.picked.has(c.id);
    const box = h("input", { type: "checkbox", class: "conv-check", "data-conv": c.id });
    box.checked = on;
    box.addEventListener("click", (e) => this.choose(c.id, box.checked, e.shiftKey));
    return h("label", { class: "conv pick" + (on ? " picked" : "") }, box, convIcon(c), h("span", { class: "conv-title" }, c.title || "New chat"));
  },

  // start begins refreshing the list every few seconds while the page is visible.
  start() { this.resume(); this.stop(); this.timer = setInterval(() => { if (!document.hidden) this.load(); }, 8000); },
  stop() { if (this.timer) clearInterval(this.timer); this.timer = null; this.sig = ""; },
};
