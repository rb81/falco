// Falco web UI: the chat list in the sidebar, the "seen" marker and the
// helpers the chat screen shares with it.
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
    const sig = Workspaces.sig() + "|" + this.current + "|" + JSON.stringify(this.list.map((c) => [c.id, c.title, c.display, c.outcome, c.workspace_id, c.updated_at]));
    if (sig === this.sig) return;
    this.sig = sig;
    const focused = document.activeElement;
    const keep = focused && this.box.contains(focused) ? focused.getAttribute("href") : null;
    const chats = this.recent();
    const loose = chats.filter((c) => !c.workspace_id || !Workspaces.nameOf(c.workspace_id));
    fill(this.box, Workspaces.groups(chats, (c) => this.link(c)),
      loose.length ? h("ul", { class: "conv-list", "aria-label": "Chats outside any workspace" }, loose.map((c) => h("li", {}, this.link(c))))
        : (this.list.length ? null : h("p", { class: "conv-empty" }, "Your chats will appear here.")));
    if (keep) [...this.box.querySelectorAll("a")].find((a) => a.getAttribute("href") === keep)?.focus();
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
    return h("a", { class: "conv" + (c.id === this.current ? " current" : ""), href: "#/chat/" + c.id, "aria-current": c.id === this.current ? "page" : null },
      convIcon(c), h("span", { class: "conv-title" }, c.title || "New chat"));
  },

  // start begins refreshing the list every few seconds while the page is visible.
  start() { this.stop(); this.timer = setInterval(() => { if (!document.hidden) this.load(); }, 8000); },
  stop() { if (this.timer) clearInterval(this.timer); this.timer = null; this.sig = ""; },
};
