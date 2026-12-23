// Falco web UI: the To-dos page (todos.js). It lists To-do groups and, at
// #/todos/<group id>, one group's tasks. It can create, edit, reorder, archive
// and restore both, page and filter lists, and pick prerequisites. Due times
// are entered as a local wall time plus an IANA zone (prefilled with the
// owner's saved zone) and resolved on the server; the task row shows the exact
// stored time. Overdue labels refresh about every 60 seconds while the page is
// open. Everything is built with textContent; layout and feedback rules are in
// docs/design-language.md.
"use strict";

const TODOS_PAGE = 20;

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

// groupsView lists the To-do groups with filters, paging and group actions.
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
  const newBtn = button("New group", () => toggleForm(), "primary");
  const formBox = h("div", {});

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
      listBox.append(h("div", { class: "empty-state" }, icon("checks"), h("strong", {}, msg[0]), h("p", {}, msg[1])));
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
    if (archived !== "archived") {
      acts.push(button("Move up", () => move(g.id, "up"), "small ghost", { "aria-label": "Move " + g.name + " up", disabled: null }));
      acts.push(button("Move down", () => move(g.id, "down"), "small ghost", { "aria-label": "Move " + g.name + " down" }));
    }
    if (g.archived) acts.push(button("Restore", () => archiveRestore(g.id, false), "small", { "aria-label": "Restore " + g.name }));
    else acts.push(button("Archive", () => archiveGroup(g), "small ghost danger", { "aria-label": "Archive " + g.name }));
    acts.push(button("Edit", () => editGroupForm(g), "small ghost", { "aria-label": "Edit " + g.name }));
    return acts;
  }

  async function move(id, dir) {
    const r = await api("POST", "/api/todos/groups/" + id + "/move", { direction: dir });
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    load();
  }

  async function archiveGroup(g) {
    const ok = await confirmDialog("Archive " + g.name + "?",
      "The group and its tasks are hidden from the active list and search. Everything stays and can be restored.", "Archive", true);
    if (!ok) return;
    const r = await api("POST", "/api/todos/groups/" + g.id + "/archive", {});
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Group archived. Its tasks are hidden and restorable.", "ok");
    load();
  }

  async function archiveRestore(id, arch) {
    const r = await api("POST", "/api/todos/groups/" + id + (arch ? "/archive" : "/restore"), {});
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast(arch ? "Group archived." : "Group restored.", "ok");
    load();
  }

  function toggleForm(g) {
    const wasOpen = formBox.childNodes.length > 0;
    formBox.replaceChildren();
    if (wasOpen) return;
    formBox.append(groupForm(g || null, () => { formBox.replaceChildren(); load(); }));
  }

  function editGroupForm(g) {
    formBox.replaceChildren(groupForm(g, () => { formBox.replaceChildren(); load(); }));
    if (formBox.scrollIntoView) formBox.scrollIntoView({ block: "nearest" });
  }

  root.replaceChildren(
    h("div", { class: "page" },
      pageHead("To-dos", "Personal task groups you and the chat agent plan in. Separate from worker Tasks and Timers.", newBtn),
      h("div", { class: "row", role: "group", "aria-label": "Group filters" }, qInput, archSelect.el),
      status, errBox, formBox, listBox, pager.el));
  await load();
  return () => { /* no timers on this view */ };
}

// groupForm builds the create/edit form for one group.
function groupForm(g, done) {
  const name = input("text", g ? g.name : "", { maxlength: 480, required: true });
  const desc = textarea(g ? g.description : "", 3, { maxlength: 2000 });
  const err = h("p", { class: "notice bad", role: "alert", hidden: true });
  const submit = button(g ? "Save group" : "Create group", async (ev) => {
    ev.preventDefault();
    err.hidden = true;
    const body = { name: name.value, description: desc.value };
    if (g) body.updated_at = g.updated_at;
    const r = g ? await api("PUT", "/api/todos/groups/" + g.id, body)
      : await api("POST", "/api/todos/groups", body);
    if (!r.ok) {
      err.textContent = errMsg(r);
      err.hidden = false;
      if (r.status === 409) err.textContent = "This group changed since you read it; the form keeps your values. Reload to start over.";
      return;
    }
    toast(g ? "Group saved." : "Group created.", "ok");
    done();
  }, "primary");
  return card({
    title: g ? "Edit group" : "New group",
    body: h("form", { class: "stack" }, err,
      field("Name", name), field("Description", desc, "Optional, up to 2,000 bytes."),
      h("div", { class: "row end" }, button("Cancel", () => done(), "ghost", {}), submit)),
  });
}

