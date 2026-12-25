// Falco web UI: the Backup tab of the settings screen. It creates one-time
// encrypted backups of the data directory, runs scheduled backups on a daily
// or weekly rhythm with a retention count, lists every archive with its kind,
// size and expiry, and downloads or deletes them. The restore flow joins this
// page as it ships; the cards and the table stay the same.
"use strict";

// scheduleCard builds the scheduled-backups card: an on/off switch, the
// interval, the retention count and the passphrase. The passphrase is required
// when switching on and is stored on the server in an owner-only file (never
// in the database, which the archives contain); leaving the field empty keeps
// the saved one. The card saves as one form with the single primary action in
// its foot.
function scheduleCard(d, out) {
  let interval = d.interval || "daily";
  const enabledSwitch = switchEl("Scheduled backups", d.enabled, null, ["Off", "On"]);
  const intervalSel = select([{ value: "daily", label: "Daily" }, { value: "weekly", label: "Weekly" }], interval, (v) => { interval = v; }, "Interval");  const retention = input("number", String(d.retention || 7), { min: "1", max: "100", step: "1", inputmode: "numeric" });
  const pass = input("password", "", { autocomplete: "new-password", placeholder: d.passphrase_set ? "Leave empty to keep the saved passphrase" : "" });
  const save = h("button", { type: "submit", class: "btn primary" }, "Save schedule");
  const form = h("form", {}, card({ title: "Scheduled backups",
    help: "Automatic encrypted backups of this data directory. The passphrase is kept in an owner-only file on this machine so backups can run on their own; it is never stored in the database. Changing it leaves older archives on the old passphrase.",
    body: [out,
      settingRow("Automatic backups", "Run a backup on a schedule and keep the newest archives.", enabledSwitch.el),
      field("Interval", intervalSel.el, { help: "How often a scheduled backup runs. Switching on runs the first one within a minute." }),
      field("Keep", retention, { help: "How many scheduled archives are kept. Older ones are purged only after a new one has verified." }),
      field("Passphrase", pass, { help: d.passphrase_set ? "A passphrase is saved. Enter a new one to change it; older archives keep the old passphrase." : "Required to switch on. At least 12 characters." })],
    foot: [save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const on = enabledSwitch.value;
    const ret = Number(retention.value);
    if (!Number.isInteger(ret) || ret < 1 || ret > 100) { failIn(out, "Keep must be a whole number between 1 and 100."); retention.focus(); return; }
    if (pass.value && pass.value.length < 12) { failIn(out, "The passphrase must be at least 12 characters."); pass.focus(); return; }
    if (on && !d.passphrase_set && !pass.value) { failIn(out, "A passphrase is required to switch on scheduled backups."); pass.focus(); return; }
    const body = { enabled: on, interval, retention: ret };
    if (pass.value) body.passphrase = pass.value;
    const r = await busy(save, "Saving…", () => api("PUT", "/api/backups/schedule", body));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    pass.value = "";
    d = r.data.schedule;
    pass.placeholder = d.passphrase_set ? "Leave empty to keep the saved passphrase" : "";
    setSlot(out);
    toast("Schedule saved.");
  });
  return form;
}

// uploadRestore posts the multipart restore form (archive file + passphrase)
// and shapes the reply like api() does. fetch sets the multipart boundary
// itself, so this cannot go through api()'s JSON content type.
async function uploadRestore(fd) {
  try {
    const res = await fetch("/api/backups/restore", {
      method: "POST",
      headers: { "X-Falco-Request": "1", "X-Falco-CSRF": csrf },
      body: fd, credentials: "same-origin",
    });
    const text = await res.text();
    let data = {};
    try { data = text ? JSON.parse(text) : {}; } catch (e) { data = { error: text.trim() }; }
    return { ok: res.ok, status: res.status, data };
  } catch (e) {
    return { ok: false, status: 0, data: { error: "Cannot reach the server." } };
  }
}

// stagedNotice tells the owner a restore is waiting for the next start.
function stagedNotice(name) {
  return h("div", { class: "notice info", role: "status" },
    h("strong", {}, "A restore is staged."),
    h("p", {}, "Restart Falco to apply it" + (name ? " (" + name + ")" : "") +
      ". Your current data is kept as a rollback copy next to the data directory, so nothing is lost either way."));
}

// restoreCard builds the restore card: choose a stored archive or upload a
// file, enter its passphrase, and stage the restore. Staging only verifies
// and materializes the archive; the swap happens at the next start and the
// current data is kept as a rollback copy. onStaged redraws the card after a
// successful staging.
function restoreCard(backups, out, onStaged) {
  const options = backups.map((b) => ({
    value: b.name,
    label: new Date(b.created).toLocaleString() + (b.one_time ? " (one-time)" : " (scheduled)"),
  }));
  let picked = options.length ? options[0].value : "";
  const archiveSel = options.length
    ? select(options, picked, (v) => { picked = v; }, "Archive")
    : null;
  const archiveControl = archiveSel ? archiveSel.el : h("p", { class: "hint" }, "No stored archives — upload one below.");
  const file = input("file", "", { accept: ".falco-backup" });
  const pass = input("password", "", { autocomplete: "off" });
  const stage = h("button", { type: "submit", class: "btn primary" }, "Stage restore");
  const form = h("form", {}, card({ title: "Restore from a backup",
    help: "Restoring replaces this data directory with the archive's contents at the next start. The current data is kept as a rollback copy next to it, so a restore can be undone by hand. The archive is verified before anything is staged.",
    body: [out,
      field("Stored archive", archiveControl, { help: "Pick one of the archives listed below." }),
      field("Or upload an archive", file, { help: "For recovering onto a fresh installation. A chosen file wins over the stored archive." }),
      field("Passphrase", pass, { help: "The passphrase the archive was created with." })],
    foot: [stage] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const hasFile = file.files && file.files.length > 0;
    if (!hasFile && !picked) { failIn(out, "Choose a stored archive or upload a file."); return; }
    if (!pass.value) { failIn(out, "Enter the archive's passphrase."); pass.focus(); return; }
    if (!await confirmDialog("Stage restore", "The restore is applied when Falco restarts. Your current data is kept as a rollback copy next to the data directory.", "Stage restore", false)) return;
    let r;
    if (hasFile) {
      const fd = new FormData();
      fd.append("passphrase", pass.value);
      fd.append("file", file.files[0]);
      r = await busy(stage, "Staging…", () => uploadRestore(fd));
    } else {
      r = await busy(stage, "Staging…", () => api("POST", "/api/backups/" + encodeURIComponent(picked) + "/restore", { passphrase: pass.value }));
    }
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    pass.value = "";
    file.value = "";
    setSlot(out);
    toast("Restore staged. Restart Falco to apply it.");
    onStaged();
  });
  return form;
}

// backupTab builds the tab: the create card, the schedule card, the restore
// card, then the archives section. The list reloads after every change, so
// the table always shows what the server has.
async function backupTab(box) {
  const out = slotEl();
  const schedOut = slotEl();
  const restoreOut = slotEl();
  const restoreSlot = h("div", {});
  const listBox = h("div", {});
  let backups = [];
  let listLoaded = false;
  let restoreState = null;

  const head = sectionHead("Backups", "Encrypted archives of this data directory. One-time backups expire after 7 days.");
  const count = h("span", { class: "count" });
  head.querySelector("h2").append(count);

  // drawList fills the section with the table or the empty state. When the
  // list has not loaded it renders nothing: the shell's error slot explains
  // the failure, so the tab must not stack a second message.
  const drawList = () => {
    count.hidden = !listLoaded || backups.length === 0;
    fill(count, String(backups.length), h("span", { class: "sr-only" }, backups.length === 1 ? " backup" : " backups"));
    if (!listLoaded) { fill(listBox); return; }
    fill(listBox, backups.length ? dataTable([
      { label: "Created", cell: (b) => [relTime(b.created), h("span", { class: "sub" }, new Date(b.created).toLocaleString())] },
      { label: "Kind", cell: (b) => pill(b.one_time ? "One-time" : "Scheduled", b.one_time ? "warn" : "ok") },
      { label: "Size", cell: (b) => fmtBytes(b.size) },
      { label: "Expires", cell: (b) => (b.one_time ? relTime(b.expires) : "–") },
      { label: "Actions", cls: "actions", cell: (b) => h("div", { class: "row" },
        h("a", { class: "icon-btn", href: "/api/backups/" + encodeURIComponent(b.name) + "/download", download: b.name, title: "Download", "aria-label": "Download backup from " + new Date(b.created).toLocaleString() }, icon("download")),
        menuButton("more", "Actions for the backup from " + new Date(b.created).toLocaleString(), [
          { label: "Delete backup", icon: "trash", danger: true, onclick: () => remove(b) }])) },
    ], backups, { caption: "Backups", pageSize: SETTINGS_PAGE }) : emptyIn("download", "No backups yet", "Create one above and it will appear here."));
  };

  // refresh reloads the list from the server. A failure goes to the shell's
  // error slot and leaves the current list untouched.
  const refresh = async () => {
    const r = await api("GET", "/api/backups");
    if (!r.ok) { settingsLoadError("backups", errMsg(r)); return; }
    listLoaded = true;
    backups = r.data.backups || [];
    drawList();
    drawRestore();
  };

  // drawRestore redraws the restore card from the current state: the staged
  // notice when a restore waits, the form otherwise. It renders nothing while
  // the status or the archive list is unknown; the shell's error slot covers
  // those failures.
  const drawRestore = () => {
    if (!restoreState) { fill(restoreSlot); return; }
    if (restoreState.staged) { fill(restoreSlot, stagedNotice(restoreState.name)); return; }
    if (!listLoaded) { fill(restoreSlot); return; }
    fill(restoreSlot, restoreCard(backups, restoreOut, async () => {
      const r = await api("GET", "/api/backups/restore");
      if (r.ok) { restoreState = r.data || { staged: false }; } else { settingsLoadError("the restore status", errMsg(r)); }
      drawRestore();
    }));
  };

  // remove deletes one archive after a confirmation and redraws the list.
  async function remove(b) {
    if (!await confirmDialog("Delete backup", "Delete the backup from " + new Date(b.created).toLocaleString() + "? This cannot be undone.", "Delete", true)) return;
    const r = await api("DELETE", "/api/backups/" + encodeURIComponent(b.name));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    toast("Backup deleted.");
    await refresh();
  }

  // The create card: one passphrase, repeated, and the single primary action.
  // The passphrase is never stored for a one-time backup; the archive can be
  // downloaded from the list until it expires.
  const pass = input("password", "", { autocomplete: "new-password" });
  const pass2 = input("password", "", { autocomplete: "new-password" });
  const createBtn = h("button", { type: "submit", class: "btn primary" }, "Back up now");
  const form = h("form", {}, card({ title: "Create a backup",
    help: "A backup is one encrypted archive holding a snapshot of the database and the key that decrypts your saved credentials. Keep the passphrase safe: without it the archive cannot be opened.",
    body: [out,
      field("Passphrase", pass, { help: "At least 12 characters. You will need it to restore this backup." }),
      field("Repeat passphrase", pass2)],
    foot: [createBtn] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (pass.value.length < 12) { failIn(out, "The passphrase must be at least 12 characters."); pass.focus(); return; }
    if (pass.value !== pass2.value) { failIn(out, "The two passphrases do not match."); pass2.focus(); return; }
    const r = await busy(createBtn, "Creating…", () => api("POST", "/api/backups", { passphrase: pass.value }));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    pass.value = "";
    pass2.value = "";
    setSlot(out);
    toast("Backup created.");
    await refresh();
  });

  const [listReply, schedReply, restoreReply] = await Promise.all([
    api("GET", "/api/backups"),
    api("GET", "/api/backups/schedule"),
    api("GET", "/api/backups/restore"),
  ]);
  const schedSlot = h("div", {});
  // drawSchedule redraws the schedule card. A failed fetch goes to the shell's
  // error slot and leaves the slot empty.
  const drawSchedule = (reply) => {
    if (!reply.ok) { settingsLoadError("the schedule", errMsg(reply)); fill(schedSlot); return; }
    fill(schedSlot, scheduleCard(reply.data.schedule || {}, schedOut));
  };

  fill(box, h("div", { class: "stack-lg" }, form, schedSlot, restoreSlot, h("section", { class: "section" }, head, out, listBox)));
  // Report failures in a fixed order — list, schedule, restore — so the
  // shell's error slot names the backups first when the server is down.
  if (listReply.ok) { listLoaded = true; backups = listReply.data.backups || []; } else { settingsLoadError("backups", errMsg(listReply)); }
  drawSchedule(schedReply);
  if (restoreReply.ok) { restoreState = restoreReply.data || { staged: false }; } else { settingsLoadError("the restore status", errMsg(restoreReply)); }
  drawList();
  drawRestore();
}
