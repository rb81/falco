// Falco web UI: the Backup tab of the settings screen. Two tabs sit above the
// archives table: "Back up now" creates a one-time encrypted archive and asks
// for its passphrase only there, and "Schedule a backup" runs automatic daily
// or weekly archives with a retention count. The table lists every archive
// with its kind, size and expiry; each row downloads, restores or deletes the
// archive, and a button in the list head restores from an uploaded file.
"use strict";

// createPanel builds the "Back up now" tab: one card with the passphrase
// (repeated) and the single primary action. The passphrase is never stored;
// the archive can be downloaded from the list until it expires. A success
// shows an inline notice pointing at the list, which onCreated refreshes.
function createPanel(out, onCreated) {
  const pass = input("password", "", { autocomplete: "new-password" });
  const pass2 = input("password", "", { autocomplete: "new-password" });
  const createBtn = h("button", { type: "submit", class: "btn primary" }, "Create backup");
  const form = h("form", {}, card({ title: "Back up now",
    help: "One encrypted archive holding a snapshot of the database and the key that decrypts your saved credentials. Keep the passphrase safe: without it the archive cannot be opened. One-time archives are removed 7 days after creation.",
    body: [out,
      field("Passphrase", pass, { help: "At least 12 characters. You will need it to open or restore this backup." }),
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
    setSlot(out, h("p", { class: "notice ok", role: "status" }, "Backup created. It is at the top of the list below and kept for 7 days."));
    toast("Backup created.");
    await onCreated();
  });
  return form;
}

// schedulePanel builds the "Schedule a backup" tab: the on/off switch, the
// interval, the retention count and the passphrase. The passphrase is required
// only when switching on and is stored on the server in an owner-only file
// (never in the database, which the archives contain); leaving the field empty
// keeps the saved one. A status line says when the last scheduled backup ran.
// The card saves as one form with the single primary action in its foot.
function schedulePanel(d, out) {
  let interval = d.interval || "daily";
  const enabledSwitch = switchEl("Scheduled backups", d.enabled, null, ["Off", "On"]);
  const intervalSel = select([{ value: "daily", label: "Daily" }, { value: "weekly", label: "Weekly" }], interval, (v) => { interval = v; }, "Interval");
  const retention = input("number", String(d.retention || 7), { min: "1", max: "100", step: "1", inputmode: "numeric" });
  const pass = input("password", "", { autocomplete: "new-password", placeholder: d.passphrase_set ? "Leave empty to keep the saved passphrase" : "" });
  const status = h("p", { class: "hint" });
  const drawStatus = () => fill(status, d.last_run
    ? "Last scheduled backup ran " + relTime(d.last_run) + "."
    : d.enabled ? "On. The first backup runs within a minute of saving." : "Off. No scheduled backup has run yet.");
  const save = h("button", { type: "submit", class: "btn primary" }, "Save schedule");
  const form = h("form", {}, card({ title: "Schedule a backup",
    help: "Automatic encrypted backups of this data directory. The passphrase is kept in an owner-only file on this machine so backups can run on their own; it is never stored in the database. Changing it leaves older archives on the old passphrase.",
    body: [out,
      settingRow("Automatic backups", "Run a backup on a schedule and keep the newest archives.", enabledSwitch.el),
      status,
      field("Interval", intervalSel.el, { help: "How often a scheduled backup runs." }),
      field("Keep", retention, { help: "How many scheduled archives are kept. Older ones are purged only after a new one has verified." }),
      field("Passphrase", pass, { help: d.passphrase_set ? "A passphrase is saved. Enter a new one to change it; older archives keep the old passphrase." : "Required to switch on. At least 12 characters." })],
    foot: [save] }));
  drawStatus();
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
    drawStatus();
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

// stagedNotice tells the owner a restore is waiting for the next start, with
// a one-click restart that applies it.
function stagedNotice(name) {
  return h("div", { class: "notice info", role: "status" },
    h("strong", {}, "A restore is staged."),
    h("p", {}, "Restart Falco to apply it" + (name ? " (" + name + ")" : "") +
      ". Your current data is kept as a rollback copy in the restore-rollback folder inside the data directory, so nothing is lost either way."),
    h("div", { class: "row" }, button("Restart now", () => restartFalco("The staged restore is applied when Falco restarts."), "primary")));
}

// restoreDialog asks for one stored archive's passphrase and stages its
// restore. The passphrase is asked only here, inside the dialog; a wrong one
// is reported inline and the dialog stays open. It resolves true when a
// restore was staged, false when cancelled.
function restoreDialog(b) {
  return openDialog("Restore from this backup", (done) => {
    const out = slotEl();
    const pass = input("password", "", { autocomplete: "off" });
    const stage = h("button", { type: "submit", class: "btn primary" }, "Stage restore");
    const form = h("form", { class: "dialog-body" },
      h("p", {}, "Archive from " + new Date(b.created).toLocaleString() + ". The restore is applied when Falco restarts; your current data is kept as a rollback copy in the restore-rollback folder inside the data directory, so nothing is lost either way."),
      out,
      field("Passphrase", pass, { help: "The passphrase this archive was created with." }),
      dialogFoot(button("Cancel", () => done(false), "ghost"), stage));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!pass.value) { failIn(out, "Enter the archive's passphrase."); pass.focus(); return; }
      const r = await busy(stage, "Staging…", () => api("POST", "/api/backups/" + encodeURIComponent(b.name) + "/restore", { passphrase: pass.value }));
      if (!r.ok) { failIn(out, errMsg(r)); return; }
      done(true);
    });
    setTimeout(() => pass.focus(), 0);
    return form;
  });
}

