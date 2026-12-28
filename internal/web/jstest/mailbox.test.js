// These DOM tests exercise the Mailbox page: the four tabs (Inbox, Sent,
// Archive, Trash — no fifth tab), the box-filtered fetches, the archive,
// trash (with its linked-chat warning), restore and delete-forever flows, and
// that untrusted mail text stays text. It needs the jsdom package; without it
// the test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><main></main><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only", pretendToBeVisual: true });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
// jsdom has no layout: give the screen a size and the popovers a content
// height, so the row menus open like popup.test.js sets up.
Object.defineProperty(w.document.documentElement, "clientHeight", { value: 720 });
Object.defineProperty(w.document.documentElement, "clientWidth", { value: 400 });
Object.defineProperty(w.HTMLElement.prototype, "scrollHeight", { get() { return 200; } });
Object.defineProperty(w.HTMLElement.prototype, "offsetWidth", { get() { return 180; } });
w.HTMLElement.prototype.showPopover = function () { this.setAttribute("data-open", ""); };
w.HTMLElement.prototype.hidePopover = function () { this.removeAttribute("data-open"); };
w.Element.prototype.matches = (function (orig) { return function (q) { return q === ":popover-open" ? this.hasAttribute("data-open") : orig.call(this, q); }; })(w.Element.prototype.matches);
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "pages.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const wait = () => new Promise((resolve) => setTimeout(resolve, 10));
const settle = async () => { await wait(); await wait(); await wait(); };
let checks = 0;
function check(ok, what) { checks++; if (!ok) throw new Error(what); }
function button(text, root = w.document) { return [...root.querySelectorAll("button")].find((b) => b.textContent.trim() === text); }

// Four messages, one per box. The inbound one carries a linked chat, so
// trashing it must warn about the cascade.
const inbound = { id: 1, plugin_id: "p", instance_id: "i", direction: "in", status: "received",
  recipients: [{ name: "Eve", identifier: "eve@example.com", identifier_type: "email", role: "from" }],
  subject: "Hello <img src=x onerror=alert(1)>", body: "Body <b>text</b>", detail: "", conversation_id: "chat-1",
  created_at: "2026-01-01T10:00:00Z", updated_at: "2026-01-01T10:00:00Z" };
const outbound = { id: 2, plugin_id: "p", instance_id: "i", direction: "out", status: "sent",
  recipients: [{ identifier: "bob@example.com", identifier_type: "email", role: "to" }],
  subject: "Report", body: "Sent body", detail: "", conversation_id: "chat-9",
  created_at: "2026-01-02T10:00:00Z", updated_at: "2026-01-02T10:00:00Z" };
const archived = { id: 30, plugin_id: "p", instance_id: "i", direction: "in", status: "received",
  recipients: [{ identifier: "eve@example.com", identifier_type: "email", role: "from" }],
  subject: "Filed", body: "Filed body", detail: "", conversation_id: "",
  created_at: "2026-01-03T10:00:00Z", updated_at: "2026-01-03T10:00:00Z" };
const trashed = { id: 4, plugin_id: "p", instance_id: "i", direction: "in", status: "received",
  recipients: [{ identifier: "eve@example.com", identifier_type: "email", role: "from" }],
  subject: "Bin", body: "Bin body", detail: "", conversation_id: "",
  created_at: "2026-01-04T10:00:00Z", updated_at: "2026-01-04T10:00:00Z" };
const all = [inbound, outbound, archived, trashed];
const boxes = { inbox: [inbound], sent: [outbound], archive: [archived], trash: [trashed] };
const older = { ...archived, id: 20, subject: "Older filed message" };
let failOlder = true;

