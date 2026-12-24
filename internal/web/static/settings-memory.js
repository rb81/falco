// Falco web UI: the memory bank. The Memory page (#/memory, in the main
// navigation) lists what the agent chose or was told to remember as a table:
// the owner can search, add, edit, promote, demote, archive, restore and
// permanently delete memories, and approve those saved after the agent read
// outside content. The suggestion settings are a separate card on the
// Settings > Memory tab. Only the agent sees memories; workers never do. See
// docs/memory.md and docs/design-language.md.
"use strict";

const MEMORY_PAGE = 25; // rows per page; the server pages at the same size

// memoryExpiry says in words when a memory ends.
function memoryExpiry(m) {
  return m.expires_at ? "Until " + memoryLastDay(m) : "Forever";
}

// memoryLastDay is the last day a memory is kept as YYYY-MM-DD. The stored end
// is the start of the next day for a date the owner typed, so a second is taken off.
function memoryLastDay(m) {
  return new Date(Date.parse(m.expires_at) - 1000).toISOString().slice(0, 10);
}

// memoryWeightText names a memory's weight.
function memoryWeightText(w) {
  return w > 0 ? "Promoted" : w < 0 ? "Demoted" : "Neutral";
}

// memoryEnded is true when a memory's end date has passed.
function memoryEnded(m) {
  return !!m.expires_at && new Date(m.expires_at) < new Date();
}

// memoryForm opens a dialog to add or edit a memory. mem is null when adding.
// save(body) returns the API reply; the dialog closes when it succeeds.
function memoryForm(mem, save) {
  const title = input("text", mem ? mem.title : "", { maxlength: 120, "aria-label": "Title" });
  const desc = textarea(mem ? mem.description : "", 4);
  const when = textarea(mem ? mem.when_to_recall : "", 3);
  const event = textarea(mem ? mem.event : "", 3);
  const was = mem ? (mem.expires_at ? memoryLastDay(mem) : "forever") : "forever";
  const exp = input("text", was);
  const slot = slotEl();
  return openDialog(mem ? "Edit memory" : "Add a memory", (close) => h("div", { class: "dialog-body" },
    field("Title", title),
    field("What to remember", desc),
    field("When to recall it", when, "Say when the agent should bring this up."),
    field("Keep for", exp, "forever, a length such as 30 days or 1 year, or a date as YYYY-MM-DD."),
    field("What happened (optional)", event, "The event or context this memory comes from."),
    slot,
    dialogFoot(button("Cancel", () => close(null), "ghost"), button("Save", async (e) => {
      const r = await busy(e.currentTarget, "Saving…", () => save({ title: title.value, event: event.value, description: desc.value, when_to_recall: when.value, expires: mem && exp.value.trim() === was ? "keep" : exp.value }));
      if (r.ok) close(true); else failIn(slot, errMsg(r));
    }, "primary"))), true);
}

// MEMORY_STATUS and MEMORY_ORIGIN give the stored enum values human words.
const MEMORY_STATUS = { active: "Active", pending: "Waiting for approval", archived: "Archived" };
const MEMORY_ORIGIN = { user: "You", agent: "The agent" };

// memoryWord maps a stored enum value to its human word, capitalising unknown ones.
function memoryWord(map, v) {
  return map[v] || String(v || "Unknown").charAt(0).toUpperCase() + String(v || "").slice(1);
}

// memoryDetail opens a read-only dialog with everything about one memory.
// onEdit and onDelete are called after the dialog closes.
function memoryDetail(m, onEdit, onDelete) {
  const facts = [["What to remember", m.description], ["When to recall it", m.when_to_recall || "Not set"]];
  if (m.event) facts.push(["What happened", m.event]);
  facts.push(["Keep for", memoryExpiry(m)], ["Weight", memoryWeightText(m.weight)],
    ["Saved by", memoryWord(MEMORY_ORIGIN, m.origin) + (m.source ? " · " + m.source : "")], ["Status", memoryWord(MEMORY_STATUS, m.status)]);
  const versions = memoryVersionsView(m);
  return openDialog(m.title, (close) => h("div", { class: "dialog-body" },
    m.external ? h("p", { class: "notice warn", role: "status" }, "Saved after the agent read outside content.") : null,
    memoryEnded(m) ? h("p", { class: "notice warn", role: "status" }, "This memory has ended. Edit its expiry before restoring it.") : null,
    settingsFacts(facts),
    versions.button,
    versions.panel,
    dialogFoot([button("Delete", () => { close(null); onDelete(); }, "ghost danger"), h("span", { class: "spacer" })],
      button("Close", () => close(null), "ghost"), button("Edit", () => { close(null); onEdit(); }, "primary"))), true);
}