// groupDetailView shows one group's tasks: filters, paged table, task form,
// reorder, archive/restore, and the overdue refresh.
async function groupDetailView(root, gid, ownerZone) {
  let offset = 0, total = 0, more = false;
  let q = "", statusF = "", archived = "active";
  let group = null;
  const status = h("p", { class: "hint", role: "status", "aria-live": "polite" });
  const listBox = h("div", { class: "stack" });
  const errBox = h("div", {});
  const pager = pagerBar((page) => { offset = page * TODOS_PAGE; load(); });
  const formBox = h("div", {});

  const qInput = input("search", "", { placeholder: "Search tasks", "aria-label": "Search tasks in this group" });
  qInput.addEventListener("input", debounce(() => { q = qInput.value.trim(); offset = 0; load(); }, 300));
  const statusSelect = select(
    [{ value: "", label: "Any status" }, { value: "open", label: "Open" }, { value: "in_progress", label: "In progress" }, { value: "completed", label: "Completed" }, { value: "cancelled", label: "Cancelled" }],
    statusF, (v) => { statusF = v; offset = 0; load(); }, "Status");
  const archSelect = select(
    [{ value: "active", label: "Active" }, { value: "archived", label: "Archived" }, { value: "all", label: "All" }],
    archived, (v) => { archived = v; offset = 0; load(); }, "Show");
  const newBtn = button("New task", () => { formBox.replaceChildren(taskForm(null, group, ownerZone, () => { formBox.replaceChildren(); load(); })); if (formBox.scrollIntoView) formBox.scrollIntoView({ block: "nearest" }); }, "primary");

  async function load() {
    status.textContent = "Loading…";
    listBox.replaceChildren();
    errBox.replaceChildren();
    const [gr, tr] = await Promise.all([
      api("GET", "/api/todos/groups/" + gid),
      api("GET", "/api/todos/groups/" + gid + "/tasks?limit=" + TODOS_PAGE + "&offset=" + offset +
        "&q=" + encodeURIComponent(q) + "&status=" + encodeURIComponent(statusF) + "&archived=" + encodeURIComponent(archived)),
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
    const tasks = tr.data.tasks || [];
    if (!tasks.length) {
      const msg = archived === "archived" ? ["No archived tasks", "Archived tasks appear here and can be restored."]
        : q || statusF ? ["No tasks match", "Try clearing the filters."]
        : ["No tasks yet", "Add the first task to this group."];
      listBox.append(h("div", { class: "empty-state" }, icon("checks"), h("strong", {}, msg[0]), h("p", {}, msg[1])));
    } else {
      listBox.append(dataTable(
        [
          { label: "Task", cls: "main", cell: (t) => h("span", {}, t.title) },
          { label: "Status", cell: (t) => statusPill(t) },
          { label: "Priority", cls: "muted", cell: (t) => t.priority },
          { label: "Due", cls: "muted", cell: (t) => fmtDue(t.due_at, t.due_zone || ownerZone) },
          { label: "Owner", cls: "muted", cell: (t) => t.owner || "" },
          { label: "Depends on", cls: "muted", cell: (t) => (t.prereqs || []).length ? t.prereqs.length + " task" + (t.prereqs.length > 1 ? "s" : "") : "" },
          { label: "Actions", cls: "actions", cell: (t) => taskActions(t) },
        ],
        tasks, { caption: "Tasks in " + (group.name || "group") }));
    }
    status.textContent = total + (total === 1 ? " task" : " tasks") + " in " + (group.name || "this group");
    pager.set(offset / TODOS_PAGE, (offset + 1) + "–" + Math.min(offset + tasks.length, total) + " of " + total, more);
  }

  function taskActions(t) {
    const acts = [];
    if (!t.archived) {
      acts.push(button("Move up", () => move(t.id, "up"), "small ghost", { "aria-label": "Move task up" }));
      acts.push(button("Move down", () => move(t.id, "down"), "small ghost", { "aria-label": "Move task down" }));
    }
    acts.push(button("Edit", () => { formBox.replaceChildren(taskForm(t, group, ownerZone, () => { formBox.replaceChildren(); load(); })); if (formBox.scrollIntoView) formBox.scrollIntoView({ block: "nearest" }); }, "small ghost", { "aria-label": "Edit " + t.title }));
    if (t.archived) acts.push(button("Restore", () => archiveRestore(t.id, false), "small", { "aria-label": "Restore " + t.title }));
    else acts.push(button("Archive", () => archiveTask(t), "small ghost danger", { "aria-label": "Archive " + t.title }));
    return acts;
  }

  async function move(id, dir) {
    const r = await api("POST", "/api/todos/tasks/" + id + "/move", { direction: dir });
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    load();
  }

  async function archiveTask(t) {
    const ok = await confirmDialog("Archive " + t.title + "?",
      "The task is hidden from the active list and search. It stays and can be restored.", "Archive", true);
    if (!ok) return;
    await archiveRestore(t.id, true);
  }

  async function archiveRestore(id, arch) {
    const r = await api("POST", "/api/todos/tasks/" + id + (arch ? "/archive" : "/restore"), {});
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast(arch ? "Task archived." : "Task restored.", "ok");
    load();
  }

  root.replaceChildren(
    h("div", { class: "page" },
      pageHead("To-dos", "", h("div", { class: "row" },
        h("a", { href: "#/todos", class: "btn ghost small" }, "All groups"),
        newBtn)),
      groupHeadBox(), h("div", { class: "row", role: "group", "aria-label": "Task filters" }, qInput, statusSelect.el, archSelect.el),
      status, errBox, formBox, listBox, pager.el));

  function groupHeadBox() {
    const box = h("div", {});
    const render = () => {
      box.replaceChildren(group ? h("div", { class: "section-head" },
        h("div", {}, h("h2", {}, group.name), group.description ? h("p", { class: "hint" }, group.description) : null,
          pill(group.archived ? "Archived" : "Active", group.archived ? "" : "ok")),
        h("div", { class: "row" },
          button("Edit group", () => { formBox.replaceChildren(groupForm(group, () => { formBox.replaceChildren(); load(); })); }, "small ghost", { "aria-label": "Edit group" }),
          group.archived
            ? button("Restore group", () => archiveRestoreGroup(true), "small", {})
            : button("Archive group", () => archiveRestoreGroup(false), "small ghost danger", {}))) : null);
    };
    render();
    const origLoad = load;
    load = async () => { await origLoad(); render(); };
    async function archiveRestoreGroup(arch) {
      if (!arch) {
        const ok = await confirmDialog("Archive " + (group ? group.name : "this group") + "?",
          "The group and its tasks are hidden from the active list and search. Everything stays and can be restored.", "Archive", true);
        if (!ok) return;
      }
      const r = await api("POST", "/api/todos/groups/" + gid + (arch ? "/restore" : "/archive"), {});
      if (!r.ok) { toast(errMsg(r), "bad"); return; }
      toast(arch ? "Group restored." : "Group archived; its tasks are hidden and restorable.", "ok");
      await load();
      if (arch === false && group && group.archived) location.hash = "#/todos";
    }
    return box;
  }

  await load();
  // Overdue labels are derived at serve time, so refresh them about every 60 s
  // while the page is open; the interval stops on route cleanup.
  const timer = setInterval(() => { if (!document.hidden) load(); }, 60000);
  return () => clearInterval(timer);
}

// taskForm builds the create/edit form for one task, including the prerequisite
// picker (same-group tasks, at most 20).
function taskForm(t, group, ownerZone, done) {
  const title = input("text", t ? t.title : "", { maxlength: 800, required: true });
  const desc = textarea(t ? t.description : "", 3, { maxlength: 8000 });
  const owner = input("text", t ? (t.owner || "") : "", { maxlength: 400, placeholder: "Unassigned" });
  const priority = select([{ value: "normal", label: "Normal" }, { value: "low", label: "Low" }, { value: "high", label: "High" }], t ? t.priority : "normal", null, "Priority");
  const statusSel = select([{ value: "open", label: "Open" }, { value: "in_progress", label: "In progress" }, { value: "completed", label: "Completed" }, { value: "cancelled", label: "Cancelled" }], t ? t.status : "open", null, "Status");
  const dueLocal = input("datetime-local", t && t.due_at ? toLocalInput(t.due_at, t.due_zone) : "", {});
  const zone = input("text", t && t.due_zone ? t.due_zone : ownerZone, { maxlength: 128, list: "todo-zones" });
  const zones = h("datalist", { id: "todo-zones" }, h("option", { value: ownerZone }), h("option", { value: "UTC" }));
  const preview = h("p", { class: "hint", role: "status" });
  const updatePreview = () => {
    if (!dueLocal.value) { preview.textContent = ""; return; }
    const z = zone.value.trim() || "UTC";
    const inst = resolveLocalPreview(dueLocal.value, z);
    preview.textContent = inst ? "Stored as " + inst.toISOString().replace(".000Z", "Z") + " (" + z + ")"
      : "That local time does not exist in " + z + " (a clock change); the server will refuse it.";
  };
  dueLocal.addEventListener("input", updatePreview);
  zone.addEventListener("input", updatePreview);
  updatePreview();

  // Prerequisite picker: every other active task of the group, at most 20.
  const prereqBox = h("div", { class: "stack" });
  const err = h("p", { class: "notice bad", role: "alert", hidden: true });
  const selected = new Set(t && t.prereqs ? t.prereqs : []);

  const submit = button(t ? "Save task" : "Create task", async (ev) => {
    ev.preventDefault();
    err.hidden = true;
    const body = {
      title: title.value, description: desc.value, owner: owner.value,
      priority: priority.value, status: statusSel.value,
    };
    if (dueLocal.value) {
      body.due_local = dueLocal.value;
      body.due_zone = zone.value.trim() || "UTC";
    } else if (t && t.due_at) {
      body.due_at = ""; // cleared
    }
    const prereqs = [...selected];
    if (prereqs.length) body.prereqs = prereqs;
    if (t) {
      body.updated_at = t.updated_at;
      if (!prereqs.length && !(t.prereqs || []).length) { /* keep none */ } else if (t) body.prereqs = prereqs;
    }
    const r = t ? await api("PUT", "/api/todos/tasks/" + t.id, body)
      : await api("POST", "/api/todos/groups/" + group.id + "/tasks", body);
    if (!r.ok) {
      err.textContent = errMsg(r);
      if (r.status === 409) err.textContent = "This task changed since you read it; the form keeps your values. Reload to start over.";
      err.hidden = false;
      return;
    }
    toast(t ? "Task saved." : "Task created.", "ok");
    done();
  }, "primary");

  const form = card({
    title: t ? "Edit task" : "New task",
    body: h("form", { class: "stack" }, err,
      field("Title", title), field("Description", desc, "Optional, up to 8,000 bytes."),
      h("div", { class: "row" }, field("Owner", owner, "A display label only, blank means unassigned."), field("Priority", priority.el), field("Status", statusSel.el)),
      h("div", { class: "row" }, field("Due (local time)", dueLocal), field("Zone", zone, "IANA zone the local time is read in."), zones),
      preview,
      h("fieldset", { class: "field" }, h("legend", {}, "Depends on (same group, at most 20)"), prereqBox),
      h("div", { class: "row end" }, button("Cancel", () => done(), "ghost", {}), submit)),
  });

  // Load the group's active tasks for the prerequisite picker.
  api("GET", "/api/todos/groups/" + group.id + "/tasks?limit=50&archived=active").then((r) => {
    if (!r.ok) return;
    for (const o of r.data.tasks || []) {
      if (t && o.id === t.id) continue;
      const cb = h("input", { type: "checkbox" });
      cb.checked = selected.has(o.id);
      cb.setAttribute("aria-label", "Depends on " + o.title);
      cb.addEventListener("change", () => {
        if (cb.checked) {
          if (selected.size >= 20) { cb.checked = false; toast("At most 20 prerequisites.", "bad"); return; }
          selected.add(o.id);
        } else selected.delete(o.id);
      });
      prereqBox.append(h("label", { class: "row" }, cb, h("span", {}, o.title)));
    }
  });
  return form;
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
