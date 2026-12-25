// This test checks the Memory page (table, approval cards, details page,
// version folds, the add and edit form pages, pager, empty state, no stray
// "null") and the Settings > Memory tab.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><main></main><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
// Loaded in index.html order, so settings-memory.js comes before pages.js:
// runDecision is only called at runtime, never while a script loads.
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "chat-list.js", "settings-common.js", "settings-memory.js", "pages.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };

// run runs a snippet inside the page context, where the scripts' top-level
// bindings (Convs, memoryCache) live.
const run = (src) => new vm.Script(src).runInContext(ctx);
const wait = () => new Promise((r) => setTimeout(r, 20));
const must = (c, msg) => { if (!c) throw new Error(msg); };
const noDialogs = () => w.document.querySelectorAll("dialog").forEach((d) => d.remove());

const mk = (id, over) => Object.assign({ id, title: "Memory " + id, event: "", description: "Body " + id, when_to_recall: "when " + id, expires_at: "", weight: 0, origin: "agent", external: false, status: "active", source: "Memory page", created_at: "2026-12-20T12:00:00Z", updated_at: "2026-12-20T12:00:00Z" }, over || {});
let memories = [];
const sent = [];
let versionHandler = async () => ({ ok: true, data: { versions: [] } });
const versionRequests = [];

// The mock serves the memory endpoints from `memories`, honouring the status,
// q and offset parameters like the server does.
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  const url = new URL(p, "http://x");
  if (url.pathname === "/api/memory" && m === "GET") {
    const status = url.searchParams.get("status") || "";
    const q = (url.searchParams.get("q") || "").toLowerCase();
    const offset = Number(url.searchParams.get("offset") || 0);
    let list = memories.filter((x) => !status || x.status === status);
    if (q) list = list.filter((x) => (x.title + " " + x.description).toLowerCase().includes(q));
    const counts = { active: 0, pending: 0, archived: 0 };
    memories.forEach((x) => { counts[x.status] = (counts[x.status] || 0) + 1; });
    return { ok: true, data: { memories: list.slice(offset, offset + 25), more: list.length > offset + 25, counts, enabled: true, suggestions: 3 } };
  }
  if (url.pathname.endsWith("/versions")) { versionRequests.push(url.pathname); return versionHandler(); }
  const mm = /^\/api\/memory\/(\d+)(\/(\w+))?$/.exec(url.pathname);
  if (mm) {
    const mem = memories.find((x) => String(x.id) === mm[1]);
    if (!mem) return { ok: false, status: 404, data: { error: "no such memory" } };
    if (m === "PUT" && !mm[2]) {
      const body = b;
      Object.assign(mem, { title: body.title, event: body.event, description: body.description, when_to_recall: body.when_to_recall });
      if (body.expires === "forever") mem.expires_at = "";
      return { ok: true, data: mem };
    }
    if (m === "PUT" && mm[3] === "weight") { mem.weight = b.weight; return { ok: true, data: { weight: mem.weight } }; }
    if (m === "POST" && mm[3]) {
      mem.status = mm[3] === "archive" ? "archived" : "active";
      return { ok: true, data: mem };
    }
    if (m === "DELETE") { memories = memories.filter((x) => x !== mem); return { ok: true, data: { deleted: true } }; }
  }
  if (url.pathname === "/api/memory" && m === "POST") {
    const mem = mk(100 + memories.length, b);
    memories.push(mem);
    return { ok: true, data: mem };
  }
  return { ok: false, status: 404, data: { error: "not mocked: " + m + " " + p } };
};

