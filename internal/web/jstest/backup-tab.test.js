// Node test for Settings > Backup: the empty state, the archives table with
// kind pills and download links, the create flow (short and mismatched
// passphrases refused inline, a good one posted once and listed) and delete
// through the row menu with its confirmation. It needs the jsdom package;
// without it the test prints "skipped" and passes.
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
const must = (c, msg) => { if (!c) { console.error("FAIL: " + msg); process.exit(1); } };
const wait = () => new Promise((r) => setTimeout(r, 30));
const click = (el) => el.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
const sent = [];
let backups = [];
let schedule = { enabled: false, interval: "daily", retention: 7, passphrase_set: false };
let restoreState = { staged: false, name: "" };
let failList = false;
let confirmed = 0;
w.confirmDialog = async () => { confirmed++; return true; };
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
    schedule = Object.assign({}, schedule, { enabled: b.enabled, interval: b.interval, retention: b.retention });
    if (b.passphrase) schedule.passphrase_set = true;
    if (!b.enabled) schedule.passphrase_set = false;
    return { ok: true, data: { schedule } };
  }
  if (m === "POST" && p === "/api/backups") {
    const row = { name: "falco-backup-once-20261225-143058.falco-backup", size: 12345, created: "2026-12-25T14:30:58Z", one_time: true, expires: "2027-01-01T14:30:58Z", expired: false };
    backups = [row].concat(backups);
    return { ok: true, status: 201, data: { backup: row } };
  }
  const dm = /^DELETE \/api\/backups\/(.+)$/.exec(m + " " + p);
  if (dm) { backups = backups.filter((x) => x.name !== decodeURIComponent(dm[1])); return { ok: true, status: 204, data: {} }; }
  return { ok: false, status: 404, data: { error: "not found" } };
};
const rows = () => w.document.getElementById("box").querySelectorAll("tbody tr").length;

(async () => {
  const box = w.document.getElementById("box");

  // The empty state shows when there are no archives.
  await w.backupTab(box);
  must(box.textContent.includes("No backups yet"), "empty state missing: " + box.textContent);
  must(!box.textContent.includes("[object Object]"), "a control rendered as [object Object]: " + box.textContent);

  // The table lists both kinds, each with a download link.
  backups = [
    { name: "falco-backup-scheduled-20261224-100000.falco-backup", size: 2048, created: "2026-12-24T10:00:00Z", one_time: false },
    { name: "falco-backup-once-20261225-090000.falco-backup", size: 4096, created: "2026-12-25T09:00:00Z", one_time: true, expires: "2027-01-01T09:00:00Z", expired: false },
  ];
  await w.backupTab(box);
  must(rows() === 2, "expected 2 rows, got " + rows());
  must(box.textContent.includes("Scheduled") && box.textContent.includes("One-time"), "kind pills missing: " + box.textContent);
  must(!box.textContent.includes("[object Object]"), "a control rendered as [object Object]: " + box.textContent);
  // The Interval and Stored archive fields hold real comboboxes, not objects.
  const combos = box.querySelectorAll("button[role=combobox]");
  must(combos.length === 2, "expected the Interval and Stored archive comboboxes, got " + combos.length);
  must(combos[0].textContent.includes("Daily"), "Interval combobox does not show its value: " + combos[0].textContent);
  const links = [...box.querySelectorAll("a[download]")];
  must(links.length === 2, "expected 2 download links, got " + links.length);
  must(links[0].href.includes("/api/backups/falco-backup-scheduled-20261224-100000.falco-backup/download"), "download href wrong: " + links[0].href);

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

  // A good passphrase posts exactly once, clears the fields and lists the archive.
  passes[1].value = "correct horse battery staple";
  form.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  await wait();
  const posts = sent.filter((s) => s.startsWith("POST"));
  must(posts.length === 1 && posts[0].includes("correct horse battery staple"), "create did not post the passphrase exactly once: " + sent.join(" | "));
  must(passes[0].value === "" && passes[1].value === "", "passphrase fields were not cleared");
  must(rows() === 3, "the new archive is not listed, rows = " + rows());

  // Delete goes through the row menu and its confirmation, then the list shrinks.
  const menuBtn = [...box.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") || "").startsWith("Actions for the backup"));
  must(menuBtn, "row menu missing");
  click(menuBtn);
  await wait();
  const item = [...w.document.querySelectorAll("[role=menuitem]")].find((b) => /Delete backup/.test(b.textContent));
  must(item, "Delete backup missing from the row menu");
  click(item);
  await wait();
  await wait();
  must(confirmed === 1, "delete was not confirmed");
  must(sent.some((s) => s.startsWith("DELETE /api/backups/")), "delete was not sent: " + sent.join(" | "));
  must(rows() === 2, "the list did not shrink after delete, rows = " + rows());

  // The schedule card: switching on without a passphrase is refused inline.
  const forms = box.querySelectorAll("form");
  must(forms.length === 3, "expected the create, schedule and restore forms, got " + forms.length);
  const schedForm = forms[1];
  const sw = schedForm.querySelector("button[role=switch]");
  must(sw, "schedule switch missing");
  click(sw);
  await wait();
  schedForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  must(box.textContent.includes("A passphrase is required"), "enabling without a passphrase was not refused: " + box.textContent);
  must(!sent.some((s) => s.startsWith("PUT")), "an invalid schedule was saved: " + sent.join(" | "));

  // With a passphrase the schedule saves once and reports the saved state.
  schedForm.querySelector("input[type=password]").value = "correct horse battery staple";
  schedForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  await wait();
  const puts = sent.filter((s) => s.startsWith("PUT /api/backups/schedule"));
  must(puts.length === 1, "schedule was not saved exactly once: " + sent.join(" | "));
  must(puts[0].includes('"enabled":true') && puts[0].includes("correct horse battery staple"), "schedule body wrong: " + puts[0]);
  must(schedForm.querySelector("input[type=password]").value === "", "schedule passphrase field was not cleared");

  // The restore card: a passphrase and a confirmation stage the stored archive,
  // and the card then shows the waiting notice.
  const restoreForm = forms[2];
  const beforeConfirm = confirmed;
  restoreForm.querySelector("input[type=password]").value = "correct horse battery staple";
  restoreForm.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  await wait();
  await wait();
  must(confirmed === beforeConfirm + 1, "restore was not confirmed");
  const restores = sent.filter((s) => /^POST \/api\/backups\/.+\/restore/.test(s));
  must(restores.length === 1 && restores[0].includes("correct horse battery staple"), "restore was not posted once with the passphrase: " + sent.join(" | "));
  must(box.textContent.includes("A restore is staged"), "the staged notice did not appear: " + box.textContent);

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
  must(box2.querySelectorAll("tbody tr").length === 2, "the list did not redraw after Retry: " + box2.textContent);

  console.log("backup-tab.test.js: passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
