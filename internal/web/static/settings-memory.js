// Falco web UI: the Memory page (#/memory, in the main navigation). It shows the agent's
// memory bank: what the agent chose or was told to remember. The owner can
// search, add, edit, promote, demote, archive, restore and permanently delete
// memories, approve memories saved after the agent read outside content, and
// control how many suggestions reach the agent. Only the agent sees memories;
// workers never do. See docs/memory.md and docs/design-language.md.
"use strict";

// memoryExpiry says in words when a memory ends.
function memoryExpiry(m) {
  return m.expires_at ? "Until " + m.expires_at.slice(0, 10) : "Forever";
}

// memoryWeightText names a memory's weight.
function memoryWeightText(w) {
  return w > 0 ? "Promoted" : w < 0 ? "Demoted" : "Neutral";
}

// memoryForm opens a dialog to add or edit a memory. mem is null when adding.
function memoryForm(mem, save) {
  const title = input("text", mem ? mem.title : "", { maxlength: 120 });
  const event = textarea(mem ? mem.event : "", 3);
  const desc = textarea(mem ? mem.description : "", 4);
  const when = textarea(mem ? mem.when_to_recall : "", 3);
  const was = mem ? (mem.expires_at ? mem.expires_at.slice(0, 10) : "forever") : "forever";
  const exp = input("text", was);
  const slot = slotEl();
  openDialog(mem ? "Edit memory" : "Add a memory", (close) => h("div", { class: "stack" },
    field("Title", title), field("What happened", event, "The event or context this memory comes from."),
    field("What to remember", desc), field("When to recall it", when, "Say when the agent should bring this up."),
    field("Keep for", exp, "forever, a length such as 30 days or 1 year, or a date as YYYY-MM-DD."), slot,
    dialogFoot(button("Cancel", close, ""), button("Save", async (e) => {
      const r = await busy(e.currentTarget, "Saving…", () => save({ title: title.value, event: event.value, description: desc.value, when_to_recall: when.value, expires: mem && exp.value.trim() === was ? "keep" : exp.value }));
      if (r.ok) close(); else failIn(slot, errMsg(r));
    }, "primary"))));
}

// memoryView is the Memory page: a title and intro, then the memory bank.
async function memoryView(root) {
  const box = h("div", {});
  root.replaceChildren(h("div", { class: "page" },
    pageHead("Memory", "What your agent chose or was told to remember. Only the agent sees these notes; it brings them up when they matter.", null), box));
  await memoryTab(box);
  return null;
}

