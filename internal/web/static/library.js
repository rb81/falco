// Falco web UI: the Library screen. The Library holds reference files the user
// adds on purpose (PDF, Word, Excel, PowerPoint, OpenDocument, text). Each file
// is a table row with its status, type, size, who can use it (chips: Global, or
// one chip per workspace) and actions. A usage card shows the space used against
// the quota, a drop zone adds files, and a search card looks through all files
// by keyword or meaning. libTable, libNotices, libTags and libUploaded are
// shared with the workspace settings, which lists one workspace's files. Components and spacing follow docs/design-language.md.
"use strict";

// LIB_STATUS gives each file status its pill colour and plain words.
const LIB_STATUS = {
  queued: ["info", "Waiting"], converting: ["info", "Reading"], ready: ["ok", "Ready"], failed: ["bad", "Failed"],
};
// LIB_TYPES names each format the converter reports.
const LIB_TYPES = {
  pdf: "PDF", text: "Text, Markdown or CSV", docx: "Word", xlsx: "Excel", pptx: "PowerPoint",
  odt: "OpenDocument text", ods: "OpenDocument spreadsheet", odp: "OpenDocument presentation",
};
// LIB_PAGE is how many files load at first and each time "Show more" is used.
const LIB_PAGE = 100;
// LIB_ACCEPT lists the file types the picker offers; the server decides by content.
const LIB_ACCEPT = ".pdf,.txt,.md,.csv,.docx,.xlsx,.pptx,.odt,.ods,.odp";

// libSize writes a byte count in plain words.
function libSize(n) {
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1).replace(".0", "") + " GiB";
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1).replace(".0", "") + " MiB";
  if (n >= 1 << 10) return Math.round(n / (1 << 10)) + " KiB";
  return n + " bytes";
}

// libNotices returns one notice per file that needs the user's attention: a file
// that could not be read, one that was cut short, or one tagged with a workspace
// that is gone.
function libNotices(files) {
  const out = [];
  for (const f of files) {
    if (f.status === "failed") out.push(h("p", { class: "notice bad", role: "alert" }, f.name + ": " + (f.reason || "The file could not be read.")));
    if (f.truncated) out.push(h("p", { class: "notice warn", role: "status" }, f.name + ": only the first part of its text was kept because it is very long."));
    if ((f.workspaces || []).some((id) => !Workspaces.nameOf(id))) out.push(h("p", { class: "notice warn", role: "status" }, f.name + ": one of its workspaces no longer exists."));
  }
  return out;
}

// libProgress words how far reading a file has got: its status, and for a ready
// file whether searching by meaning is prepared.
function libProgress(f) {
  if (f.status !== "ready" || !f.chunks || f.embedded >= f.chunks) return "";
  return "Preparing search: " + f.embedded + " of " + f.chunks + " parts";
}

// libTags draws who can use a file as chips: one "Global" chip, or one chip per
// workspace. The chips are a list so a screen reader counts them.
function libTags(f) {
  const names = f.global ? [h("li", { class: "tag-chip global" }, "Global")]
    : f.workspaces.map((id) => h("li", { class: "tag-chip" }, Workspaces.nameOf(id) || "Deleted workspace"));
  return h("ul", { class: "tag-chips", "aria-label": "Available to" }, names);
}

