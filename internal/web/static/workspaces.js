// Falco web UI: workspaces. A workspace groups chats and carries its own
// instructions for the chat agent. This file loads the workspace list, draws
// the grouped sidebar, and has the dialogs to create, change, delete and move
// chats, and the Library files section of the workspace settings (files can belong
// to several workspaces).
// Workers never see workspace instructions (docs/workspaces.md).
// The chat list itself is in chat-list.js.
"use strict";

const MAX_WS_NAME = 80; // bytes, same as the server
const MAX_WS_TEXT = 16384; // bytes, same as the server

// byteLength is the size of a string as the server counts it (UTF-8).
function byteLength(s) { return new TextEncoder().encode(s).length; }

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
  sig() { return JSON.stringify([this.list.map((w) => [w.id, w.name]), [...this.shut]]); },

  // toggle opens or closes one group and keeps focus on its button.
  toggle(id) {
    if (this.shut.has(id)) this.shut.delete(id); else this.shut.add(id);
    // A hidden chat must never stay picked in select mode.
    if (this.shut.has(id) && Convs.mode) for (const c of Convs.list) if (c.workspace_id === id) Convs.picked.delete(c.id);
    this.remember();
    Convs.sig = "";
    Convs.draw();
    Convs.box.querySelector('[data-ws="' + id + '"] .grp-toggle')?.focus();
  },

  // groups draws the "Workspaces" heading with its new button, then one
  // collapsible group per workspace holding that workspace's chats. pick(w, chats)
  // may return a checkbox for the group's heading (select mode).
  groups(chats, link, pick) {
    const head = h("div", { class: "side-head-row" }, h("h2", { class: "side-label" }, "Workspaces"),
      iconButton("plus", "New workspace", () => this.create(), "mini"));
    if (!this.list.length) return [head, h("p", { class: "conv-empty" }, "Group chats and give them shared instructions.")];
    return [head, this.list.map((w) => this.group(w, chats.filter((c) => c.workspace_id === w.id), link, pick))];
  },

  // group draws one workspace: a toggle button (aria-expanded), a button for a
  // new chat inside it, a settings button, and its chats.
  group(w, chats, link, pick) {
    const open = !this.shut.has(w.id);
    const listId = "grp-" + w.id;
    const toggle = h("button", { type: "button", class: "grp-toggle", "aria-expanded": String(open), "aria-controls": listId, onclick: () => this.toggle(w.id) },
      icon(open ? "down" : "next"), icon("folder"), h("span", { class: "conv-title" }, w.name),
      h("span", { class: "nav-count steady" }, String(chats.length), h("span", { class: "sr-only" }, chats.length === 1 ? " chat" : " chats")));
    const body = chats.length
      ? h("ul", { class: "conv-list", id: listId }, chats.map((c) => h("li", {}, link(c))))
      : h("p", { class: "conv-empty", id: listId }, "No chats yet.");
    body.hidden = !open;
    return h("div", { class: "grp", "data-ws": w.id },
      h("div", { class: "grp-head" }, pick ? pick(w, chats) : null, toggle,
        iconButton("plus", "New chat in " + w.name, () => this.startChat(w.id), "mini"),
        iconButton("gear", "Settings for " + w.name, () => this.settings(w.id), "mini")),
      body);
  },

  // startChat opens an empty chat that will be created inside a workspace
  // when its first message is sent.
  startChat(id) {
    this.next = id;
    if (location.hash === "#/chat" || location.hash === "") route(); else location.hash = "#/chat";
  },

  // takeNext returns the workspace chosen for the next new chat and clears it.
  takeNext() { const id = this.next; this.next = ""; return id; },

  // create asks for a name and makes the workspace, then opens its settings so
  // the instructions can be written straight away.
  async create() {
    const name = await promptDialog("New workspace", "Workspace name", "", MAX_WS_NAME);
    if (name === null) return;
    const r = await api("POST", "/api/workspaces", { name });
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    await Convs.load();
    toast("Workspace created.");
    this.settings(r.data.id);
  },

  // settings opens the dialog to rename a workspace, edit its instructions or
  // delete it. Deleting keeps its chats; they move to "no workspace".
  async settings(id) {
    const r = await api("GET", "/api/workspaces/" + id);
    if (!r.ok) { toast(errMsg(r), "bad"); Convs.load(); return; }
    const w = r.data;
    const saved = await openDialog("Workspace settings", (done) => {
      const name = input("text", w.name, { maxlength: MAX_WS_NAME, required: true });
      const text = textarea(w.instructions, 8, { maxlength: MAX_WS_TEXT, placeholder: "Rules and background for chats in this workspace" });
      const count = h("span", {});
      const slot = h("div", {});
      const library = this.libraryPanel(id);
      const save = h("button", { type: "submit", class: "btn primary" }, "Save");
      const update = () => {
        const n = byteLength(text.value);
        count.textContent = n.toLocaleString() + " of " + MAX_WS_TEXT.toLocaleString() + " bytes used";
        save.disabled = n > MAX_WS_TEXT;
      };
      text.addEventListener("input", update);
      update();
      const del = button("Delete workspace", async () => {
        // Only files this workspace alone holds need a choice, so ask the server now:
        // the panel may have changed tags since the dialog opened.
        const fresh = await api("GET", "/api/workspaces/" + id);
        const files = fresh.ok ? fresh.data.library_files || 0 : 0;
        let choice = "";
        if (files > 0) {
          choice = await this.libraryChoice(files);
          if (!choice) return;
        } else if (!await confirmDialog("Delete this workspace?", "The chats in it are kept and move to no workspace. Its instructions are deleted.", "Delete workspace", true)) return;
        const d = await api("DELETE", "/api/workspaces/" + id + (choice ? "?library=" + choice : ""));
        if (!d.ok) { fill(slot, h("p", { class: "notice bad", role: "alert" }, errMsg(d))); return; }
        done("deleted");
      }, "ghost danger");
      const form = h("form", { class: "dialog-body" }, slot,
        field("Name", name),
        field("Instructions", text, "Added after your personality and general instructions, for the agent in this workspace's chats only. Workers never see them."),
        h("p", { class: "hint", "aria-live": "polite" }, count),
        library,
        h("div", { class: "row between" }, del, dialogFoot(button("Cancel", () => done(null), "ghost"), save)));
      form.addEventListener("submit", async (e) => {
        e.preventDefault();
        const u = await busy(save, "Saving…", () => api("PUT", "/api/workspaces/" + id, { name: name.value, instructions: text.value }));
        if (!u.ok) { fill(slot, h("p", { class: "notice bad", role: "alert" }, errMsg(u))); return; }
        done("saved");
      });
      return form;
    }, true);
    if (!saved) return;
    await Convs.load();
    toast(saved === "deleted" ? "Workspace deleted. Its chats were kept." : "Workspace saved.");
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
    const picker = h("input", { type: "file", multiple: true, hidden: true, accept: LIB_ACCEPT, "aria-label": "Files to add to this workspace" });
    const moveBox = h("div", { class: "lib-move" });
    let max = 0, files = [], shown = "", pick = "";
    const failed = (text) => notes.append(h("p", { class: "notice bad", role: "alert" }, text));

    // load fetches this workspace's files and redraws when something changed.
    const load = async () => {
      const r = await api("GET", "/api/library?limit=200&workspace=" + encodeURIComponent(id));
      if (!r.ok) { shown = ""; box.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
      files = r.data.files;
      max = r.data.max_file_bytes;
      const sig = JSON.stringify(files);
      if (sig === shown) return;
      shown = sig;
      draw();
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
      if (!files.length) { box.replaceChildren(h("p", { class: "hint" }, "No files yet. Add files here, or move a global file in.")); return; }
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
      reload();
    };
    picker.addEventListener("change", () => { const picked = Array.from(picker.files); picker.value = ""; upload(picked); });

    const el = h("section", { class: "lib-panel" },
      h("div", { class: "section-head" },
        h("div", {}, h("h3", {}, "Library files"), h("p", { class: "hint" }, "Chats in this workspace can read these files and the global ones. A file can also belong to other workspaces.")),
        button("Add files", () => picker.click(), "small")),
      notes, box, moveBox, picker);
    load();
    // Refresh quickly while files are being read, and stop when the dialog closes.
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

  // libraryChoice asks what happens to the Library files that only this
  // workspace holds (count of them). There is no default: it resolves "delete", "promote" or null when cancelled.
  libraryChoice(count) {
    const noun = count === 1 ? "1 Library file belongs" : count.toLocaleString() + " Library files belong";
    return openDialog("Delete this workspace?", (done) => h("div", { class: "dialog-body" },
      h("p", {}, noun + " only to this workspace. Files shared with other workspaces just leave this one. The chats in it are kept and move to no workspace. Choose what happens to the files that belong only here."),
      h("div", { class: "row end" },
        button("Cancel", () => done(null), "ghost"),
        button("Keep files as global", () => done("promote"), "primary"),
        button("Delete files too", () => done("delete"), "danger"))));
  },

  // move opens a dialog to put a chat in a workspace or take it out of one.
  async move(convId) {
    const current = (Convs.list.find((c) => c.id === convId) || {}).workspace_id || "";
    const options = [{ value: "", label: "No workspace" }].concat(this.list.map((w) => ({ value: w.id, label: w.name })));
    const picked = await openDialog("Move chat", (done) => {
      const sel = select(options, current, null, "Workspace");
      sel.btn.id = nextId("f");
      const slot = h("div", {});
      const go = h("button", { type: "submit", class: "btn primary" }, "Move");
      const form = h("form", { class: "dialog-body" }, slot,
        h("div", { class: "field" }, h("label", { for: sel.btn.id }, "Workspace"), sel.el,
          h("p", { class: "hint" }, "The chat uses the workspace's instructions from its next reply.")),
        dialogFoot(button("Cancel", () => done(null), "ghost"), go));
      form.addEventListener("submit", async (e) => {
        e.preventDefault();
        const r = await busy(go, "Moving…", () => api("PUT", "/api/conversations/" + convId + "/workspace", { workspace_id: sel.value || null }));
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
  // chats there in one step: either every chat moves or none does. It resolves
  // true when they moved.
  async moveMany(ids) {
    const noun = ids.length === 1 ? "1 chat" : ids.length + " chats";
    const dests = [{ value: "", label: "No workspace", icon: "chat" }].concat(this.list.map((w) => ({ value: w.id, label: w.name, icon: "folder" })));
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
