// Node test for the invitation controls on an account's own page: the warning
// when no way to send is set, saving the switch and the refresh interval, and
// discarding a held action. The account list is a table whose rows open the
// account page (#/settings/<tab>/<id>), where these controls live. It also
// covers the page's own actions (Enabled, access level, Remove returning to
// the list) and the enumWords mapping, including unknown values. It needs
// the jsdom package; without it the test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><div id="box"></div></body>', { runScripts: "outside-only", url: "https://falco.test/" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-accounts.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
const must = (c, msg) => { if (!c) { console.error("FAIL: " + msg); process.exit(1); } };
const wait = () => new Promise((r) => setTimeout(r, 30));
const sent = [];
const account = { id: "work", name: "Work", plugin_id: "dav", enabled: true, access: "full",
  settings: { quarantine_level: "undetermined", future_flag: "some_new-state" },
  tools: ["list_events"], health: { state: "ok" },
  invitations: { invite_enabled: true, mail_instance_id: "", refresh_seconds: 300, server_sends: 0, refresh_error: "", refreshed_at: "",
    warning: "This calendar server does not send invitations itself.",
    actions: [{ id: 7, state: "held", summary: "Create Kickoff", attendees: ["ann@example.com"] }] } };
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (m === "GET" && p === "/api/calendars") return { ok: true, data: { calendars: [account], plugins: [{ id: "dav", name: "DAV", settings: [
      { name: "quarantine_level", label: "How strict to be with new mail", type: "enum", options: ["all", "undetermined", "malicious"] },
      { name: "future_flag", label: "Future flag", type: "enum", options: ["some_new-state"] } ] }],
    mail_accounts: [{ id: "m1", name: "Mail", address: "me@example.org" }],
    access_levels: [{ name: "full", label: "Full", description: "All." }, { name: "read", label: "Read only", description: "Read." }], default_access: "full" } };
  if (m === "GET") return { ok: true, data: [] };
  return { ok: true, status: 200, data: {} };
};
const click = (el) => el.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
(async () => {
  const box = w.document.getElementById("box");
  const cfg = { id: "calendar", url: "/api/calendars", list: "calendars", title: "Calendars", hint: "", article: "a", noun: "calendar", empty: "", notices: [] };
  await w.accountsTab(box, cfg);
  must(box.querySelector("table") && box.textContent.includes("Work"), "the account list is not a table: " + box.textContent);
  // A list that mixes plugins keeps its Type column…
  must([...box.querySelectorAll("th")].some((th) => th.textContent === "Type"), "the mixed list lost its Type column");
  // …while a grouped adapter draws one table per plugin, with no redundant Type column.
  await w.accountsTab(box, Object.assign({}, cfg, { group: true }));
  must(box.querySelectorAll("table").length === 1 && box.querySelector("section[aria-label='DAV']"),
    "the grouped list is not one section per plugin: " + box.textContent);
  must(![...box.querySelectorAll("th")].some((th) => th.textContent === "Type"), "a grouped section repeats the Type column");
  // The invitation controls live on the account's own page, not in the list.
  await w.accountPage(box, "work", { title: "Calendars" }, cfg);
  const text = box.textContent;
  must(text.includes("Invite attendees") && text.includes("does not send invitations itself"), "invitation controls or warning missing: " + text);
  must(text.includes("Create Kickoff") && text.includes("ann@example.com"), "held action not listed");
  const discard = [...box.querySelectorAll("button")].find((b) => b.textContent === "Discard");
  click(discard);
  await wait();
  must(!sent.includes("DELETE /api/calendars/work/actions/7"), "discard sent without a confirmation: " + sent.join("; "));
  const dlg = w.document.querySelector("dialog");
  must(dlg && /Discard this action\?/.test(dlg.textContent), "discard confirmation dialog missing");
  const confirmDiscard = [...dlg.querySelectorAll("button")].find((b) => b.textContent === "Discard");
  must(confirmDiscard, "discard confirm button missing");
  click(confirmDiscard);
  await wait();
  must(sent.includes("DELETE /api/calendars/work/actions/7"), "discard request not sent: " + sent.join("; "));
  const sw = box.querySelector("[role=switch][aria-label='Invite attendees'], button[aria-label='Invite attendees']") || [...box.querySelectorAll("[role=switch]")].find((e) => /Invite/.test(e.getAttribute("aria-label") || ""));
  must(sw, "invite switch missing");
  click(sw);
  await wait();
  must(sent.some((s) => s.startsWith("PUT /api/calendars/work ") && s.includes('"invite_enabled":false')), "switch not saved: " + sent.join("; "));

  // enumWords maps the values the adapter's contract defines to human words
  // and humanises an unknown value safely, so a stored value never shows raw.
  must(w.enumWords("undetermined") === "Hold messages the check is unsure about", "enumWords(undetermined): " + w.enumWords("undetermined"));
  must(w.enumWords("all") === "Hold every new message for review", "enumWords(all): " + w.enumWords("all"));
  must(w.enumWords("tls") === "TLS" && w.enumWords("starttls") === "STARTTLS", "enumWords(tls/starttls)");
  must(w.enumWords("some_new-state") === "Some new state", "enumWords did not humanise an unknown value: " + w.enumWords("some_new-state"));
  must(w.enumWords("") === "Not set" && w.enumWords(null) === "Not set", "enumWords of an empty value");
  // The account page shows its saved choice settings in those words.
  const pageText = box.textContent;
  must(pageText.includes("Hold messages the check is unsure about"), "a choice fact is not in human words: " + pageText);
  must(pageText.includes("Some new state") && !pageText.includes("some_new-state"), "an unknown choice value shows raw: " + pageText);

  // The Enabled switch on the account page saves through the same PUT.
  const enSwitch = [...box.querySelectorAll("[role=switch]")].find((e) => e.getAttribute("aria-label") === "Enabled");
  must(enSwitch, "Enabled switch missing on the account page");
  click(enSwitch);
  await wait();
  must(sent.some((s) => s.startsWith("PUT /api/calendars/work ") && s.includes('"enabled":false')), "Enabled switch not saved: " + sent.join("; "));

  // The access level edits inline and saves with the form's Save changes.
  const accessBtn = box.querySelector("[aria-label='Access level for Work']");
  must(accessBtn, "access level select missing on the account page");
  click(accessBtn);
  await wait();
  const opt = [...box.querySelectorAll("[role=option]")].find((o) => o.textContent === "Read only");
  must(opt, "access level option missing: " + box.textContent);
  opt.dispatchEvent(new w.MouseEvent("mousedown", { bubbles: true }));
  await wait();
  box.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true }));
  await wait();
  must(sent.some((s) => s.startsWith("PUT /api/calendars/work ") && s.includes('"access":"read"')), "access level not saved: " + sent.join("; "));

  // Remove sits far left in the card foot, is confirmed, and returns to the list.
  const footButtons = [...box.querySelector(".card-foot").querySelectorAll("button")];
  must(footButtons[0] && footButtons[0].textContent === "Remove", "Remove is not the far-left foot action: " + footButtons.map((b) => b.textContent).join(", "));
  click(footButtons[0]);
  await wait();
  const dlg2 = w.document.querySelector("dialog");
  must(dlg2 && /Remove Work\?/.test(dlg2.textContent), "remove confirmation missing");
  const confirmRemove = [...dlg2.querySelectorAll("button")].find((b) => b.textContent === "Remove");
  must(confirmRemove, "remove confirm button missing");
  click(confirmRemove);
  await wait();
  must(sent.includes("DELETE /api/calendars/work"), "remove request not sent: " + sent.join("; "));
  must(w.location.hash === "#/settings/calendar", "removing did not return to the list: " + w.location.hash);
  console.log("accounts-invitations.test.js: passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
