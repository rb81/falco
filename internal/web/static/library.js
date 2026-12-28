// Falco web UI: the Library screen. The Library holds reference files the user
// adds on purpose (PDF, Word, Excel, PowerPoint, OpenDocument, text). Each file
// is a table row: its name with the type (and, for a failed file, the reason)
// on a small line underneath, its status, its size, where it is used (read-only
// chips) and one menu holding all its actions. A drop zone adds files, a search
// card looks through all files by keyword or meaning, and the Files section
// keeps the count as a neutral badge and the quota in its head's hint line and
// pages the list one server page at a time. libTable, libNotices, libTags and libUploaded are shared with the workspace settings,
// which lists one workspace's files. Components and spacing follow
// docs/design-language.md.
"use strict";

// LIB_STATUS gives each file status its pill colour, its word and what the
// word means (shown as a tooltip and read out by screen readers).
const LIB_STATUS = {
  queued: ["info", "Queued", "Waiting its turn to be processed."],
  converting: ["info", "Processing", "Extracting the text so the agent can search it."],
  ready: ["ok", "Ready", "The agent can search and read this file."],
  failed: ["bad", "Failed", "The text could not be extracted."],
};
// LIB_TYPES names each format the converter reports, and each media type the
// Library keeps for its bytes (media has no text to extract).
const LIB_TYPES = {
  pdf: "PDF", text: "Text, Markdown or CSV", docx: "Word", xlsx: "Excel", pptx: "PowerPoint",
  odt: "OpenDocument text", ods: "OpenDocument spreadsheet", odp: "OpenDocument presentation",
  "image/png": "PNG image", "image/jpeg": "JPEG image", "image/gif": "GIF image", "image/webp": "WebP image",
  "audio/mpeg": "MP3 audio", "audio/wav": "WAV audio", "audio/ogg": "OGG audio", "audio/flac": "FLAC audio",
  "audio/aac": "AAC audio", "audio/mp4": "MP4 audio",
  "video/mp4": "MP4 video", "video/webm": "WebM video",
};
// LIB_PAGE is how many files one page of the list holds.
const LIB_PAGE = 100;
// LIB_ACCEPT lists the file types the picker offers; the server decides by content.
const LIB_ACCEPT = ".pdf,.txt,.md,.csv,.docx,.xlsx,.pptx,.odt,.ods,.odp,.png,.jpg,.jpeg,.gif,.webp,.wav,.ogg,.flac,.mp3,.m4a,.aac,.mp4,.webm";

// libMediaTag picks the native element for an image, audio or video preview.
function libMediaTag(format) {
  if (format.startsWith("image/")) return "img";
  if (format.startsWith("audio/")) return "audio";
  if (format.startsWith("video/")) return "video";
  return "";
}

// libPreviewMedia displays a Library file without navigating or downloading it.
async function libPreviewMedia(f, tag, url) {
  const notice = h("p", { class: "notice bad", role: "alert", hidden: true },
    "This file could not be previewed. Use Download to open it in another app.");
  const player = tag !== "img";
  const media = h(tag, {
    class: tag === "audio" ? "artifact-audio" : "artifact-large",
    alt: player ? null : f.name,
    "aria-label": player ? f.name : null,
    controls: player, autoplay: player, playsinline: tag === "video",
    onerror: () => { media.hidden = true; notice.hidden = false; },
    src: url + "?view=1",
  });
  await openDialog(f.name, (done) => h("div", { class: "dialog-body artifact-view" },
    media, notice, dialogFoot(
      h("a", { class: "btn", href: url, download: f.name }, "Download"),
      button("Close", () => done(null), "primary"))), tag !== "audio");
  if (player) {
    media.pause();
    media.removeAttribute("src");
    media.load();
  }
}

// libSize writes a byte count in plain words.
function libSize(n) {
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1).replace(".0", "") + " GiB";
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1).replace(".0", "") + " MiB";
  if (n >= 1 << 10) return Math.round(n / (1 << 10)) + " KiB";
  return n + " bytes";
}

// libNotices returns at most one page-level notice about the files on show
// that need attention beyond what their rows say: files cut short because they
// are very long, and files linked to a workspace that is gone. A file that
// failed shows its reason under its name, so it gets no notice of its own.
function libNotices(files) {
  const cut = files.filter((f) => f.truncated).length;
  const gone = files.filter((f) => (f.workspaces || []).some((id) => !Workspaces.nameOf(id))).length;
  const sentences = [];
  if (cut) sentences.push(cut === 1 ? "1 file is very long, so only its first part was kept." : cut + " files are very long, so only their first parts were kept.");
  if (gone) sentences.push(gone === 1 ? "1 file links to a workspace that no longer exists." : gone + " files link to a workspace that no longer exists.");
  return sentences.length ? [h("p", { class: "notice warn", role: "status" }, sentences.join(" "))] : [];
}