// memoryVersionsView lazily shows the current wording and the API's older
// wordings in the open detail dialog, using plain text for every stored field.
function memoryVersionsView(m) {
  const id = nextId("memory-versions");
  let loaded = false, loading = false;
  const panel = h("section", {
    id, class: "stack", hidden: true, "aria-label": "Older versions of " + m.title,
    "aria-live": "polite", "aria-busy": "false",
  });
  const load = async () => {
    if (loading) return;
    loading = true;
    panel.setAttribute("aria-busy", "true");
    panel.replaceChildren(h("p", { class: "notice info", role: "status" }, "Loading older versions…"));
    const r = await api("GET", "/api/memory/" + m.id + "/versions");
    loading = false;
    panel.setAttribute("aria-busy", "false");
    if (!r.ok || !r.data || !Array.isArray(r.data.versions)) {
      const error = r.ok ? "The version history could not be read." : errMsg(r);
      panel.replaceChildren(
        h("p", { class: "notice bad", role: "alert" }, error),
        button("Retry loading older versions", load, "ghost"));
      return;
    }
    loaded = true;
    const current = h("section", { class: "stack" },
      h("h3", {}, "Current version"),
      settingsFacts([["Title", m.title], ["What to remember", m.description],
        ["When to recall it", m.when_to_recall || "Not set"], ["What happened", m.event || "Not recorded"]]));
    if (!r.data.versions.length) {
      panel.replaceChildren(current, emptyState("layers", "No older versions", "Edits to this memory will appear here."));
      return;
    }
    const older = r.data.versions.map((v, i) => h("section", { class: "stack" },
      h("h3", {}, "Older version " + (i + 1)),
      h("p", { class: "hint" }, "Changed " + (v.changed_at ? relTime(v.changed_at) : "at an unknown time")),
      settingsFacts([["Title", v.title], ["What to remember", v.description],
        ["When to recall it", v.when_to_recall || "Not set"], ["What happened", v.event || "Not recorded"]])));
    panel.replaceChildren(current, ...older);
  };
  const toggle = button("Show older versions", async () => {
    const opening = toggle.getAttribute("aria-expanded") !== "true";
    toggle.setAttribute("aria-expanded", String(opening));
    toggle.textContent = opening ? "Hide older versions" : "Show older versions";
    panel.hidden = !opening;
    if (opening && !loaded) await load();
  }, "ghost", { "aria-expanded": "false", "aria-controls": id });
  return { button: toggle, panel };
}

// memoryDelete confirms and deletes one memory. It returns true when deleted.
async function memoryDelete(m) {
  const ok = await confirmDialog("Delete this memory for good?", "The memory, its older versions and its search entries are deleted. Older backups of Falco still hold it, and search keeps no readable copy afterwards. This cannot be undone.", "Delete", true);
  if (!ok) return false;
  const r = await api("DELETE", "/api/memory/" + m.id);
  toast(r.ok ? "Deleted." : errMsg(r), r.ok ? undefined : "bad");
  return r.ok;
}

// memorySettingsTab is the Settings > Memory tab: the suggestion switch and
// the number of suggestions per message.
async function memorySettingsTab(box) {
  const r = await api("GET", "/api/memory?status=active");
  if (!r.ok) { box.replaceChildren(errorNote(errMsg(r))); return; }
  const d = r.data;
  const save = (enabled, n) => api("PUT", "/api/memory/settings", { enabled, suggestions: n });
  const sw = switchEl("Memory suggestions", d.enabled, async (on) => {
    const res = await save(on, d.suggestions);
    if (!res.ok) { toast(errMsg(res), "bad"); return false; }
    d.enabled = on;
    pick.btn.disabled = !on;
    toast(on ? "Suggestions are on." : "Suggestions are off. The agent can still search its memories.");
  }, ["Off", "On"]);
  const pick = select([1, 2, 3, 4, 5].map((n) => ({ value: String(n), label: String(n) })), String(d.suggestions), async (v) => {
    const res = await save(d.enabled, Number(v));
    if (!res.ok) { toast(errMsg(res), "bad"); pick.value = String(d.suggestions); return; }
    d.suggestions = Number(v);
    toast("Saved.");
  }, "Suggestions per message");
  pick.btn.disabled = !d.enabled;
  box.replaceChildren(card({ title: "Suggestions", hint: "With every message, Falco looks for memories that may matter and tells the agent about a few.",
    body: [settingRow("Suggest memories", "When off, the agent only finds memories by searching.", sw.el),
      field("Suggestions per message", pick.el, d.enabled ? null : "Turn suggestions on to change this."),
      h("p", { class: "notice info" }, "Only your agent sees memories. Workers never do; the agent decides what to pass on."),
      h("div", { class: "row" }, h("a", { class: "btn", href: "#/memory" }, "Open the Memory page"))] }));
}