// memoryTab draws the memory bank and redraws it after each change.
async function memoryTab(box) {
  const state = { status: "active", q: "", offset: 0 };
  const holder = h("div", { class: "stack-lg" });
  box.replaceChildren(holder);
  let d = null;

  // load fetches the current page of memories.
  async function load() {
    const p = new URLSearchParams({ status: state.status, q: state.q, offset: String(state.offset) });
    const r = await api("GET", "/api/memory?" + p.toString());
    if (!r.ok) { holder.replaceChildren(errorNote(errMsg(r))); return; }
    d = r.data;
    draw();
  }

  // act sends one change, shows a toast and reloads.
  async function act(btn, label, method, path, body, done) {
    const r = await busy(btn, label, () => api(method, path, body));
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    if (done) toast(done);
    await load();
  }

  // settingsCard holds the on/off switch and the number of suggestions.
  function settingsCard() {
    const save = (enabled, n) => api("PUT", "/api/memory/settings", { enabled, suggestions: n });
    const sw = switchEl("Memory suggestions", d.enabled, async (on) => {
      const r = await save(on, d.suggestions);
      if (!r.ok) { toast(errMsg(r), "bad"); return false; }
      d.enabled = on;
      toast(on ? "Suggestions are on." : "Suggestions are off. The agent can still search its memories.");
    });
    const pick = select([1, 2, 3, 4, 5].map((n) => ({ value: String(n), label: String(n) })), String(d.suggestions), async (v) => {
      const r = await save(d.enabled, Number(v));
      if (!r.ok) { toast(errMsg(r), "bad"); pick.value = String(d.suggestions); return; }
      d.suggestions = Number(v);
      toast("Saved.");
    }, "Suggestions per message");
    return card({ title: "Suggestions", hint: "With every message, Falco looks for memories that may matter and tells the agent about a few.",
      body: [settingRow("Suggest memories", "When off, the agent only finds memories by searching.", sw.el),
        field("Suggestions per message", pick.el),
        h("p", { class: "notice info" }, "Only your agent sees memories. Workers never do; the agent decides what to pass on. Memories are searched on this computer unless you chose a provider for search by meaning.")] });
  }

  // rowOf draws one memory with its actions.
  function rowOf(m) {
    const tags = [pill(memoryWeightText(m.weight), m.weight > 0 ? "ok" : ""), pill(memoryExpiry(m), "")];
    if (m.external) tags.push(pill("From outside content", "warn"));
    const edit = button("Edit", () => memoryForm(m, async (b) => { const r = await api("PUT", "/api/memory/" + m.id, b); if (r.ok) { toast("Saved."); load(); } return r; }), "");
    const acts = [];
    if (m.status === "pending") {
      acts.push(edit, button("Reject", (e) => act(e.currentTarget, "…", "POST", "/api/memory/" + m.id + "/archive", null, "Rejected."), ""),
        button("Approve", (e) => act(e.currentTarget, "…", "POST", "/api/memory/" + m.id + "/approve", null, "Approved."), "primary"));
    } else if (m.status === "active") {
      acts.push(edit,
        button("Demote", (e) => act(e.currentTarget, "…", "PUT", "/api/memory/" + m.id + "/weight", { weight: Math.max(-2, m.weight - 1) }), ""),
        button("Promote", (e) => act(e.currentTarget, "…", "PUT", "/api/memory/" + m.id + "/weight", { weight: Math.min(2, m.weight + 1) }), ""),
        button("Archive", (e) => act(e.currentTarget, "…", "POST", "/api/memory/" + m.id + "/archive", null, "Archived."), "primary"));
    } else {
      acts.push(edit, button("Restore", (e) => act(e.currentTarget, "…", "POST", "/api/memory/" + m.id + "/restore", null, "Restored."), "primary"));
    }
    // A destructive action sits alone at the far left of the foot.
    const del = button("Delete", async (e) => {
      const ok = await confirmDialog("Delete this memory for good?", "The memory, its older versions and its search entries are deleted. Older backups of Falco still hold it, and search keeps no readable copy afterwards. This cannot be undone.", "Delete", true);
      if (ok) await act(e.currentTarget, "…", "DELETE", "/api/memory/" + m.id, null, "Deleted.");
    }, "ghost danger");
    acts.unshift(del, h("span", { class: "spacer" }));
    return card({ title: m.title, hint: m.origin + (m.source ? " · " + m.source : ""), status: pill(m.status, m.status === "pending" ? "warn" : ""),
      body: [h("p", {}, m.description), m.status === "archived" && m.expires_at && new Date(m.expires_at) < new Date() ? h("p", { class: "notice warn", role: "status" }, "This memory has ended. Edit its expiry before restoring it.") : null, m.event ? h("p", { class: "hint" }, "What happened: " + m.event) : null,
        m.when_to_recall ? h("p", { class: "hint" }, "Recall when: " + m.when_to_recall) : null, h("div", { class: "row" }, tags)],
      foot: acts });
  }

  // draw builds the whole page from the last reply.
  function draw() {
    const c = d.counts || {};
    const tabs = ["active", "pending", "archived"].map((s) => button(s[0].toUpperCase() + s.slice(1) + " (" + (c[s] || 0) + ")",
      () => { state.status = s; state.offset = 0; load(); }, s === state.status ? "primary" : ""));
    const search = input("search", state.q, { "aria-label": "Search memories", placeholder: "Search memories" });
    search.addEventListener("keydown", (e) => { if (e.key === "Enter") { state.q = search.value; state.offset = 0; load(); } });
    const list = d.memories.length ? d.memories.map(rowOf) : [emptyCard("layers", "No memories here", state.status === "active" ? "Memories appear when you or the agent save one." : "Nothing in this list.")];
    const pager = [];
    if (state.offset > 0) pager.push(button("Previous", () => { state.offset = Math.max(0, state.offset - 25); load(); }, ""));
    if (d.more) pager.push(button("Next", () => { state.offset += 25; load(); }, ""));
    holder.replaceChildren(settingsCard(),
      sectionHead("Memories", "Archived memories are deleted automatically after " + d.grace_days + " days. Memories saved after reading outside content wait here for your approval.",
        button("Add a memory", () => memoryForm(null, async (b) => { const r = await api("POST", "/api/memory", b); if (r.ok) { toast("Saved."); load(); } return r; }), "primary")),
      h("div", { class: "row" }, tabs, search), h("div", { class: "stack" }, list), pager.length ? h("div", { class: "row end" }, pager) : null);
  }

  await load();
}
