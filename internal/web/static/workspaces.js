// Falco web UI: workspaces. A workspace groups chats and carries its own
// instructions for the chat agent. This file loads the workspace list, draws
// the grouped sidebar, the workspace settings page (#/workspaces/<id>) with
// its Library files section, and the dialogs to create and move chats (files
// can belong to several workspaces).
// Workers never see workspace instructions (docs/workspaces.md).
// The chat list itself is in chat-list.js.
"use strict";

const MAX_WS_NAME = 80; // bytes, same as the server
const MAX_WS_TEXT = 16384; // characters the dialog counts and caps; the server limits the saved text to 16384 bytes
const WORKSPACE_LIBRARY_PAGE = 200;
const WORKSPACE_CONTEXT_MODES = [
  { value: "reference", label: "Reference" },
  { value: "full_text", label: "Full text" },
];

// isMediaFormat reports whether a Library format name is a media type,
// which has no text to extract (the same rule the server applies, see
// docs/library.md). Such a file's workspace link is reference-only.
function isMediaFormat(format) {
  return typeof format === "string" && (format.startsWith("image/") || format.startsWith("audio/") || format.startsWith("video/"));
}

const Workspaces = {
  list: [], // {id, name, instructions_bytes}
  next: "", // workspace for the chat that is about to be started ("" = none)
  shut: new Set(), // ids of collapsed groups, remembered in this browser

  // load fetches the workspace list. It returns false when the request fails.
  async load() {
    const r = await api("GET", "/api/workspaces");
    if (!r.ok) return false;
    const by = (a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()) || a.name.localeCompare(b.name);
    this.list = (r.data.workspaces || []).slice().sort(by);
    return true;
  },

  // restore reads which groups were collapsed last time.
  restore() {
    try { this.shut = new Set(JSON.parse(localStorage.getItem("falco.groups") || "[]")); } catch (e) { this.shut = new Set(); }
  },

  // remember stores which groups are collapsed; failing to store is harmless.
  remember() {
    try { localStorage.setItem("falco.groups", JSON.stringify([...this.shut])); } catch (e) { /* the choice just is not remembered */ }
  },

  // nameOf is the name of a workspace, or "" for none.
  nameOf(id) { const w = this.list.find((x) => x.id === id); return w ? w.name : ""; },

  // sig is a short fingerprint so the sidebar redraws only when something changed.
  sig() { return JSON.stringify([this.list.map((w) => [w.id, w.name, w.hidden]), [...this.shut]]); },

  // toggle opens or closes one group and keeps focus on its button.
  toggle(id) {
    if (this.shut.has(id)) this.shut.delete(id); else this.shut.add(id);
    // A chat of a collapsed group must never stay picked in select mode.
    if (this.shut.has(id) && Convs.mode) for (const c of Convs.list) if (c.workspace_id === id) Convs.picked.delete(c.id);
    this.remember();
    Convs.sig = "";
    Convs.draw();
    Convs.box.querySelector('[data-ws="' + id + '"] .grp-toggle')?.focus();
  },

  // groups draws the "Workspaces" heading with its new button, then one
  // collapsible group per visible workspace holding that workspace's chats.
  // A hidden workspace (the user's choice, offered for the Back Office) is
  // not drawn; the server already leaves its chats out of the list. pick(w,
  // chats) may return a checkbox for the group's heading (select mode).
  groups(chats, link, pick) {
    const head = h("div", { class: "side-head-row" }, h("h2", { class: "side-label" }, "Workspaces"),
      iconButton("plus", "New workspace", () => this.create(), "mini"));
    const shown = this.list.filter((w) => !w.hidden);
    if (!shown.length) return [head, h("p", { class: "conv-empty" }, "Group chats and give them shared instructions.")];
    return [head, shown.map((w) => this.group(w, chats.filter((c) => c.workspace_id === w.id), link, pick))];
  },

  // group draws one workspace: a toggle button (aria-expanded), a button for a
  // new chat inside it, a settings button, and its chats. A system-owned
  // workspace (the Back Office) fills only through triggers, so it gets no
  // new-chat button.
  group(w, chats, link, pick) {
    const open = !this.shut.has(w.id);
    const listId = "grp-" + w.id;
    const toggle = h("button", { type: "button", class: "grp-toggle", "aria-expanded": String(open), "aria-controls": listId, onclick: () => this.toggle(w.id) },
      icon(open ? "down" : "next"), icon("folder"), h("span", { class: "conv-title" }, w.name),
      h("span", { class: "count" }, String(chats.length), h("span", { class: "sr-only" }, chats.length === 1 ? " chat" : " chats")));
    const body = chats.length
      ? h("ul", { class: "conv-list", id: listId }, chats.map((c) => h("li", {}, link(c))))
      : h("p", { class: "conv-empty", id: listId }, "No chats yet.");
    body.hidden = !open;
    return h("div", { class: "grp", "data-ws": w.id },
      h("div", { class: "grp-head" }, pick ? pick(w, chats) : null, toggle,
        w.system ? null : iconButton("plus", "New chat in " + w.name, () => this.startChat(w.id), "mini"),
        w.system ? iconButton("gear", "Hide the Back Office workspace", () => this.hideBackOffice(), "mini")
          : iconButton("gear", "Settings for " + w.name, () => { location.hash = "#/workspaces/" + w.id; }, "mini")),
      body);
  },

  // hideBackOffice explains how to restore the workspace before hiding its sidebar group.
  async hideBackOffice() {
    if (!await confirmDialog("Hide the Back Office workspace?",
      "The agent keeps working there. To show it again, go to Settings > Agent and turn on Show the Back Office workspace.",
      "Hide workspace")) return;
    const r = await api("PUT", "/api/settings/back-office", { show: false });
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    await Convs.load();
    toast("The Back Office workspace is hidden from the sidebar.");
  },

  // startChat opens an empty chat that will be created inside a workspace
  // when its first message is sent.
  startChat(id) {
    this.next = id;
    if (location.hash === "#/chat" || location.hash === "") route(); else location.hash = "#/chat";
  },

  // takeNext returns the workspace chosen for the next new chat and clears it.
  takeNext() { const id = this.next; this.next = ""; return id; },

  // create asks for a name and makes the workspace, then opens its settings
  // page so the instructions can be written straight away.
  async create() {
    const name = await promptDialog("New workspace", "Workspace name", "", MAX_WS_NAME);
    if (name === null) return;
    const r = await api("POST", "/api/workspaces", { name });
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    await Convs.load();
    toast("Workspace created.");
    location.hash = "#/workspaces/" + r.data.id;
  },

  // libraryPanel builds the "Library files" section of the workspace settings:
  // the files this workspace can use (tagged with it) with their status and tag
  // chips, a button to add files, a way to move a global file in, and per-file
  // "Remove from workspace" and "Make global". A file can belong to several
  // workspaces, so removing the tag leaves it in the others; removing the last
  // tag asks whether to delete the file or make it global. Files go through
  // the same Library API as the Library page, tagged with this workspace. The
  // panel refreshes itself while files are being read and stops once it leaves
  // the page.
  libraryPanel(id) {
    const notes = h("div", { class: "stack" });
    const box = h("div", {});
    const modesBox = h("div", { class: "stack" });
    const pages = pagerBar((n) => { page = Math.max(0, n); load(page); });
    const picker = h("input", { type: "file", multiple: true, hidden: true, accept: LIB_ACCEPT, "aria-label": "Files to add to this workspace" });
    const moveBox = h("div", { class: "lib-move" });
    let max = 0, files = [], modeFiles = [], matching = 0, page = 0, shown = "", pick = "";
    let latestLoad = 0, modeSaves = 0, deferredPage = null;
    const failed = (text) => notes.append(h("p", { class: "notice bad", role: "alert" }, text));

    // load fetches linked files and their separately saved per-link context modes.
    const load = async (requestedPage = page) => {
      requestedPage = Math.max(0, requestedPage);
      if (modeSaves) { deferredPage = requestedPage; return; }
      const requestID = ++latestLoad;
      const [r, modes] = await Promise.all([
        api("GET", "/api/library?limit=" + WORKSPACE_LIBRARY_PAGE + "&offset=" +
          requestedPage * WORKSPACE_LIBRARY_PAGE + "&workspace=" + encodeURIComponent(id)),
        api("GET", "/api/workspaces/" + encodeURIComponent(id) + "/library-context"),
      ]);
      if (requestID !== latestLoad || modeSaves) return;
      if (!r.ok) {
        shown = "";
        box.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
        modesBox.replaceChildren();
        return;
      }
      matching = r.data.files_matching;
      const lastPage = Math.max(0, Math.ceil(matching / WORKSPACE_LIBRARY_PAGE) - 1);
      if (requestedPage > lastPage) return load(lastPage);
      page = requestedPage;
      const start = matching ? page * WORKSPACE_LIBRARY_PAGE + 1 : 0;
      const end = page * WORKSPACE_LIBRARY_PAGE + r.data.files.length;
      pages.set(page, matching ? start + "–" + end + " of " + matching : "0 files",
        end < matching);
      if (!modes.ok) {
        shown = "";
        files = r.data.files;
        max = r.data.max_file_bytes;
        draw();
        modesBox.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(modes)));
        return;
      }
      files = r.data.files;
      modeFiles = modes.data.files || [];
      max = r.data.max_file_bytes;
      const sig = JSON.stringify([files, modeFiles]);
      if (sig === shown) return;
      shown = sig;
      draw();
      drawModes();
      drawMove();
    };
    const reload = () => { shown = ""; return load(); };

    // removeTag takes this workspace's tag off a file. If it is the file's last
    // tag the user must choose: delete the file or make it global.
    const removeTag = async (f) => {
      let when = "";
      if (f.workspaces.length === 1) {
        when = await this.lastTagChoice(f.name);
        if (!when) return;
      }
      const r = await api("PUT", "/api/library/" + f.id, { remove_workspace: id, when_last: when || undefined });
      if (!r.ok) { toast(errMsg(r), "bad"); reload(); return; }
      toast(r.data.deleted ? "Deleted " + f.name + "." : f.name + (when === "global" ? " is now global." : " was removed from this workspace."));
      reload();
    };

    // draw shows the files, or a short line when there are none.
    const draw = () => {
      if (!files.length) {
        box.replaceChildren(h("p", { class: "hint" }, "No files yet. Add files here, or move a global file in."));
        modesBox.replaceChildren();
        return;
      }
      const extra = (f) => [
        button("Remove from workspace", () => removeTag(f), "small ghost", { "aria-label": "Remove " + f.name + " from this workspace" }),
        button("Make global", async () => {
          const r = await api("PUT", "/api/library/" + f.id, { global: true });
          if (!r.ok) { toast(errMsg(r), "bad"); return; }
          toast(f.name + " is now global.");
          reload();
        }, "small ghost", { "aria-label": "Make " + f.name + " global" }),
      ];
      box.replaceChildren(...libNotices(files), libTable(files, { reload, fixed: true, extra }));
    };

    // drawModes shows a saved, accessible choice for each linked file.
    const drawModes = () => {
      if (!files.length) { modesBox.replaceChildren(); return; }
      const modesByID = new Map(modeFiles.map((f) => [f.id, f]));
      const missing = files.filter((f) => !modesByID.has(f.id));
      if (missing.length) {
        modesBox.replaceChildren(h("p", { class: "notice bad", role: "alert" }, "Could not load a saved chat-context mode for every file. Reload this section before changing a mode."));
        return;
      }
      const rows = files.map((f) => {
        const saved = modesByID.get(f.id);
        let savedMode = saved.mode;
        const status = h("span", { class: "hint", "aria-live": "polite" });
        const error = h("div", { role: "alert" });
        // Media (images and audio) has no text to extract, so Full text is
        // never offered for it: the link is reference-only here, and the
        // server refuses a full-text save for it as well (docs/library.md).
        if (isMediaFormat(saved.format)) {
          const row = h("div", { class: "stack" },
            settingRow("Chat context: " + f.name,
              "Images and audio have no text to extract, so this file is always linked as a reference.",
              h("span", { class: "hint" }, "Reference")),
            error, status);
          if (savedMode === "full_text") {
            // A link saved as Full text before media became reference-only:
            // name the problem and offer the way back, never the broken mode.
            const fix = button("Use Reference", async () => {
              fix.disabled = true;
              const r = await api("PUT", "/api/workspaces/" + encodeURIComponent(id) + "/library-context/" + encodeURIComponent(f.id), { mode: "reference" });
              fix.disabled = false;
              if (!r.ok) { error.replaceChildren(h("p", { class: "notice bad" }, errMsg(r))); return; }
              savedMode = "reference";
              saved.mode = "reference";
              shown = JSON.stringify([files, modeFiles]);
              status.textContent = "Saved. New replies use this mode.";
              toast("Chat context mode saved for " + f.name + ".");
              drawModes();
            }, "small ghost");
            row.append(h("p", { class: "notice bad", role: "alert" }, "This link was saved as Full text, but images and audio have no text, so replies in this workspace stop with an error."), fix);
          }
          return row;
        }
        const control = select(WORKSPACE_CONTEXT_MODES, savedMode, async (mode) => {
          if (mode === savedMode) return;
          control.btn.disabled = true;
          status.textContent = "";
          error.replaceChildren();
          modeSaves++;
          latestLoad++;
          let result;
          try {
            result = await api("PUT", "/api/workspaces/" + encodeURIComponent(id) + "/library-context/" + encodeURIComponent(f.id), { mode });
          } catch {
            result = { ok: false, data: { error: "Could not save the mode." } };
          }
          control.btn.disabled = false;
          if (!result.ok) {
            control.value = savedMode;
            error.replaceChildren(h("p", { class: "notice bad" }, errMsg(result)));
          } else {
            savedMode = mode;
            modesByID.get(f.id).mode = mode;
            shown = JSON.stringify([files, modeFiles]);
            status.textContent = "Saved. New replies use this mode.";
            toast("Chat context mode saved for " + f.name + ".");
          }
          modeSaves--;
          if (!modeSaves && deferredPage !== null) {
            const nextPage = deferredPage;
            deferredPage = null;
            load(nextPage);
          }
        }, "Chat context for " + f.name);
        const row = h("div", { class: "stack" },
          settingRow("Chat context: " + f.name,
            "Reference adds a file reference. Full text adds the complete extracted text to chats in this workspace.",
            control.el),
          error, status);
        return row;
      });
      modesBox.replaceChildren(
        h("h4", {}, "Chat context"),
        h("p", { class: "hint" }, "Existing links use Reference by default. Full text is treated as untrusted data. If extraction is unavailable, incomplete, or over the chat context budget, the reply stops instead of shortening the text or switching to a reference. Images and audio have no text to extract, so they are always linked as a reference. Workers never receive workspace files automatically."),
        ...rows);
    };

    // drawMove offers the global files that can be moved into this workspace.
    const drawMove = async () => {
      const r = await api("GET", "/api/library?limit=200&workspace=global");
      if (!r.ok) { moveBox.replaceChildren(); return; }
      const list = r.data.files;
      if (!list.length) { moveBox.replaceChildren(); return; }
      if (!list.some((f) => f.id === pick)) pick = "";
      const choice = select([{ value: "", label: "Choose a global file" }].concat(list.map((f) => ({ value: f.id, label: f.name }))), pick, (v) => { pick = v; go.disabled = !v; }, "Global file to move here");
      const go = button("Move here", async () => {
        const r2 = await api("PUT", "/api/library/" + pick, { workspaces: [id] });
        if (!r2.ok) { toast(errMsg(r2), "bad"); return; }
        toast("Moved into this workspace. It is no longer global.");
        pick = "";
        page = 0;
        reload();
      }, "");
      go.disabled = !pick;
      moveBox.replaceChildren(h("div", { class: "field" }, h("span", { class: "label" }, "Move a global file here"), h("div", { class: "row" }, choice.el, go)));
    };

    // upload sends the chosen files one after another, tagged with this workspace.
    const upload = async (picked) => {
      notes.replaceChildren();
      for (const file of picked) {
        if (max && file.size > max) { failed(file.name + " is over " + libSize(max) + "."); continue; }
        const r = await api("POST", "/api/library?name=" + encodeURIComponent(file.name) + "&workspace=" + encodeURIComponent(id), file, "application/octet-stream");
        if (!r.ok) failed(file.name + ": " + errMsg(r));
        else libUploaded(file, r.data, id);
      }
      page = 0;
      reload();
    };
    picker.addEventListener("change", () => { const picked = Array.from(picker.files); picker.value = ""; upload(picked); });

    const el = h("section", { class: "lib-panel" },
      h("div", { class: "section-head" },
        h("div", {}, h("h3", {}, "Library files"), h("p", { class: "hint" }, "Link files here to organize them. All chats can read every Library file, regardless of workspace links.")),
        button("Add files", () => picker.click(), "small")),
      notes, box, modesBox, pages.el, moveBox, picker);
    load();
    // Refresh quickly while files are being read, and stop when the page is left.
    const tick = async () => {
      if (!el.isConnected) return;
      if (!document.hidden) await load();
      const reading = files.some((f) => f.status === "queued" || f.status === "converting");
      setTimeout(tick, reading ? 3000 : 15000);
    };
    setTimeout(tick, 3000);
    return el;
  },

  // lastTagChoice asks what happens to a file when it is taken out of its last
  // workspace. There is no default: it resolves "delete", "global" or null.
  lastTagChoice(name) {
    return openDialog("Remove from this workspace?", (done) => h("div", { class: "dialog-body" },
      h("p", {}, name + " belongs to no other workspace. Choose what happens to it."),
      h("div", { class: "row end" },
        button("Cancel", () => done(null), "ghost"),
        button("Make it global", () => done("global"), "primary"),
        button("Delete the file", () => done("delete"), "danger"))));
  },

  // inSystem reports whether the chat sits in a system-owned workspace (the
  // Back Office). Its chats cannot be moved by hand in either direction, so
  // the move dialogs never offer them.
  inSystem(convId) {
    const c = Convs.list.find((x) => x.id === convId);
    const w = c && this.list.find((x) => x.id === c.workspace_id);
    return !!(w && w.system);
  },

  // move opens a dialog to put a chat in a workspace or take it out of one.
  // Like moveMany it asks with a radio list of places (.dest rows, never a
  // dropdown); the chat's current workspace is chosen to start with, so Move
  // is on from the start.
  async move(convId) {
    // A Back Office chat has no move to offer: replying in it is the only
    // way out of the workspace.
    if (this.inSystem(convId)) {
      toast("Back Office chats move out only when you reply in them.");
      return false;
    }
    let current = (Convs.list.find((c) => c.id === convId) || {}).workspace_id || "";
    if (!this.list.some((w) => w.id === current)) current = ""; // a deleted workspace counts as none
    // System-owned workspaces are not offered: the server refuses chats moved
    // into them by hand.
    const dests = [{ value: "", label: "No workspace", icon: "chat" }].concat(this.list.filter((w) => !w.system).map((w) => ({ value: w.id, label: w.name, icon: "folder" })));
    const picked = await openDialog("Move chat", (done) => {
      const slot = h("div", {});
      const go = h("button", { type: "submit", class: "btn primary" }, "Move");
      let chosen = current;
      const name = nextId("dest");
      const rows = dests.map((d) => {
        const radio = h("input", { type: "radio", name, value: d.value });
        radio.checked = d.value === current;
        const row = h("label", { class: "dest" + (d.value === current ? " on" : "") }, radio, icon(d.icon), h("span", { class: "dest-name" }, d.label));
        radio.addEventListener("change", () => {
          chosen = d.value;
          rows.forEach((r) => r.classList.toggle("on", r === row));
        });
        return row;
      });
      const form = h("form", { class: "dialog-body" }, slot,
        h("fieldset", { class: "dest-set" }, h("legend", {}, "Move to"), h("div", { class: "dest-list" }, rows),
          h("p", { class: "hint" }, "The chat uses the workspace's instructions from its next reply.")),
        dialogFoot(button("Cancel", () => done(null), "ghost"), go));
      form.addEventListener("submit", async (e) => {
        e.preventDefault();
        const r = await busy(go, "Moving…", () => api("PUT", "/api/conversations/" + convId + "/workspace", { workspace_id: chosen || null }));
        if (!r.ok) { fill(slot, h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
        done(true);
      });
      return form;
    });
    if (!picked) return false;
    await Convs.load();
    toast("Chat moved.");
    return true;
  },

  // moveMany asks for a workspace (or "No workspace") and moves all the given
  // chats there in one step: either every chat moves or none does. Back
  // Office chats are left out of the batch — they cannot be moved by hand —
  // and the user is told. It resolves true when they moved.
  async moveMany(ids) {
    const movable = ids.filter((id) => !this.inSystem(id));
    if (movable.length < ids.length) {
      toast(movable.length
        ? "Back Office chats were left out: they move out only when you reply in them."
        : "Back Office chats move out only when you reply in them.");
    }
    if (!movable.length) return false;
    ids = movable;
    const noun = ids.length === 1 ? "1 chat" : ids.length + " chats";
    const dests = [{ value: "", label: "No workspace", icon: "chat" }].concat(this.list.filter((w) => !w.system).map((w) => ({ value: w.id, label: w.name, icon: "folder" })));
    const picked = await openDialog("Move " + noun, (done) => {
      const slot = h("div", {});
      const go = h("button", { type: "submit", class: "btn primary" }, "Move");
      go.disabled = true;
      let chosen = null;
      const name = nextId("dest");
      const rows = dests.map((d) => {
        const radio = h("input", { type: "radio", name, value: d.value });
        const row = h("label", { class: "dest" }, radio, icon(d.icon), h("span", { class: "dest-name" }, d.label));
        radio.addEventListener("change", () => {
          chosen = d.value;
          go.disabled = false;
          rows.forEach((r) => r.classList.toggle("on", r === row));
        });
        return row;
      });
      const form = h("form", { class: "dialog-body" }, slot,
        h("fieldset", { class: "dest-set" }, h("legend", {}, "Move to"), h("div", { class: "dest-list" }, rows),
          h("p", { class: "hint" }, "Each chat uses the workspace's instructions from its next reply.")),
        dialogFoot(button("Cancel", () => done(null), "ghost"), go));
      form.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (chosen === null) return;
        const r = await busy(go, "Moving…", () => api("POST", "/api/conversations/bulk/move", { ids, workspace_id: chosen || null }));
        if (!r.ok) { fill(slot, h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
        done(true);
      });
      return form;
    });
    if (!picked) return false;
    toast("Moved " + noun + ".");
    return true;
  },
};

// workspacePage shows one workspace's settings on its own page
// (#/workspaces/<id>): a back link, the workspace's name as the heading, a
// card with the name and instructions form, Delete far left in the foot and
// confirmed, and the Library files panel below. The character count and the
// byte cap match what the server enforces, so an over-long text is refused
// here instead of at the server. Saving keeps the reader on the page and
// follows a rename in the heading; deleting returns to the chat list with the
// chats kept. Workspace ids are hex, so the segment is always a real id.
async function workspacePage(root, id) {
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  const back = h("a", { class: "back", href: "#/chat" }, icon("back"), h("span", {}, "All chats"));
  const r = await api("GET", "/api/workspaces/" + encodeURIComponent(id));
  if (!r.ok) {
    page.replaceChildren(back, h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
    return () => {};
  }
  const w = r.data;
  document.title = w.name + " · Falco";
  // A system-owned workspace (the Back Office) is read-only: Falco owns its
  // name and notice text, and the server refuses edits and deletion.
  if (w.system) {
    page.replaceChildren(back,
      pageHead(w.name, "Falco's own workspace: inbound messages, timers and other triggers each open a fresh chat here.", null),
      card({ title: "Managed by Falco",
        body: [
          h("p", {}, w.instructions || ""),
          h("p", { class: "hint" }, "This workspace cannot be renamed, edited or deleted, and chats cannot be moved into it by hand. Writing in one of its chats moves that chat to the global list, where it is kept. You can hide the workspace in Settings, on the Agent tab."),
        ] }));
    return () => {};
  }
  const name = input("text", w.name, { maxlength: MAX_WS_NAME, required: true });
  const text = textarea(w.instructions, 8, { maxlength: MAX_WS_TEXT, placeholder: "Rules and background for chats in this workspace" });
  const count = h("span", {});
  const byteNote = h("span", { class: "hint", hidden: true }, " This text is too long once non-ASCII characters are counted; shorten it to save.");
  const slot = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const update = () => {
    // Characters, the same unit maxlength caps, so the count and the cap agree.
    const n = text.value.length;
    count.textContent = n.toLocaleString() + " of " + MAX_WS_TEXT.toLocaleString() + " characters";
    // The server caps the saved text at MAX_WS_TEXT bytes, so text heavy in
    // non-ASCII characters can run out of room before the character count
    // does; say so and refuse the save here instead of at the server.
    const tooManyBytes = new TextEncoder().encode(text.value).length > MAX_WS_TEXT;
    save.disabled = n > MAX_WS_TEXT || tooManyBytes;
    byteNote.hidden = !tooManyBytes;
  };
  text.addEventListener("input", update);
  update();
  const form = h("form", { class: "stack-lg" },
    card({ title: "Workspace settings",
      hint: "Added after your personality and general instructions, for the agent in this workspace's chats only. Workers never see them.",
      body: [
        field("Name", name),
        field("Instructions", text),
        h("p", { class: "hint", "aria-live": "polite" }, count, byteNote),
        slot,
      ],
      foot: [
        button("Delete workspace", async () => {
          if (!await confirmDialog("Delete this workspace?", "Its chats and Library files are kept. Its instructions are deleted.", "Delete workspace", true)) return;
          const d = await api("DELETE", "/api/workspaces/" + encodeURIComponent(id));
          if (!d.ok) { failIn(slot, errMsg(d)); return; }
          await Convs.load();
          toast("Workspace deleted. Its chats were kept.");
          location.hash = "#/chat";
        }, "ghost danger"),
        h("span", { class: "spacer" }),
        save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const u = await busy(save, "Saving…", () => api("PUT", "/api/workspaces/" + encodeURIComponent(id), { name: name.value, instructions: text.value }));
    if (!u.ok) { failIn(slot, errMsg(u)); return; }
    await Convs.load();
    toast("Workspace saved.");
    // The heading and the window title follow a rename.
    const head = page.querySelector("h1");
    if (head) head.textContent = name.value;
    document.title = name.value + " · Falco";
  });
  page.replaceChildren(back,
    pageHead(w.name, "Group chats and give them shared instructions.", null),
    form,
    Workspaces.libraryPanel(id));
  return () => {};
}