// uploadDialog stages a restore from an uploaded archive file, for recovering
// onto a fresh installation. The file and its passphrase are asked only here.
// It resolves true when a restore was staged, false when cancelled.
function uploadDialog() {
  return openDialog("Restore from a file", (done) => {
    const out = slotEl();
    const file = input("file", "", { accept: ".falco-backup" });
    const pass = input("password", "", { autocomplete: "off" });
    const stage = h("button", { type: "submit", class: "btn primary" }, "Stage restore");
    const form = h("form", { class: "dialog-body" },
      h("p", {}, "Upload an archive to recover this installation from it. The restore is applied when Falco restarts; your current data is kept as a rollback copy in the restore-rollback folder inside the data directory."),
      out,
      field("Archive file", file),
      field("Passphrase", pass, { help: "The passphrase the archive was created with." }),
      dialogFoot(button("Cancel", () => done(false), "ghost"), stage));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!file.files || !file.files.length) { failIn(out, "Choose an archive file."); return; }
      if (!pass.value) { failIn(out, "Enter the archive's passphrase."); pass.focus(); return; }
      const fd = new FormData();
      fd.append("passphrase", pass.value);
      fd.append("file", file.files[0]);
      const r = await busy(stage, "Staging…", () => uploadRestore(fd));
      if (!r.ok) { failIn(out, errMsg(r)); return; }
      done(true);
    });
    return form;
  });
}

