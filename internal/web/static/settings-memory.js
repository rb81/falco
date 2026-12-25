// Falco web UI: the memory bank. The Memory page (#/memory, in the main
// navigation) lists what the agent chose or was told to remember as a table:
// the owner can search, add, edit, promote, demote, archive, restore and
// permanently delete memories, and approve those saved after the agent read
// outside content. A row opens the memory's own details page (#/memory/<id>)
// with its full text, facts and older versions, and memories waiting for
// approval sit as cards above the list. Pending memories also appear in the
// central approval carousel and on the Review page. The suggestion settings
// are a separate card on the Settings > Memory tab. Only the agent sees
// memories; workers never do. See docs/memory.md and docs/design-language.md.
"use strict";

const MEMORY_PAGE = 25; // rows per page; the server pages at the same size

// memoryCache remembers the memories already shown, by id, so a details page
// opened from the list needs no request. Every list load and every saved
// change refreshes the entries it touches; a cold deep link pages the list
// until the memory turns up (the API has no single-memory read). Two tradeoffs
// are deliberate: a cached memory can be stale when the agent changed it
// elsewhere (a reload or a save refreshes what they touch, and a cold deep
// link reads fresh from the server), and the cache is capped so a long session
// cannot grow it without bound.
const MEMORY_CACHE_MAX = 500; // entries; twenty list pages
const memoryCache = new Map();

// memoryCached stores one memory in the cache, youngest first, evicting the
// oldest entries past the cap. Keys are strings, so a route id and a stored
// id compare equal.
function memoryCached(m) {
  const key = String(m.id);
  memoryCache.delete(key); // a refreshed entry becomes the youngest again
  memoryCache.set(key, m);
  while (memoryCache.size > MEMORY_CACHE_MAX) memoryCache.delete(memoryCache.keys().next().value);
}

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

// memoryFormFields builds the five inputs of the memory form for mem (null
// when adding) and returns them with read(), which collects the save body.
// expires reads "keep" while the field is unchanged, so an untouched expiry
// is never rewritten.
function memoryFormFields(mem) {
  const title = input("text", mem ? mem.title : "", { maxlength: 120, "aria-label": "Title" });
  const desc = textarea(mem ? mem.description : "", 4);
  const when = textarea(mem ? mem.when_to_recall : "", 3);
  const event = textarea(mem ? mem.event : "", 3);
  const was = mem ? (mem.expires_at ? memoryLastDay(mem) : "forever") : "forever";
  const exp = input("text", was);
  return {
    fields: [
      field("Title", title),
      field("What to remember", desc),
      field("When to recall it", when, "Say when the agent should bring this up."),
      field("Keep for", exp, "forever, a length such as 30 days or 1 year, or a date as YYYY-MM-DD."),
      field("What happened (optional)", event, "The event or context this memory comes from."),
    ],
    read: () => ({ title: title.value, event: event.value, description: desc.value, when_to_recall: when.value, expires: mem && exp.value.trim() === was ? "keep" : exp.value }),
  };
}

