// Falco web UI: owner file browsing for remote file accounts. The folder path
// is its own encapsulated bar above the list, in the same well style as the
// toolbar, with quiet link steps and chevron spacers between them; each file
// row carries one actions menu like the Library's: Download, Move or rename
// when the account allows it, Delete last and confirmed. Components and
// spacing follow docs/design-language.md.
"use strict";

// FILES_PAGE is how many entries one browse page holds.
const FILES_PAGE = 50;
// OWNER_UPLOAD_LIMIT is the largest upload the server accepts. No API response
// carries the limit, so the page keeps its own copy; the server enforces it too.
const OWNER_UPLOAD_LIMIT = 50 * 1024 * 1024;

// ownerFileSize labels bytes in binary units.
function ownerFileSize(n) {
  if (n >= 1024 * 1024 * 1024) return (n / (1024 * 1024 * 1024)).toFixed(1) + " GiB";
  if (n >= 1024 * 1024) return (n / (1024 * 1024)).toFixed(1) + " MiB";
  if (n >= 1024) return Math.round(n / 1024) + " KiB";
  return n + " bytes";
}

// filesView browses one account with opaque folder references and bounded pages.
async function filesView(root) {
  let gone = false, generation = 0, accounts = [], selected = "", folder = "", cursor = "", nextCursor = "";
  let history = [], crumbs = [], canWrite = false, canUpload = false, canDelete = false, focusList = false, mutating = false;
  const notice = slotEl();
  const contents = h("div", { class: "stack" });
  // options is the toolbar directly under the page head; it holds the account
  // picker once the accounts are loaded.
  const options = h("div", { class: "toolbar", hidden: true });
  const accessNote = slotEl();
  const picker = h("input", { type: "file", hidden: true, "aria-label": "File to upload" });
  const upload = button("Upload file", () => picker.click(), "primary");
  upload.disabled = true;
  // pager pages the listing one cursor page at a time; browse reports the range.
  const pager = pagerBar((n) => {
    if (n === history.length + 1) {
      if (!nextCursor) return;
      history.push(cursor);
      cursor = nextCursor;
    } else if (n === history.length - 1) {
      if (!history.length) return;
      cursor = history.pop() || "";
    } else {
      return;
    }
    focusList = true;
    browse();
  });
  root.replaceChildren(h("div", { class: "page" },
    pageHead("Files", "Browse files in an account. These are separate from the Library.", upload),
    options, notice, accessNote, contents, picker));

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
          folders.replaceChildren(loadErrorNotice("folders", errMsg(result), () => loadFolders(true)));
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

  // fileMenu builds the one actions menu of a file row, as the Library does:
  // Download first, Move or rename when the account allows it, and Delete
  // last, confirmed. Folders open from their name, so they get no menu.
  function fileMenu(item) {
    const items = [{ label: "Download", onclick: () => download(item) }];
    if (canWrite && item.mutation_available === true) items.push({ label: "Move or rename…", onclick: () => move(item) });
    if (canDelete && item.mutation_available === true) items.push({ label: "Delete", danger: true, onclick: () => deleteFile(item) });
    return menuButton("more", "Actions for " + item.name, items);
  }

  // browse loads a page and preserves the selected account on errors.
  async function browse() {
    const token = ++generation;
    upload.disabled = true;
    if (!selected) return;
    contents.replaceChildren(h("p", { class: "loading" }, "Loading files…"));
    const q = new URLSearchParams({ limit: String(FILES_PAGE) });
    if (folder) q.set("folder_id", folder);
    if (cursor) q.set("cursor", cursor);
    const result = await api("GET", base() + "/browse?" + q.toString());
    if (gone || token !== generation) return;
    if (!result.ok) {
      // A failed browse leaves Upload as the account allows it, not disabled.
      upload.disabled = !canUpload;
      const failed = loadErrorNotice("files", errMsg(result), () => browse());
      failed.querySelector(".row").append(
        button("Return to root", () => { folder = ""; cursor = ""; history = []; crumbs = []; focusList = true; browse(); }, "small ghost"));
      contents.replaceChildren(failed);
      return;
    }
    setSlot(notice);
    upload.disabled = !canUpload;
    nextCursor = result.data.next_cursor || "";
    const goFolder = (item) => {
      crumbs.push({ id: folder, name: item.name });
      folder = item.id; cursor = ""; history = []; focusList = true;
      browse();
    };
    // The breadcrumb trail: quiet links with a chevron spacer between the
    // steps, not hover-effect buttons. The current folder is plain text marked
    // aria-current; every earlier step and Root are link-styled buttons that
    // jump back to that folder.
    const goRoot = () => { folder = ""; cursor = ""; history = []; crumbs = []; focusList = true; browse(); };
    const steps = [{ label: "Root", go: goRoot }];
    crumbs.forEach((crumb, i) => {
      steps.push({
        label: crumb.name,
        go: i === crumbs.length - 1 ? null : () => {
          folder = crumbs[i + 1].id; crumbs = crumbs.slice(0, i + 1); cursor = ""; history = []; focusList = true; browse();
        },
      });
    });
    const trail = h("ol", {}, steps.map((s, i) => h("li", {},
      i ? h("span", { class: "crumb-sep", "aria-hidden": "true" }, icon("next")) : null,
      s.go ? h("button", { type: "button", class: "crumb-link", onclick: s.go }, s.label)
        : h("span", { class: "crumb-here", "aria-current": "location" }, s.label))));
    const entries = result.data.items || [];
    const rows = entries.length ? dataTable([
      { label: "Name", cls: "main", cell: (item) => item.kind === "folder"
        ? button(item.name, () => goFolder(item), "small ghost", { "aria-label": "Open folder " + item.name })
        : [item.name, canWrite && item.mutation_available !== true ? h("span", { class: "sub" }, "Move and delete unavailable: file version unknown.") : null] },
      { label: "Type", cell: (item) => item.kind === "folder" ? "Folder" : "File" },
      { label: "Size", cls: "num", cell: (item) => item.size == null ? "Not reported" : ownerFileSize(item.size) },
      { label: "Actions", cls: "actions", cell: (item) => item.kind === "file" ? fileMenu(item) : null },
    ], entries, { caption: "Files in this folder" }) : emptyCard("folder", "No files in this folder",
      canUpload ? "Files you upload appear here." : "Files in this folder will appear here.",
      canUpload ? button("Upload file", () => picker.click(), "primary") : null);
    const page = history.length;
    const from = page * FILES_PAGE;
    pager.set(page, entries.length ? (from + 1) + "–" + (from + entries.length) : "0 files", !!nextCursor);
    const heading = h("h2", { tabindex: "-1" }, "Folder contents");
    // The pager is the table's footer: it sits inside the table's border, as
    // on the Library page, never as a bare row floating below it. An empty
    // folder keeps it beside the empty state (hidden unless a next page exists).
    const parts = [h("nav", { class: "crumbs", "aria-label": "Folder breadcrumb" }, trail), heading, rows];
    if (entries.length) rows.append(pager.el); else parts.push(pager.el);
    contents.replaceChildren(...parts);
    if (focusList) { focusList = false; heading.focus(); }
  }

  picker.addEventListener("change", async () => {
    const file = picker.files[0];
    picker.value = "";
    if (!file || !selected || !canUpload) return;
    if (file.size > OWNER_UPLOAD_LIMIT) { error("The file is over 50 MiB."); return; }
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
  if (!response.ok) { contents.replaceChildren(loadErrorNotice("file accounts", errMsg(response), () => filesView(root))); return () => { gone = true; }; }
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
      ? h("p", { class: "notice info" }, "This account is read-only for you and the agent.")
      : !canUpload ? h("p", { class: "notice info" }, "Binary uploads are unavailable for this account. Use an account with upload support.") : null);
    browse();
  };
  const choice = select(accounts.map((a) => ({ value: a.id, label: a.name })), selected, change, "File account");
  options.replaceChildren(field("File account", choice.el, "Change access in Settings → File accounts."));
  options.hidden = false;
  change(selected);
  return () => { gone = true; generation++; };
}