// libTagsDialog lets the user choose who can use a file: Global, or any number
// of workspaces. Choosing Global clears and disables the workspace boxes, since
// a global file is already in every workspace. It resolves true after a save.
function libTagsDialog(f) {
  return openDialog("Available to: " + f.name, (done) => {
    const slot = h("div", {});
    const globalBox = checkbox("Global (every chat)", f.global);
    const boxes = Workspaces.list.map((w) => ({ id: w.id, box: checkbox(w.name, !f.global && f.workspaces.includes(w.id)) }));
    const save = h("button", { type: "submit", class: "btn primary" }, "Save");
    const sync = () => {
      for (const b of boxes) { if (globalBox.box.checked) b.box.box.checked = false; b.box.box.disabled = globalBox.box.checked; }
      save.disabled = !globalBox.box.checked && !boxes.some((b) => b.box.box.checked);
    };
    globalBox.box.addEventListener("change", sync);
    for (const b of boxes) b.box.box.addEventListener("change", sync);
    sync();
    const form = h("form", { class: "dialog-body" }, slot,
      h("fieldset", { class: "group stack" }, h("legend", {}, "Who can use this file"),
        globalBox.el, boxes.map((b) => b.box.el),
        h("p", { class: "hint" }, "Chats in a chosen workspace can read the file. Global files are available in every chat. To stop sharing a file, delete it.")),
      dialogFoot(button("Cancel", () => done(null), "ghost"), save));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const picked = boxes.filter((b) => b.box.box.checked).map((b) => b.id);
      const body = globalBox.box.checked ? { global: true } : { workspaces: picked };
      const r = await busy(save, "Saving…", () => api("PUT", "/api/library/" + f.id, body));
      if (!r.ok) { fill(slot, h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
      toast(body.global ? f.name + " is now global." : f.name + " is now available in " + picked.map((id) => Workspaces.nameOf(id) || "a workspace").join(", ") + ".");
      done(true);
    });
    return form;
  });
}

// libUploaded tells the user what an upload did. A file already in the Library
// is not added twice: the answer says whether its tags changed, and the toast
// says where it is available now. workspace is the id the upload asked for, or
// "" for global.
function libUploaded(file, data, workspace) {
  if (!data.duplicate) { toast("Added " + file.name + ". It is being read."); return; }
  if (!data.tags_changed) { toast(file.name + " is already in the Library.", "info"); return; }
  const where = data.file.global ? "now global" : "added to " + (Workspaces.nameOf(workspace) || "that workspace");
  toast("Already in your Library \u2013 " + where, "info");
}

// libTable draws files as a table: name, status, type, size, who can use the
// file (chips), and actions. opts.reload redraws after a change; opts.fixed
// hides the "Change" button (the workspace settings list one workspace's files
// and manage tags themselves); opts.extra(f) adds more buttons to a row.
function libTable(files, opts) {
  const change = (f) => button("Change", async () => { if (await libTagsDialog(f)) opts.reload(); }, "small ghost", { "aria-label": "Change who can use " + f.name });
  const reindex = (f) => iconButton("retry", "Read " + f.name + " again", async () => {
    const r = await api("POST", "/api/library/" + f.id + "/reindex");
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Reading " + f.name + " again.");
    opts.reload();
  });
  const remove = (f) => iconButton("trash", "Delete " + f.name, async () => {
    if (!await confirmDialog("Delete " + f.name + "?", "The file and its text are removed for good. Chats that already used it keep what they quoted.", "Delete", true)) return;
    const r = await api("DELETE", "/api/library/" + f.id);
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Deleted " + f.name + ".");
    opts.reload();
  }, "danger");
  const cols = [
    { label: "Name", cls: "main", cell: (f) => f.name },
    { label: "Status", cell: (f) => { const st = LIB_STATUS[f.status] || ["", f.status]; return h("span", { title: libProgress(f) || null }, pill(st[1], st[0]), libProgress(f) ? h("span", { class: "sr-only" }, ". " + libProgress(f)) : null); } },
    { label: "Type", cls: "muted", cell: (f) => LIB_TYPES[f.format] || f.format },
    { label: "Size", cls: "num", cell: (f) => libSize(f.size) },
  ];
  cols.push({ label: "Available to", cell: (f) => (opts.fixed ? libTags(f) : h("div", { class: "row" }, libTags(f), change(f))) });
  cols.push({ label: "Actions", cls: "actions", cell: (f) => [opts.extra ? opts.extra(f) : null, reindex(f), remove(f)] });
  return dataTable(cols, files, { caption: "Library files" });
}

