// Node test for Settings > File accounts: the add flow (choose a type, fill the plugin's settings,
// test the connection, confirm a new server fingerprint, save) and the few actions an account keeps.
// It needs the jsdom package; without it the test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><div id="box"></div></body>', { runScripts: "outside-only" });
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
const page = { heading: "File accounts", hint: "Hint.", empty: "Nothing yet.", remove_note: "Your files are not touched.", notices: [] };
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (m === "GET" && p === "/api/file-accounts") return { ok: true, data: {
    "file-accounts": accounts, default_access: "read",
    access_levels: [{ name: "read", label: "Read only", description: "Read." }, { name: "full", label: "Full", description: "Everything." }],
    plugins: [{ id: "sftp", name: "SFTP files", settings: [{ name: "host", label: "Server host", type: "string", required: true }, { name: "password", label: "Password", type: "secret", required: true }, { name: "root_url", label: "Server address", type: "url" }, { name: "folder", label: "Folder (optional)", type: "string" }] }] } };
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
  const dlg = w.document.querySelector("dialog");
  must(dlg && dlg.textContent.includes("Server host") && dlg.textContent.includes("Type"), "form lacks type or plugin settings: " + (dlg && dlg.textContent));
  must(!dlg.querySelector("input[type=url]"), "a url setting must be a text box so a bare host is not refused by the browser");
  must(!/\(optional\)\s*\(optional\)/.test(dlg.textContent), "optional suffix is doubled: " + dlg.textContent);
  must(!dlg.textContent.includes("Approve") && !dlg.textContent.includes("Revoke"), "approval wording is back");
  const inputs = dlg.querySelectorAll("input");
  const set = (el, v) => { el.value = v; };
  set(inputs[0], "My server"); set(inputs[1], "files.example.com"); set(inputs[2], "secret");
  const testBtn = [...dlg.querySelectorAll("button")].find((b) => b.textContent === "Test connection");
  testReplies = [{ ok: false, status: 409, data: { error: "x", identity_required: true, host: "files.example.com", port: 22, identity: "SHA256:AAAA", non_atomic_mutations: true } }];
  click(testBtn);
  await wait();
  must(dlg.textContent.includes("SHA256:AAAA") && dlg.textContent.includes("files.example.com:22"), "fingerprint not shown: " + dlg.textContent);
  click(testBtn);
  await wait();
  must(dlg.textContent.includes("tick the box"), "unconfirmed fingerprint was accepted");
  const box2 = [...dlg.querySelectorAll("input")].find((i) => i.type === "checkbox");
  box2.checked = true;
  testReplies = [{ ok: true, status: 200, data: { connected: true } }];
  click(testBtn);
  await wait();
  must(dlg.textContent.includes("Connected"), "success not shown");
  const last = sent.filter((s) => s.includes("test-connection")).pop();
  must(last.includes('"confirm_identity":"SHA256:AAAA"') && last.includes('"plugin_id":"sftp"'), "test did not send the confirmed fingerprint: " + last);
  dlg.querySelector("form").dispatchEvent(new w.Event("submit", { cancelable: true, bubbles: true }));
  await wait();
  const created = sent.find((s) => s.startsWith("POST /api/file-accounts "));
  must(created && created.includes('"confirm_identity":"SHA256:AAAA"') && created.includes('"access":"read"') && !created.includes("approve"), "create body: " + created);
  must(box.textContent.includes("Connected") && box.textContent.includes("One"), "account not listed");
  const labels = [...box.querySelectorAll("button")].map((b) => b.textContent);
  must(labels.includes("Edit") && labels.includes("Remove") && !labels.some((l) => /endpoint|Approve|Revoke|Review/i.test(l)), "unexpected actions: " + labels);
  console.log("file-accounts-tab.test.js: passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