// memoryFormPage shows the add or edit form on its own page: #/memory/new
// adds a memory and #/memory/<id>/edit edits one. A back link returns to the
// list (add) or the memory's details (edit), and saving returns the same way.
// A failure stays inline next to the save button.
async function memoryFormPage(root, id) {
  const editing = id !== null;
  const backHash = editing ? "#/memory/" + id : "#/memory";
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  const back = h("a", { class: "back", href: backHash }, icon("back"),
    h("span", {}, editing ? "Back to the memory" : "All memories"));
  let mem = null;
  if (editing) {
    const got = await memoryFetch(id);
    if (got.error) {
      page.replaceChildren(back, h("p", { class: "notice bad", role: "alert" }, got.error));
      return () => {};
    }
    if (!got.m) {
      page.replaceChildren(back, h("p", { class: "notice warn", role: "status" }, "This memory is not in the bank any more. It may have been deleted."));
      return () => {};
    }
    mem = got.m;
  }
  const f = memoryFormFields(mem);
  const slot = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, editing ? "Save changes" : "Save memory");
  const form = h("form", { class: "stack-lg" },
    card({ title: editing ? mem.title : "New memory",
      hint: "Only the agent sees this memory; workers never do.",
      body: [...f.fields, slot],
      foot: [h("span", { class: "spacer" }), button("Cancel", () => { location.hash = backHash; }, "ghost"), save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const r = await busy(save, "Saving…", () => editing
      ? api("PUT", "/api/memory/" + mem.id, f.read())
      : api("POST", "/api/memory", f.read()));
    if (r.ok) {
      toast("Saved.");
      memoryCached(r.data);
      location.hash = backHash;
    } else failIn(slot, errMsg(r));
  });
  page.replaceChildren(back,
    pageHead(editing ? "Edit memory" : "New memory",
      editing ? "Changes apply from the next reply." : "A note only the agent sees; workers never do.", null),
    form);
  setTimeout(() => { const t = form.querySelector("input"); if (t) t.focus(); }, 0);
  return () => {};
}

// MEMORY_STATUS and MEMORY_ORIGIN give the stored enum values human words.
const MEMORY_STATUS = { active: "Active", pending: "Waiting for approval", archived: "Archived" };
const MEMORY_ORIGIN = { user: "You", agent: "The agent" };

// memoryWord maps a stored enum value to its human word, capitalising unknown ones.
function memoryWord(map, v) {
  return map[v] || String(v || "Unknown").charAt(0).toUpperCase() + String(v || "").slice(1);
}

// memoryFetch returns one memory by id as { m }, { m: null } when it is not in
// the bank, or { error } when a request failed. The cache answers first; a
// cold lookup pages the whole list (newest first) until the memory turns up.
async function memoryFetch(id) {
  const key = String(id);
  const cached = memoryCache.get(key);
  if (cached) { memoryCached(cached); return { m: cached }; } // a hit stays young
  let offset = 0;
  for (;;) {
    const r = await api("GET", "/api/memory?" + new URLSearchParams({ status: "", offset: String(offset) }).toString());
    if (!r.ok) return { error: errMsg(r) };
    const list = r.data.memories || [];
    list.forEach(memoryCached);
    const found = list.find((m) => String(m.id) === key);
    if (found) return { m: found };
    if (!r.data.more || !list.length) return { m: null };
    offset += list.length;
  }
}

// memoryChat resolves a memory's source note to a chat in the sidebar list.
// The agent stamps its saves "chat <prefix>", the first characters of the
// conversation id, so the note is matched as an id prefix; that prefix is the
// only chat identifier the memory payload carries. Returns null when the
// memory did not come from a chat or the chat is not in the list. The typeof
// guard keeps the page working where the chat list script is not loaded.
function memoryChat(m) {
  if (typeof Convs === "undefined" || !Array.isArray(Convs.list)) return null;
  const note = /^chat\s+(\S+)/i.exec(m.source || "");
  if (!note) return null;
  return Convs.list.find((c) => c.id && c.id.startsWith(note[1])) || null;
}

// memoryOriginText says who saved a memory, with the source note when it is
// human words; a "chat <id>" note is shown as the Chat fact instead.
function memoryOriginText(m) {
  const who = memoryWord(MEMORY_ORIGIN, m.origin);
  return m.source && !/^chat\s/i.test(m.source) ? who + " · " + m.source : who;
}

// memoryDetailPage shows one memory on its own page (#/memory/<id>): a back
// link, the memory's title as the heading, its full text, its facts, its older
// versions and its actions. Edit opens the memory's own edit page
// (#/memory/<id>/edit); Delete sits far left in the card foot as a ghost
// danger button and is confirmed.
async function memoryDetailPage(root, id) {
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  const back = h("a", { class: "back", href: "#/memory" }, icon("back"), h("span", {}, "All memories"));
  const got = await memoryFetch(id);
  if (got.error) {
    page.replaceChildren(back, h("p", { class: "notice bad", role: "alert" }, got.error));
    return;
  }
  if (!got.m) {
    page.replaceChildren(back, h("p", { class: "notice warn", role: "status" }, "This memory is not in the bank any more. It may have been deleted."));
    return;
  }
  const m = got.m;

  // draw rebuilds the page from m. The heading takes focus after a redraw,
  // so a keyboard reader stays oriented.
  function draw(focus) {
    const facts = [["When to recall it", m.when_to_recall || "Not set"]];
    if (m.event) facts.push(["What happened", m.event]);
    facts.push(["Keep for", memoryExpiry(m)], ["Weight", memoryWeightText(m.weight)],
      ["Saved", relTime(m.created_at)], ["Saved by", memoryOriginText(m)]);
    const chat = memoryChat(m);
    if (chat) facts.push(["Chat", h("a", { href: "#/chat/" + chat.id }, chat.title || "New chat")]);
    const versions = memoryVersionsView(m);
    const head = pageHead(m.title, "Only the agent sees this memory; workers never do.", null);
    const title = head.querySelector("h1");
    title.tabIndex = -1;
    const el = card({
      title: "What to remember",
      status: pill(memoryWord(MEMORY_STATUS, m.status), m.status === "active" ? "ok" : m.status === "pending" ? "warn" : ""),
      body: [
        m.external ? h("p", { class: "notice warn", role: "status" }, "Saved after the agent read outside content.") : null,
        memoryEnded(m) ? h("p", { class: "notice warn", role: "status" }, "This memory has ended. Edit its expiry before restoring it.") : null,
        h("p", { class: "brief" }, m.description),
        settingsFacts(facts),
        versions.button,
        versions.panel,
      ],
      foot: [
        button("Delete", async () => { if (await memoryDelete(m)) location.hash = "#/memory"; }, "ghost danger"),
        h("span", { class: "spacer" }),
        button("Edit", edit, "primary"),
      ],
    });
    page.replaceChildren(back, head, el);
    if (focus) title.focus();
  }

  // edit opens the memory's own edit page; a saved edit shows at once when
  // the page is drawn again.
  function edit() {
    location.hash = "#/memory/" + m.id + "/edit";
  }

  draw(true);
}

// memoryVersionsView lazily shows the API's older wordings of a memory on its
// details page. Each older wording is its own fold, closed by default, so a
// reader opens only the one they want and can close it again; the button hides
// the whole set again. Every stored field is shown as plain text.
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
    if (!r.data.versions.length) {
      panel.replaceChildren(emptyState("layers", "No older versions", "Edits to this memory will appear here."));
      return;
    }
    const folds = r.data.versions.map((v, i) => h("details", { class: "fold" },
      h("summary", {}, "Older version " + (i + 1) + (v.changed_at ? ", " + relTime(v.changed_at) : "")),
      settingsFacts([["Title", v.title], ["What to remember", v.description],
        ["When to recall it", v.when_to_recall || "Not set"], ["What happened", v.event || "Not recorded"]])));
    panel.replaceChildren(...folds);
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

// memoryApprovalCard is the approval request for one memory the agent saved
// after reading outside content; every waiting memory is such a save. It
// follows the contactChangeCard pattern: the decision buttons sit in the card
// foot, Delete far left and confirmed, Approve last as the primary. onChange
// runs with true after a successful decision. onLater, if given, adds a
// "Decide later" button.
function memoryApprovalCard(m, onChange, onLater) {
  const decide = (call, okText) => async () => onChange(await runDecision(el, call, okText));
  const el = card({
    title: m.title,
    status: pill("Needs your approval", "warn"),
    body: [
      h("p", {}, m.description),
      h("p", { class: "hint" }, "Saved " + relTime(m.created_at) + " after the agent read outside content. The agent does not use it until you approve."),
    ],
    foot: [
      button("Delete", async () => { if (await memoryDelete(m)) onChange(true); }, "ghost danger"),
      h("span", { class: "spacer" }),
      onLater ? button("Decide later", onLater, "ghost") : null,
      button("Approve", decide(() => api("POST", "/api/memory/" + m.id + "/approve"), "Approved."), "primary"),
    ],
  });
  el.setAttribute("aria-label", "Approval request: " + m.title);
  return el;
}

// memorySettingsTab is the Settings > Memory tab: the suggestion switch and
// the number of suggestions per message, as two aligned setting rows with
// their explanations in help tooltips. Failed saves show inline, never as a
// toast alone.
async function memorySettingsTab(box) {
  const r = await api("GET", "/api/memory?status=active");
  if (!r.ok) { box.replaceChildren(loadErrorNotice("the memory settings", errMsg(r), () => memorySettingsTab(box))); return; }
  const d = r.data;
  const out = slotEl();
  const save = (enabled, n) => api("PUT", "/api/memory/settings", { enabled, suggestions: n });
  // countHint is the live line under the count row: it says why the select is
  // disabled while suggestions are off.
  const countHint = h("span", { class: "hint", hidden: d.enabled }, "Turn suggestions on to change this.");
  const sw = switchEl("Memory suggestions", d.enabled, async (on) => {
    const res = await save(on, d.suggestions);
    if (!res.ok) { failIn(out, errMsg(res)); return false; }
    d.enabled = on;
    pick.btn.disabled = !on;
    countHint.hidden = on;
    setSlot(out);
    toast(on ? "Suggestions are on." : "Suggestions are off. The agent can still search its memories.");
  }, ["Off", "On"]);
  const pick = select([1, 2, 3, 4, 5].map((n) => ({ value: String(n), label: String(n) })), String(d.suggestions), async (v) => {
    const res = await save(d.enabled, Number(v));
    if (!res.ok) { failIn(out, errMsg(res)); pick.value = String(d.suggestions); return; }
    d.suggestions = Number(v);
    setSlot(out);
    toast("Saved.");
  }, "Suggestions per message");
  pick.btn.disabled = !d.enabled;
  // Both settings are setting rows with the control on the right, so the
  // switch and the select line up.
  const countRow = settingRow("Suggestions per message", null, pick.el, "How many memories the agent may be told about with each message.");
  countRow.querySelector(".setting-text").append(countHint);
  box.replaceChildren(card({ title: "Suggestions", help: "With every message, Falco looks for memories that may matter and tells the agent about a few.",
    body: [out,
      settingRow("Suggest memories", null, sw.el, "When off, the agent only finds memories by searching."),
      countRow,
      h("p", { class: "notice info", role: "status" }, "Only your agent sees memories. Workers never do; the agent decides what to pass on.")],
    foot: [h("a", { class: "btn", href: "#/memory" }, "Open the Memory page")] }));
}

// memoryView is the Memory page: with no id, a title, a search and filter row
// and one page of memories as a table, with the waiting memories as approval
// cards above the list; with an id, that memory's details page; with
// #/memory/new, the add form; with #/memory/<id>/edit, the edit form.
async function memoryView(root, id, sub) {
  if (id === "new" && !sub) return memoryFormPage(root, null);
  if (id && sub === "edit") return memoryFormPage(root, id);
  if (id) return memoryDetailPage(root, id);
  const box = h("div", { class: "stack-lg" });
  let status = "active", offset = 0, lastQuery = "";
  const pages = pagerBar((n) => { offset = Math.max(0, n) * MEMORY_PAGE; load(); });
  const q = input("search", "", { maxlength: 100, placeholder: "Search by title or text", id: "memory-search" });
  const filter = select([{ value: "active", label: "Active" }, { value: "pending", label: "Waiting for approval" }, { value: "archived", label: "Archived" }],
    "active", (v) => { status = v; load(); }, "Show");
  const add = button("Add a memory", () => { location.hash = "#/memory/new"; }, "primary");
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
  const edit = (m) => { location.hash = "#/memory/" + m.id + "/edit"; };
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

  // untilOf says when a memory ends: the last day itself (the column head
  // already says "Until"), "Forever", or an Ended pill once the day has passed.
  const untilOf = (m) => memoryEnded(m) ? pill("Ended", "warn") : (m.expires_at ? memoryLastDay(m) : "Forever");

  // load fetches one page and redraws the table. A page past the end steps back.
  async function load() {
    const words = q.value.trim();
    if (words + "|" + status !== lastQuery) { offset = 0; lastQuery = words + "|" + status; }
    // The waiting memories are fetched alongside, so they can sit as approval
    // cards above the list; on the waiting list itself the rows carry the
    // decision, so no second fetch is made there.
    const waiting = status === "pending" ? Promise.resolve(null)
      : api("GET", "/api/memory?" + new URLSearchParams({ status: "pending", offset: "0" }).toString());
    const [r, pr] = await Promise.all([api("GET", "/api/memory?" + new URLSearchParams({ status, q: words, offset: String(offset) }).toString()), waiting]);
    if (!r.ok) { box.replaceChildren(loadErrorNotice("memories", errMsg(r), load)); return; }
    const list = r.data.memories || [];
    list.forEach(memoryCached);
    if (!list.length && offset > 0) { offset = Math.max(0, offset - MEMORY_PAGE); return load(); }
    // Nothing above the list renders a null child as text, so the conditional
    // pieces are collected and filtered before replaceChildren is called.
    const above = [];
    if (pr) {
      if (!pr.ok) {
        above.push(loadErrorNotice("waiting memories", errMsg(pr), load));
      } else {
        const pending = pr.data.memories || [];
        pending.forEach(memoryCached);
        if (pending.length) {
          above.push(h("div", { class: "stack" },
            sectionHead("Waiting for your approval", "Memories the agent saved after reading outside content.",
              h("span", { class: "count" }, String(pending.length), h("span", { class: "sr-only" }, " waiting"))),
            ...pending.map((m) => memoryApprovalCard(m, (ok) => { if (ok) load(); }))));
        }
      }
    }
    if (!list.length) {
      const narrowed = words || status !== "active";
      above.push(narrowed
        ? emptyState("layers", "No memories here", "Try other words, or show another list.")
        : emptyState("layers", "No memories yet", "Memories appear when you or the agent save one."));
      box.replaceChildren(...above);
      return;
    }
    const table = dataTable([
      { label: "Memory", cls: "main", cell: (m) => m.title },
      { label: "Recall when", cls: "text", cell: (m) => m.when_to_recall || "" },
      { label: "Outside content", cell: (m) => m.external ? stateIcon("alert", "Saved after the agent read outside content", "warn") : h("span", { class: "sr-only" }, "No") },
      { label: "Until", cls: "muted", cell: untilOf },
      { label: "Actions", cls: "actions", cell: actionsOf },
    ], list, { onOpen: (m) => { location.hash = "#/memory/" + m.id; }, caption: "Memories" });
    const total = (r.data.counts || {})[status];
    const hasNext = !!r.data.more;
    pages.set(offset / MEMORY_PAGE, (offset + 1) + "–" + (offset + list.length) + (!words && total ? " of " + total : ""), hasNext);
    table.append(pages.el);
    above.push(table);
    box.replaceChildren(...above);
  }
  let pause = null;
  q.addEventListener("input", () => { clearTimeout(pause); pause = setTimeout(load, 250); });
  await load();
  return () => clearTimeout(pause);
}