// The api stub emulates the server's filing: every action moves the message
// between boxes, so the flows can be followed end to end.
const calls = [];
w.api = async (method, url) => {
  calls.push({ method, url });
  let m = url.match(/^\/api\/channel-messages\?box=(\w+)&limit=50(?:&before_id=(\d+))?$/);
  if (method === "GET" && m) {
    if (m[1] === "archive" && m[2] === "30") {
      if (failOlder) return { ok: false, data: { error: "Connection lost" } };
      return { ok: true, data: { messages: [older] } };
    }
    if (m[2]) throw new Error("unexpected cursor " + m[2]);
    return { ok: true, data: { messages: boxes[m[1]], ...(m[1] === "archive" ? { next_before_id: 30 } : {}) } };
  }
  m = url.match(/^\/api\/channel-messages\/(\d+)\/(archive|unarchive|trash|restore)$/);
  if (method === "POST" && m) {
    const msg = all.find((x) => x.id === Number(m[1])), action = m[2];
    for (const b of Object.keys(boxes)) boxes[b] = boxes[b].filter((x) => x !== msg);
    if (action === "archive") boxes.archive.push(msg);
    if (action === "unarchive" || action === "restore") boxes.inbox.push(msg);
    if (action === "trash") boxes.trash.push(msg);
    return { ok: true, data: msg };
  }
  m = url.match(/^\/api\/channel-messages\/(\d+)$/);
  if (method === "DELETE" && m) {
    const msg = all.find((x) => x.id === Number(m[1]));
    for (const b of Object.keys(boxes)) boxes[b] = boxes[b].filter((x) => x !== msg);
    return { ok: true, data: {} };
  }
  throw new Error("unexpected request " + method + " " + url);
};

