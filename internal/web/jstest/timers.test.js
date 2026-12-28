// These DOM tests exercise scheduled-message review, safe text and controls.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><main></main><div id="toasts-polite"></div><div id="toasts-urgent"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
Object.defineProperty(w, "innerWidth", { value: 320, writable: true });
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "pages.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const wait = () => new Promise((resolve) => setTimeout(resolve, 10));
let checks = 0;
function check(ok, what) { checks++; if (!ok) throw new Error(what); }
function button(text, root = w.document) { return [...root.querySelectorAll("button")].find((b) => b.textContent.trim() === text); }

(async () => {
  const message = { recipients: [{ identifier: "person@example.org", identifier_type: "email", role: "bcc", contact_status: "pending" }],
    subject: "<img src=x onerror=alert(1)>", body: "Exact body", attachments: [{ name: "test.txt", mime: "text/plain", size: 3, source: "library", id: "1", sha256: "abc" }],
    account: "Primary", state: "pending", can_edit: true, can_cancel: true };
  const timer = { id: 1, title: "Later", instance_id: "mail", operation: "send", status: "pending", run_at: "2030-01-01T10:00:00Z",
    local_time: "2030-01-01T05:00", time_zone: "America/New_York", args: { recipients: message.recipients, subject: message.subject, body: message.body }, scheduled_send: message };
  const reminderTimer = { id: 2, title: "Standup", operation: "reminder", status: "pending", run_at: "2030-01-01T09:00:00Z",
    reminder: "Bring the report <img src=x onerror=alert(1)>" };
  const calls = [];
  w.api = async (method, url, data) => {
    calls.push({ method, url, data });
    if (url === "/api/timers") return { ok: true, data: { timers: [timer, reminderTimer] } };
    if (url.startsWith("/api/people")) return { ok: true, data: { people: [], more: false } };
    if (url === "/api/contact-changes?status=pending") return { ok: true, data: { changes: [] } };
    if (url.startsWith("/api/channel-messages")) return { ok: true, data: { messages: [] } };
    if (url === "/api/models") return { ok: true, data: { roles: {} } };
    if (url === "/api/channels") return { ok: true, data: { channels: [{ id: "mail", name: "Primary", enabled: true, tools: ["send"] }] } };
    if (url.endsWith("/replacement-preview")) return { ok: true, data: { message: data.message, schedule: message, title: data.title, run_at: timer.run_at, review_token: "review" } };
    if (url.endsWith("/replace")) return { ok: false, data: { error: "Schedule already started" } };
    if (method === "DELETE" && url === "/api/timers/2") return { ok: true, data: {} };
    if (method === "DELETE") return { ok: false, data: { error: "Already started" } };
    throw new Error("unexpected request " + method + " " + url);
  };
  w.coreSections(w.document.querySelector("main"), ["timers"]);
  await wait();
  const main = w.document.querySelector("main");
  // Two tabs split the list by kind: Reminders first, Scheduled actions
  // second, each one table under its own search toolbar with a status filter.
  // Row actions live on the details page, not in the list.
  check(button("Reminders", main) && button("Scheduled actions", main), "both tabs are offered");
  check(main.textContent.includes("Standup") && !main.textContent.includes("Later"), "the Reminders tab lists the reminder");
  button("Scheduled actions", main).click();
  check(main.textContent.includes("Later") && !main.textContent.includes("Standup"), "the Scheduled actions tab lists the scheduled send");
  button("Reminders", main).click();
  // The list is one table: the name with its preview line, the schedule, the
  // run time under one neutral header and the status word.
  const sub = main.querySelector(".col-main .sub");
  check(sub && sub.textContent.includes("Bring the report <img"), "the reminder preview sits under the timer name as text");
  check(!main.querySelector("img"), "untrusted reminder text is text, not markup");
  check([...main.querySelectorAll("th")].some((th) => th.textContent.trim() === "Run at"), "the run-time column keeps one neutral header for every status");
  check(main.textContent.includes("Scheduled") && main.textContent.includes("Once"), "the status word and the schedule are visible");
  check(!button("Edit or reschedule", main) && !button("Cancel timer", main), "the list carries no actions; they live on the details page");

  // A long reminder is cut at 120 characters with a marked ellipsis.
  reminderTimer.reminder = "x".repeat(200);
  w.document.dispatchEvent(new w.Event("review-changed"));
  await wait();
  const cut = main.querySelector(".col-main .sub");
  check(cut && cut.textContent === "x".repeat(120) + "…", "a long reminder is cut at 120 characters with a marked ellipsis");
  delete reminderTimer.reminder;
  w.document.dispatchEvent(new w.Event("review-changed"));
  await wait();
  const standupRow = [...main.querySelectorAll("tbody tr")].find((tr) => tr.textContent.includes("Standup"));
  check(standupRow && !standupRow.querySelector(".sub"), "a timer without reminder text shows no preview line");
  reminderTimer.reminder = "Bring the report <img src=x onerror=alert(1)>";

  // Filters belong to the kind, and both are restored after a list redraw.
  const search = () => main.querySelector('input[type="search"]');
  const status = () => main.querySelector('[role="combobox"][aria-label="Show"]');
  const filter = (query, label) => {
    search().value = query;
    search().dispatchEvent(new w.Event("input", { bubbles: true }));
    status().click();
    [...main.querySelectorAll('[role="option"]')].find((o) => o.textContent.trim() === label)
      .dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
  };
  filter("Standup", "Finished");
  check(main.textContent.includes("No timers match"), "reminders apply the selected status filter");
  button("Scheduled actions", main).click();
  check(search().value === "" && status().textContent === "Any status" && main.textContent.includes("Later"),
    "scheduled actions do not inherit reminder filters");
  filter("Later", "Upcoming");
  w.document.dispatchEvent(new w.Event("review-changed"));
  await wait();
  check(search().value === "Later" && status().textContent === "Upcoming" && main.textContent.includes("Later"),
    "scheduled action filters and selection survive a redraw");
  button("Reminders", main).click();
  check(search().value === "Standup" && status().textContent === "Finished" && main.textContent.includes("No timers match"),
    "reminders keep their own filters after the redraw");

  // The details page shows the whole scheduled message, its states and its
  // actions. It fetches on open, so each state change re-opens it.
  const openDetails = async () => { await w.pageView(main, "timers", "1"); await wait(); };
  await openDetails();
  check(main.textContent.includes("BCC: person@example.org") && main.textContent.includes("pending"), "recipient role and trust are visible");
  check(main.textContent.includes("UTC-05:00") && main.textContent.includes("America/New_York") && main.textContent.includes("test.txt") && main.textContent.includes("Exact body"), "stored time, offset, file and body are visible");
  check(main.textContent.includes("<img") && !main.querySelector("img"), "untrusted subject is text, not markup");
  check(button("Edit or reschedule", main) && button("Cancel timer", main), "a pending schedule offers both actions");
  button("Edit or reschedule", main).focus();
  check(w.document.activeElement === button("Edit or reschedule", main), "edit is keyboard focusable at 320px");
  button("Edit or reschedule", main).click();
  check(w.location.hash === "#/timers/1/edit", "edit opens the schedule's own page: " + w.location.hash);
  check(!w.document.querySelector("dialog"), "edit opened a dialog instead of the page");
  await w.pageView(main, "timers", "1", "edit");
  await wait();
  const form = main.querySelector("form");
  check(!!form && main.querySelector(".page-head h1").textContent === "Edit scheduled message", "the edit page shows the form");
  form.dispatchEvent(new w.Event("submit", { bubbles: true, cancelable: true }));
  await wait();
  check(w.document.activeElement.textContent === "Review the complete replacement", "preview receives keyboard focus");
  check(!calls.some((c) => c.url.endsWith("/replace")), "preview does not replace the schedule");
  check(button("Confirm replacement", main), "preview requires explicit confirmation");
  button("Confirm replacement", main).click();
  await wait();
  check(calls.find((c) => c.url.endsWith("/replace")).data.review_token === "review", "confirmation includes the reviewed snapshot token");
  check(main.querySelector(".notice.bad").textContent.includes("Schedule already started"), "replacement race error stays inline");
  button("Back to editing", main).click();
  check(!!main.querySelector("form") && main.textContent.includes("Preview replacement"), "back to editing returns to the form");
  await openDetails();

  // Cancelling asks first and keeps a failure inline on the details page.
  button("Cancel timer", main).click();
  await wait();
  const cancelDlg = w.document.querySelector("dialog");
  check(!!cancelDlg && /cancel/i.test(cancelDlg.textContent), "Cancel asks for confirmation first");
  button("Cancel timer", cancelDlg).click();
  await wait(); await wait();
  check(main.querySelector(".notice.bad").textContent.includes("Already started"), "cancellation error stays inline");

  message.can_edit = false; message.can_cancel = true;
  await openDetails();
  check(!button("Edit or reschedule", main) && button("Cancel timer", main), "a send that cannot be edited stays cancellable");
  message.state = "uncertain"; message.reason = "Delivery may have happened. Check before creating another send.";
  message.can_edit = false; message.can_cancel = false;
  await openDetails();
  check(main.textContent.includes("Outcome uncertain") && !button("Edit or reschedule", main) && !button("Cancel timer", main), "uncertain schedule has no retry or cancellation");
  check([...main.querySelectorAll(".notice.warn")].some((n) => n.textContent.includes("Delivery may have happened")), "uncertain delivery has a warning");
  check(![...main.querySelectorAll("button")].some((b) => /retry/i.test(b.textContent)), "no retry is offered");
  for (const [state, label] of [["sending", "Sending"], ["sent", "Sent"], ["held", "Held — contact approval needed"],
    ["failed", "Failed"], ["missed", "Missed"], ["cancelled", "Cancelled"], ["discarded", "Discarded"]]) {
    message.state = state;
    message.reason = state === "failed" ? "The account is disabled. Review settings." :
      (state === "held" || state === "missed" ? "Review this outcome." : "");
    await openDetails();
    check(main.textContent.includes(label) && !button("Edit or reschedule", main) && !button("Cancel timer", main),
      state + " shows a text state without pending actions");
    if (state === "held") check(main.querySelector('a[href="#/review"]') && main.querySelector('a[href="#/contacts"]'), "held message links to Review and Contacts");
    if (state === "failed") check([...main.querySelectorAll(".notice.bad")].some((n) => n.textContent.includes("account is disabled")), "failure guidance uses an inline error");
    if (state === "held" || state === "missed") check(!!main.querySelector(".notice.warn"), state + " uses an inline warning");
  }
  message.state = "failed";
  for (const [reason, href] of [["account", "#/settings/channels"], ["approval", "#/settings/channels"], ["recipient", "#/contacts"]]) {
    timer.detail = reason;
    await openDetails();
    const link = main.querySelector('a[href="' + href + '"]');
    check(!!link, reason + " links to the relevant settings");
    link.focus();
    check(w.document.activeElement === link, reason + " link is keyboard focusable");
  }
  for (const [reason, guidance] of [
    ["attachment_missing", "An attachment is unavailable."],
    ["attachment_changed", "An attachment changed."],
    ["attachment_unsupported", "This account no longer supports attachments."],
    ["attachment_limit", "An attachment exceeds the supported limit."],
    ["rejected", "The provider rejected the message or a recipient."],
    ["unknown", "The send failed."],
  ]) {
    timer.detail = reason;
    message.reason = guidance;
    await openDetails();
    check([...main.querySelectorAll(".notice.bad")].some((n) => n.textContent.includes(guidance)), reason + " shows corrective guidance");
    check(![...main.querySelectorAll("button")].some((b) => /retry/i.test(b.textContent)), reason + " offers no retry");
  }
  delete timer.detail;
  message.state = "pending"; message.reason = ""; message.can_edit = true; message.can_cancel = true;

  // Back to the list for the row-opens-details checks below.
  await w.pageView(main, "timers");
  await wait();

  // The details page: a row opens #/timers/<id> with the full reminder text,
  // and cancelling happens there, confirmed, not as a bare row button.
  reminderTimer.reminder = "Bring the report and the slides.";
  w.document.dispatchEvent(new w.Event("review-changed"));
  await wait();
  check(![...main.querySelectorAll("tbody button")].some((b) => b.textContent === "Cancel"), "no bare Cancel button sits in the table rows");
  const row = [...main.querySelectorAll("tbody tr")].find((tr) => tr.textContent.includes("Standup"));
  check(!!row, "the reminder timer has a row");
  row.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  check(w.location.hash === "#/timers/2", "a row opens the timer's details page: " + w.location.hash);
  await w.pageView(main, "timers", "2");
  await wait();
  check(!!main.querySelector("a.back[href='#/timers']"), "details page has a back link to the list");
  check(main.querySelector("h1").textContent === "Standup", "details page titles the timer");
  check(main.textContent.includes("Bring the report and the slides."), "details page shows the full reminder text");
  check(main.textContent.includes("Scheduled") && main.textContent.includes("Once"), "details page shows the status and schedule facts");
  const cancelBtn = button("Cancel timer", main);
  check(!!cancelBtn && cancelBtn.className.includes("danger"), "Cancel sits on the details page as a ghost danger button");
  cancelBtn.click();
  await wait();
  const confirmDlg = w.document.querySelector("dialog");
  check(!!confirmDlg && /cancel/i.test(confirmDlg.textContent), "Cancel asks for confirmation first");
  button("Cancel timer", confirmDlg).click();
  await wait(); await wait();
  check(w.location.hash === "#/timers", "a cancelled timer returns to the list: " + w.location.hash);
  check(w.document.getElementById("toasts-polite").textContent.includes("Timer cancelled."), "cancelling toasts the result");

  // A scheduled send on its own details page renders the whole message, with
  // no null text from the conditional parts of scheduleDetails. Earlier steps
  // turned can_cancel off, so restore it to check the Cancel foot as well.
  message.can_cancel = true;
  await w.pageView(main, "timers", "1");
  await wait();
  check(!!main.querySelector("a.back[href='#/timers']"), "a scheduled send's details page has a back link");
  check(main.textContent.includes("Exact body") && main.textContent.includes("person@example.org"), "a scheduled send's details page shows the message and its recipients");
  check(!main.textContent.includes("null"), "the scheduled-send details page renders no null text");
  check(!!button("Cancel timer", main), "a cancellable scheduled send offers Cancel on its details page");

  // An unknown timer id shows a notice with the way back, not a blank page.
  await w.pageView(main, "timers", "999");
  await wait();
  check(!!main.querySelector("a.back[href='#/timers']"), "an unknown timer id still shows the back link");
  check(!!main.querySelector(".notice.warn") && main.textContent.includes("not in the list any more"), "an unknown timer id says the timer is gone");

  // A failed fetch says so plainly instead of showing a half-built page.
  const realApi = w.api;
  w.api = async () => ({ ok: false, status: 500, data: { error: "timers unavailable" } });
  await w.pageView(main, "timers", "2");
  await wait();
  check(!!main.querySelector(".notice.bad") && main.textContent.includes("timers unavailable"), "a failed timer fetch shows the error inline");
  w.api = realApi;
  console.log("timers.test.js: " + checks + " checks passed");
  process.exit(0);
})().catch((e) => { console.error(e.stack || e); process.exit(1); });
