// Falco web UI: the Library screen. The Library holds reference files the user
// adds on purpose (PDF, Word, Excel, PowerPoint, OpenDocument, text). Each file
// is a card with its status, size, workspace tag and actions. A usage bar shows
// the space used against the quota, and a search box looks through all files by
// keyword or meaning. Components and spacing follow docs/design-language.md.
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
  const list = h("div", { class: "stack" });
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
      } else if (r.data.duplicate) {
        toast(file.name + " is already in the Library.", "info");
      } else {
        toast("Added " + file.name + ". It is being read.");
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
      h("p", { class: "hint" }, "or use Add files. PDF, Word, Excel, PowerPoint, OpenDocument, text, Markdown and CSV. Old .doc, .xls and .ppt files and scans without text are not supported.")),
    h("div", { class: "field" }, h("label", { for: "lib-target" }, "Add new files to"), tagSelect.el));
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
  const q = input("search", "", { maxlength: 1024, placeholder: "Search inside your files" });
  q.id = "lib-search";
  const modeSelect = select([
    { value: "auto", label: "Automatic" }, { value: "keyword", label: "Exact words" }, { value: "meaning", label: "Meaning" },
  ], mode, (v) => { mode = v; }, "How to search");
  const go = h("button", { type: "submit", class: "btn" }, "Search");
  const form = h("form", { class: "toolbar", role: "search" },
    h("div", { class: "field grow" }, h("label", { for: "lib-search" }, "Search the Library"), q),
    h("div", { class: "field" }, h("span", { class: "label" }, "How"), modeSelect.el), go);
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

  root.replaceChildren(h("div", { class: "page" },
    pageHead("Library", "Reference files your agent can look things up in. Nothing in here is sent anywhere on its own: the agent only reads what it searches for, and only from files in its workspace or marked global.", add),
    h("div", { class: "stack-lg" }, usage, notes, drop, form, results, list), picker));

  // load fetches the files and redraws when something changed.
  async function load() {
    const r = await api("GET", "/api/library?limit=" + limit);
    if (!r.ok) { shown = ""; list.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return; }
    data = r.data;
    const sig = JSON.stringify([data, Workspaces.list.map((w) => [w.id, w.name])]);
    if (sig === shown) return;
    shown = sig;
    tagSelect.setOptions(tags());
    drawUsage();
    drawList();
  }

  // drawUsage shows the space used against the quota.
  function drawUsage() {
    const used = data.bytes, quota = data.quota;
    const meter = h("progress", { max: String(quota), value: String(used), "aria-label": "Library space used" });
    usage.replaceChildren(card({
      title: "Space", hint: "Each file can be up to " + libSize(data.max_file_bytes) + ". Deleting a file frees its space.",
      body: [h("div", { class: "row" }, meter, h("span", {}, libSize(used) + " of " + libSize(quota) + " used")),
        h("p", { class: "hint" }, data.files_total === 1 ? "1 file" : data.files_total.toLocaleString() + " files")],
    }));
  }

  // drawList draws one card per file, or the empty state.
  function drawList() {
    if (!data.files.length) {
      list.replaceChildren(emptyCard("library", "No files yet", "Files you add appear here, with whether they are ready to search.", null));
      return;
    }
    const cards = data.files.map(fileCard);
    if (data.files.length < data.files_total && limit < 500) {
      cards.push(h("div", { class: "row end" }, button("Show more", () => { limit = Math.min(limit + LIB_PAGE, 500); shown = ""; load(); }, "small")));
    }
    list.replaceChildren(...cards);
  }

  // fileCard draws one file: status, facts, workspace tag and actions.
  function fileCard(f) {
    const st = LIB_STATUS[f.status] || ["", f.status];
    const facts = [["Type", LIB_TYPES[f.format] || f.format], ["Size", libSize(f.size)], ["Added", relTime(f.created_at)]];
    if (f.status === "ready") {
      if (f.units) facts.push([f.format === "pdf" ? "Pages" : f.format === "xlsx" || f.format === "ods" ? "Sheets" : "Slides or pages", String(f.units)]);
      facts.push(["Search by meaning", f.chunks === 0 ? "Not needed" : f.embedded >= f.chunks ? "Ready" : "Preparing: " + f.embedded + " of " + f.chunks + " parts"]);
    }
    const tag = select(tags(), f.workspace_id, async (v) => {
      const r = await api("PUT", "/api/library/" + f.id, { workspace_id: v });
      if (!r.ok) { toast(errMsg(r), "bad"); shown = ""; load(); return; }
      toast(v ? "Now only for " + (Workspaces.nameOf(v) || "that workspace") + "." : "Now global.");
      shown = "";
      load();
    }, "Workspace of " + f.name);
    const wsGone = f.workspace_id && !Workspaces.nameOf(f.workspace_id);
    const reindex = button("Read again", async () => {
      const r = await api("POST", "/api/library/" + f.id + "/reindex");
      if (!r.ok) { toast(errMsg(r), "bad"); return; }
      toast("Reading " + f.name + " again.");
      shown = "";
      load();
    }, "");
    const del = button("Delete", async () => {
      if (!await confirmDialog("Delete " + f.name + "?", "The file and its text are removed for good. Chats that already used it keep what they quoted.", "Delete", true)) return;
      const r = await api("DELETE", "/api/library/" + f.id);
      if (!r.ok) { toast(errMsg(r), "bad"); return; }
      toast("Deleted " + f.name + ".");
      shown = "";
      load();
    }, "ghost danger");
    return card({
      title: f.name, status: pill(st[1], st[0]),
      body: [
        f.status === "failed" ? h("p", { class: "notice bad", role: "alert" }, f.reason || "The file could not be read.") : null,
        f.truncated ? h("p", { class: "notice warn", role: "status" }, "Only the first part of this file's text was kept because it is very long.") : null,
        wsGone ? h("p", { class: "notice warn", role: "status" }, "Its workspace no longer exists.") : null,
        settingsFacts(facts),
        h("div", { class: "field" }, h("span", { class: "label" }, "Available to"), tag.el,
          h("p", { class: "hint" }, "Global files are available in every chat. A workspace file is only available in that workspace's chats.")),
      ],
      foot: [del, h("span", { class: "spacer" }), reindex],
    });
  }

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
