// Falco web UI: the To-dos page (todos.js). It lists To-do groups and, at
// #/todos/<group id>, one group's tasks. The group create/edit form is its own
// page: #/todos/new creates a group and #/todos/<group id>/edit edits one. The
// task create/edit form is its own page too: #/todos/<group id>/new creates a
// task and #/todos/<group id>/<task id> edits one. Groups and tasks can be created, edited, reordered, archived and
// restored (editing un-archives, so the loop closes without the agent), and
// permanently deleted (with a confirmation, since that cannot be undone),
// move a task to another group, set recurrence and a task-native reminder,
// filter by text, status, owner, priority and archived state, page, pick
// prerequisites, and run bulk actions on a selection. Due times are entered as
// a local wall time plus an IANA zone (prefilled with the owner's saved zone)
// and resolved on the server; the row shows the due time in its zone without
// the zone name, and the task form page shows the full zoned time. A row's actions
// sit in one "more" menu, and prerequisite progress rides the small line under
// the task title. Both lists refresh in place: current rows stay visible while
// loading and a redraw happens only when the data changed. Overdue labels
// refresh about every 60 seconds while the page is open. Everything is built
// with textContent; layout and feedback rules are in
// docs/design-language.md.
"use strict";

const TODOS_PAGE = 20;

// REMIND_OPTIONS are the "nudge me before due" choices, in minutes. The
// reminder is claimed before delivery and lands in the notification bell, not
// in a conversation. A crash between claim and delivery can lose the nudge;
// a hook that fails after delivering can deliver it again.
const REMIND_OPTIONS = [
  { value: 0, label: "No reminder" },
  { value: 15, label: "15 min before" },
  { value: 30, label: "30 min before" },
  { value: 60, label: "1 hour before" },
  { value: 180, label: "3 hours before" },
  { value: 360, label: "6 hours before" },
  { value: 720, label: "12 hours before" },
  { value: 1440, label: "1 day before" },
  { value: 2880, label: "2 days before" },
  { value: 10080, label: "1 week before" },
];

// RECUR_OPTIONS are the repeat rules; completing a repeating task adds the
// next occurrence to the same group.
const RECUR_OPTIONS = [
  { value: "", label: "Does not repeat" },
  { value: "daily", label: "Daily" },
  { value: "weekly", label: "Weekly" },
  { value: "monthly", label: "Monthly" },
];

// PRIORITY_WORDS maps a stored priority to the word the filters and the task
// form use, so a raw enum never reaches a cell.
const PRIORITY_WORDS = { low: "Low", normal: "Normal", high: "High" };

