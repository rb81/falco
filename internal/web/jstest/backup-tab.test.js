// Node test for Settings > Backup: the two option tabs (Back up now default,
// Schedule a backup), the archives table with kind pills, honest expiry labels
// and download links, the create flow (short and mismatched passphrases
// refused inline, a good one posted once, an inline success notice and the
// list refreshed), delete through the row menu with its confirmation, the
// schedule save with its last-run line, restore through the row-menu dialog
// and the upload dialog, and the shell's single error slot on a failed load.
// It needs the jsdom package; without it the test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><div id="box"></div></body>', { runScripts: "outside-only", url: "https://falco.test/" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-backup.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
w.csrf = "test-csrf";
const must = (c, msg) => { if (!c) { console.error("FAIL: " + msg); process.exit(1); } };
const wait = () => new Promise((r) => setTimeout(r, 30));
const click = (el) => el.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
const H = 3600e3, D = 86400e3;
const iso = (ms) => new Date(Date.now() + ms).toISOString();
const sent = [];
let backups = [];
let schedule = { enabled: false, interval: "daily", retention: 7, passphrase_set: false };
let restoreState = { staged: false, name: "" };
let failList = false;
let confirmed = 0;
let uploads = 0;
w.confirmDialog = async () => { confirmed++; return true; };
w.fetch = async (url, opts) => {
  uploads++;
  restoreState = { staged: true, name: "uploaded.falco-backup" };
  return { ok: true, status: 200, text: async () => '{"staged":true}' };
};
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (m === "GET" && p === "/api/backups") return failList ? { ok: false, status: 0, data: { error: "Cannot reach the server." } } : { ok: true, data: { backups } };
  if (m === "GET" && p === "/api/backups/schedule") return { ok: true, data: { schedule } };
  if (m === "GET" && p === "/api/backups/restore") return { ok: true, data: restoreState };
  const rr = /^POST \/api\/backups\/(.+)\/restore$/.exec(m + " " + p);
  if (rr) {
    restoreState = { staged: true, name: decodeURIComponent(rr[1]) };
    return { ok: true, data: { staged: true } };
  }
  if (m === "PUT" && p === "/api/backups/schedule") {
    schedule = Object.assign({}, schedule, { enabled: b.enabled, interval: b.interval, retention: b.retention, last_run: b.enabled ? iso(-2 * H) : schedule.last_run });
    if (b.passphrase) schedule.passphrase_set = true;
    if (!b.enabled) schedule.passphrase_set = false;
    return { ok: true, data: { schedule } };
  }
  if (m === "POST" && p === "/api/backups") {
    const row = { name: "falco-backup-once-" + Date.now() + ".falco-backup", size: 12345, created: iso(0), one_time: true, expires: iso(6.5 * D), expired: false };
    backups = [row].concat(backups);
    return { ok: true, status: 201, data: { backup: row } };
  }
  const dm = /^DELETE \/api\/backups\/(.+)$/.exec(m + " " + p);
  if (dm) { backups = backups.filter((x) => x.name !== decodeURIComponent(dm[1])); return { ok: true, status: 204, data: {} }; }
  return { ok: false, status: 404, data: { error: "not found" } };
};
const rows = (box) => box.querySelectorAll("tbody tr").length;
const tabBtn = (box, label) => [...box.querySelectorAll("[role=tab]")].find((b) => b.textContent === label);
const openMenu = async (box, idx) => {
  const btns = [...box.querySelectorAll("button")].filter((b) => (b.getAttribute("aria-label") || "").startsWith("Actions for the backup"));
  must(btns[idx], "row menu " + idx + " missing");
  click(btns[idx]);
  await wait();
};
const menuItem = (re) => [...w.document.querySelectorAll("[role=menuitem]")].find((b) => re.test(b.textContent));