// memoryView is the Memory page: a title, a search and filter row and one
// page of memories as a table.
async function memoryView(root) {
  const box = h("div", {});
  let status = "active", offset = 0, lastQuery = "";
  const pages = pagerBar((n) => { offset = Math.max(0, n) * MEMORY_PAGE; load(); });
  const q = input("search", "", { maxlength: 100, placeholder: "Search by title or text", id: "memory-search" });
  const filter = select([{ value: "active", label: "Active" }, { value: "pending", label: "Waiting for approval" }, { value: "archived", label: "Archived" }],
    "active", (v) => { status = v; load(); }, "Show");
  const add = button("Add a memory", () => memoryForm(null, async (b) => { const r = await api("POST", "/api/memory", b); if (r.ok) { toast("Saved."); load(); } return r; }), "primary");
  const bar = h("div", { class: "toolbar", role: "search" },
    h("div", { class: "grow" }, field("Search memories", q)),
    field("Show", filter.el));
  root.replaceChildren(h("div", { class: "page" },
    pageHead("Memory", "What your agent chose or was told to remember; only the agent sees these notes.", add),
    h("p", { class: "notice info", role: "status" }, "Ended memories are deleted after 30 days. Memories saved after the agent read outside content wait here for your approval."),
    bar, box));

  // change runs one change, tells the owner and reloads the list.
  async function change(btn, method, path, body, done) {
    const r = btn ? await busy(btn, "…", () => api(method, path, body)) : await api(method, path, body);
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    if (done) toast(done);
    load();
  }
  const edit = (m) => memoryForm(m, async (b) => { const r = await api("PUT", "/api/memory/" + m.id, b); if (r.ok) { toast("Saved."); load(); } return r; });
  const remove = async (m) => { if (await memoryDelete(m)) load(); };

  // actionsOf gives a row its buttons: a decision for pending memories, and a
  // menu of the other actions.
  function actionsOf(m) {
    const post = (what, done) => (e) => change(e.currentTarget, "POST", "/api/memory/" + m.id + "/" + what, null, done);
    const weight = (w) => () => change(null, "PUT", "/api/memory/" + m.id + "/weight", { weight: w });
    const items = [{ label: "Edit", onclick: () => edit(m) }];
    if (m.status === "active") {
      if (m.weight < 2) items.push({ label: "Promote", onclick: weight(m.weight + 1) });
      if (m.weight > -2) items.push({ label: "Demote", onclick: weight(m.weight - 1) });
      items.push({ label: "Archive", onclick: () => change(null, "POST", "/api/memory/" + m.id + "/archive", null, "Archived.") });
    } else if (m.status === "archived") {
      items.push({ label: "Restore", onclick: () => change(null, "POST", "/api/memory/" + m.id + "/restore", null, "Restored.") });
    } else {
      items.push({ label: "Archive", onclick: () => change(null, "POST", "/api/memory/" + m.id + "/archive", null, "Archived.") });
    }
    items.push({ label: "Delete", danger: true, onclick: () => remove(m) });
    return [m.status === "pending" ? button("Approve", post("approve", "Approved."), "small", { "aria-label": "Approve " + m.title }) : null,
      menuButton("more", "Actions for " + m.title, items)];
  }

  // untilOf says when a memory ends, with a pill once it has.
  const untilOf = (m) => memoryEnded(m) ? pill("Ended", "warn") : memoryExpiry(m);

  // load fetches one page and redraws the table. A page past the end steps back.
  async function load() {
    const words = q.value.trim();
    if (words + "|" + status !== lastQuery) { offset = 0; lastQuery = words + "|" + status; }
    const r = await api("GET", "/api/memory?" + new URLSearchParams({ status, q: words, offset: String(offset) }).toString());
    if (!r.ok) { box.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    const list = r.data.memories || [];
    if (!list.length && offset > 0) { offset = Math.max(0, offset - MEMORY_PAGE); return load(); }
    if (!list.length) {
      const narrowed = words || status !== "active";
      box.replaceChildren(narrowed
        ? emptyState("layers", "No memories here", "Try other words, or show another list.")
        : emptyState("layers", "No memories yet", "Memories appear when you or the agent save one."));
      return;
    }
    const table = dataTable([
      { label: "Memory", cls: "main", cell: (m) => [m.title, m.external ? pill("Outside content", "warn") : null] },
      { label: "Recall when", cls: "text", cell: (m) => m.when_to_recall || "" },
      { label: "Until", cls: "muted", cell: untilOf },
      { label: "Weight", cell: (m) => m.weight ? pill(memoryWeightText(m.weight), m.weight > 0 ? "ok" : "warn") : "" },
      { label: "Actions", cls: "actions", cell: actionsOf },
    ], list, { onOpen: (m) => memoryDetail(m, () => edit(m), () => remove(m)), caption: "Memories" });
    const pending = (r.data.counts || {}).pending || 0;
    const total = (r.data.counts || {})[status];
    const hasNext = !!r.data.more;
    pages.set(offset / MEMORY_PAGE, (offset + 1) + "–" + (offset + list.length) + (!words && total ? " of " + total : ""), hasNext);
    table.append(pages.el);
    // Native replaceChildren renders a null child as the text "null", so the
    // conditional notice is filtered out of the child list instead.
    const kids = [pending && status !== "pending" ? h("p", { class: "notice warn", role: "status" }, pending + (pending === 1 ? " memory is" : " memories are") + " waiting for your approval. Choose “Waiting for approval” to review.") : null, table].filter(Boolean);
    box.replaceChildren(...kids);
  }
  let pause = null;
  q.addEventListener("input", () => { clearTimeout(pause); pause = setTimeout(load, 250); });
  await load();
  return () => clearTimeout(pause);
}
