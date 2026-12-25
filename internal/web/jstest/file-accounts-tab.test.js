// Node test for Settings > File accounts: the add flow (choose a type, fill the plugin's settings,
// test the connection, confirm a new server fingerprint, save) on the account's own page
// (#/settings/file-accounts/new), and the few actions an account keeps in the list.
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
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-models.js", "settings-file-accounts.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
const must = (c, msg) => { if (!c) { console.error("FAIL: " + msg); process.exit(1); } };
const wait = () => new Promise((r) => setTimeout(r, 30));
const sent = [];
let accounts = [];
let testReplies = [];
let failGet = 0; // how many upcoming GET /api/file-accounts replies fail
const page = { id: "file-accounts", title: "File accounts", heading: "File accounts", hint: "Hint.", empty: "Nothing yet.", remove_note: "Your files are not touched.", notices: [] };
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (m === "GET" && p === "/api/file-accounts") {
    if (failGet > 0) { failGet--; return { ok: false, status: 500, data: { error: "reload broke" } }; }
    return { ok: true, data: {
    "file-accounts": accounts, default_access: "read",
    access_levels: [{ name: "read", label: "Read only", description: "Read." }, { name: "full", label: "Full", description: "Everything." }],
    plugins: [{ id: "sftp", name: "SFTP files", settings: [{ name: "host", label: "Server host", type: "string", required: true }, { name: "password", label: "Password", type: "secret", required: true }, { name: "root_url", label: "Server address", type: "url" }, { name: "folder", label: "Folder (optional)", type: "string" }] }] } };
  }
  if (p.endsWith("/test-connection")) return testReplies.shift();
  if (m === "POST" && p === "/api/file-accounts") { accounts = [{ id: "one", name: "One", plugin_id: "sftp", enabled: true, access: "read", settings: { host: "h" }, health: { state: "ok" } }]; return { ok: true, status: 201, data: {} }; }
  return { ok: true, data: {} };
};
w.confirmDialog = async () => true;
const click = (el) => el.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
(async () => {
  const box = w.document.getElementById("box");
  await w.fileAccountsTab(box, page);
  must(box.textContent.includes("No file accounts yet"), "empty state missing");
  const add = [...box.querySelectorAll("button")].find((b) => b.textContent === "Add a file account");
  click(add);
  await wait();
  must(w.location.hash === "#/settings/file-accounts/new", "Add did not open the add page: " + w.location.hash);
  // The add form is a page now, not a dialog: routing would open it here.
  await w.fileAccountPage(box, "new", page);
  must(box.textContent.includes("Server host") && box.textContent.includes("Type"), "form lacks type or plugin settings: " + box.textContent);
  must(!box.querySelector("dialog"), "the form still opens as a dialog");
  must(!box.querySelector("input[type=url]"), "a url setting must be a text box so a bare host is not refused by the browser");
  must(!/\(optional\)\s*\(optional\)/.test(box.textContent), "optional suffix is doubled: " + box.textContent);
  must(!box.textContent.includes("Approve") && !box.textContent.includes("Revoke"), "approval wording is back");
  const inputs = box.querySelectorAll("input");
  const set = (el, v) => { el.value = v; };
  set(inputs[0], "My server"); set(inputs[1], "files.example.com"); set(inputs[2], "secret");
  const testBtn = [...box.querySelectorAll("button")].find((b) => b.textContent === "Test connection");
  testReplies = [{ ok: false, status: 409, data: { error: "x", identity_required: true, host: "files.example.com", port: 22, identity: "SHA256:AAAA", non_atomic_mutations: true } }];
  click(testBtn);
  await wait();
  must(box.textContent.includes("SHA256:AAAA") && box.textContent.includes("files.example.com:22"), "fingerprint not shown: " + box.textContent);
  click(testBtn);
  await wait();
  must(box.textContent.includes("tick the box"), "unconfirmed fingerprint was accepted");
  const box2 = [...box.querySelectorAll("input")].find((i) => i.type === "checkbox");
  box2.checked = true;
  testReplies = [{ ok: true, status: 200, data: { connected: true } }];
  click(testBtn);
  await wait();
  must(box.textContent.includes("Connected"), "success not shown");
  const last = sent.filter((s) => s.includes("test-connection")).pop();
  must(last.includes('"confirm_identity":"SHA256:AAAA"') && last.includes('"plugin_id":"sftp"'), "test did not send the confirmed fingerprint: " + last);
  box.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true, bubbles: true }));
  await wait();
  const created = sent.find((s) => s.startsWith("POST /api/file-accounts "));
  must(created && created.includes('"confirm_identity":"SHA256:AAAA"') && created.includes('"access":"read"') && !created.includes("approve"), "create body: " + created);
  must(w.location.hash === "#/settings/file-accounts", "saving did not return to the list: " + w.location.hash);
  // Routing would redraw the list here; the account is listed in the table.
  await w.fileAccountsTab(box, page);
  must(box.querySelector("table") && box.textContent.includes("Connected") && box.textContent.includes("One"), "account not listed in the table: " + box.textContent);
  must([...box.querySelectorAll("thead th")].map((th) => th.textContent).join("|") === "Name|Type|Access|Status|Actions",
    "the list columns follow the collection standard: " + box.textContent);
  // Clicking a row opens the account's own page.
  const row = [...box.querySelectorAll("tbody tr")].find((tr) => tr.textContent.includes("One"));
  click(row);
  await wait();
  must(w.location.hash === "#/settings/file-accounts/one", "row click did not open the account page: " + w.location.hash);

  // The edit page round-trip: change the name, save, and return to the list.
  await w.fileAccountPage(box, "one", page);
  must(box.textContent.includes("Edit One") && box.textContent.includes("SFTP files"), "edit form missing: " + box.textContent);
  must(!box.querySelector("dialog"), "the edit form still opens as a dialog");
  // The edit page carries the account's live state: status pill, Enabled
  // switch and Remove far left in the foot beside Test connection and Save.
  must(/Connected/.test(box.textContent), "the edit page lacks the status pill: " + box.textContent);
  const enSwitch = [...box.querySelectorAll("[role=switch]")].find((e) => e.getAttribute("aria-label") === "Enabled");
  must(enSwitch, "Enabled switch missing on the edit page");
  const footBtns = [...box.querySelector(".card-foot").querySelectorAll("button")].map((b) => b.textContent);
  must(footBtns[0] === "Remove" && footBtns.includes("Test connection") && footBtns[footBtns.length - 1] === "Save changes",
    "edit foot order: " + footBtns.join(", "));
  const nameInput = box.querySelector("input");
  must(nameInput && nameInput.value === "One", "edit form does not start from the saved name");
  nameInput.value = "Renamed";
  box.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true, bubbles: true }));
  await wait();
  const patch = sent.find((s) => s.startsWith("PUT /api/file-accounts/one "));
  must(patch && patch.includes('"name":"Renamed"') && !patch.includes("settings") && !patch.includes("access"),
    "edit sent more than the changed name: " + patch);
  must(w.location.hash === "#/settings/file-accounts", "saving an edit did not return to the list: " + w.location.hash);

  // An account whose id is "new" wins over the add form, so it stays reachable.
  accounts = [{ id: "new", name: "New account", plugin_id: "sftp", enabled: true, access: "read", settings: { host: "h" }, health: { state: "ok" } }];
  await w.fileAccountPage(box, "new", page);
  must(box.textContent.includes("Edit New account"), "an account id of \"new\" did not win over the add form: " + box.textContent);

  // A failed reload reports into the page's single error slot, which the
  // shell owns, and the box replaces the content below it: the list hides
  // until Retry reloads the whole page.
  // Remove from the row menu: the delete succeeds but the reload fails.
  const errSlot = w.document.createElement("div");
  w.document.body.append(errSlot);
  let reloaded = 0;
  const reload = async () => {
    reloaded++;
    w.setSettingsErrorSlot(errSlot, reload, box); // the shell re-registers (and clears) on every build
    await w.fileAccountsTab(box, page);
  };
  w.setSettingsErrorSlot(errSlot, reload, box);
  await w.fileAccountsTab(box, page);
  failGet = 1;
  const menuBtn = [...box.querySelectorAll("button")].find((b) => b.getAttribute("aria-label") === "Actions for New account");
  must(menuBtn, "row menu missing in the list");
  click(menuBtn);
  await wait();
  const removeItem = [...box.querySelectorAll("[role=menuitem]")].find((b) => /Remove/.test(b.textContent));
  must(removeItem, "Remove missing from the row menu");
  click(removeItem);
  await wait();
  await wait();
  must(box.hidden, "the list still shows under the error box after a failed reload");
  must(errSlot.textContent.includes("Could not load the list.") && errSlot.textContent.includes("reload broke"),
    "the failed reload is not reported in the error slot: " + errSlot.textContent);
  must(!box.querySelector(".notice.bad"), "the tab rendered its own error box: " + box.textContent);
  const retry = [...errSlot.querySelectorAll("button")].find((b) => b.textContent === "Retry");
  must(retry, "Retry missing in the error slot");
  click(retry);
  await wait();
  await wait();
  must(reloaded === 1, "Retry did not reload the page, reloaded = " + reloaded);
  must(!errSlot.textContent.includes("Could not load the list."), "Retry did not clear the notice: " + errSlot.textContent);
  must(!box.hidden && box.textContent.includes("New account"), "Retry did not bring the list back: " + box.textContent);
  console.log("file-accounts-tab.test.js: passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