// libStatus returns the pill word, colour and meaning for a file. A ready file
// whose meaning search is still being prepared shows as Indexing: exact-word
// search already works, search by meaning follows. A status this page does not
// know shows as Unknown, never as the raw value.
function libStatus(f) {
  if (f.status === "ready" && f.chunks && f.embedded < f.chunks) {
    return ["info", "Indexing", "Exact-word search works. Search by meaning is being prepared: " + f.embedded + " of " + f.chunks + " parts done."];
  }
  return LIB_STATUS[f.status] || ["", "Unknown", ""];
}

// libTags draws where a file is used as read-only chips: one "Global" chip, or
// one chip per workspace. The chips are a list so a screen reader counts them.
function libTags(f) {
  const names = f.global ? [h("li", { class: "tag-chip global" }, "Global")]
    : f.workspaces.map((id) => h("li", { class: "tag-chip" }, Workspaces.nameOf(id) || "Deleted workspace"));
  return h("ul", { class: "tag-chips", "aria-label": "Used in" }, names);
}

// libTagsDialog lets the user choose workspace links or clear them.
function libTagsDialog(f) {
  return openDialog("Where " + f.name + " is used", (done) => {
    const slot = h("div", {});
    const globalBox = checkbox("Global (no workspace links)", f.global);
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
      h("fieldset", { class: "group stack" }, h("legend", {}, "Workspace links"),
        globalBox.el, boxes.map((b) => b.box.el),
        h("p", { class: "hint" }, "All chats can search and read Library files. Workspace links organise them.")),
      dialogFoot(button("Cancel", () => done(null), "ghost"), save));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const picked = boxes.filter((b) => b.box.box.checked).map((b) => b.id);
      const body = globalBox.box.checked ? { global: true } : { workspaces: picked };
      const r = await busy(save, "Saving…", () => api("PUT", "/api/library/" + f.id, body));
      if (!r.ok) { fill(slot, h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
      toast(body.global ? f.name + " is now global." : f.name + " is now linked to " + picked.map((id) => Workspaces.nameOf(id) || "a workspace").join(", ") + ".");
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
  if (!data.tags_changed) {
    if (workspace && data.file.global) {
      toast(file.name + " is already in the Library and remains global; no workspace link or context mode was added.", "info");
    } else {
      toast(file.name + " is already in the Library.", "info");
    }
    return;
  }
  const where = data.file.global ? "now global" : "added to " + (Workspaces.nameOf(workspace) || "that workspace");
  toast("Already in your Library \u2013 " + where, "info");
}

// libTable draws files as a table: name (with the type and, for a failed file,
// the reason, on small lines underneath), status, size, where the file is used
// as read-only chips, and one actions menu per row. opts.reload redraws after a
// change; opts.fixed marks the workspace settings list, which manages a file's
// tags itself, so its menu omits "Change where used…"; opts.extra(f) returns
// extra action buttons for a row, which join the same menu.
function libTable(files, opts) {
  // menuOf separates previewing the content from downloading the original.
  const menuOf = (f) => {
    const items = [];
    const url = "/api/library/" + encodeURIComponent(f.id) + "/content";
    const tag = libMediaTag(f.format);
    if (tag) {
      items.push({ label: tag === "img" ? "View" : "Play", onclick: () => libPreviewMedia(f, tag, url) });
    } else if (f.format === "pdf" || f.format === "text") {
      items.push({ label: "View", onclick: () => window.open(url + "?view=1", "_blank", "noopener,noreferrer") });
    }
    items.push({ label: "Download", onclick: () => {
      const a = h("a", { href: url, download: f.name });
      document.body.append(a);
      a.click();
      a.remove();
    } });
    if (!opts.fixed) {
      items.push({ label: "Change where used…", onclick: async () => { if (await libTagsDialog(f)) opts.reload(); } });
    }
    // Extra actions arrive as buttons (the workspace settings build them); each
    // becomes a menu item that presses its button.
    for (const b of (opts.extra ? opts.extra(f) : [])) {
      if (b) items.push({ label: b.textContent, danger: b.classList.contains("danger"), onclick: () => b.click() });
    }
    // Only a file that failed can be read again; a ready file never needs it.
    if (f.status === "failed") {
      items.push({ label: "Try again", onclick: async () => {
        const r = await api("POST", "/api/library/" + f.id + "/reindex");
        if (!r.ok) { toast(errMsg(r), "bad"); return; }
        toast("Processing " + f.name + " again.");
        opts.reload();
      } });
    }
    items.push({ label: "Delete", danger: true, onclick: async () => {
      if (!await confirmDialog("Delete " + f.name + "?", "The file and its text are removed for good. Chats that already used it keep what they quoted.", "Delete", true)) return;
      const r = await api("DELETE", "/api/library/" + f.id);
      if (!r.ok) { toast(errMsg(r), "bad"); return; }
      toast("Deleted " + f.name + ".");
      opts.reload();
    } });
    return menuButton("more", "Actions for " + f.name, items);
  };
  const cols = [
    { label: "Name", cls: "main", cell: (f) => [
      f.author === "agent" ? [f.name + " ", pill("Added by agent", "")] : f.name,
      h("span", { class: "sub" }, LIB_TYPES[f.format] || f.format),
      f.status === "failed" ? h("span", { class: "sub" }, f.reason || "The file could not be read.") : null,
    ] },
    { label: "Status", cell: (f) => { const st = libStatus(f); return h("span", { title: st[2] || null }, pill(st[1], st[0]), st[2] ? h("span", { class: "sr-only" }, ". " + st[2]) : null); } },
    { label: "Size", cls: "num", cell: (f) => libSize(f.size) },
    { label: "Used in", cell: (f) => libTags(f) },
    { label: "Actions", cls: "actions", cell: (f) => menuOf(f) },
  ];
  return dataTable(cols, files, { caption: "Library files" });
}

// libFilesHead draws the Files section head: the title with the number of
// files as a neutral .count badge beside it, and the quota as the head's one
// quiet hint line, so no facts float bare between the head and the table. The
// word "file" is screen-reader only, so the count never floats as bare text
// next to the heading.
function libFilesHead(total, data) {
  const head = sectionHead("Files", libSize(data.bytes) + " of " + libSize(data.quota) + " used · files up to " + libSize(data.max_file_bytes));
  head.querySelector("h2").append(h("span", { class: "count" },
    total.toLocaleString(), h("span", { class: "sr-only" }, total === 1 ? " file" : " files")));
  return head;
}

// libraryView draws the page and keeps the list fresh while it is open. It
// returns a cleanup function that stops the refresh.
async function libraryView(root) {
  let data = null;
  let page = 0;
  let shown = "";
  let target = ""; // workspace tag for files added next; empty means global
  const notes = h("div", { class: "stack" }); // upload problems, shown until the next upload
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
        // The inline notice is the report; a toast would say the same thing twice.
        notes.append(h("p", { class: "notice bad", role: "alert" }, file.name + ": " + errMsg(r)));
      } else {
        libUploaded(file, r.data, target);
      }
    }
    page = 0; // new files are newest first
    shown = "";
    await load();
  }
  picker.addEventListener("change", () => { const files = Array.from(picker.files); picker.value = ""; upload(files); });

  const drop = h("div", { class: "dropzone" },
    icon("download"),
    h("div", { class: "dropzone-text" },
      h("strong", {}, "Drop files here, or use Add files above"),
      h("p", { class: "hint" }, "PDF, Word, Excel, PowerPoint, OpenDocument, text, Markdown and CSV. Old .doc, .xls and .ppt files and scans without text are not supported.")),
    h("div", { class: "dropzone-side" },
      h("div", { class: "field" }, h("label", { for: "lib-target" }, "Add new files to"), tagSelect.el)));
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
  ], mode, (v) => { mode = v; }, "Match by");
  const go = h("button", { type: "submit", class: "btn" }, "Search");
  const form = h("form", { class: "toolbar", role: "search", "aria-label": "Search the Library" },
    h("div", { class: "field grow" }, h("label", { for: "lib-search" }, "Search inside your files"), q),
    field("Match by", modeSelect.el), go);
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

  const filesBox = h("div", { class: "stack" });
  // pages pages the list one server page at a time; drawList reports the range.
  const pages = pagerBar((n) => { page = n; shown = ""; load(); });
  root.replaceChildren(h("div", { class: "page" },
    pageHead("Library", "Reference files your agent can search and read from any chat.", add),
    notes, drop, searchCard, results,
    h("section", { class: "stack" }, filesHead, filesBox), picker));

  // matching is how many files the list holds in total. The server counts the
  // files the filter selects; an answer without that count falls back to
  // files_total, which is the same number on this unfiltered page.
  const matching = () => (data.files_matching == null ? data.files_total : data.files_matching);

  // load fetches one page of files and redraws when something changed. A page
  // past the end (files were removed) steps back to the last page.
  async function load() {
    const r = await api("GET", "/api/library?limit=" + LIB_PAGE + "&offset=" + page * LIB_PAGE);
    if (!r.ok) { shown = ""; filesBox.replaceChildren(loadErrorNotice("Library files", errMsg(r), load)); return; }
    data = r.data;
    const lastPage = Math.max(Math.ceil(matching() / LIB_PAGE) - 1, 0);
    if (page > lastPage) { page = lastPage; shown = ""; return load(); }
    const sig = JSON.stringify([page, data, Workspaces.list.map((w) => [w.id, w.name])]);
    if (sig === shown) return;
    shown = sig;
    tagSelect.setOptions(tags());
    drawList();
  }

  // drawList draws the Files heading with the count and the quota, at most one
  // notice about problem files and the table of files, or the empty state.
  function drawList() {
    filesHead.replaceWith(filesHead = libFilesHead(data.files_total, data));
    if (!data.files.length) {
      filesBox.replaceChildren(emptyCard("library", "No files yet", "Files you add appear here, with whether they are ready to search.", null));
      return;
    }
    const from = page * LIB_PAGE;
    const table = libTable(data.files, { reload });
    pages.set(page, (from + 1) + "–" + (from + data.files.length) + " of " + matching(), from + data.files.length < matching());
    table.append(pages.el);
    const parts = [
      ...libNotices(data.files),
      table,
    ];
    if (data.bytes >= data.quota * 0.9) parts.unshift(h("p", { class: "notice warn", role: "status" }, "The Library is almost full. Delete files to make room for new ones."));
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
