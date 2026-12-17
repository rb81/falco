// Falco web UI: the chat list in the sidebar, the "seen" marker and the
// helpers the chat screen shares with it. The list also has a select mode: a
// Select button shows a checkbox on every chat (Shift-click picks a range) and
// on every workspace heading (picks that workspace's chats), with a bar to move
// the picked chats to a workspace or delete them in one go.
"use strict";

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
  list: [], current: "", box: null, timer: null, sig: "",
  // Select mode: mode is on while chats can be picked, picked holds the chosen
  // chat ids, anchor is the last one clicked (the start of a Shift-click range)
  // and order is the chat ids as drawn, top to bottom, in groups that are open.
  mode: false, picked: new Set(), anchor: "", order: [],

  // mount puts the list into the sidebar element and starts light polling.
  mount(box) { this.box = box; Workspaces.restore(); },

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
    const sig = Workspaces.sig() + "|" + this.current + "|" + this.mode + "|" + [...this.picked].join(",") + "|" + JSON.stringify(this.list.map((c) => [c.id, c.title, c.display, c.outcome, c.workspace_id, c.updated_at]));
    if (sig === this.sig) return;
    this.sig = sig;
    const focused = document.activeElement;
    const keyOf = (el) => el.getAttribute("data-conv") || el.getAttribute("data-group") || el.getAttribute("href");
    const keep = focused && this.box.contains(focused) ? keyOf(focused) : null;
    const chats = this.recent();
    const loose = chats.filter((c) => !c.workspace_id || !Workspaces.nameOf(c.workspace_id));
    this.order = Workspaces.list.filter((w) => !Workspaces.shut.has(w.id)).flatMap((w) => chats.filter((c) => c.workspace_id === w.id)).concat(loose).map((c) => c.id);
    const looseBox = this.groupBox("chats outside any workspace", loose, "");
    fill(this.box, this.toolbar(), this.mode ? this.bar() : null, Workspaces.groups(chats, (c) => this.link(c), (w, list) => this.groupBox(w.name, list, w.id)),
      loose.length && Workspaces.list.length ? h("div", { class: "side-head-row loose-head" }, looseBox, h("h2", { class: "side-label" }, "No workspace")) : null,
      loose.length ? h("ul", { class: "conv-list", "aria-label": "Chats outside any workspace" }, loose.map((c) => h("li", {}, this.link(c))))
        : (this.list.length ? null : h("p", { class: "conv-empty" }, "Your chats will appear here.")));
    if (keep) [...this.box.querySelectorAll("a, input")].find((a) => keyOf(a) === keep)?.focus();
  },

  // toolbar is the "Chats" row at the top of the list. Its Select button (a
  // word, not an icon) starts select mode and, while it is on, ends it.
  toolbar() {
    const b = button(this.mode ? "Done" : "Select", () => this.setMode(!this.mode), "small ghost");
    b.setAttribute("aria-pressed", String(this.mode));
    b.setAttribute("aria-label", this.mode ? "Done selecting chats" : "Select chats to move or delete");
    return h("div", { class: "side-head-row chats-head" }, h("h2", { class: "side-label" }, "Chats"), b);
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

  // setMode turns select mode on or off. Leaving it forgets the picks.
  setMode(on) {
    this.mode = on;
    this.picked = new Set();
    this.anchor = "";
    this.sig = "";
    this.draw();
    if (on) this.box.querySelector(".bulk-bar")?.focus();
    else this.box.querySelector(".chats-head [aria-pressed]")?.focus();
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

  // bar is the action bar shown in select mode: how many are picked, with
  // Clear, Move to workspace and Delete. Picking many at once is done with the
  // checkbox on each workspace heading.
  bar() {
    const n = this.picked.size;
    const move = button("Move", () => this.bulkMove(), "small");
    const del = button("Delete", () => this.bulkDelete(), "small danger");
    move.disabled = del.disabled = n === 0;
    return h("div", { class: "bulk-bar", role: "group", "aria-label": "Manage chats", tabindex: "-1" },
      h("p", { class: "bulk-count", "aria-live": "polite" }, n === 0 ? "Pick chats, or a whole workspace" : n === 1 ? "1 chat selected" : n + " chats selected"),
      h("div", { class: "bulk-actions" }, move, del, n ? button("Clear", () => { this.picked = new Set(); this.anchor = ""; this.draw(); this.box.querySelector(".bulk-bar")?.focus(); }, "small ghost") : null));
  },

  // bulkMove asks for a workspace and moves every picked chat there.
  async bulkMove() {
    const ids = [...this.picked];
    if (!ids.length) return;
    if (await Workspaces.moveMany(ids)) { this.picked = new Set(); this.anchor = ""; this.sig = ""; await this.load(); }
  },

  // bulkDelete confirms, with the count, then deletes every picked chat. If the
  // open chat is among them the view returns to a new chat.
  async bulkDelete() {
    const ids = [...this.picked];
    if (!ids.length) return;
    const noun = ids.length === 1 ? "1 chat" : ids.length + " chats";
    if (!await confirmDialog("Delete " + noun + "?", "The " + (ids.length === 1 ? "chat and its messages are" : "chats and their messages are") + " removed for good, and any running reply is stopped. This cannot be undone.", "Delete " + noun, true)) return;
    const r = await api("POST", "/api/conversations/bulk/delete", { ids });
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Deleted " + noun + ".");
    this.picked = new Set();
    this.anchor = "";
    this.sig = "";
    if (ids.includes(this.current)) location.hash = "#/chat";
    await this.load();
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
  start() { this.stop(); this.timer = setInterval(() => { if (!document.hidden) this.load(); }, 8000); },
  stop() { if (this.timer) clearInterval(this.timer); this.timer = null; this.sig = ""; },
};
