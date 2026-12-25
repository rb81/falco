// Falco web UI: the Backup tab of the settings screen. It creates one-time
// encrypted backups of the data directory, lists every archive with its kind,
// size and expiry, and downloads or deletes them. Scheduled backups and the
// restore flow join this page as they ship; the table and the create card stay
// the same.
"use strict";

// backupTab builds the tab: a create card, then the archives section. The list
// reloads after every change, so the table always shows what the server has.
async function backupTab(box) {
  const out = slotEl();
  const listBox = h("div", {});
  let backups = [];
  let loadFailed = null;

  const head = sectionHead("Backups", "Encrypted archives of this data directory. One-time backups expire after 7 days.");
  const count = h("span", { class: "count" });
  head.querySelector("h2").append(count);

  // drawList fills the section: the table, the empty state or the error.
  const drawList = () => {
    count.hidden = backups.length === 0 && !loadFailed;
    fill(count, String(backups.length), h("span", { class: "sr-only" }, backups.length === 1 ? " backup" : " backups"));
    if (loadFailed) { fill(listBox, errorNote("Could not load the backups. " + loadFailed)); return; }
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

  // refresh reloads the list from the server.
  const refresh = async () => {
    const r = await api("GET", "/api/backups");
    if (!r.ok) { loadFailed = errMsg(r); drawList(); return; }
    loadFailed = null;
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

  fill(box, h("div", { class: "stack-lg" }, form, h("section", { class: "section" }, head, out, listBox)));
  await refresh();
}
