// Falco web UI: the To-dos page (todos.js). It lists To-do groups and, at
// #/todos/<group id>, one group's tasks. It can create, edit, reorder, archive
// and restore both (editing un-archives, so the loop closes without the agent),
// move a task to another group, set recurrence and a task-native reminder,
// filter by text, status, owner, priority and archived state, page, pick
// prerequisites, and run bulk actions on a selection. Due times are entered as
// a local wall time plus an IANA zone (prefilled with the owner's saved zone)
// and resolved on the server; the task row shows the exact stored time.
// Overdue labels refresh about every 60 seconds while the page is open.
// Everything is built with textContent; layout and feedback rules are in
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

// zoneOffsetMinutes returns the offset of an IANA zone at a UTC instant, in
// minutes, using Intl (no network).
function zoneOffsetMinutes(zone, date) {
  const parts = new Intl.DateTimeFormat("en-US", { timeZone: zone, hourCycle: "h23", year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit" }).formatToParts(date);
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

// fmtDue renders a stored due instant in its display zone.
function fmtDue(dueAt, zone) {
  if (!dueAt) return "";
  const d = new Date(dueAt);
  const z = zone || "UTC";
  try {
    const s = new Intl.DateTimeFormat("en-GB", { timeZone: z, hourCycle: "h23", year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }).format(d);
    return s + " " + z;
  } catch (e) {
    return d.toISOString().replace("T", " ").slice(0, 16) + " UTC";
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
function statusPill(t) {
  if (t.archived) return pill("Archived", "");
  switch (t.status) {
    case "completed": return pill("Completed", "ok");
    case "cancelled": return pill("Cancelled", "");
    case "in_progress": return pill(t.overdue ? "Overdue" : "In progress", t.overdue ? "bad" : "info");
    default: return pill(t.overdue ? "Overdue" : "Open", t.overdue ? "bad" : "info");
  }
}

// remindLabel renders a reminder offset for a row's secondary line.
function remindLabel(min) {
  if (!min) return "";
  const opt = REMIND_OPTIONS.find((o) => o.value === min);
  return (opt ? opt.label : min + " min") + " before due";
}

// subFacts is the one small secondary line under a task's name: owner, repeat
// rule and reminder, so the row says what the task is without opening it.
function subFacts(t) {
  const parts = [t.owner || "Unassigned"];
  if (t.recurrence) parts.push("Repeats " + t.recurrence);
  const r = remindLabel(t.remind_before);
  if (r) parts.push(r);
  return parts.join(" · ");
}

// prereqCell is the "x of y done" readout. Prerequisites never block
// completion, so a completed task with unmet ones says so instead of staying
// silent.
function prereqCell(t) {
  const n = (t.prereqs || []).length;
  if (!n) return "";
  const done = t.prereqs_done || 0;
  const cell = h("span", {}, done + " of " + n + " done");
  if (t.status === "completed" && done < n) cell.append(" ", pill("Out of order", "warn"));
  return cell;
}

// moveToast maps a boundary error to a plain sentence.
function moveErrMsg(r, dir) {
  const msg = errMsg(r);
  if (msg.includes("boundary")) return "Already at the " + (dir === "up" ? "top" : "bottom") + " of the list.";
  return msg;
}

// todosView shows the To-dos page: the group list, or one group's tasks when
// groupID is set. It returns a cleanup function that stops the overdue timer.
async function todosView(root, groupID) {
  let ownerZone = "";
  try {
    const r = await api("GET", "/api/instructions");
    if (r.ok && r.data.timezone) ownerZone = r.data.timezone;
  } catch (e) { /* UTC fallback below */ }
  if (!ownerZone) ownerZone = "UTC";
  if (groupID) return groupDetailView(root, groupID, ownerZone);
  return groupsView(root, ownerZone);
}

// groupsView lists the To-do groups with search, an archived filter, paging
// and per-row reorder, edit, archive and restore actions.
async function groupsView(root, ownerZone) {
  let offset = 0, total = 0, more = false;
  let q = "", archived = "active";
  const status = h("p", { class: "hint", role: "status", "aria-live": "polite" });
  const listBox = h("div", { class: "stack" });
  const errBox = h("div", {});
  const pager = pagerBar((page) => { offset = page * TODOS_PAGE; load(); });

  const qInput = input("search", "", { placeholder: "Search groups", "aria-label": "Search groups" });
  qInput.addEventListener("input", debounce(() => { q = qInput.value.trim(); offset = 0; load(); }, 300));
  const archSelect = select(
    [{ value: "active", label: "Active" }, { value: "archived", label: "Archived" }, { value: "all", label: "All" }],
    archived, (v) => { archived = v; offset = 0; load(); }, "Show");
  const newBtn = button("New group", () => openGroupDialog(null), "primary");

  async function load() {
    status.textContent = "Loading…";
    listBox.replaceChildren();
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
    if (!groups.length) {
      const msg = archived === "archived" ? ["No archived groups", "Archived groups appear here and can be restored."]
        : q ? ["No groups match", "Try a different search."]
        : ["No groups yet", "Create a group to plan tasks in."];
      const box = emptyState("checks", msg[0], msg[1]);
      if (!q && archived === "active") box.append(button("New group", () => openGroupDialog(null), "primary"));
      listBox.append(box);
    } else {
      listBox.append(dataTable(
        [
          { label: "Group", cls: "main", cell: (g) => h("a", { href: "#/todos/" + g.id }, g.name) },
          { label: "Description", cls: "text", cell: (g) => g.description || "" },
          { label: "Status", cell: (g) => pill(g.archived ? "Archived" : "Active", g.archived ? "" : "ok") },
          { label: "Updated", cls: "muted", cell: (g) => relTime(g.updated_at) },
          { label: "Actions", cls: "actions", cell: (g) => groupActions(g) },
        ],
        groups, { caption: "To-do groups" }));
    }
    status.textContent = total + (total === 1 ? " group" : " groups");
    pager.set(offset / TODOS_PAGE, (offset + 1) + "–" + Math.min(offset + groups.length, total) + " of " + total, more);
  }

  function groupActions(g) {
    const acts = [];
    if (!g.archived) {
      acts.push(iconButton("up", "Move " + g.name + " up", () => move(g.id, "up")));
      acts.push(iconButton("down", "Move " + g.name + " down", () => move(g.id, "down")));
    }
    acts.push(iconButton("edit", "Edit " + g.name, () => openGroupDialog(g)));
    if (g.archived) acts.push(iconButton("retry", "Restore " + g.name, () => archiveRestore(g.id, false)));
    else acts.push(iconButton("trash", "Archive " + g.name, () => archiveGroup(g), "danger"));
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
    toast(arch ? "Group archived. Its tasks are hidden and stay restorable." : "Group restored.", "ok");
    load();
  }

  async function openGroupDialog(g) {
    const ok = await groupDialog(g);
    if (ok === true) load();
  }

  root.replaceChildren(
    h("div", { class: "page" },
      pageHead("To-dos", "Personal task groups you and the chat agent plan in. Separate from worker Tasks and Timers.", newBtn),
      h("div", { class: "toolbar", role: "group", "aria-label": "Group filters" },
        h("div", { class: "grow" }, qInput), archSelect.el),
      status, errBox, listBox, pager.el));
  await load();
  return () => { /* no timers on this view */ };
}

// groupDialog opens the create/edit form for one group in a modal. Saving an
// archived group with the switch off restores it. It resolves true on save.
function groupDialog(g) {
  return openDialog(g ? "Edit group" : "New group", (done) => {
    const name = input("text", g ? g.name : "", { maxlength: 480, required: true });
    const desc = textarea(g ? g.description : "", 3, { maxlength: 2000 });
    const arch = g ? switchEl("Archived", g.archived, null, ["Active", "Archived"]) : null;
    const err = h("p", { class: "notice bad", role: "alert", hidden: true });
    const form = h("form", { class: "dialog-body stack" }, err,
      field("Name", name), field("Description", desc, "Optional, up to 2,000 bytes."),
      arch ? field("Archived", arch.el, "Archived groups and their tasks are hidden but never deleted; turn this off to restore.") : null,
      dialogFoot(button("Cancel", () => done(null), "ghost"),
        h("button", { type: "submit", class: "btn primary" }, g ? "Save group" : "Create group")));
    form.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      err.hidden = true;
      const body = { name: name.value, description: desc.value };
      if (g) {
        body.updated_at = g.updated_at;
        if (arch && arch.value !== g.archived) body.archived = arch.value;
      }
      const r = g ? await api("PUT", "/api/todos/groups/" + g.id, body)
        : await api("POST", "/api/todos/groups", body);
      if (!r.ok) {
        err.textContent = r.status === 409
          ? "This group changed since you read it; the form keeps your values. Reload to start over."
          : errMsg(r);
        err.hidden = false;
        return;
      }
      toast(g ? "Group saved." : "Group created.", "ok");
      done(true);
    });
    setTimeout(() => name.focus(), 0);
    return form;
  });
}

// groupDetailView shows one group's tasks: filters, a paged table with
// selection, bulk actions, the task form in a dialog, reorder, archive/restore,
// move to another group, and the overdue refresh.
async function groupDetailView(root, gid, ownerZone) {
  let offset = 0, total = 0, more = false;
  let q = "", statusF = "", ownerF = "", priorityF = "", archived = "active";
  let group = null;
  let pageTasks = [];
  const selected = new Set();
  let headCb = null;

  const status = h("p", { class: "hint", role: "status", "aria-live": "polite" });
  const listBox = h("div", { class: "stack" });
  const errBox = h("div", {});
  const headBox = h("div", {});
  const pager = pagerBar((page) => { offset = page * TODOS_PAGE; load(); });

  const qInput = input("search", "", { placeholder: "Search tasks", "aria-label": "Search tasks in this group" });
  qInput.addEventListener("input", debounce(() => { q = qInput.value.trim(); offset = 0; load(); }, 300));
  const statusSelect = select(
    [{ value: "", label: "Any status" }, { value: "open", label: "Open" }, { value: "in_progress", label: "In progress" }, { value: "completed", label: "Completed" }, { value: "cancelled", label: "Cancelled" }],
    statusF, (v) => { statusF = v; offset = 0; load(); }, "Status");
  const ownerCombo = combo("", { placeholder: "Any owner", "aria-label": "Filter by owner" });
  ownerCombo.input.addEventListener("input", debounce(() => { ownerF = ownerCombo.value; offset = 0; load(); }, 300));
  const prioritySelect = select(
    [{ value: "", label: "Any priority" }, { value: "low", label: "Low" }, { value: "normal", label: "Normal" }, { value: "high", label: "High" }],
    priorityF, (v) => { priorityF = v; offset = 0; load(); }, "Priority");
  const archSelect = select(
    [{ value: "active", label: "Active" }, { value: "archived", label: "Archived" }, { value: "all", label: "All" }],
    archived, (v) => { archived = v; offset = 0; load(); }, "Show");
  const newBtn = button("New task", async () => { if (await openTaskDialog(null)) load(); }, "primary");

  // Bulk selection bar: hidden until at least one row is ticked.
  const selText = h("span", { class: "hint" }, "");
  const selBar = h("div", { class: "row", role: "group", "aria-label": "Actions on the selected tasks", hidden: true },
    selText,
    button("Archive", () => bulk("archive"), "small"),
    button("Restore", () => bulk("restore"), "small"),
    button("Move to group…", moveSelectedToGroup, "small ghost"),
    button("Mark completed", () => bulk("status", { status: "completed" }), "small ghost"),
    button("Clear", () => { selected.clear(); refreshSel(); }, "small ghost"));

  function refreshSel() {
    selBar.hidden = selected.size === 0;
    selText.textContent = selected.size + (selected.size === 1 ? " task selected" : " tasks selected");
    if (headCb) {
      headCb.checked = pageTasks.length > 0 && pageTasks.every((t) => selected.has(t.id));
      headCb.indeterminate = selected.size > 0 && !headCb.checked;
    }
  }

  async function load() {
    status.textContent = "Loading…";
    listBox.replaceChildren();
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
    // Keep the selection to tasks that still exist on this page view.
    for (const id of [...selected]) if (!pageTasks.some((t) => t.id === id)) selected.delete(id);
    refreshSel();
    renderHead();
    if (!pageTasks.length) {
      const msg = archived === "archived" ? ["No archived tasks", "Archived tasks appear here and can be restored."]
        : q || statusF || ownerF || priorityF ? ["No tasks match", "Try clearing the filters."]
        : ["No tasks yet", "Add the first task to this group."];
      const box = emptyState("checks", msg[0], msg[1]);
      if (!q && !statusF && !ownerF && !priorityF && archived === "active") box.append(button("New task", async () => { if (await openTaskDialog(null)) load(); }, "primary"));
      listBox.append(box);
    } else {
      const wrap = dataTable(
        [
          { label: "Select", cell: (t) => rowCheckbox(t) },
          { label: "Task", cls: "main", cell: (t) => h("div", {}, h("span", {}, t.title), h("div", { class: "sub" }, subFacts(t))) },
          { label: "Status", cell: (t) => statusPill(t) },
          { label: "Priority", cls: "muted", cell: (t) => t.priority },
          { label: "Due", cls: "muted", cell: (t) => fmtDue(t.due_at, t.due_zone || ownerZone) },
          { label: "Depends on", cls: "muted", cell: prereqCell },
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
      listBox.append(wrap);
    }
    status.textContent = total + (total === 1 ? " task" : " tasks") + " in " + (group.name || "this group");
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

  // renderHead draws the group's section head and its own actions; it runs
  // after every load so the name, description and archive state stay current.
  function renderHead() {
    headBox.replaceChildren(group ? h("div", { class: "section-head" },
      h("div", {}, h("h2", {}, group.name),
        group.description ? h("p", { class: "hint" }, group.description) : null,
        h("p", { class: "hint" }, pill(group.archived ? "Archived" : "Active", group.archived ? "" : "ok"))),
      h("div", { class: "row" },
        button("Edit group", async () => { if (await groupDialog(group)) load(); }, "small ghost", { "aria-label": "Edit group" }),
        group.archived
          ? button("Restore group", () => archiveRestoreGroup(true), "small", {})
          : button("Archive group", () => archiveRestoreGroup(false), "small ghost danger", {}))) : null,
      group && group.archived
        ? h("p", { class: "notice warn" }, "This group is archived: its tasks are hidden from the active list and search. Restore the group to bring everything back; nothing was deleted.")
        : null);
  }

  function taskActions(t) {
    const acts = [];
    if (!t.archived) {
      acts.push(iconButton("up", "Move task up", () => move(t.id, "up")));
      acts.push(iconButton("down", "Move task down", () => move(t.id, "down")));
    }
    acts.push(iconButton("edit", "Edit " + t.title, async () => { if (await openTaskDialog(t)) load(); }));
    if (t.archived) acts.push(iconButton("retry", "Restore " + t.title, () => archiveRestore(t.id, false)));
    else acts.push(iconButton("trash", "Archive " + t.title, () => archiveTask(t), "danger"));
    return acts;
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
    toast(arch ? "Task archived. It stays and can be restored." : "Task restored.", "ok");
    load();
  }

  async function archiveRestoreGroup(arch) {
    if (!arch) {
      const ok = await confirmDialog("Archive " + (group ? group.name : "this group") + "?",
        "The group and its tasks are hidden from the active list and search. Everything stays and can be restored.", "Archive", true);
      if (!ok) return;
    }
    const r = await api("POST", "/api/todos/groups/" + gid + (arch ? "/restore" : "/archive"), {});
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast(arch ? "Group restored." : "Group archived; its tasks are hidden and restorable.", "ok");
    if (!arch) { location.hash = "#/todos"; return; }
    load();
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

  // openTaskDialog opens the create/edit form for one task; it resolves true
  // when the task was saved.
  async function openTaskDialog(t) {
    const groupsR = await api("GET", "/api/todos/groups?limit=50&archived=active");
    const groups = groupsR.ok ? (groupsR.data.groups || []) : [{ id: gid, name: group ? group.name : "This group" }];
    return taskDialog(t, group, groups, ownerZone);
  }

  root.replaceChildren(
    h("div", { class: "page" },
      pageHead("To-dos", "", h("div", { class: "row" },
        h("a", { href: "#/todos", class: "btn ghost small" }, "All groups"),
        newBtn)),
      headBox,
      h("div", { class: "toolbar", role: "group", "aria-label": "Task filters" },
        h("div", { class: "grow" }, qInput), statusSelect.el, ownerCombo.el, prioritySelect.el, archSelect.el),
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

// taskDialog builds the create/edit form for one task in a modal dialog:
// fields, due time with a live preview, repeat rule, reminder, the group
// (changing it moves the task), the archived switch (editing un-archives) and
// the same-group prerequisite picker. It resolves true when saved.
function taskDialog(t, group, groups, ownerZone) {
  const editing = !!t;
  return openDialog(editing ? "Edit task" : "New task", (done) => {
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
          cb.setAttribute("aria-label", "Depends on " + o.title);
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
    let currentGroup = t ? t.group_id : (group ? group.id : "");
    const groupSel = select(groups.map((g) => ({ value: g.id, label: g.name })), currentGroup, (v) => {
      if (v === currentGroup) return;
      currentGroup = v;
      selected.clear(); // old prereqs cannot cross groups
      loadPrereqs(v);
    }, "Group");
    const recur = select(RECUR_OPTIONS, t ? (t.recurrence || "") : "", null, "Repeat");
    const remind = select(REMIND_OPTIONS, t ? (t.remind_before || 0) : 0, null, "Remind me");
    const arch = editing ? switchEl("Archived", t.archived, null, ["Active", "Archived"]) : null;
    const dueLocal = input("datetime-local", t && t.due_at ? toLocalInput(t.due_at, t.due_zone) : "", {});
    const zone = input("text", t && t.due_zone ? t.due_zone : ownerZone, { maxlength: 128, list: "todo-zones" });
    const zones = h("datalist", { id: "todo-zones" }, h("option", { value: ownerZone }), h("option", { value: "UTC" }));
    const preview = h("p", { class: "hint", role: "status" });
    const updatePreview = () => {
      if (!dueLocal.value) {
        preview.textContent = "";
        // A reminder needs a due time, so clearing it turns the reminder off.
        if (remind.value) remind.value = 0;
        return;
      }
      const z = zone.value.trim() || "UTC";
      const inst = resolveLocalPreview(dueLocal.value, z);
      preview.textContent = inst ? "Stored as " + inst.toISOString().replace(".000Z", "Z") + " (" + z + ")"
        : "That local time does not exist in " + z + " (a clock change); the server will refuse it.";
    };
    dueLocal.addEventListener("input", updatePreview);
    zone.addEventListener("input", updatePreview);
    updatePreview();

    // Load the prerequisite picker for the group selected right now.
    loadPrereqs(currentGroup);

    const err = h("p", { class: "notice bad", role: "alert", hidden: true });
    const form = h("form", { class: "dialog-body stack" }, err,
      field("Title", title),
      field("Description", desc, "Optional, up to 8,000 bytes."),
      h("div", { class: "field-row" },
        field("Owner", owner, "A display label only; blank means unassigned."),
        field("Priority", priority.el),
        field("Status", statusSel.el),
        field("Group", groupSel.el, editing ? "Another group moves the task there (its prerequisites are dropped)." : null)),
      h("div", { class: "field-row" },
        field("Due (local time)", dueLocal),
        field("Zone", zone, "IANA zone the local time is read in."), zones),
      preview,
      h("div", { class: "field-row" },
        field("Repeat", recur.el, "Completing a repeating task adds the next occurrence."),
        field("Remind me", remind.el, "A nudge before the due time, in the notification bell — not tied to one chat.")),
      arch ? field("Archived", arch.el, "Archived tasks are hidden but never deleted; turn this off to restore.") : null,
      h("fieldset", { class: "field" }, h("legend", {}, "Depends on (same group, at most 20)"), prereqBox),
      dialogFoot(button("Cancel", () => done(null), "ghost"),
        h("button", { type: "submit", class: "btn primary" }, editing ? "Save task" : "Create task")));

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
        body.due_zone = zone.value.trim() || "UTC";
      } else if (editing && t.due_at) {
        body.due_at = ""; // cleared
      }
      if (editing) {
        body.updated_at = t.updated_at;
        if (arch && arch.value !== t.archived) body.archived = arch.value;
      }
      const r = editing ? await api("PUT", "/api/todos/tasks/" + t.id, body)
        : await api("POST", "/api/todos/groups/" + newGroup + "/tasks", body);
      if (!r.ok) {
        err.textContent = r.status === 409
          ? "This task changed since you read it; the form keeps your values. Reload to start over."
          : errMsg(r);
        err.hidden = false;
        return;
      }
      toast(editing ? "Task saved." : "Task created.", "ok");
      done(true);
    });
    setTimeout(() => title.focus(), 0);
    return form;
  }, true);
}