// libraryView draws the page and keeps the list fresh while it is open. It
// returns a cleanup function that stops the refresh.
async function libraryView(root) {
  let data = null;
  let limit = LIB_PAGE;
  let shown = "";
  let target = ""; // workspace tag for files added next; empty means global
  const notes = h("div", { class: "stack" }); // upload problems, shown until the next upload
  const usage = h("div", {});
  const results = h("div", {});
  const picker = h("input", { type: "file", multiple: true, hidden: true, accept: LIB_ACCEPT, "aria-label": "Files to add" });
  const add = button("Add files", () => picker.click(), "primary");

  const tags = () => [{ value: "", label: "Global (every chat)" }].concat(Workspaces.list.map((w) => ({ value: w.id, label: w.name })));
  const tagSelect = select(tags(), target, (v) => { target = v; }, "Add new files to");
  tagSelect.btn.id = "lib-target";

  // upload sends the chosen files one after another and reports each outcome.
  async function upload(files) {
    notes.replaceChildren();
    for (const file of files) {
      if (data && file.size > data.max_file_bytes) {
        notes.append(h("p", { class: "notice bad", role: "alert" }, file.name + " is over " + libSize(data.max_file_bytes) + "."));
        continue;
      }
      const r = await api("POST", "/api/library?name=" + encodeURIComponent(file.name) + "&workspace=" + encodeURIComponent(target), file, "application/octet-stream");
      if (!r.ok) {
        notes.append(h("p", { class: "notice bad", role: "alert" }, file.name + ": " + errMsg(r)));
        toast("Could not add " + file.name + ".", "bad");
      } else {
        libUploaded(file, r.data, target);
      }
    }
    shown = "";
    await load();
  }
  picker.addEventListener("change", () => { const files = Array.from(picker.files); picker.value = ""; upload(files); });

  const drop = h("div", { class: "dropzone" },
    icon("download"),
    h("div", { class: "dropzone-text" },
      h("strong", {}, "Drop files here"),
      h("p", { class: "hint" }, "PDF, Word, Excel, PowerPoint, OpenDocument, text, Markdown and CSV. Old .doc, .xls and .ppt files and scans without text are not supported.")),
    h("div", { class: "dropzone-side" },
      h("div", { class: "field" }, h("label", { for: "lib-target" }, "Add new files to"), tagSelect.el),
      button("Choose files", () => picker.click(), "")));
  const hasFiles = (e) => e.dataTransfer && Array.from(e.dataTransfer.types).includes("Files");
  drop.addEventListener("dragover", (e) => { if (hasFiles(e)) { e.preventDefault(); drop.classList.add("over"); } });
  drop.addEventListener("dragleave", () => drop.classList.remove("over"));
  drop.addEventListener("drop", (e) => {
    if (!hasFiles(e)) return;
    e.preventDefault();
    drop.classList.remove("over");
    upload(Array.from(e.dataTransfer.files));
  });

  // search form: keyword, meaning or automatic.
  let mode = "auto";
  const q = input("search", "", { maxlength: 1024, placeholder: "A word, phrase or question" });
  q.id = "lib-search";
  const modeSelect = select([
    { value: "auto", label: "Automatic" }, { value: "keyword", label: "Exact words" }, { value: "meaning", label: "Meaning" },
  ], mode, (v) => { mode = v; }, "How to search");
  const go = h("button", { type: "submit", class: "btn" }, "Search");
  const form = h("form", { class: "toolbar", role: "search", "aria-label": "Search the Library" },
    h("div", { class: "field grow" }, h("label", { for: "lib-search" }, "Search inside your files"), q),
    h("div", { class: "field" }, h("span", { class: "label" }, "How"), modeSelect.el), go);
  const searchCard = card({ title: "Search", hint: "Look through every file by exact words or by meaning.", body: form });
  let filesHead = sectionHead("Files");
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const text = q.value.trim();
    if (!text) { results.replaceChildren(); return; }
    const r = await busy(go, "Searching…", () => api("GET", "/api/library/search?limit=10&mode=" + mode + "&q=" + encodeURIComponent(text)));
    if (!r.ok) { results.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    const hits = r.data.hits || [];
    results.replaceChildren(card({
      title: hits.length ? "Matches" : "No matches",
      hint: hits.length ? "Found " + (r.data.mode === "keyword" ? "by exact words" : "by meaning") + (r.data.more ? ". Showing the first 10." : ".") : "Try other words, or search by meaning.",
      actions: h("button", { type: "button", class: "btn small ghost", onclick: () => results.replaceChildren() }, "Clear"),
      body: [r.data.note ? h("p", { class: "notice info", role: "status" }, r.data.note) : null,
        hits.map((x) => h("div", { class: "hit" }, h("strong", {}, x.name), h("p", { class: "hint" }, x.excerpt)))],
    }));
  });

  const filesBox = h("div", {});
  root.replaceChildren(h("div", { class: "page" },
    pageHead("Library", "Reference files your agent can look things up in. Nothing in here is sent anywhere on its own: the agent only reads what it searches for, and only from files in its workspace or marked global. A file can belong to several workspaces.", add),
    usage, notes, drop, searchCard, results,
    h("section", { class: "stack" }, filesHead, filesBox), picker));

  // load fetches the files and redraws when something changed.
  async function load() {
    const r = await api("GET", "/api/library?limit=" + limit);
    if (!r.ok) { shown = ""; filesBox.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    data = r.data;
    const sig = JSON.stringify([data, Workspaces.list.map((w) => [w.id, w.name])]);
    if (sig === shown) return;
    shown = sig;
    tagSelect.setOptions(tags());
    drawUsage();
    drawList();
  }

  // drawUsage shows the space used against the quota and how many files there are.
  function drawUsage() {
    const used = data.bytes, quota = data.quota;
    const meter = h("progress", { max: String(quota), value: String(used), "aria-label": "Library space used" });
    const count = data.files_total === 1 ? "1 file" : data.files_total.toLocaleString() + " files";
    usage.replaceChildren(card({
      title: "Space", hint: "Each file can be up to " + libSize(data.max_file_bytes) + ". Deleting a file frees its space.",
      status: h("span", { class: "hint" }, count),
      body: h("div", { class: "row" }, meter, h("span", {}, libSize(used) + " of " + libSize(quota) + " used")),
    }));
  }

  // drawList draws the notices about problem files and the table of files, or
  // the empty state.
  function drawList() {
    filesHead.replaceWith(filesHead = sectionHead("Files", data.files_total ? "Pick who can use each file. Global files are available in every chat; other files only in the chats of their workspaces." : null));
    if (!data.files.length) {
      filesBox.replaceChildren(emptyCard("library", "No files yet", "Files you add appear here, with whether they are ready to search.", null));
      return;
    }
    const parts = [...libNotices(data.files), libTable(data.files, { reload })];
    if (data.files.length < data.files_total && limit < 500) {
      parts.push(h("div", { class: "row end" }, button("Show more", () => { limit = Math.min(limit + LIB_PAGE, 500); shown = ""; load(); }, "small")));
    }
    filesBox.replaceChildren(...parts);
  }
  // reload redraws after a change made from a row.
  function reload() { shown = ""; return load(); }

  await load();
  // Refresh quickly while files are being read, slowly otherwise.
  let timer = null;
  const tick = async () => {
    if (!document.hidden) await load();
    const active = data && data.files.some((f) => f.status === "queued" || f.status === "converting" || (f.status === "ready" && f.embedded < f.chunks));
    timer = setTimeout(tick, active ? 3000 : 15000);
  };
  timer = setTimeout(tick, 3000);
  return () => clearTimeout(timer);
}