(async () => {
  const box = w.document.getElementById("box");

  // relTime renders past and future timestamps honestly.
  must(w.relTime(iso(-1.5 * H)) === "1 h ago", "relTime past wrong: " + w.relTime(iso(-1.5 * H)));
  must(w.relTime(iso(-30e3)) === "just now", "relTime just-now wrong: " + w.relTime(iso(-30e3)));
  must(w.relTime(iso(6.5 * D)) === "in 6 d", "relTime future wrong: " + w.relTime(iso(6.5 * D)));
  must(w.relTime(iso(30e3)) === "in under a minute", "relTime near future wrong: " + w.relTime(iso(30e3)));

  // The empty state shows, with the two tabs and Back up now open by default.
  await w.backupTab(box);
  must(box.textContent.includes("No backups yet"), "empty state missing: " + box.textContent);
  must(!box.textContent.includes("[object Object]"), "a control rendered as [object Object]: " + box.textContent);
  must(tabBtn(box, "Back up now") && tabBtn(box, "Schedule a backup"), "the two tabs are missing: " + box.textContent);
  must(tabBtn(box, "Back up now").getAttribute("aria-selected") === "true", "Back up now is not the default tab");
  must(box.querySelector("form"), "the create form is not shown on the default tab");

  // The table lists both kinds with download links and honest expiry labels.
  backups = [
    { name: "falco-backup-scheduled-20261224-100000.falco-backup", size: 2048, created: iso(-1.5 * H), one_time: false },
    { name: "falco-backup-once-20261225-090000.falco-backup", size: 4096, created: iso(-2 * H), one_time: true, expires: iso(6.5 * D), expired: false },
    { name: "falco-backup-once-20261220-090000.falco-backup", size: 4096, created: iso(-6 * D), one_time: true, expires: iso(-2 * H), expired: true },
  ];
  await w.backupTab(box);
  must(rows(box) === 3, "expected 3 rows, got " + rows(box));
  must(box.textContent.includes("Scheduled") && box.textContent.includes("One-time"), "kind pills missing: " + box.textContent);
  must(box.textContent.includes("1 h ago"), "created relative time missing: " + box.textContent);
  must(box.textContent.includes("in 6 d"), "future expiry not rendered as 'in 6 d': " + box.textContent);
  must(box.textContent.includes("Expired"), "lapsed one-time archive not marked Expired: " + box.textContent);
  const expiryCells = [...box.querySelectorAll("tbody tr")].map((tr) => tr.children[3].textContent);
  must(!expiryCells.some((t) => t.includes("just now")), "an expiry still renders as 'just now': " + expiryCells.join(" | "));
  must(!box.textContent.includes("[object Object]"), "a control rendered as [object Object]: " + box.textContent);
  const links = [...box.querySelectorAll("a[download]")];
  must(links.length === 3, "expected 3 download links, got " + links.length);
  must(links[0].href.includes("/api/backups/falco-backup-scheduled-20261224-100000.falco-backup/download"), "download href wrong: " + links[0].href);
  must([...box.querySelectorAll("button")].some((b) => b.textContent === "Restore from a file…"), "the upload-restore button is missing");

  // A short passphrase is refused inline and never posted.
  const form = box.querySelector("form");
  const passes = form.querySelectorAll("input[type=password]");
  passes[0].value = "short";
  passes[1].value = "short";
  form.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(box.textContent.includes("at least 12 characters"), "short passphrase not refused: " + box.textContent);
  must(!sent.some((s) => s.startsWith("POST")), "a short passphrase was posted: " + sent.join(" | "));

  // Mismatched passphrases are refused inline and never posted.
  passes[0].value = "correct horse battery staple";
  passes[1].value = "different horse battery staple";
  form.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(box.textContent.includes("do not match"), "mismatch not refused: " + box.textContent);
  must(!sent.some((s) => s.startsWith("POST")), "a mismatched passphrase was posted");

  // A good passphrase posts exactly once, clears the fields, shows an inline
  // success notice and lists the new archive at the top.
  passes[1].value = "correct horse battery staple";
  form.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  await wait();
  const posts = sent.filter((s) => s.startsWith("POST"));
  must(posts.length === 1 && posts[0].includes("correct horse battery staple"), "create did not post the passphrase exactly once: " + sent.join(" | "));
  must(passes[0].value === "" && passes[1].value === "", "passphrase fields were not cleared");
  must(box.textContent.includes("Backup created"), "no inline success notice after create: " + box.textContent);
  must(rows(box) === 4, "the new archive is not listed, rows = " + rows(box));

  // Delete goes through the row menu and its confirmation, then the list shrinks.
  await openMenu(box, 0);
  const delItem = menuItem(/Delete backup/);
  must(delItem, "Delete backup missing from the row menu");
  click(delItem);
  await wait();
  await wait();
  must(confirmed === 1, "delete was not confirmed");
  must(sent.some((s) => s.startsWith("DELETE /api/backups/")), "delete was not sent: " + sent.join(" | "));
  must(rows(box) === 3, "the list did not shrink after delete, rows = " + rows(box));

  // The schedule tab: built on first open, with its status line and Interval
  // combobox; switching on without a passphrase is refused inline.
  click(tabBtn(box, "Schedule a backup"));
  await wait();
  await wait();
  must(box.textContent.includes("No scheduled backup has run yet"), "schedule status line missing: " + box.textContent);
  const combos = box.querySelectorAll("button[role=combobox]");
  must(combos.length === 1 && combos[0].textContent.includes("Daily"), "Interval combobox wrong: " + (combos[0] && combos[0].textContent));
  const schedForm = [...box.querySelectorAll("form")].find((f) => f.textContent.includes("Save schedule"));
  must(schedForm, "schedule form missing after opening its tab");
  const sw = schedForm.querySelector("button[role=switch]");
  must(sw, "schedule switch missing");
  click(sw);
  await wait();
  schedForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(box.textContent.includes("A passphrase is required"), "enabling without a passphrase was not refused: " + box.textContent);
  must(!sent.some((s) => s.startsWith("PUT")), "an invalid schedule was saved: " + sent.join(" | "));

  // With a passphrase the schedule saves once and the status line reports the
  // last run from the saved schedule.
  schedForm.querySelector("input[type=password]").value = "correct horse battery staple";
  schedForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  await wait();
  const puts = sent.filter((s) => s.startsWith("PUT /api/backups/schedule"));
  must(puts.length === 1, "schedule was not saved exactly once: " + sent.join(" | "));
  must(puts[0].includes('"enabled":true') && puts[0].includes("correct horse battery staple"), "schedule body wrong: " + puts[0]);
  must(schedForm.querySelector("input[type=password]").value === "", "schedule passphrase field was not cleared");
  must(box.textContent.includes("Last scheduled backup ran 2 h ago"), "last-run line did not update: " + box.textContent);

  // Restore through the row menu: the dialog asks only for the passphrase, a
  // wrong one stays inline, a good one stages and shows the waiting notice.
  await openMenu(box, 0);
  const restoreItem = menuItem(/Restore from this backup/);
  must(restoreItem, "Restore from this backup missing from the row menu");
  click(restoreItem);
  await wait();
  let dlg = w.document.querySelector("dialog");
  must(dlg, "restore dialog did not open");
  must(dlg.textContent.includes("rollback copy"), "restore dialog does not explain the rollback copy: " + dlg.textContent);
  let dlgForm = dlg.querySelector("form");
  dlgForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(dlg.textContent.includes("Enter the archive's passphrase"), "empty passphrase not refused in the dialog: " + dlg.textContent);
  dlg.querySelector("input[type=password]").value = "correct horse battery staple";
  dlgForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  await wait();
  await wait();
  const restores = sent.filter((s) => /^POST \/api\/backups\/.+\/restore/.test(s));
  must(restores.length === 1 && restores[0].includes("correct horse battery staple"), "restore was not posted once with the passphrase: " + sent.join(" | "));
  must(!w.document.querySelector("dialog"), "restore dialog did not close after staging");
  must(box.textContent.includes("A restore is staged"), "the staged notice did not appear: " + box.textContent);
  must([...box.querySelectorAll("button")].some((b) => b.textContent === "Restart now"), "the staged notice has no Restart now button: " + box.textContent);

  // The upload dialog refuses a missing file, then stages an upload.
  restoreState = { staged: false, name: "" };
  const upBtn = [...box.querySelectorAll("button")].find((b) => b.textContent === "Restore from a file…");
  click(upBtn);
  await wait();
  dlg = w.document.querySelector("dialog");
  must(dlg, "upload dialog did not open");
  dlgForm = dlg.querySelector("form");
  dlgForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(dlg.textContent.includes("Choose an archive file"), "missing file not refused in the upload dialog: " + dlg.textContent);
  const fileInput = dlg.querySelector("input[type=file]");
  Object.defineProperty(fileInput, "files", { value: [new w.File(["bytes"], "a.falco-backup")] });
  dlg.querySelector("input[type=password]").value = "correct horse battery staple";
  dlgForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  await wait();
  await wait();
  must(uploads === 1, "the upload was not posted exactly once, uploads = " + uploads);
  must(box.textContent.includes("A restore is staged"), "the staged notice did not appear after upload: " + box.textContent);

  // A failed load reports into the page's single error slot, which the shell
  // owns (docs/design-language.md): one box with subject, reason and Retry;
  // the tab itself renders no error box, and Retry reloads the whole page.
  failList = true;
  const box2 = w.document.createElement("div");
  const errSlot = w.document.createElement("div");
  w.document.body.append(box2, errSlot);
  let reloaded = 0;
  const reload = async () => {
    reloaded++;
    failList = false;
    w.setSettingsErrorSlot(errSlot, reload, box2); // the shell re-registers (and clears) on every build
    await w.backupTab(box2);
  };
  w.setSettingsErrorSlot(errSlot, reload, box2);
  await w.backupTab(box2);
  const notice = errSlot.querySelector(".notice.bad");
  must(notice, "no load-failure notice in the error slot: " + errSlot.textContent);
  must(!box2.querySelector(".notice.bad"), "the tab rendered its own error box: " + box2.textContent);
  must(box2.hidden, "the tab content still shows under the error box");
  must(notice.getAttribute("role") === "alert", "notice is not an alert");
  must(notice.querySelector("strong") && notice.querySelector("strong").textContent === "Could not load backups.",
    "subject wrong: " + notice.textContent);
  must(notice.textContent.includes("Cannot reach the server."), "reason missing: " + notice.textContent);
  const retryBtn = [...notice.querySelectorAll("button")].find((b) => b.textContent === "Retry");
  must(retryBtn, "Retry is not inside the notice: " + notice.textContent);
  click(retryBtn);
  await wait();
  await wait();
  await wait();
  must(reloaded === 1, "Retry did not reload the page, reloaded = " + reloaded);
  must(!errSlot.querySelector(".notice.bad"), "Retry did not clear the notice: " + errSlot.textContent);
  must(!box2.hidden, "Retry did not reveal the tab content");
  must(box2.querySelectorAll("tbody tr").length === 3, "the list did not redraw after Retry: " + box2.textContent);

  console.log("backup-tab.test.js: passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
