// Falco web UI: owner file browsing and retained managed-data actions.
"use strict";

// ownerFileSize labels bytes in binary units.
function ownerFileSize(n) {
  if (n >= 1024 * 1024 * 1024) return (n / (1024 * 1024 * 1024)).toFixed(1) + " GiB";
  if (n >= 1024 * 1024) return (n / (1024 * 1024)).toFixed(1) + " MiB";
  if (n >= 1024) return Math.round(n / 1024) + " KiB";
  return n + " bytes";
}

// filesView browses one account with opaque folder references and bounded pages.
async function filesView(root) {
  let gone = false, generation = 0, accounts = [], selected = "", folder = "", cursor = "";
  let history = [], crumbs = [], canWrite = false, canUpload = false, canDelete = false, focusList = false, mutating = false;
  const notice = slotEl();
  const contents = h("div", { class: "stack" });
  const options = h("div", {});
  const accessNote = slotEl();
  const picker = h("input", { type: "file", hidden: true, "aria-label": "File to upload" });
  const upload = button("Upload file", () => picker.click(), "primary");
  upload.disabled = true;
  root.replaceChildren(h("div", { class: "page" },
    pageHead("Files", "Browse files in an account. These are separate from the Library.", upload),
    h("p", { class: "notice info" }, "Your access here follows the account's access level, set in Settings > File accounts."),
    notice, options, accessNote, contents, picker));

  // error keeps a failure visible rather than reporting an empty listing.
  const error = (text) => setSlot(notice, h("p", { class: "notice bad", role: "alert" }, text));
  const base = () => "/api/owner-files/" + encodeURIComponent(selected);

  // move chooses an opaque destination and optionally a replacement name.
  async function move(file) {
    if (mutating) return;
    const account = selected, sourceFolder = folder, endpoint = base();
    let alive = true;
    // reportMove keeps an in-flight result visible even if its dialog was closed.
    async function reportMove(result) {
      if (gone || selected !== account || folder !== sourceFolder) return;
      if (!result.ok) { error(errMsg(result)); return; }
      toast("File moved or renamed.");
      cursor = ""; history = []; focusList = true;
      await browse();
    }
    const moved = await openDialog("Move or rename " + file.name, (close) => {
      let destination = sourceFolder, label = crumbs.length ? crumbs[crumbs.length - 1].name : "Root";
      let parents = crumbs.map((crumb, i) => ({ id: crumb.id, label: i ? crumbs[i - 1].name : "Root" }));
      let page = "", pages = [], request = 0, saving = false;
      const out = slotEl();
      const folders = h("div", { class: "stack", tabindex: "-1", "aria-live": "polite" });
      const name = input("text", "", { maxlength: 255 });
      const save = h("button", { type: "submit", class: "btn primary" }, "Move or rename");
      const finish = (value) => { alive = false; close(value); };

      // loadFolders browses only folders within the selected account.
      async function loadFolders(focus) {
        const seq = ++request;
        save.disabled = true;
        folders.replaceChildren(h("p", { class: "loading" }, "Loading folders…"));
        const q = new URLSearchParams({ limit: "50" });
        if (destination) q.set("folder_id", destination);
        if (page) q.set("cursor", page);
        const result = await api("GET", endpoint + "/browse?" + q.toString());
        if (!alive || seq !== request) return;
        if (!result.ok) {
          folders.replaceChildren(errorNote(errMsg(result)), button("Retry", () => loadFolders(true), "small"));
          if (focus) folders.focus();
          return;
        }
        save.disabled = false;
        const root = button("Root", () => {
          if (saving) return;
          destination = ""; label = "Root"; parents = []; page = ""; pages = []; loadFolders(true);
        }, "small ghost");
        const up = button("Parent folder", () => {
          if (saving || !parents.length) return;
          const parent = parents.pop();
          destination = parent.id; label = parent.label; page = ""; pages = []; loadFolders(true);
        }, "small");
        up.disabled = !parents.length;
        const entries = (result.data.items || []).filter((item) => item.kind === "folder");
        const next = button("Next", () => {
          if (saving) return;
          pages.push(page); page = result.data.next_cursor; loadFolders(true);
        }, "small");
        next.disabled = !result.data.next_cursor;
        const previous = button("Previous", () => {
          if (saving) return;
          page = pages.pop() || ""; loadFolders(true);
        }, "small");
        previous.disabled = !pages.length;
        folders.replaceChildren(h("p", {}, "Destination: " + label), h("div", { class: "row" }, root, up),
          entries.length ? h("div", { class: "stack" }, entries.map((item) =>
            button(item.name, () => {
              if (saving) return;
              parents.push({ id: destination, label }); destination = item.id; label = item.name;
              page = ""; pages = []; loadFolders(true);
            }, "small ghost", { "aria-label": "Choose folder " + item.name })))
            : h("p", { class: "hint" }, "No folders on this page."),
          h("div", { class: "row end" }, previous, next));
        if (focus) folders.focus();
      }

      const form = h("form", { class: "dialog-body" },
        field("New name (optional)", name, "Leave blank to keep the current name."),
        h("p", { class: "hint" }, "Choose a destination. Existing files are not overwritten."),
        folders, out, dialogFoot(button("Cancel", () => finish(false), "ghost"), save));
      form.addEventListener("submit", async (event) => {
        event.preventDefault();
        if (saving || mutating || save.disabled) return;
        saving = true; mutating = true;
        const result = await busy(save, "Moving…", () => api("POST", endpoint + "/move/" + encodeURIComponent(file.id),
          { destination_folder_id: destination, name: name.value }));
        saving = false; mutating = false;
        if (!alive) { await reportMove(result); return; }
        if (!result.ok) { failIn(out, errMsg(result)); return; }
        finish(true);
      });
      loadFolders(false);
      return form;
    });
    alive = false;
    if (moved) await reportMove({ ok: true });
  }

  // deleteFile confirms a permanent deletion and keeps failures visible.
  async function deleteFile(file) {
    if (mutating) return;
    const account = selected, sourceFolder = folder, endpoint = base();
    if (!await confirmDialog("Delete " + file.name + "?", "This permanently deletes the file. It cannot be undone.", "Delete file", true)) return;
    if (mutating || gone || selected !== account || folder !== sourceFolder) return;
    mutating = true;
    const result = await api("POST", endpoint + "/delete/" + encodeURIComponent(file.id), { confirm: true });
    mutating = false;
    if (gone || selected !== account || folder !== sourceFolder) return;
    if (!result.ok) { error(errMsg(result)); return; }
    toast("File deleted.");
    cursor = ""; history = []; focusList = true;
    await browse();
  }

  // download fetches the attachment with the same-origin marker and session.
  async function download(file) {
    let response;
    try {
      response = await fetch(base() + "/download/" + encodeURIComponent(file.id), {
        headers: { "X-Falco-Request": "1" }, credentials: "same-origin",
      });
    } catch (e) { error("Could not reach the server."); return; }
    if (!response.ok) {
      if (response.status === 401) { csrf = ""; onUnauthorized(); }
      let message = "Could not download the file.";
      try { message = (await response.json()).error || message; } catch (e) { /* use the safe message */ }
      error(message);
      return;
    }
    let blob;
    try { blob = await response.blob(); } catch (e) { error("The download was interrupted. Try again."); return; }
    const url = URL.createObjectURL(blob);
    const link = h("a", { href: url, download: file.name });
    document.body.append(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    setSlot(notice);
  }

  // browse loads a page and preserves the selected account on errors.
  async function browse() {
    const token = ++generation;
    upload.disabled = true;
    if (!selected) return;
    contents.replaceChildren(h("p", { class: "loading" }, "Loading files…"));
    const q = new URLSearchParams({ limit: "50" });
    if (folder) q.set("folder_id", folder);
    if (cursor) q.set("cursor", cursor);
    const result = await api("GET", base() + "/browse?" + q.toString());
    if (gone || token !== generation) return;
    if (!result.ok) {
      contents.replaceChildren(errorNote(errMsg(result)), h("div", { class: "row" },
        button("Retry", () => browse(), "small"),
        button("Return to root", () => { folder = ""; cursor = ""; history = []; crumbs = []; focusList = true; browse(); }, "small ghost")));
      return;
    }
    setSlot(notice);
    upload.disabled = !canUpload;
    const goFolder = (item) => {
      crumbs.push({ id: folder, name: item.name });
      folder = item.id; cursor = ""; history = []; focusList = true;
      browse();
    };
    const back = button("Root", () => { folder = ""; cursor = ""; history = []; crumbs = []; focusList = true; browse(); }, "small ghost");
    const trail = [back];
    crumbs.forEach((crumb, i) => {
      const current = i === crumbs.length - 1;
      trail.push(current ? h("span", { "aria-current": "location" }, crumb.name)
        : button(crumb.name, () => {
          folder = crumbs[i + 1].id; crumbs = crumbs.slice(0, i + 1); cursor = ""; history = []; focusList = true; browse();
        }, "small ghost"));
    });
    const entries = result.data.items || [];
    const rows = entries.length ? dataTable([
      { label: "Name", cls: "main", cell: (item) => item.kind === "folder"
        ? button(item.name, () => goFolder(item), "small ghost", { "aria-label": "Open folder " + item.name })
        : item.name },
      { label: "Type", cell: (item) => item.kind === "folder" ? "Folder" : "File" },
      { label: "Size", cls: "num", cell: (item) => item.size == null ? "Not reported" : ownerFileSize(item.size) },
      { label: "Actions", cls: "actions", cell: (item) => item.kind === "file" ? [
        button("Download", () => download(item), "small ghost", { "aria-label": "Download " + item.name }),
        canWrite && item.mutation_available === true ? button("Move or rename", () => move(item), "small ghost", { "aria-label": "Move or rename " + item.name }) : null,
        canDelete && item.mutation_available === true ? button("Delete", () => deleteFile(item), "small ghost danger", { "aria-label": "Delete " + item.name }) : null,
        canWrite && item.mutation_available !== true ? h("span", { class: "hint" }, "Move and delete unavailable: file version unknown.") : null,
      ] : null },
    ], entries, { caption: "Files in this folder" }) : emptyCard("folder", "No files in this folder", "Files in this folder will appear here.", null);
    const previous = button("Previous", () => { cursor = history.pop() || ""; focusList = true; browse(); }, "small");
    previous.disabled = !history.length;
    const next = button("Next", () => { history.push(cursor); cursor = result.data.next_cursor; focusList = true; browse(); }, "small");
    next.disabled = !result.data.next_cursor;
    const heading = h("h2", { tabindex: "-1" }, "Folder contents");
    contents.replaceChildren(h("nav", { class: "row", "aria-label": "Folder breadcrumb" }, trail),
      heading, rows, h("div", { class: "row end" }, previous, next));
    if (focusList) { focusList = false; heading.focus(); }
  }

  picker.addEventListener("change", async () => {
    const file = picker.files[0];
    picker.value = "";
    if (!file || !selected || !canUpload) return;
    if (file.size > 50 * 1024 * 1024) { error("The file is over 50 MiB."); return; }
    const q = new URLSearchParams({ name: file.name });
    if (folder) q.set("parent_id", folder);
    upload.disabled = true;
    const result = await api("POST", base() + "/upload?" + q.toString(), file, "application/octet-stream");
    if (gone) return;
    if (!result.ok) { upload.disabled = !canUpload; error(errMsg(result)); return; }
    toast("Uploaded " + file.name + ".");
    cursor = ""; history = [];
    await browse();
  });

  const response = await api("GET", "/api/file-accounts");
  if (gone) return () => {};
  if (!response.ok) { error(errMsg(response)); return () => { gone = true; }; }
  accounts = (response.data["file-accounts"] || []).filter((a) => a.enabled);
  if (!accounts.length) {
    contents.replaceChildren(emptyCard("fileAccounts", "No enabled file accounts", "Add or enable an account in Settings.", h("a", { class: "btn", href: "#/settings/file-accounts" }, "File accounts")));
    return () => { gone = true; };
  }
  selected = accounts[0].id;
  const change = (id) => {
    selected = id; folder = ""; cursor = ""; history = []; crumbs = []; focusList = false;
    const account = accounts.find((a) => a.id === id);
    canWrite = !!account && (account.access === "read_write" || account.access === "full");
    canUpload = canWrite && account.owner_upload_available === true;
    canDelete = !!account && account.access === "full";
    setSlot(accessNote, !canWrite
      ? h("p", { class: "notice info" }, "This account is read-only for you and the agent. Change its access level in File accounts to allow changes.")
      : !canUpload ? h("p", { class: "notice info" }, "Binary uploads are unavailable for this account. Use an account with upload support.") : null);
    browse();
  };
  const choice = select(accounts.map((a) => ({ value: a.id, label: a.name })), selected, change, "File account");
  options.replaceChildren(field("File account", choice.el, "Change access in Settings → File accounts."));
  change(selected);
  return () => { gone = true; generation++; };
}

// retainedFilesCard makes preserved local data visible even without any plugin.
async function retainedFilesCard() {
  const out = slotEl();
  const list = h("div", { class: "stack", tabindex: "-1", role: "region", "aria-label": "Retained local data" });
  let cursor = "", history = [];
  const refresh = button("Refresh", () => load(), "small");

  // recover asks for an enabled writable account and lets the backend check eligibility.
  async function recover(item) {
    const accounts = await api("GET", "/api/file-accounts");
    if (!accounts.ok) { failIn(out, errMsg(accounts)); return; }
    const choices = (accounts.data["file-accounts"] || []).filter((a) => a.enabled && (a.access === "read_write" || a.access === "full"));
    if (!choices.length) {
      setSlot(out, h("div", { class: "notice warn", role: "status" },
        h("p", {}, "Add or enable an empty compatible file account with write access before recovering."),
        h("a", { href: "#/settings/plugins" }, "Open Plugins")));
      return;
    }
    const chosen = await openDialog("Recover " + item.label, (close) => {
      const pick = select(choices.map((a) => ({ value: a.id, label: a.name })), choices[0].id, null, "Destination file account");
      return h("div", { class: "dialog-body" },
        h("p", {}, "Choose an empty compatible account. Its access level applies to you and the agent. Recovery will be refused if the account is not eligible."),
        field("Destination account", pick.el),
        dialogFoot(button("Cancel", () => close(null), "ghost"), button("Recover", () => close(pick.value), "primary")));
    });
    if (!chosen) return;
    const result = await api("POST", "/api/managed-files/retained/" + encodeURIComponent(item.id) + "/recover", { instance_id: chosen });
    if (!result.ok) { failIn(out, errMsg(result)); return; }
    toast("Recovered " + item.label + ".");
    cursor = ""; history = [];
    await load(true, true);
  }

  // cleanup requires an explicit confirmation and reports queued work, not success.
  async function cleanup(item) {
    if (!await confirmDialog("Delete " + item.label + "?", "This permanently deletes the retained local files. It cannot be undone.", "Delete retained data", true)) return;
    const result = await api("POST", "/api/managed-files/retained/" + encodeURIComponent(item.id) + "/cleanup", { confirm: true });
    if (!result.ok) { failIn(out, errMsg(result)); return; }
    setSlot(out, h("p", { class: "notice info", role: "status" }, "Cleanup is queued. Refresh to check its result."));
    await load(false, true);
  }

  // load displays a bounded page and preserves failed jobs for retry.
  async function load(clear = true, moveFocus = false) {
    const q = new URLSearchParams({ limit: "50" });
    if (cursor) q.set("cursor", cursor);
    const result = await api("GET", "/api/managed-files/retained?" + q.toString());
    if (!result.ok) { list.replaceChildren(errorNote(errMsg(result))); if (moveFocus) list.focus(); return; }
    if (clear) setSlot(out);
    const items = result.data.items || [];
    const rows = items.length ? dataTable([
      { label: "Name", cls: "main", cell: (item) => item.label },
      { label: "Status", cell: (item) => item.state === "cleanup_pending" ? "Cleanup pending" : item.state === "cleanup_failed" ? "Cleanup failed" : "Retained" },
      { label: "Retained", cell: (item) => item.retained_at ? new Date(item.retained_at).toLocaleDateString() : "Not reported" },
      { label: "Size", cls: "num", cell: (item) => item.size == null ? "Unknown" : ownerFileSize(item.size) },
      { label: "Actions", cls: "actions", cell: (item) => item.state === "cleanup_pending" ? null : [
        item.state === "retained" ? button("Recover", () => recover(item), "small", { "aria-label": "Recover " + item.label }) : null,
        button(item.state === "cleanup_failed" ? "Retry cleanup" : "Delete", () => cleanup(item), "small ghost danger", { "aria-label": "Delete retained data " + item.label }),
      ] },
    ], items, { caption: "Retained local data" }) : h("p", { class: "hint" }, "No retained data on this page.");
    const prev = button("Previous", () => { cursor = history.pop() || ""; load(true, true); }, "small");
    prev.disabled = !history.length;
    const next = button("Next", () => { history.push(cursor); cursor = result.data.next_cursor; load(true, true); }, "small");
    next.disabled = !result.data.next_cursor;
    list.replaceChildren(rows, h("div", { class: "row end" }, prev, next));
    if (moveFocus) list.focus();
  }
  await load();
  return card({ title: "Retained local files", hint: "Removing an account keeps its local data. Recover it or explicitly delete it here, even if its plugin is removed.",
    body: [out, list], foot: refresh });
}