// zoneOffsetMinutes returns the offset of an IANA zone at a UTC instant, in
// minutes, using Intl (no network). An unknown zone name makes Intl throw; the
// catch answers null instead, so the caller can say so in words.
function zoneOffsetMinutes(zone, date) {
  let parts;
  try {
    parts = new Intl.DateTimeFormat("en-US", { timeZone: zone, hourCycle: "h23", year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit" }).formatToParts(date);
  } catch (e) {
    return null;
  }
  const get = (t) => Number(parts.find((p) => p.type === t).value);
  const asUTC = Date.UTC(get("year"), get("month") - 1, get("day"), get("hour"), get("minute"), get("second"));
  return Math.round((asUTC - date.getTime()) / 60000);
}

// resolveLocalPreview interprets a wall time in a zone for the form's preview
// line. It returns null when the wall time does not exist in that zone (a
// clock-change gap); the server rejects those too.
function resolveLocalPreview(local, zone) {
  const wall = Date.UTC(+local.slice(0, 4), +local.slice(5, 7) - 1, +local.slice(8, 10), +local.slice(11, 13), +local.slice(14, 16), 0);
  let off = zoneOffsetMinutes(zone, new Date(wall));
  let utc = wall - off * 60000;
  if (zoneOffsetMinutes(zone, new Date(utc)) !== off) {
    off = zoneOffsetMinutes(zone, new Date(utc));
    utc = wall - off * 60000;
  }
  // Round-trip: the wall time must read back the same in the zone.
  const back = new Date(utc + zoneOffsetMinutes(zone, new Date(utc)) * 60000);
  if (back.getUTCFullYear() !== +local.slice(0, 4) || back.getUTCMonth() !== +local.slice(5, 7) - 1 ||
    back.getUTCDate() !== +local.slice(8, 10) || back.getUTCHours() !== +local.slice(11, 13) || back.getUTCMinutes() !== +local.slice(14, 16)) {
    return null; // gap: no such local time
  }
  return new Date(utc);
}

// fmtDue renders a stored due instant in its display zone. withZone false drops
// the zone name for the narrow table cell; the edit dialog keeps the full
// zoned time.
function fmtDue(dueAt, zone, withZone) {
  if (!dueAt) return "";
  const d = new Date(dueAt);
  const z = zone || "UTC";
  try {
    const s = new Intl.DateTimeFormat("en-GB", { timeZone: z, hourCycle: "h23", year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }).format(d);
    return withZone === false ? s : s + " " + z;
  } catch (e) {
    const s = d.toISOString().replace("T", " ").slice(0, 16);
    return withZone === false ? s : s + " UTC";
  }
}

// toLocalInput renders a stored instant as a datetime-local value in its zone.
function toLocalInput(dueAt, zone) {
  const d = new Date(dueAt);
  const z = zone || "UTC";
  try {
    const parts = new Intl.DateTimeFormat("en-CA", { timeZone: z, hourCycle: "h23", year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" }).formatToParts(d);
    const get = (t) => parts.find((p) => p.type === t).value;
    return get("year") + "-" + get("month") + "-" + get("day") + "T" + get("hour") + ":" + get("minute");
  } catch (e) {
    return d.toISOString().slice(0, 16);
  }
}

// debounce delays a handler.
function debounce(fn, ms) {
  let t = null;
  return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); };
}

// statusPill maps a task state to a word plus a pill kind, never colour alone.
// An overdue task keeps its real status word and adds a separate "Overdue" pill
// beside it, so the lateness never hides the state.
function statusPill(t) {
  let p;
  if (t.archived) p = pill("Archived", "");
  else if (t.status === "completed") p = pill("Completed", "ok");
  else if (t.status === "cancelled") p = pill("Cancelled", "");
  else if (t.status === "in_progress") p = pill("In progress", "info");
  else p = pill("Open", "info");
  return t.overdue && !t.archived ? h("span", { class: "row" }, p, pill("Overdue", "bad")) : p;
}

// remindLabel renders a reminder offset for a row's secondary line.
function remindLabel(min) {
  if (!min) return "";
  const opt = REMIND_OPTIONS.find((o) => o.value === min);
  return (opt ? opt.label : min + " min") + " before due";
}

// recurWord maps a stored repeat rule to the word the form's Repeat field
// uses, so a raw enum never reaches a row.
function recurWord(v) {
  const opt = RECUR_OPTIONS.find((o) => o.value === v);
  return opt ? opt.label : v;
}

// subFacts is the one small secondary line under a task's name: owner, repeat
// rule, reminder and prerequisite progress, so the row says what the task is
// without opening it. It returns the parts; the row joins them with middots.
// Prerequisites never block completion, so a completed task with unmet ones
// says so in plain words instead of staying silent.
function subFacts(t) {
  const parts = [t.owner || "Unassigned"];
  if (t.recurrence) parts.push("Repeats " + recurWord(t.recurrence));
  const r = remindLabel(t.remind_before);
  if (r) parts.push(r);
  const n = (t.prereqs || []).length;
  if (n) {
    const done = t.prereqs_done || 0;
    parts.push(done + " of " + n + " done");
    if (t.status === "completed" && done < n) parts.push(pill("Unmet", "warn"));
  }
  return parts;
}

// joinSub joins the secondary line's parts with middots, keeping pills as nodes.
function joinSub(parts) {
  const out = [];
  parts.forEach((p, i) => { if (i) out.push(" · "); out.push(p); });
  return out;
}

// archiveToast is the one wording for archive and restore results, shared by
// the group list, the task rows and the group page, so the same action says
// the same thing everywhere. what is the noun: "Group" or "Task".
function archiveToast(what, arch) {
  toast(arch
    ? what + " archived. Hidden from the active list and search; nothing was deleted."
    : what + " restored. Back in the active list and search.", "ok");
}

// moveToast maps a boundary error to a plain sentence.
function moveErrMsg(r, dir) {
  const msg = errMsg(r);
  if (msg.includes("boundary")) return "Already at the " + (dir === "up" ? "top" : "bottom") + " of the list.";
  return msg;
}

// todosView shows the To-dos page: the group list, one group's tasks at
// #/todos/<group id>, the group form at #/todos/new (create) and
// #/todos/<group id>/edit (edit), or the task form at #/todos/<group id>/new
// (create) and #/todos/<group id>/<task id> (edit). Group and task ids are
// numeric, so the words "new" and "edit" never collide with a real id. It
// returns a cleanup function that stops the overdue timer.
async function todosView(root, groupID, taskID) {
  let ownerZone = "";
  try {
    const r = await api("GET", "/api/instructions");
    if (r.ok && r.data.timezone) ownerZone = r.data.timezone;
  } catch (e) { /* UTC fallback below */ }
  if (!ownerZone) ownerZone = "UTC";
  if (groupID === "new" && !taskID) return groupFormPage(root, null);
  if (groupID && taskID === "edit") return groupFormPage(root, groupID);
  if (groupID && taskID) return taskFormPage(root, groupID, taskID, ownerZone);
  if (groupID) return groupDetailView(root, groupID, ownerZone);
  return groupsView(root, ownerZone);
}

// groupsView lists the To-do groups with search, an archived filter, paging
// and per-row reorder, edit, archive and restore actions. The number of groups
// sits as a .count badge in the Groups section head. Rows stay visible
// while loading, swap only on success, and redraw only when the data changed.
async function groupsView(root, ownerZone) {
  let offset = 0, total = 0, more = false;
  let lastSig = "";
  let q = "", archived = "active";
  // The count lives in the section-head badge now, so this live region is
  // screen-reader only: it announces the first load and stays out of the
  // layout, because a visible line that appears and clears on every refresh
  // would shift the list (the rows themselves stay in place while loading).
  const status = h("p", { class: "sr-only", role: "status", "aria-live": "polite" });
  const listBox = h("div", { class: "stack" });
  const errBox = h("div", {});
  const pager = pagerBar((page) => { offset = page * TODOS_PAGE; load(); });

  const qInput = input("search", "", { placeholder: "Search groups", "aria-label": "Search groups" });
  qInput.addEventListener("input", debounce(() => { q = qInput.value.trim(); offset = 0; load(); }, 300));
  const archSelect = select(
    [{ value: "active", label: "Active" }, { value: "archived", label: "Archived" }, { value: "all", label: "All" }],
    archived, (v) => { archived = v; offset = 0; load(); }, "Show");
  const newBtn = button("New group", () => { location.hash = "#/todos/new"; }, "primary");

  // groupsHead draws the Groups section head with the number of groups as a
  // neutral .count badge beside the title, so the count never floats as bare
  // text (the Library Files head follows the same pattern). The word "group"
  // is screen-reader only.
  function groupsHead(n) {
    const head = sectionHead("Groups");
    head.querySelector("h2").append(h("span", { class: "count" },
      String(n), h("span", { class: "sr-only" }, n === 1 ? " group" : " groups")));
    return head;
  }

  // load fetches one page of groups. The refresh policy (shared with the group
  // detail): the current rows stay visible while loading, they swap only on
  // success, a failure keeps them and offers Retry, and a redraw is skipped
  // when nothing changed.
  async function load() {
    if (!listBox.childNodes.length) status.textContent = "Loading…";
    errBox.replaceChildren();
    const r = await api("GET", "/api/todos/groups?limit=" + TODOS_PAGE + "&offset=" + offset +
      "&q=" + encodeURIComponent(q) + "&archived=" + encodeURIComponent(archived));
    if (!r.ok) {
      status.textContent = "";
      errBox.append(h("p", { class: "notice bad", role: "alert" }, errMsg(r) + " "),
        button("Retry", load, "small", {}));
      return;
    }
    total = r.data.total; more = r.data.more;
    const groups = r.data.groups || [];
    const sig = JSON.stringify([total, more, groups, q, archived, offset]);
    if (sig === lastSig) { status.textContent = ""; return; }
    lastSig = sig;
    if (!groups.length) {
      const msg = archived === "archived" ? ["No archived groups", "Archived groups appear here and can be restored."]
        : q ? ["No groups match", "Try a different search."]
        : ["No groups yet", "Create a group to plan tasks in."];
      const box = emptyState("checks", msg[0], msg[1]);
      if (!q && archived === "active") box.append(button("New group", () => { location.hash = "#/todos/new"; }, "primary"));
      listBox.replaceChildren(groupsHead(total), box);
    } else {
      listBox.replaceChildren(groupsHead(total), dataTable(
        [
          { label: "Group", cls: "main", cell: (g) => h("a", { href: "#/todos/" + g.id }, g.name) },
          { label: "Description", cls: "text", cell: (g) => g.description || "" },
          { label: "Status", cell: (g) => pill(g.archived ? "Archived" : "Active", g.archived ? "" : "ok") },
          { label: "Updated", cls: "muted", cell: (g) => relTime(g.updated_at) },
          { label: "Actions", cls: "actions", cell: (g) => groupActions(g) },
        ],
        groups, { caption: "To-do groups" }));
    }
    status.textContent = "";
    pager.set(offset / TODOS_PAGE, (offset + 1) + "–" + Math.min(offset + groups.length, total) + " of " + total, more);
  }

  function groupActions(g) {
    const acts = [];
    if (!g.archived) {
      acts.push(iconButton("up", "Move " + g.name + " up", () => move(g.id, "up")));
      acts.push(iconButton("down", "Move " + g.name + " down", () => move(g.id, "down")));
    }
    acts.push(iconButton("edit", "Edit " + g.name, () => { location.hash = "#/todos/" + g.id + "/edit"; }));
    if (g.archived) acts.push(iconButton("retry", "Restore " + g.name, () => archiveRestore(g.id, false)));
    else acts.push(iconButton("archive", "Archive " + g.name, () => archiveGroup(g)));
    acts.push(iconButton("trash", "Delete " + g.name, () => deleteGroup(g), "danger"));
    return acts;
  }

  async function move(id, dir) {
    const r = await api("POST", "/api/todos/groups/" + id + "/move", { direction: dir });
    if (!r.ok) { toast(moveErrMsg(r, dir), errMsg(r).includes("boundary") ? "info" : "bad"); return; }
    load();
  }

  async function archiveGroup(g) {
    const ok = await confirmDialog("Archive " + g.name + "?",
      "The group and its tasks are hidden from the active list and search. Everything stays and can be restored; nothing is deleted.", "Archive", true);
    if (!ok) return;
    await archiveRestore(g.id, true);
  }

  async function archiveRestore(id, arch) {
    const r = await api("POST", "/api/todos/groups/" + id + (arch ? "/archive" : "/restore"), {});
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    archiveToast("Group", arch);
    load();
  }

  // deleteGroup permanently removes the group with all its tasks, after a
  // confirmation that says the deletion cannot be undone.
  async function deleteGroup(g) {
    const ok = await confirmDialog("Delete " + g.name + "?",
      "The group and all its tasks are permanently deleted. This cannot be undone; archiving keeps everything restorable.", "Delete", true);
    if (!ok) return;
    const r = await api("DELETE", "/api/todos/groups/" + g.id);
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Group deleted.", "ok");
    load();
  }

  root.replaceChildren(
    h("div", { class: "page" },
      pageHead("To-dos", "Personal task groups you and the chat agent plan in. Separate from worker Tasks and Timers.", newBtn),
      h("div", { class: "toolbar", role: "group", "aria-label": "Group filters" },
        h("div", { class: "grow" }, field("Search groups", qInput)),
        field("Show", archSelect.el)),
      status, errBox, listBox, pager.el));
  await load();
  return () => { /* no timers on this view */ };
}

// groupFormPage shows the create/edit form for one group on its own page:
// #/todos/new creates a group and #/todos/<group id>/edit edits one. A back
// link returns to the group list (create) or the group's tasks (edit). Saving
// an archived group with the switch off restores it; a stale updated_at is a
// 409 and keeps the entered values. Creating goes to the new group's page.
async function groupFormPage(root, gid) {
  const editing = gid !== null;
  const backHash = editing ? "#/todos/" + gid : "#/todos";
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  const back = h("a", { class: "back", href: backHash }, icon("back"),
    h("span", {}, editing ? "Back to the group" : "All groups"));
  let g = null;
  if (editing) {
    const r = await api("GET", "/api/todos/groups/" + gid);
    if (!r.ok) {
      page.replaceChildren(back, h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
      return () => {};
    }
    g = r.data;
  }
  const name = input("text", g ? g.name : "", { maxlength: 480, required: true });
  const desc = textarea(g ? g.description : "", 3, { maxlength: 2000 });
  const arch = g ? switchEl("Archived", g.archived, null, ["Active", "Archived"]) : null;
  const err = h("p", { class: "notice bad", role: "alert", hidden: true });
  const saveBtn = h("button", { type: "submit", class: "btn primary" }, g ? "Save group" : "Create group");
  const form = h("form", { class: "stack" },
    field("Name", name),
    field("Description", desc, "Optional, up to 2,000 bytes."),
    arch ? field("Archived", arch.el, "Archived groups and their tasks are hidden from the active list and search; turn this off to restore.") : null,
    err,
    h("div", { class: "row end" },
      button("Cancel", () => { location.hash = backHash; }, "ghost"),
      saveBtn));
  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    err.hidden = true;
    const body = { name: name.value, description: desc.value };
    if (g) {
      body.updated_at = g.updated_at;
      if (arch.value !== g.archived) body.archived = arch.value;
    }
    saveBtn.disabled = true;
    const r = g ? await api("PUT", "/api/todos/groups/" + g.id, body)
      : await api("POST", "/api/todos/groups", body);
    saveBtn.disabled = false;
    if (!r.ok) {
      err.textContent = r.status === 409
        ? "This group changed since you read it; the form keeps your values. Reload to start over."
        : errMsg(r);
      err.hidden = false;
      return;
    }
    toast(g ? "Group saved." : "Group created.", "ok");
    location.hash = g ? "#/todos/" + g.id : "#/todos/" + r.data.id;
  });
  page.replaceChildren(back,
    pageHead(g ? "Edit group" : "New group",
      g ? "Rename it, change its description or archive it." : "A named place for the tasks you and the agent plan in.", null),
    form);
  setTimeout(() => name.focus(), 0);
  return () => {};
}

// groupDetailView shows one group's tasks: a back link, the group's name as the
// page title with one main action and a one-line lede, one encapsulated toolbar
// with every filter, a paged table with selection, bulk actions, reorder,
// archive/restore, move to another group, and the overdue refresh. The task
// count sits as a .count badge in the Tasks section head, and the create/edit
// form is its own page (#/todos/<group id>/new, #/todos/<group id>/<task id>).
// Row actions sit in one "more" menu per row, and prerequisite progress rides
// the small line under the task title.
async function groupDetailView(root, gid, ownerZone) {
  let offset = 0, total = 0, more = false;
  let lastSig = "";
  let q = "", statusF = "", ownerF = "", priorityF = "", archived = "active";
  let group = null;
  let pageTasks = [];
  const selected = new Set();
  let headCb = null;

  // Screen-reader-only live region, as in the group list: the count lives in
  // the Tasks section-head badge, and a visible loading line would shift the
  // list on every refresh (the 60 s overdue tick included).
  const status = h("p", { class: "sr-only", role: "status", "aria-live": "polite" });
  const listBox = h("div", { class: "stack" });
  const errBox = h("div", {});
  const headBox = h("div", { class: "stack" });
  const pager = pagerBar((page) => { offset = page * TODOS_PAGE; load(); });

  const qInput = input("search", "", {});
  qInput.addEventListener("input", debounce(() => { q = qInput.value.trim(); offset = 0; load(); }, 300));
  const statusSelect = select(
    [{ value: "", label: "Any status" }, { value: "open", label: "Open" }, { value: "in_progress", label: "In progress" }, { value: "completed", label: "Completed" }, { value: "cancelled", label: "Cancelled" }],
    statusF, (v) => { statusF = v; offset = 0; load(); }, "Status");
  const ownerCombo = combo("", { placeholder: "Any owner" });
  ownerCombo.input.addEventListener("input", debounce(() => { ownerF = ownerCombo.value; offset = 0; load(); }, 300));
  const prioritySelect = select(
    [{ value: "", label: "Any priority" }, { value: "low", label: "Low" }, { value: "normal", label: "Normal" }, { value: "high", label: "High" }],
    priorityF, (v) => { priorityF = v; offset = 0; load(); }, "Priority");
  const archSelect = select(
    [{ value: "active", label: "Active" }, { value: "archived", label: "Archived" }, { value: "all", label: "All" }],
    archived, (v) => { archived = v; offset = 0; load(); }, "Show");
  // New task opens the create form on its own page.
  const newBtn = button("New task", () => { location.hash = "#/todos/" + gid + "/new"; }, "primary");

  // Bulk selection bar: hidden until at least one row is ticked. Like the chat
  // select-mode panel, a header row holds the count and a bordered Clear, and
  // the action row below shows only what fits the picked tasks.
  const selCount = h("p", { class: "bulk-count", "aria-live": "polite" }, "");
  const selActions = h("div", { class: "bulk-actions" });
  const selBar = h("div", { class: "bulk-bar", role: "group", "aria-label": "Actions on the selected tasks", hidden: true },
    h("div", { class: "bulk-top" },
      selCount,
      button("Clear", () => { selected.clear(); refreshSel(); }, "small")),
    selActions);

  // refreshSel shows the bar when something is picked and rebuilds its actions:
  // Archive for active tasks, Restore for archived ones — a uniform selection
  // never shows both.
  function refreshSel() {
    selBar.hidden = selected.size === 0;
    selCount.textContent = selected.size + (selected.size === 1 ? " task selected" : " tasks selected");
    const picked = pageTasks.filter((t) => selected.has(t.id));
    const acts = [];
    if (picked.some((t) => !t.archived)) acts.push(button("Archive", () => bulk("archive"), "small"));
    if (picked.some((t) => t.archived)) acts.push(button("Restore", () => bulk("restore"), "small"));
    acts.push(button("Move to group…", moveSelectedToGroup, "small ghost"));
    acts.push(button("Mark completed", () => bulk("status", { status: "completed" }), "small ghost"));
    selActions.replaceChildren(...acts);
    if (headCb) {
      headCb.checked = pageTasks.length > 0 && pageTasks.every((t) => selected.has(t.id));
      headCb.indeterminate = selected.size > 0 && !headCb.checked;
    }
  }

  // load fetches the group and one page of its tasks. Same refresh policy as
  // the group list: current rows stay while loading, swap only on success, a
  // failure keeps them with a Retry notice, and an unchanged signature skips
  // the redraw so the 60 s overdue refresh never rebuilds the page under the
  // user.
  async function load() {
    if (!listBox.childNodes.length) status.textContent = "Loading…";
    errBox.replaceChildren();
    const [gr, tr] = await Promise.all([
      api("GET", "/api/todos/groups/" + gid),
      api("GET", "/api/todos/groups/" + gid + "/tasks?limit=" + TODOS_PAGE + "&offset=" + offset +
        "&q=" + encodeURIComponent(q) + "&status=" + encodeURIComponent(statusF) +
        "&owner=" + encodeURIComponent(ownerF) + "&priority=" + encodeURIComponent(priorityF) +
        "&archived=" + encodeURIComponent(archived)),
    ]);
    if (!gr.ok || !tr.ok) {
      status.textContent = "";
      const r = !gr.ok ? gr : tr;
      errBox.append(h("p", { class: "notice bad", role: "alert" }, errMsg(r) + " "),
        button("Retry", load, "small", {}));
      return;
    }
    group = gr.data;
    total = tr.data.total; more = tr.data.more;
    pageTasks = tr.data.tasks || [];
    const sig = JSON.stringify([group, total, more, pageTasks, q, statusF, ownerF, priorityF, archived, offset]);
    if (sig === lastSig) { status.textContent = ""; return; }
    lastSig = sig;
    // Keep the selection to tasks that still exist on this page view.
    for (const id of [...selected]) if (!pageTasks.some((t) => t.id === id)) selected.delete(id);
    refreshSel();
    renderHead();
    if (!pageTasks.length) {
      const msg = archived === "archived" ? ["No archived tasks", "Archived tasks appear here and can be restored."]
        : q || statusF || ownerF || priorityF ? ["No tasks match", "Try clearing the filters."]
        : ["No tasks yet", "Add the first task to this group."];
      const box = emptyState("checks", msg[0], msg[1]);
      if (!q && !statusF && !ownerF && !priorityF && archived === "active") box.append(button("New task", () => { location.hash = "#/todos/" + gid + "/new"; }, "primary"));
      listBox.replaceChildren(box);
    } else {
      const wrap = dataTable(
        [
          { label: "Select", cell: (t) => rowCheckbox(t) },
          { label: "Task", cls: "main", cell: (t) => h("div", {}, h("span", {}, t.title), h("div", { class: "sub" }, joinSub(subFacts(t)))) },
          { label: "Status", cell: (t) => statusPill(t) },
          { label: "Priority", cls: "muted", cell: (t) => PRIORITY_WORDS[t.priority] || t.priority },
          { label: "Due", cls: "muted", cell: (t) => fmtDue(t.due_at, t.due_zone || ownerZone, false) },
          { label: "Actions", cls: "actions", cell: (t) => taskActions(t) },
        ],
        pageTasks, { caption: "Tasks in " + (group.name || "group") });
      // The first header cell becomes a select-all-on-this-page checkbox.
      const th = wrap.querySelector("thead th");
      if (th) {
        headCb = h("input", { type: "checkbox", "aria-label": "Select all tasks on this page" });
        headCb.addEventListener("change", () => {
          for (const t of pageTasks) {
            if (headCb.checked) selected.add(t.id); else selected.delete(t.id);
          }
          refreshSel();
        });
        th.replaceChildren(headCb);
        refreshSel();
      }
      listBox.replaceChildren(wrap);
    }
    status.textContent = "";
    pager.set(offset / TODOS_PAGE, (offset + 1) + "–" + Math.min(offset + pageTasks.length, total) + " of " + total, more);
  }

  function rowCheckbox(t) {
    const cb = h("input", { type: "checkbox", "aria-label": "Select " + t.title });
    cb.checked = selected.has(t.id);
    cb.addEventListener("change", () => {
      if (cb.checked) selected.add(t.id); else selected.delete(t.id);
      refreshSel();
    });
    return cb;
  }

  // renderHead draws the page head — the group's name as the title, a one-line
  // lede and the actions: the group's own Archive (or Restore), Edit group and
  // Delete group beside the one main action, New task, which stays last as the
  // primary. Under it sits the archived notice directly under the head (a
  // notice that describes the page sits above the toolbar), then the Tasks
  // section head with the task count as a .count badge. It runs after every
  // load so the name, description, count and archive state stay current.
  function renderHead() {
    if (!group) { headBox.replaceChildren(); return; }
    const actions = h("div", { class: "row" },
      group.archived
        ? button("Restore group", () => archiveRestoreGroup(true), "ghost")
        : button("Archive group", () => archiveRestoreGroup(false), "ghost"),
      button("Edit group", () => { location.hash = "#/todos/" + group.id + "/edit"; }, ""),
      button("Delete group", () => deleteGroup(), "ghost danger"),
      newBtn);
    const tasksHead = sectionHead("Tasks");
    tasksHead.querySelector("h2").append(h("span", { class: "count" },
      String(total), h("span", { class: "sr-only" }, total === 1 ? " task" : " tasks")));
    // Native replaceChildren renders a null child as the text "null", so the
    // conditional archived notice is filtered out of the child list instead.
    headBox.replaceChildren(...[
      pageHead(group.name, group.description || "Tasks in this group.", actions),
      group.archived
        ? h("p", { class: "notice warn" }, "This group is archived: its tasks are hidden from the active list and search. Restore the group to bring everything back; nothing was deleted.")
        : null,
      tasksHead,
    ].filter(Boolean));
  }

  // taskActions is the one "more" menu per row — reorder (active tasks only),
  // edit (on the task's own page), archive or restore, and permanent delete —
  // so the row stays narrow at any width.
  function taskActions(t) {
    const items = [];
    if (!t.archived) {
      items.push({ label: "Move up", icon: "up", onclick: () => move(t.id, "up") });
      items.push({ label: "Move down", icon: "down", onclick: () => move(t.id, "down") });
    }
    items.push({ label: "Edit", icon: "edit", onclick: () => { location.hash = "#/todos/" + (t.group_id || gid) + "/" + t.id; } });
    if (t.archived) items.push({ label: "Restore", icon: "retry", onclick: () => archiveRestore(t.id, false) });
    else items.push({ label: "Archive", icon: "archive", onclick: () => archiveTask(t) });
    items.push({ label: "Delete", icon: "trash", danger: true, onclick: () => deleteTask(t) });
    return menuButton("more", "Actions for " + t.title, items);
  }

  async function move(id, dir) {
    const r = await api("POST", "/api/todos/tasks/" + id + "/move", { direction: dir });
    if (!r.ok) { toast(moveErrMsg(r, dir), errMsg(r).includes("boundary") ? "info" : "bad"); return; }
    load();
  }

  async function archiveTask(t) {
    const ok = await confirmDialog("Archive " + t.title + "?",
      "The task is hidden from the active list and search. It stays and can be restored; nothing is deleted.", "Archive", true);
    if (!ok) return;
    await archiveRestore(t.id, true);
  }

  async function archiveRestore(id, arch) {
    const r = await api("POST", "/api/todos/tasks/" + id + (arch ? "/archive" : "/restore"), {});
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    archiveToast("Task", arch);
    load();
  }

  // deleteTask permanently removes one task after a confirmation.
  async function deleteTask(t) {
    const ok = await confirmDialog("Delete " + t.title + "?",
      "The task is permanently deleted. This cannot be undone; archiving keeps it restorable.", "Delete", true);
    if (!ok) return;
    const r = await api("DELETE", "/api/todos/tasks/" + t.id);
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Task deleted.", "ok");
    load();
  }

  // archiveRestoreGroup archives the group (with a confirmation) or restores
  // it; archiving returns to the group list, restoring reloads this page.
  async function archiveRestoreGroup(restore) {
    if (!restore) {
      const ok = await confirmDialog("Archive " + (group ? group.name : "this group") + "?",
        "The group and its tasks are hidden from the active list and search. Everything stays and can be restored.", "Archive", true);
      if (!ok) return;
    }
    const r = await api("POST", "/api/todos/groups/" + gid + (restore ? "/restore" : "/archive"), {});
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    archiveToast("Group", !restore);
    if (!restore) { location.hash = "#/todos"; return; }
    load();
  }

  // deleteGroup permanently removes this group with all its tasks, then
  // returns to the group list.
  async function deleteGroup() {
    const ok = await confirmDialog("Delete " + (group ? group.name : "this group") + "?",
      "The group and all its " + total + " " + (total === 1 ? "task is" : "tasks are") + " permanently deleted. This cannot be undone; archiving keeps everything restorable.", "Delete", true);
    if (!ok) return;
    const r = await api("DELETE", "/api/todos/groups/" + gid);
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Group deleted.", "ok");
    location.hash = "#/todos";
  }

  // bulk runs one action on every selected id through the bulk endpoint and
  // reports per-id failures without stopping the rest.
  async function bulk(action, extra) {
    const ids = [...selected];
    if (!ids.length) return;
    if (action === "archive") {
      const ok = await confirmDialog("Archive " + ids.length + (ids.length === 1 ? " task" : " tasks") + "?",
        "They are hidden from the active list and search, and every one stays restorable. Nothing is deleted.", "Archive", true);
      if (!ok) return;
    }
    const r = await api("POST", "/api/todos/tasks/bulk", Object.assign({ action, ids }, extra || {}));
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    const done = r.data.done || 0;
    const failed = (r.data.failed || []).length;
    selected.clear();
    refreshSel();
    const verb = { archive: "Archived", restore: "Restored", move_group: "Moved", status: "Marked completed" }[action] || "Updated";
    toast(verb + " " + done + (done === 1 ? " task" : " tasks") + (failed ? "; " + failed + " could not be done" : "") + ".",
      failed ? "warn" : "ok");
    lastSig = ""; // the selection changed, so redraw even if the data did not
    load();
  }

  // moveSelectedToGroup opens a radio-list dialog of the other active groups
  // (never a dropdown) and moves the selection there.
  async function moveSelectedToGroup() {
    const ids = [...selected];
    if (!ids.length) return;
    const r = await api("GET", "/api/todos/groups?limit=50&archived=active");
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    const opts = (r.data.groups || []).filter((g) => g.id !== gid);
    if (!opts.length) { toast("No other active group to move to.", "info"); return; }
    const picked = await openDialog("Move " + ids.length + (ids.length === 1 ? " task" : " tasks") + " to…", (done) => {
      let sel = null;
      const moveBtn = button("Move", () => done(sel), "primary", { disabled: true });
      const list = h("div", { class: "dest-list", role: "radiogroup", "aria-label": "Target group" });
      for (const g of opts) {
        const radio = h("input", { type: "radio", name: "todo-move-dest", value: g.id, "aria-label": g.name });
        const row = h("label", { class: "dest" }, radio, h("span", { class: "dest-name" }, g.name));
        radio.addEventListener("change", () => {
          sel = g.id;
          moveBtn.disabled = false;
          for (const other of list.children) other.classList.toggle("on", other.contains(radio));
        });
        list.append(row);
      }
      return h("div", { class: "dialog-body" },
        h("fieldset", { class: "dest-set" }, h("legend", {}, "Choose a group"), list),
        dialogFoot(button("Cancel", () => done(null), "ghost"), moveBtn));
    });
    if (!picked) return;
    await bulk("move_group", { group_id: picked });
  }

  // backLink goes back to the group list, above the page head (the tasks.js
  // pattern), so the head's action slot keeps the one main action.
  function backLink() { return h("a", { class: "back", href: "#/todos" }, icon("back"), h("span", {}, "All groups")); }

  root.replaceChildren(
    h("div", { class: "page" },
      backLink(),
      headBox,
      h("div", { class: "toolbar cols", role: "group", "aria-label": "Task filters" },
        h("div", { class: "toolbar-row" },
          h("div", { class: "grow" }, field("Search tasks", qInput)),
          field("Show", archSelect.el)),
        h("div", { class: "toolbar-row" },
          field("Status", statusSelect.el),
          field("Owner", ownerCombo.el),
          field("Priority", prioritySelect.el))),
      selBar,
      status, errBox, listBox, pager.el));

  // Owner suggestions come from the group's tasks, so the combo helps without
  // inventing labels.
  api("GET", "/api/todos/groups/" + gid + "/tasks?limit=50&archived=all").then((r) => {
    if (!r.ok) return;
    const owners = [...new Set((r.data.tasks || []).map((t) => t.owner).filter(Boolean))];
    ownerCombo.setOptions(owners.map((o) => ({ value: o, label: o })), "");
  });

  await load();
  // Overdue labels are derived at serve time, so refresh them about every 60 s
  // while the page is open; the interval stops on route cleanup.
  const timer = setInterval(() => { if (!document.hidden) load(); }, 60000);
  return () => clearInterval(timer);
}

// taskFormPage shows the create/edit form for one task on its own page:
// #/todos/<group id>/new creates a task and #/todos/<group id>/<task id> edits
// one. A back link returns to the group's task list. The form is a single
// column of fields — no side-by-side field rows, whose bottom alignment
// staggered the labels — with the due time's live preview in human words, the
// repeat rule, the reminder, the group (changing it moves the task; an
// archived current group is appended to the choices), the archived switch
// (editing un-archives) and the same-group prerequisite picker. Cancel and
// the save button sit in a right-aligned row at the end; saving returns to
// the group the task ends up in.
async function taskFormPage(root, gid, taskID, ownerZone) {
  const editing = taskID !== "new";
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  // Load the task (when editing), then its group and the active groups for
  // the group picker. A failed load shows a notice with the way back, never
  // a half-built form.
  const taskR = editing ? await api("GET", "/api/todos/tasks/" + taskID) : null;
  if (editing && !taskR.ok) {
    page.replaceChildren(h("a", { class: "back", href: "#/todos/" + gid }, icon("back"), h("span", {}, "Back to the group")),
      h("p", { class: "notice bad", role: "alert" }, errMsg(taskR)));
    return () => {};
  }
  const t = editing ? taskR.data : null;
  const groupID = editing ? (t.group_id || gid) : gid;
  const [groupR, groupsR] = await Promise.all([
    api("GET", "/api/todos/groups/" + groupID),
    api("GET", "/api/todos/groups?limit=50&archived=active"),
  ]);
  const group = groupR.ok ? groupR.data : null;
  const back = h("a", { class: "back", href: "#/todos/" + groupID }, icon("back"),
    h("span", {}, group && group.name ? "Back to " + group.name : "Back to the group"));
  if (!group) {
    page.replaceChildren(back, h("p", { class: "notice bad", role: "alert" }, errMsg(groupR)));
    return () => {};
  }
  const groups = groupsR.ok ? (groupsR.data.groups || []) : [group];
  const title = input("text", t ? t.title : "", { maxlength: 800, required: true });
  const desc = textarea(t ? t.description : "", 3, { maxlength: 8000 });
  const owner = input("text", t ? (t.owner || "") : "", { maxlength: 400, placeholder: "Unassigned" });
  const priority = select([{ value: "normal", label: "Normal" }, { value: "low", label: "Low" }, { value: "high", label: "High" }], t ? t.priority : "normal", null, "Priority");
  const statusSel = select([{ value: "open", label: "Open" }, { value: "in_progress", label: "In progress" }, { value: "completed", label: "Completed" }, { value: "cancelled", label: "Cancelled" }], t ? t.status : "open", null, "Status");
  // Prerequisite picker state is declared before the group select so its
  // change callback can clear the picked set (prereqs cannot cross groups).
  const selected = new Set(t && t.prereqs ? t.prereqs : []);
  const prereqBox = h("div", { class: "stack" });
  function loadPrereqs(forGroup) {
    prereqBox.replaceChildren(h("p", { class: "hint" }, "Loading…"));
    api("GET", "/api/todos/groups/" + forGroup + "/tasks?limit=50&archived=active").then((r) => {
      prereqBox.replaceChildren();
      if (!r.ok) { prereqBox.append(h("p", { class: "notice bad" }, errMsg(r))); return; }
      const opts = (r.data.tasks || []).filter((o) => !editing || o.id !== t.id);
      if (!opts.length) { prereqBox.append(h("p", { class: "hint" }, "No other active tasks in this group.")); return; }
      for (const o of opts) {
        const cb = h("input", { type: "checkbox" });
        cb.checked = selected.has(o.id);
        cb.setAttribute("aria-label", "Prerequisite: " + o.title);
        cb.addEventListener("change", () => {
          if (cb.checked) {
            if (selected.size >= 20) { cb.checked = false; toast("At most 20 prerequisites.", "bad"); return; }
            selected.add(o.id);
          } else selected.delete(o.id);
        });
        prereqBox.append(h("label", { class: "check" }, cb, h("span", {}, o.title + " "), statusPill(o)));
      }
    });
  }
  let currentGroup = t ? t.group_id : groupID;
  // The list holds active groups only; a task in an archived group must still
  // show its own group instead of "Choose…", so append it when it is missing.
  const groupOpts = groups.map((g) => ({ value: g.id, label: g.name }));
  if (currentGroup && !groupOpts.some((o) => o.value === currentGroup)) {
    const here = group && group.id === currentGroup ? group : null;
    groupOpts.push({ value: currentGroup, label: here ? here.name + (here.archived ? " (archived)" : "") : "Current group" });
  }
  const groupSel = select(groupOpts, currentGroup, (v) => {
    if (v === currentGroup) return;
    currentGroup = v;
    selected.clear(); // old prereqs cannot cross groups
    loadPrereqs(v);
  }, "Group");
  const recur = select(RECUR_OPTIONS, t ? (t.recurrence || "") : "", null, "Repeat");
  const remind = select(REMIND_OPTIONS, t ? (t.remind_before || 0) : 0, null, "Remind me");
  const arch = editing ? switchEl("Archived", t.archived, null, ["Active", "Archived"]) : null;
  const dueLocal = input("datetime-local", t && t.due_at ? toLocalInput(t.due_at, t.due_zone) : "", {});
  // The zone is a combo: any typed name is allowed, and when the browser can
  // list them, every IANA zone is a suggestion instead of two hand-picked ones.
  const zone = combo(t && t.due_zone ? t.due_zone : ownerZone, { maxlength: 128, placeholder: "Time zone" });
  if (typeof Intl.supportedValuesOf === "function") {
    try {
      zone.setOptions(Intl.supportedValuesOf("timeZone").map((z) => ({ value: z, label: z })));
    } catch (e) { /* no list available; the free-text box still works */ }
  }
  const preview = h("p", { class: "hint", role: "status" });
  const updatePreview = () => {
    if (!dueLocal.value) {
      // A reminder needs a due time, so clearing the due time turns the
      // reminder off; the preview says so instead of doing it silently.
      const had = !!remind.value;
      if (had) remind.value = 0;
      preview.textContent = had ? "No due time, so the reminder is off as well." : "";
      return;
    }
    const z = zone.value || "UTC";
    // An unknown zone name would make Intl throw; answer in words instead.
    if (zoneOffsetMinutes(z, new Date()) === null) {
      preview.textContent = "Unknown time zone: " + z + ". Pick a suggestion, for example UTC.";
      return;
    }
    const inst = resolveLocalPreview(dueLocal.value, z);
    preview.textContent = inst ? "Stored as " + fmtDue(inst, z)
      : "That local time does not exist in " + z + " (a clock change); the server will refuse it.";
  };
  dueLocal.addEventListener("input", updatePreview);
  zone.input.addEventListener("input", updatePreview);
  updatePreview();

  // Load the prerequisite picker for the group selected right now.
  loadPrereqs(currentGroup);

  const err = h("p", { class: "notice bad", role: "alert", hidden: true });
  const saveBtn = h("button", { type: "submit", class: "btn primary" }, editing ? "Save task" : "Create task");
  const form = h("form", { class: "stack" },
    field("Title", title),
    field("Description", desc, "Optional, up to 8,000 bytes."),
    field("Owner", owner, "A display label only; blank means unassigned."),
    field("Priority", priority.el),
    field("Status", statusSel.el),
    field("Group", groupSel.el, editing ? "Another group moves the task there (its prerequisites are dropped)." : null),
    field("Due (local time)", dueLocal),
    field("Zone", zone.el, "Time zone for the due time."),
    preview,
    field("Repeat", recur.el, "Completing a repeating task adds the next occurrence."),
    field("Remind me", remind.el, "A nudge before the due time, in the notification bell — not tied to one chat."),
    arch ? field("Archived", arch.el, "Archived tasks are hidden from the active list and search; turn this off to restore.") : null,
    h("fieldset", { class: "field" }, h("legend", {}, "Prerequisites (same group, at most 20)"), prereqBox),
    err,
    h("div", { class: "row end" },
      editing ? button("Delete task", () => deleteTask(), "ghost danger") : null,
      editing ? h("span", { class: "spacer" }) : null,
      button("Cancel", () => { location.hash = "#/todos/" + groupID; }, "ghost"),
      saveBtn));

  // deleteTask permanently removes the edited task after a confirmation, then
  // returns to the group page.
  async function deleteTask() {
    const ok = await confirmDialog("Delete " + t.title + "?",
      "The task is permanently deleted. This cannot be undone; archiving keeps it restorable.", "Delete", true);
    if (!ok) return;
    const r = await api("DELETE", "/api/todos/tasks/" + t.id);
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Task deleted.", "ok");
    location.hash = "#/todos/" + groupID;
  }

  form.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    err.hidden = true;
    const body = {
      title: title.value, description: desc.value, owner: owner.value,
      priority: priority.value, status: statusSel.value,
      recurrence: recur.value || "", remind_before: Number(remind.value) || 0,
      prereqs: [...selected],
    };
    const newGroup = groupSel.value;
    if (editing && newGroup !== t.group_id) body.group_id = newGroup;
    if (dueLocal.value) {
      body.due_local = dueLocal.value;
      body.due_zone = zone.value || "UTC";
    } else if (editing && t.due_at) {
      body.due_at = ""; // cleared
    }
    if (editing) {
      body.updated_at = t.updated_at;
      if (arch && arch.value !== t.archived) body.archived = arch.value;
    }
    saveBtn.disabled = true;
    const r = editing ? await api("PUT", "/api/todos/tasks/" + t.id, body)
      : await api("POST", "/api/todos/groups/" + newGroup + "/tasks", body);
    saveBtn.disabled = false;
    if (!r.ok) {
      err.textContent = r.status === 409
        ? "This task changed since you read it; the form keeps your values. Reload to start over."
        : errMsg(r);
      err.hidden = false;
      return;
    }
    toast(editing ? "Task saved." : "Task created.", "ok");
    location.hash = "#/todos/" + newGroup;
  });
  page.replaceChildren(back,
    pageHead(editing ? "Edit task" : "New task", "In the group " + (group.name || "this group") + ".", null),
    form);
  setTimeout(() => title.focus(), 0);
  return () => {};
}