// backupTab builds the tab: the head, a staged-restore notice when one waits,
// the two option tabs, then the archives table with its row actions. The list
// reloads after every change, so the table always shows what the server has.
async function backupTab(box) {
  const out = slotEl();
  const createOut = slotEl();
  const schedOut = slotEl();
  const stagedSlot = h("div", {});
  const listBox = h("div", {});
  let backups = [];
  let listLoaded = false;
  let restoreState = null;

  // drawStaged shows the waiting-restore notice above the tabs, or nothing.
  const drawStaged = () => {
    fill(stagedSlot, restoreState && restoreState.staged ? stagedNotice(restoreState.name) : null);
  };

  // onStaged runs after a restore dialog staged an archive: it reloads the
  // restore status, shows the notice and says what happens next.
  const onStaged = async () => {
    const r = await api("GET", "/api/backups/restore");
    if (r.ok) { restoreState = r.data || { staged: false }; } else { settingsLoadError("the restore status", errMsg(r)); }
    drawStaged();
    toast("Restore staged. Restart Falco to apply it.");
  };

  // expiryCell renders the Expires column: scheduled archives never expire,
  // a one-time archive shows how long it is kept (or an Expired pill once it
  // has lapsed but not yet been swept), always with the exact date beneath.
  const expiryCell = (b) => {
    if (!b.one_time) return "–";
    const exact = h("span", { class: "sub" }, new Date(b.expires).toLocaleString());
    return b.expired ? [pill("Expired", "bad"), exact] : [relTime(b.expires), exact];
  };

  // drawList fills the section with the table or the empty state. When the
  // list has not loaded it renders nothing: the shell's error slot explains
  // the failure, so the tab must not stack a second message.
  const count = h("span", { class: "count" });
  const listHead = sectionHead("Stored archives", "One-time archives are removed 7 days after creation; scheduled ones follow the retention count.",
    button("Restore from a file…", async () => { if (await uploadDialog()) await onStaged(); }));
  listHead.querySelector("h2").append(count);

  const drawList = () => {
    count.hidden = !listLoaded || backups.length === 0;
    fill(count, String(backups.length), h("span", { class: "sr-only" }, backups.length === 1 ? " backup" : " backups"));
    if (!listLoaded) { fill(listBox); return; }
    fill(listBox, backups.length ? dataTable([
      { label: "Created", cell: (b) => [relTime(b.created), h("span", { class: "sub" }, new Date(b.created).toLocaleString())] },
      { label: "Kind", cell: (b) => pill(b.one_time ? "One-time" : "Scheduled", b.one_time ? "warn" : "ok") },
      { label: "Size", cell: (b) => fmtBytes(b.size) },
      { label: "Expires", cell: expiryCell },
      { label: "Actions", cls: "actions", cell: (b) => h("div", { class: "row" },
        h("a", { class: "icon-btn", href: "/api/backups/" + encodeURIComponent(b.name) + "/download", download: b.name, title: "Download", "aria-label": "Download backup from " + new Date(b.created).toLocaleString() }, icon("download")),
        menuButton("more", "Actions for the backup from " + new Date(b.created).toLocaleString(), [
          { label: "Restore from this backup…", icon: "back", onclick: async () => { if (await restoreDialog(b)) await onStaged(); } },
          { label: "Delete backup", icon: "trash", danger: true, onclick: () => remove(b) }])) },
    ], backups, { caption: "Backups", pageSize: SETTINGS_PAGE }) : emptyIn("download", "No backups yet", "Create one in the Back up now tab above."));
  };

  // refresh reloads the list from the server. A failure goes to the shell's
  // error slot and leaves the current list untouched.
  const refresh = async () => {
    const r = await api("GET", "/api/backups");
    if (!r.ok) { settingsLoadError("backups", errMsg(r)); return; }
    listLoaded = true;
    backups = r.data.backups || [];
    drawList();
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

  // The initial loads run together; failures are reported in a fixed order —
  // list, schedule, restore status — so the shell's error slot names the
  // backups first when the server is down.
  const [listReply, schedReply, restoreReply] = await Promise.all([
    api("GET", "/api/backups"),
    api("GET", "/api/backups/schedule"),
    api("GET", "/api/backups/restore"),
  ]);

  const tabs = subTabs([
    { id: "now", label: "Back up now", build: (b) => fill(b, createPanel(createOut, refresh)) },
    { id: "schedule", label: "Schedule a backup", build: (b) => { if (schedReply.ok) fill(b, schedulePanel(schedReply.data.schedule || {}, schedOut)); } },
  ], "Backup options");

  fill(box, h("div", { class: "stack-lg" }, stagedSlot, tabs,
    h("section", { class: "section" }, listHead, out, listBox)));

  if (listReply.ok) { listLoaded = true; backups = listReply.data.backups || []; } else { settingsLoadError("backups", errMsg(listReply)); }
  if (!schedReply.ok) settingsLoadError("the schedule", errMsg(schedReply));
  if (restoreReply.ok) { restoreState = restoreReply.data || { staged: false }; } else { settingsLoadError("the restore status", errMsg(restoreReply)); }
  drawList();
  drawStaged();
}