(async () => {
  const main = w.document.querySelector("main");
  w.coreSections(main, ["mailbox"]);
  await settle();

  // Four tabs only, and each box is fetched with the server-side filter.
  const tabs = [...main.querySelectorAll('[role="tab"]')].map((b) => b.textContent.trim());
  check(JSON.stringify(tabs) === JSON.stringify(["Inbox", "Sent", "Archive", "Trash"]), "exactly four tabs: " + tabs);
  for (const box of ["inbox", "sent", "archive", "trash"]) {
    check(calls.some((c) => c.method === "GET" && c.url === "/api/channel-messages?box=" + box + "&limit=50"), "fetches a bounded page for box=" + box);
  }
  // The Inbox tab lists the inbound message with its sender, as text.
  check(main.textContent.includes("Hello <img src=x onerror=alert(1)>"), "the inbox lists the message subject");
  check(!main.querySelector("img"), "untrusted subject is text, not markup");
  check(main.textContent.includes("From: Eve <eve@example.com>"), "the inbox row names the sender");
  check(main.textContent.includes("Received"), "the status word is shown");

  // Each tab shows its own box.
  button("Sent", main).click();
  check(main.textContent.includes("Report") && main.textContent.includes("To: bob@example.com"), "the Sent tab lists the outbound message");
  check(!main.textContent.includes("Hello <img"), "the Sent tab hides the inbox message");
  button("Archive", main).click();
  check(main.textContent.includes("Filed"), "the Archive tab lists the archived message");
  button("Next", main).click();
  await settle();
  check(main.textContent.includes("Filed") && main.querySelector(".notice.bad").textContent.includes("Connection lost"),
    "a failed page request leaves the current rows and shows the reason inline");
  failOlder = false;
  button("Retry", main).click();
  await settle();
  check(calls.filter((c) => c.url.endsWith("&before_id=30")).length === 2, "retry repeats the same older-page cursor");
  check(main.textContent.includes("Older filed message") && !main.textContent.includes("Filed") && button("Next", main).disabled,
    "the older page replaces the first and omitting the cursor disables Next");
  button("Trash", main).click();
  check(main.textContent.includes("Bin"), "the Trash tab lists the trashed message");
  button("Archive", main).click();
  check(main.textContent.includes("Older filed message"), "switching tabs keeps the box's current page");
  button("Previous", main).click();
  await settle();
  check(main.textContent.includes("Filed") && button("Previous", main).disabled, "Previous returns to the first page");
  button("Inbox", main).click();

  // A row opens the message in a dialog, body as plain text.
  const row = [...main.querySelectorAll("tbody tr")].find((tr) => tr.textContent.includes("Hello <img"));
  row.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  await settle();
  const dlg = w.document.querySelector("dialog");
  check(!!dlg && dlg.textContent.includes("Body <b>text</b>"), "the dialog shows the whole body");
  check(!dlg.querySelector("pre b") && !dlg.querySelector("img"), "untrusted body is text, not markup");
  button("Close", dlg).click();
  await settle();

  // Archive from the row's icon button: the message moves boxes on redraw.
  main.querySelector('button[aria-label^="Archive "]').click();
  await settle();
  check(calls.some((c) => c.method === "POST" && c.url === "/api/channel-messages/1/archive"), "archive posts to the archive route");
  check(!main.textContent.includes("Hello <img"), "the archived message left the Inbox");
  check(main.textContent.includes("Inbox is empty"), "the empty Inbox says so");
  button("Archive", main).click();
  check(main.textContent.includes("Hello <img"), "the archived message waits in the Archive");

  // Trashing inbound mail with a linked chat warns about the cascade, then
  // posts to the trash route.
  const filedRow = [...main.querySelectorAll("tbody tr")].find((tr) => tr.textContent.includes("Hello <img"));
  filedRow.querySelector('button[aria-label^="More actions for "]').click();
  await settle();
  const trashItem = [...w.document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent.trim() === "Move to Trash");
  check(!!trashItem, "the row menu offers Move to Trash");
  trashItem.click();
  await settle();
  const confirm1 = w.document.querySelector("dialog");
  check(!!confirm1 && confirm1.textContent.includes("linked working chat is still unpublished"), "trashing linked inbound mail warns about the possible chat cascade");
  check(!calls.some((c) => c.url === "/api/channel-messages/1/trash"), "linked inbound Trash waits for confirmation");
  button("Move to Trash", confirm1).click();
  await settle();
  check(calls.some((c) => c.method === "POST" && c.url === "/api/channel-messages/1/trash"), "trash posts to the trash route");
  button("Trash", main).click();
  check(main.textContent.includes("Hello <img"), "the trashed message waits in the Trash");

  // Restore returns it to the Inbox with one click, no confirmation.
  const trashRow = [...main.querySelectorAll("tbody tr")].find((tr) => tr.textContent.includes("Hello <img"));
  trashRow.querySelector('button[aria-label^="Restore "]').click();
  await settle();
  check(calls.some((c) => c.method === "POST" && c.url === "/api/channel-messages/1/restore"), "restore posts to the restore route");
  button("Inbox", main).click();
  check(main.textContent.includes("Hello <img"), "the restored message is back in the Inbox");

  // Trashing sent mail is reversible and does not ask for confirmation, even
  // when the outbound message has a linked chat.
  button("Sent", main).click();
  main.querySelector('button[aria-label^="More actions for "]').click();
  await settle();
  [...w.document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent.trim() === "Move to Trash").click();
  await settle();
  check(!w.document.querySelector("dialog"), "trashing sent mail does not ask for confirmation");
  check(calls.some((c) => c.method === "POST" && c.url === "/api/channel-messages/2/trash"), "sent mail trashes through the same route");

  // Delete forever is the last menu item in the Trash, confirmed, and posts
  // a DELETE.
  button("Trash", main).click();
  const binRow = [...main.querySelectorAll("tbody tr")].find((tr) => tr.textContent.includes("Report"));
  binRow.querySelector('button[aria-label^="More actions for "]').click();
  await settle();
  const items = [...w.document.querySelectorAll('[role="menuitem"]')].map((b) => b.textContent.trim());
  check(items[items.length - 1] === "Delete forever", "Delete forever is the last menu item: " + items);
  [...w.document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent.trim() === "Delete forever").click();
  await settle();
  const confirm3 = w.document.querySelector("dialog");
  check(!!confirm3 && confirm3.textContent.includes("cannot be undone"), "delete forever asks first");
  button("Delete forever", confirm3).click();
  await settle();
  check(calls.some((c) => c.method === "DELETE" && c.url === "/api/channel-messages/2"), "delete forever sends a DELETE");
  check(!main.textContent.includes("Report"), "the deleted message is gone from the Trash");

  button("Archive", main).click();
  main.querySelector('button[aria-label="More actions for Filed"]').click();
  await settle();
  [...w.document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent.trim() === "Move to Trash").click();
  await settle();
  check(!w.document.querySelector("dialog") && calls.some((c) => c.url === "/api/channel-messages/30/trash"),
    "trashing unlinked inbound mail is reversible and does not ask for confirmation");

  console.log("ok - " + checks + " checks");
})().catch((e) => { console.error("FAIL: " + e.message); process.exit(1); });
