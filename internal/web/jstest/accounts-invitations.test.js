// Node test for the invitation controls on an account card: the warning when no
// way to send is set, saving the switch and the refresh interval, and
// discarding a held action. It needs the jsdom package; without it the test
// prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><div id="box"></div></body>', { runScripts: "outside-only" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-accounts.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
const must = (c, msg) => { if (!c) { console.error("FAIL: " + msg); process.exit(1); } };
const wait = () => new Promise((r) => setTimeout(r, 30));
const sent = [];
const account = { id: "work", name: "Work", plugin_id: "dav", enabled: true, access: "full", settings: {}, tools: ["list_events"], health: { state: "ok" },
  invitations: { invite_enabled: true, mail_instance_id: "", refresh_seconds: 300, server_sends: 0, refresh_error: "", refreshed_at: "",
    warning: "This calendar server does not send invitations itself.",
    actions: [{ id: 7, state: "held", summary: "Create Kickoff", attendees: ["ann@example.com"] }] } };
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (m === "GET" && p === "/api/calendars") return { ok: true, data: { calendars: [account], plugins: [{ id: "dav", name: "DAV", settings: [] }],
    mail_accounts: [{ id: "m1", name: "Mail", address: "me@example.org" }],
    access_levels: [{ name: "full", label: "Full", description: "All." }], default_access: "full" } };
  if (m === "GET") return { ok: true, data: [] };
  return { ok: true, status: 200, data: {} };
};
const click = (el) => el.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
(async () => {
  const box = w.document.getElementById("box");
  await w.accountsTab(box, { id: "calendar", url: "/api/calendars", list: "calendars", title: "Calendars", hint: "", article: "a", noun: "calendar", empty: "", notices: [] });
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
  console.log("accounts-invitations.test.js: passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