(async () => {
  // The list page: a table with human columns only, and the waiting memory as
  // an approval card above the list, below the toolbar.
  memories = [
    mk(7, { title: "Web tip", status: "pending", external: true, source: "chat abcdef12" }),
    mk(8, { title: "Coffee order", origin: "user", source: "Memory page" }),
    mk(9, { title: "Door code", external: true }),
    mk(10, { title: "Gym", expires_at: "2027-01-31T00:00:00Z" }),
  ];
  run("Convs.list = [{ id: 'abcdef12345', title: 'Trip plans' }]; memoryCache.clear();");
  const page = w.document.querySelector("main");
  await w.memoryView(page);
  let t = page.textContent;
  must(!t.includes("null"), "page shows null: " + t);
  must(page.querySelector(".page-head h1").textContent === "Memory", "no page head");
  must(page.querySelector(".toolbar"), "no toolbar");
  must(page.querySelector("table.table"), "no table");
  must(!t.includes("Suggestions per message") && !t.includes("Suggest memories"), "settings are on the page");
  // Columns: name, recall, the outside-content mark as its own narrow column,
  // the end date, actions. Weight lives on the details page now.
  const heads = [...page.querySelectorAll("thead th")].map((th) => th.textContent);
  must(heads.join("|") === "Memory|Recall when|Outside content|Until|Actions", "unexpected columns: " + heads);
  const rows = [...page.querySelectorAll("tbody tr")];
  must(rows.length === 3, "active list should hold 3 rows: " + rows.length);
  // "Until" cells show just the date or "Forever" (the head says Until).
  must(rows[0].querySelectorAll("td")[3].textContent === "Forever", "until cell should read Forever: " + rows[0].textContent);
  must(rows[2].querySelectorAll("td")[3].textContent === "2027-01-30", "until cell should read the bare date: " + rows[2].textContent);
  // Outside content: an icon carrying the words for the external memory.
  must(rows[1].querySelector('[aria-label="Saved after the agent read outside content"]'), "external row lost its outside-content icon");
  must(rows[0].querySelectorAll("td")[2].querySelector(".sr-only"), "plain row should answer No for screen readers");
  // The waiting memory sits above the list as an approval card.
  must([...page.querySelectorAll("h2")].some((h) => h.textContent === "Waiting for your approval"), "no approval section head");
  const approveCard = [...page.querySelectorAll(".card")].find((c) => c.textContent.includes("Web tip"));
  must(approveCard, "no approval card for the waiting memory");
  must(approveCard.textContent.includes("Needs your approval") && approveCard.textContent.includes("Body 7") &&
    approveCard.textContent.includes("outside content"), "approval card is missing parts: " + approveCard.textContent);
  must(approveCard.compareDocumentPosition(page.querySelector("table")) & w.Node.DOCUMENT_POSITION_FOLLOWING,
    "approval card is not above the list");
  const cardFoot = [...approveCard.querySelectorAll(".card-foot .btn")];
  must(cardFoot[0].textContent === "Delete" && cardFoot[0].className.includes("danger") &&
    cardFoot[cardFoot.length - 1].textContent === "Approve", "card foot order: " + cardFoot.map((b) => b.textContent));
  // Approving from the card sends the decision.
  cardFoot[cardFoot.length - 1].click();
  await wait();
  must(sent.includes("POST /api/memory/7/approve"), "approve not sent: " + sent);
  noDialogs();

  // A row opens the memory's details page, not a modal; a key press inside a
  // row button does not open the row.
  memories = [mk(8, { title: "Coffee order" }), mk(9, { title: "Door code", external: true })];
  run("memoryCache.clear()");
  const page2 = w.document.createElement("main");
  await w.memoryView(page2);
  const row = page2.querySelector("tbody tr");
  must(row.getAttribute("tabindex") === "0", "record row is not focusable");
  row.dispatchEvent(new w.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  must(w.location.hash === "#/memory/8", "Enter did not open the details page: " + w.location.hash);
  must(!w.document.querySelector("dialog"), "Enter opened a modal instead of the page");
  w.location.hash = "";
  row.dispatchEvent(new w.KeyboardEvent("keydown", { key: " ", bubbles: true, cancelable: true }));
  must(w.location.hash === "#/memory/8", "Space did not open the details page: " + w.location.hash);
  w.location.hash = "";
  row.click();
  must(w.location.hash === "#/memory/8", "clicking the row did not navigate: " + w.location.hash);
  w.location.hash = "";
  row.querySelector(".icon-btn").dispatchEvent(new w.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  must(w.location.hash === "", "a row button's key press opened the row: " + w.location.hash);
  noDialogs();

  // The details page: back link, the title as the heading, the full text, the
  // facts (weight among them), the chat named and linked, Delete far left.
  memories = [
    mk(7, { title: "Web tip", status: "pending", external: true, source: "chat abcdef12" }),
    mk(8, { title: "Coffee order", origin: "user", source: "Memory page" }),
  ];
  run("memoryCache.clear()");
  const detail = w.document.createElement("main");
  await w.memoryView(detail, "7");
  const dt = detail.textContent;
  must(!dt.includes("null"), "details page shows null: " + dt);
  const back = detail.querySelector("a.back");
  must(back && back.getAttribute("href") === "#/memory" && back.textContent.includes("All memories"), "no back link");
  must(detail.querySelector(".page-head h1").textContent === "Web tip", "the title is not the heading");
  must(dt.includes("Body 7") && dt.includes("What to remember"), "full text missing");
  must(dt.includes("Weight") && dt.includes("Neutral"), "weight fact missing from the details page");
  must(dt.includes("Waiting for approval"), "status pill missing");
  must(dt.includes("Saved after the agent read outside content."), "external notice missing");
  const chatLink = detail.querySelector('a[href="#/chat/abcdef12345"]');
  must(chatLink && chatLink.textContent === "Trip plans", "chat fact is not a named link: " + dt);
  const dfoot = [...detail.querySelectorAll(".card-foot .btn")];
  must(dfoot[0].textContent === "Delete" && dfoot[0].className.includes("danger"), "Delete is not far left");
  must(dfoot[dfoot.length - 1].textContent === "Edit" && dfoot[dfoot.length - 1].className.includes("primary"), "Edit is not the primary last");
  // A memory saved from the page shows its human source and no chat link.
  const detail2 = w.document.createElement("main");
  await w.memoryView(detail2, "8");
  must(detail2.textContent.includes("You · Memory page"), "origin fact wrong: " + detail2.textContent);
  must(!detail2.querySelector('a[href^="#/chat/"]'), "owner-saved memory should not link a chat");

  // Older versions: each in its own fold, closed by default, loaded lazily and
  // hidden again without a refetch. The old text is rendered as text.
  versionRequests.length = 0;
  let finishVersionRequest;
  versionHandler = () => new Promise((resolve) => { finishVersionRequest = resolve; });
  const dpage = w.document.createElement("main");
  await w.memoryView(dpage, "7");
  const vbtn = dpage.querySelector("button[aria-controls]");
  const vpanel = dpage.querySelector("#" + vbtn.getAttribute("aria-controls"));
  const oldText = '<img src=x onerror="unsafe">' + "old\\".repeat(300);
  vbtn.click();
  must(vbtn.getAttribute("aria-expanded") === "true" && vpanel.getAttribute("aria-busy") === "true" &&
    vpanel.textContent.includes("Loading older versions"), "loading state or expanded state missing");
  finishVersionRequest({ ok: true, data: { versions: [{ title: "Old title", event: "Old event", description: oldText,
    when_to_recall: "Old timing", changed_at: "2026-12-19T12:00:00Z" }] } });
  await wait();
  const folds = [...vpanel.querySelectorAll("details.fold")];
  must(folds.length === 1, "each version should be its own fold: " + vpanel.textContent.slice(0, 300));
  must(!folds[0].hasAttribute("open"), "version fold should start closed");
  must(folds[0].querySelector("summary").textContent.includes("Older version 1"), "fold summary missing");
  must(vpanel.textContent.includes(oldText) && !vpanel.textContent.includes("2026-12-19T12:00:00Z"),
    "version text missing or the raw timestamp is still shown");
  must(!vpanel.querySelector("img") && versionRequests.includes("/api/memory/7/versions"),
    "version text was parsed as markup or the endpoint was not used");
  folds[0].open = true;
  must(folds[0].hasAttribute("open"), "fold did not open");
  folds[0].open = false;
  must(!folds[0].hasAttribute("open"), "fold did not close again");
  vbtn.click();
  must(vpanel.hidden && vbtn.getAttribute("aria-expanded") === "false", "versions view did not collapse");
  vbtn.click();
  await wait();
  must(versionRequests.length === 1, "loaded versions were fetched again unnecessarily");

  // A failed history load shows inline with Retry; an empty history says so.
  versionRequests.length = 0;
  let failOnce = true;
  versionHandler = async () => {
    if (failOnce) { failOnce = false; return { ok: false, status: 503, data: { error: "History unavailable." } }; }
    return { ok: true, data: { versions: [] } };
  };
  const dpage2 = w.document.createElement("main");
  await w.memoryView(dpage2, "8");
  const vbtn2 = dpage2.querySelector("button[aria-controls]");
  const vpanel2 = dpage2.querySelector("#" + vbtn2.getAttribute("aria-controls"));
  vbtn2.click();
  await wait();
  must(vpanel2.querySelector('[role="alert"]').textContent === "History unavailable.", "version error was not shown inline");
  vpanel2.querySelector("button").click();
  await wait();
  must(vpanel2.textContent.includes("No older versions"), "empty history state missing: " + vpanel2.textContent);

  // Editing opens the memory's own edit page (#/memory/<id>/edit) and saves
  // there, then returns to the details page with the saved wording.
  memories = [mk(7, { title: "Web tip", status: "pending", external: true, source: "chat abcdef12" })];
  run("memoryCache.clear()");
  const epage = w.document.createElement("main");
  await w.memoryView(epage, "7");
  [...epage.querySelectorAll(".card-foot .btn")].find((b) => b.textContent === "Edit").click();
  must(w.location.hash === "#/memory/7/edit", "Edit did not open the edit page: " + w.location.hash);
  must(!w.document.querySelector("dialog"), "Edit opened a dialog instead of the page");
  const editPage = w.document.createElement("main");
  await w.memoryView(editPage, "7", "edit");
  must(editPage.querySelector(".page-head h1").textContent === "Edit memory", "the edit page titles itself");
  must(editPage.querySelector("a.back[href='#/memory/7']"), "the edit page links back to the memory");
  const titleInput = editPage.querySelector('input[aria-label="Title"]');
  must(titleInput && titleInput.value === "Web tip", "the form starts from the saved title");
  titleInput.value = "Web tip v2";
  editPage.querySelector("form").dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(sent.some((s) => s.startsWith("PUT /api/memory/7 ") && s.includes("Web tip v2")), "edit not sent: " + sent);
  must(w.location.hash === "#/memory/7", "saving did not return to the memory: " + w.location.hash);
  const afterEdit = w.document.createElement("main");
  await w.memoryView(afterEdit, "7");
  must(afterEdit.querySelector(".page-head h1").textContent === "Web tip v2", "the saved title did not stick");

  // Deleting from the details page confirms, deletes and returns to the list.
  const delPage = w.document.createElement("main");
  await w.memoryView(delPage, "7");
  [...delPage.querySelectorAll(".card-foot .btn")].find((b) => b.textContent === "Delete").click();
  await wait();
  const cdlg = [...w.document.querySelectorAll("dialog")].find((d) => d.textContent.includes("Delete this memory for good?"));
  must(cdlg, "delete did not ask for confirmation");
  [...cdlg.querySelectorAll("button")].find((b) => b.textContent === "Delete").click();
  await wait();
  must(sent.includes("DELETE /api/memory/7"), "delete not sent: " + sent);
  must(w.location.hash === "#/memory", "delete did not return to the list: " + w.location.hash);
  noDialogs();

  // On the waiting list itself the rows carry the decision; no cards repeat them.
  memories = [mk(7, { title: "Web tip", status: "pending", external: true }), mk(8, { title: "Coffee order" })];
  run("memoryCache.clear()");
  const fpage = w.document.createElement("main");
  await w.memoryView(fpage);
  const fbtn = [...fpage.querySelectorAll(".toolbar button")].find((b) => b.getAttribute("role") === "combobox");
  fbtn.click();
  const opt = [...fpage.querySelectorAll('[role="option"]')].find((li) => li.textContent.includes("Waiting for approval"));
  must(opt, "filter option missing");
  opt.dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true, cancelable: true }));
  await wait();
  must(!fpage.textContent.includes("Needs your approval"), "waiting list should not repeat the approval cards");
  const frow = fpage.querySelector("tbody tr");
  must(frow && frow.textContent.includes("Web tip"), "waiting list lost its row");
  const rowApprove = [...frow.querySelectorAll("button")].find((b) => b.textContent === "Approve");
  must(rowApprove, "waiting row lost its Approve button");
  rowApprove.click();
  await wait();
  must(sent.includes("POST /api/memory/7/approve"), "row approve not sent: " + sent);
  noDialogs();

  // A long list shows a pager.
  memories = Array.from({ length: 40 }, (_, i) => mk(i + 1));
  run("memoryCache.clear()");
  const long = w.document.createElement("main");
  await w.memoryView(long);
  must(long.querySelector(".pager") && !long.querySelector(".pager").hidden && long.textContent.includes("1–25 of 40"), "no pager: " + long.textContent);

  // No waiting memories: no approval section and never the text "null".
  memories = [mk(30, { title: "Solo" })];
  run("memoryCache.clear()");
  const zeroPending = w.document.createElement("main");
  await w.memoryView(zeroPending);
  must(zeroPending.querySelector("table.table"), "pending=0 page lost its table");
  must(!zeroPending.textContent.includes("null"), "pending=0 renders the text null: " + zeroPending.textContent);
  must(!zeroPending.textContent.includes("Waiting for your approval"), "pending=0 still shows the approval section");

  // An empty list says so, with any waiting memories still carded above it.
  memories = [mk(7, { title: "Web tip", status: "pending", external: true })];
  run("memoryCache.clear()");
  const empty = w.document.createElement("main");
  await w.memoryView(empty);
  must(empty.textContent.includes("No memories yet") && !empty.textContent.includes("null"), "empty page: " + empty.textContent);
  must(empty.textContent.includes("Waiting for your approval"), "waiting memory missing above the empty list");
  memories = [];
  const empty2 = w.document.createElement("main");
  await w.memoryView(empty2);
  must(empty2.textContent.includes("No memories yet") && !empty2.textContent.includes("null"), "empty page: " + empty2.textContent);

  // Adding opens the add page (#/memory/new); Cancel returns to the list
  // without saving, and saving posts the new memory and returns to the list.
  memories = [mk(8, { title: "Coffee order" })];
  run("memoryCache.clear()");
  const listPage = w.document.createElement("main");
  await w.memoryView(listPage);
  [...listPage.querySelectorAll("button")].find((b) => b.textContent === "Add a memory").click();
  must(w.location.hash === "#/memory/new", "Add a memory did not open the add page: " + w.location.hash);
  const addPage = w.document.createElement("main");
  await w.memoryView(addPage, "new");
  must(addPage.querySelector(".page-head h1").textContent === "New memory", "the add page titles itself");
  must(addPage.querySelector("a.back[href='#/memory']"), "the add page links back to the list");
  const beforeCancel = sent.length;
  [...addPage.querySelectorAll("button")].find((b) => b.textContent === "Cancel").click();
  must(w.location.hash === "#/memory", "Cancel did not return to the list: " + w.location.hash);
  must(!sent.slice(beforeCancel).some((s) => s.startsWith("POST /api/memory")), "Cancel sent a save: " + sent.slice(beforeCancel));
  const createPage = w.document.createElement("main");
  await w.memoryView(createPage, "new");
  createPage.querySelector('input[aria-label="Title"]').value = "Brand new";
  createPage.querySelector("form").dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(sent.some((s) => s.startsWith("POST /api/memory ") && s.includes("Brand new")), "create not sent: " + sent);
  must(w.location.hash === "#/memory", "creating did not return to the list: " + w.location.hash);

  // Stacked dialogs get unique heading IDs for aria-labelledby.
  const d1 = w.openDialog("First", (done) => w.button("Close", () => done(null)));
  const d2 = w.openDialog("Second", (done) => w.button("Close", () => done(null)));
  const dlgs = [...w.document.querySelectorAll("dialog")];
  const id1 = dlgs[0].getAttribute("aria-labelledby"), id2 = dlgs[1].getAttribute("aria-labelledby");
  must(id1 && id2 && id1 !== id2, "stacked dialogs share aria-labelledby id");
  dlgs.forEach((d) => d.querySelector("button").click());
  await d1; await d2;

  // The edit form sends an unchanged expiry as "keep".
  memories = [mk(8, { title: "Coffee order" })];
  run("memoryCache.clear()");
  const keepPage = w.document.createElement("main");
  await w.memoryView(keepPage, "8", "edit");
  sent.length = 0;
  keepPage.querySelector("form").dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(sent.some((s) => s.startsWith("PUT /api/memory/8 ") && s.includes('"expires":"keep"')), "expiry not kept: " + sent);

  // A cold deep link pages the list until the memory turns up, and the cache
  // then answers a details page with no request, keyed by the exact id.
  memories = Array.from({ length: 30 }, (_, i) => mk(i + 1));
  run("memoryCache.clear()");
  sent.length = 0;
  const cold = w.document.createElement("main");
  await w.memoryView(cold, "30"); // the last memory, on the list's second page
  must(cold.querySelector(".page-head h1").textContent === "Memory 30", "cold deep link showed the wrong memory: " + cold.textContent.slice(0, 200));
  const pageReqs = sent.filter((s) => s.startsWith("GET /api/memory?"));
  must(pageReqs.length === 2 && pageReqs[0].includes("offset=0") && pageReqs[1].includes("offset=25"),
    "cold deep link did not page the list: " + pageReqs);
  // What the fetch cached answers the next details page without a request,
  // even when the id arrives as a number rather than a string.
  sent.length = 0;
  const cachedPage = w.document.createElement("main");
  await w.memoryView(cachedPage, 30);
  must(cachedPage.querySelector(".page-head h1").textContent === "Memory 30", "cached detail showed the wrong memory");
  must(!sent.some((s) => s.startsWith("GET /api/memory?")), "cached detail still fetched the list: " + sent);
  // An id outside the bank says so; it never shows another memory instead.
  const gone = w.document.createElement("main");
  await w.memoryView(gone, "999");
  must(gone.textContent.includes("not in the bank any more"), "missing memory not explained: " + gone.textContent);
  must(!gone.querySelector(".page-head h1") && !gone.querySelector(".card"), "missing memory showed a stranger: " + gone.textContent);

  // A memory whose chat is gone from the list shows no raw id and no link.
  memories = [mk(7, { title: "Web tip", source: "chat zzzz9999" })];
  run("Convs.list = []; memoryCache.clear()");
  const orphan = w.document.createElement("main");
  await w.memoryView(orphan, "7");
  const ot = orphan.textContent;
  must(!ot.includes("zzzz9999"), "deleted chat left its raw id on the page: " + ot);
  must(!orphan.querySelector('a[href^="#/chat/"]'), "deleted chat still linked");
  must(ot.includes("Saved by") && ot.includes("The agent"), "saver fact wrong for a deleted chat: " + ot);
  run("Convs.list = [{ id: 'abcdef12345', title: 'Trip plans' }]");

  // The cache stays bounded: past the cap the oldest entries are evicted.
  run("memoryCache.clear(); for (let i = 0; i <= MEMORY_CACHE_MAX; i++) memoryCached({ id: 'cap' + i });");
  must(run("memoryCache.size") === run("MEMORY_CACHE_MAX") && run("memoryCache.has('cap0')") === false &&
    run("memoryCache.has('cap' + MEMORY_CACHE_MAX)") === true, "cache cap or eviction order wrong");
  run("memoryCache.clear()");

  // The settings tab holds the switch and the count, and saves them.
  const tab = w.document.createElement("main");
  await w.memorySettingsTab(tab);
  must(tab.textContent.includes("Suggest memories") && tab.textContent.includes("Workers never do") && !tab.querySelector("table"), "settings tab: " + tab.textContent);
  must(tab.querySelectorAll(".setting").length === 2 && tab.querySelectorAll(".setting .help-tip-btn").length === 2,
    "both settings are aligned setting rows with help tooltips: " + tab.textContent);
  must(tab.querySelector(".card-foot a[href=\"#/memory\"]"), "the Memory page link sits in the card foot");
  // A failed settings save shows an inline notice, not a toast alone (B12).
  tab.querySelector("[role=switch]").click();
  await wait();
  must(tab.querySelector('[role="alert"]'), "a failed settings save shows no inline notice: " + tab.textContent);
  console.log("ok: memory page, details page and settings");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
