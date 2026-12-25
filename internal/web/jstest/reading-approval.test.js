// Node test for the web-reading approval UI: the Review page lists pending
// address requests as Web rows, and the decision card offers rejecting,
// approving this page (the primary, smaller grant) or the whole site, posting
// the right decision body. It needs the jsdom package; without it the test
// prints "skipped" and passes.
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
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "pages.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
const wait = () => new Promise((r) => setTimeout(r, 20));
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

const request = { id: 5, instance_id: "web-reader", url: "https://example.com/a?x=1", scheme: "https", host: "example.com", port: 443, path: "/a", query: "x=1", status: "pending", created_at: new Date().toISOString(), decided_at: "" };
const calls = [];
w.api = async (method, url, body) => {
  calls.push({ method, url, body });
  if (url === "/api/reading-requests" && method === "GET") return { ok: true, data: { requests: [request] } };
  if (url.startsWith("/api/reading-requests/") && method === "POST") return { ok: true, data: { ...request, status: "approved" } };
  if (url.startsWith("/api/channel-messages")) return { ok: true, data: { messages: [] } };
  if (url.startsWith("/api/contact-changes")) return { ok: true, data: { changes: [] } };
  if (url.startsWith("/api/library-deletions")) return { ok: true, data: { requests: [] } };
  if (url.startsWith("/api/calendar-invites")) return { ok: true, data: { invites: [] } };
  if (url.startsWith("/api/memory")) return { ok: true, data: { memories: [] } };
  if (url === "/api/models") return { ok: true, data: { roles: {} } };
  if (url.startsWith("/api/approval-receipts")) return { ok: true, data: { receipts: [], total: 0, more: false } };
  return { ok: false, status: 404, data: { error: "not mocked: " + url } };
};

(async () => {
  // The Review page lists the pending address request as a Web row.
  const main = w.document.querySelector("main");
  const stop = w.coreSections(main, ["review"]);
  await wait();
  const text = main.textContent.replace(/\s+/g, " ");
  check(text.includes("Read a web page"), "no reading row title: " + text);
  check(text.includes("https://example.com/a?x=1"), "no reading row address: " + text);
  const pill = [...main.querySelectorAll("tbody tr")].map((tr) => tr.textContent).join(" ");
  check(pill.includes("Web"), "no Web type pill: " + pill);
  stop();

  // The decision card offers both scopes, this page as the primary action.
  let changed = null;
  const el = w.readingApprovalCard(request, (ok) => { changed = ok; }, null);
  w.document.body.append(el);
  const label = el.getAttribute("aria-label");
  check(label === "Approval request: read https://example.com/a?x=1", "card aria-label: " + label);
  const buttons = [...el.querySelectorAll(".card-foot .btn")].map((b) => b.textContent.trim());
  check(buttons.includes("Reject") && buttons.includes("Approve this page") && buttons.includes("Approve whole site"),
    "card buttons: " + buttons);
  const primary = el.querySelector(".card-foot .btn.primary");
  check(primary && primary.textContent.trim() === "Approve this page", "primary action is not the page scope");
  check(el.textContent.includes("Settings, Web reading"), "card does not say where grants are revoked");

  // Approving this page posts the page scope; the card reports the change.
  calls.length = 0;
  primary.click();
  await wait();
  const decide = calls.find((c) => c.url === "/api/reading-requests/5/decide");
  check(decide && decide.method === "POST", "no decide call: " + JSON.stringify(calls));
  check(decide.body && decide.body.decision === "approved" && decide.body.scope === "page",
    "wrong decide body: " + JSON.stringify(decide && decide.body));
  check(changed === true, "onChange did not run with true");

  // Approving the whole site posts the host scope.
  calls.length = 0;
  changed = null;
  const el2 = w.readingApprovalCard(request, (ok) => { changed = ok; }, null);
  w.document.body.append(el2);
  [...el2.querySelectorAll(".card-foot .btn")].find((b) => b.textContent.trim() === "Approve whole site").click();
  await wait();
  const decide2 = calls.find((c) => c.url === "/api/reading-requests/5/decide");
  check(decide2 && decide2.body && decide2.body.scope === "host", "wrong host decide body: " + JSON.stringify(decide2 && decide2.body));

  // Rejecting posts no scope.
  calls.length = 0;
  const el3 = w.readingApprovalCard(request, () => {}, null);
  w.document.body.append(el3);
  [...el3.querySelectorAll(".card-foot .btn")].find((b) => b.textContent.trim() === "Reject").click();
  await wait();
  const decide3 = calls.find((c) => c.url === "/api/reading-requests/5/decide");
  check(decide3 && decide3.body && decide3.body.decision === "rejected" && !("scope" in decide3.body),
    "wrong reject body: " + JSON.stringify(decide3 && decide3.body));

  console.log("ok: " + n + " checks");
})().catch((e) => { console.error("FAIL: " + (e && e.stack || e)); process.exit(1); });
