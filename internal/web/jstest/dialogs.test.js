// Node test for confirmation dialog focus and results without a browser.
"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

class Element {
  constructor(tag) {
    this.tag = tag;
    this.children = [];
    this.attributes = {};
    this.events = {};
  }
  setAttribute(name, value) { this.attributes[name] = value; }
  addEventListener(name, fn) { this.events[name] = fn; }
  append(...children) { this.children.push(...children); }
  replaceChildren(...children) { this.children = children; }
  remove() { document.body.children = document.body.children.filter((child) => child !== this); }
  focus() {}
  showModal() { this.open = true; }
  close() { this.open = false; }
  click() { if (this.events.click) return this.events.click({ target: this }); }
}
const document = {
  body: new Element("body"),
  createElement: (tag) => new Element(tag),
  createElementNS: (_, tag) => new Element(tag),
  createTextNode: (text) => ({ text }),
};
const ctx = vm.createContext({ document, Node: Element, URLSearchParams });
for (const name of ["ui.js", "ui-components.js", "ui-dialogs.js", "files.js", "settings-accounts.js"]) {
  const file = path.join(__dirname, "..", "static", name);
  vm.runInContext(fs.readFileSync(file, "utf8"), ctx, { filename: name });
}

// buttons recursively finds actual rendered button elements.
function buttons(element) {
  if (!(element instanceof Element)) return [];
  return (element.tag === "button" ? [element] : []).concat(element.children.flatMap(buttons));
}

// rendered opens the real helper and exposes the two confirmation controls.
function rendered(label, danger) {
  const result = ctx.confirmDialog("Confirm action", "Details", label, danger);
  const dialog = document.body.children.at(-1);
  const controls = buttons(dialog);
  const cancel = controls.find((button) => button.children.some((child) => child.text === "Cancel"));
  const confirm = controls.find((button) => button.children.some((child) => child.text === label));
  assert.ok(cancel && confirm);
  return { result, dialog, cancel, confirm };
}

// labelled finds a button by its visible text.
function labelled(root, label) {
  const found = buttons(root).find((button) => button.children.some((child) => child.text === label));
  assert.ok(found, "missing button: " + label);
  return found;
}

// elements recursively finds elements with the requested tag.
function elements(root, tag) {
  if (!(root instanceof Element)) return [];
  return (root.tag === tag ? [root] : []).concat(root.children.flatMap((child) => elements(child, tag)));
}

// text gathers the visible text in a stubbed element tree.
function text(root) {
  return root instanceof Element ? root.children.map(text).join(" ") : (root && root.text || "");
}

// currentDialog checks the actual dialog produced by a caller.
function currentDialog(label) {
  const dialog = document.body.children.at(-1);
  const cancel = labelled(dialog, "Cancel");
  const confirm = labelled(dialog, label);
  assert.ok(Object.hasOwn(cancel.attributes, "autofocus"));
  assert.ok(!Object.hasOwn(confirm.attributes, "autofocus"));
  return { cancel, confirm };
}

(async () => {
  for (const label of ["Delete retained data", "Remove"]) {
    const { result, cancel, confirm } = rendered(label, true);
    assert.ok(Object.hasOwn(cancel.attributes, "autofocus"));
    assert.ok(!Object.hasOwn(confirm.attributes, "autofocus"));
    cancel.click();
    assert.equal(await result, false);
  }
  const accepted = rendered("Remove", true);
  accepted.confirm.click();
  assert.equal(await accepted.result, true);

  const dismissed = rendered("Delete retained data", true);
  let prevented = false;
  dismissed.dialog.events.cancel({ preventDefault: () => { prevented = true; } });
  assert.ok(prevented);
  assert.equal(await dismissed.result, false);

  const normal = rendered("Allow", false);
  assert.ok(!Object.hasOwn(normal.cancel.attributes, "autofocus"));
  assert.ok(Object.hasOwn(normal.confirm.attributes, "autofocus"));
  normal.cancel.click();
  assert.equal(await normal.result, false);

  const calls = [];
  ctx.slotEl = () => ctx.h("div", {});
  ctx.setSlot = (slot, ...children) => slot.replaceChildren(...children.filter(Boolean));
  ctx.api = async (method, url) => {
    calls.push(method + " " + url);
    if (method === "GET") return { ok: true, data: { items: [{ id: "root", label: "Files", state: "retained" }] } };
    return { ok: true, data: {} };
  };
  ctx.dataTable = (columns, items) => ctx.h("div", {}, items.map((item) => columns.map((col) => col.cell(item))));
  const retained = await ctx.retainedFilesCard();
  let pending = labelled(retained, "Delete").click();
  currentDialog("Delete retained data").cancel.click();
  await pending;
  assert.ok(!calls.some((call) => call.startsWith("POST ")));
  pending = labelled(retained, "Delete").click();
  currentDialog("Delete retained data").confirm.click();
  await pending;
  assert.ok(calls.includes("POST /api/managed-files/retained/root/cleanup"));

  calls.length = 0;
  ctx.loadOr = async () => ({
    plugins: [{ id: "local", settings: [] }],
    access_levels: [{ name: "read", label: "Read" }],
    accounts: [{ id: "account", name: "Account", plugin_id: "local", enabled: true, access: "read", settings: {}, tools: [] }],
  });
  ctx.noticeEls = () => null;
  ctx.adapterNotices = async () => [];
  ctx.switchEl = () => ({ el: ctx.h("div", {}) });
  ctx.select = () => ({ el: ctx.h("div", {}) });
  ctx.field = () => ctx.h("div", {});
  ctx.settingsFacts = () => null;
  ctx.dataPanel = () => null;
  const box = ctx.h("div", {});
  await ctx.accountsTab(box, { id: "file-accounts", url: "/api/file-accounts", list: "accounts", noun: "file account", article: "a" });
  pending = labelled(box, "Remove").click();
  currentDialog("Remove").cancel.click();
  await pending;
  assert.ok(!calls.some((call) => call.startsWith("DELETE ")));
  pending = labelled(box, "Remove").click();
  currentDialog("Remove").confirm.click();
  await pending;
  assert.ok(calls.includes("DELETE /api/file-accounts/account"));

  let revokeFails = true;
  const revocations = [], notices = [];
  const loadEnabledAccounts = ctx.loadOr;
  ctx.loadOr = async () => ({
    plugins: [{ id: "local", settings: [] }],
    access_levels: [{ name: "read", label: "Read" }],
    accounts: [{ id: "account", name: "Account", plugin_id: "local", enabled: false, access: "read", settings: {}, tools: [] }],
  });
  ctx.errMsg = (result) => result.data.error;
  ctx.failIn = (slot, message) => ctx.setSlot(slot, ctx.h("p", { role: "alert" }, message));
  ctx.toast = (message) => notices.push(message);
  ctx.api = async (method, url, body) => {
    if (method !== "POST" || !url.endsWith("/endpoint-revoke")) return { ok: false, data: {} };
    revocations.push({ method, url, body });
    return revokeFails ? { ok: false, data: { error: "Revocation failed" } } : { ok: true, data: {} };
  };
  const revokeBox = ctx.h("div", {});
  await ctx.accountsTab(revokeBox, { id: "file-accounts", url: "/api/file-accounts", list: "accounts", noun: "file account", article: "a" });
  pending = labelled(revokeBox, "Revoke endpoint approval").click();
  assert.match(text(document.body.children.at(-1)), /Turning the account off does not revoke approval/);
  currentDialog("Revoke approval").cancel.click();
  await pending;
  assert.equal(revocations.length, 0);
  pending = labelled(revokeBox, "Revoke endpoint approval").click();
  currentDialog("Revoke approval").confirm.click();
  await pending;
  assert.match(text(revokeBox), /Revocation failed/);
  assert.equal(notices.length, 0);
  assert.equal(revocations[0].method, "POST");
  assert.equal(revocations[0].url, "/api/file-accounts/account/endpoint-revoke");
  assert.equal(revocations[0].body.confirm, true);
  revokeFails = false;
  pending = labelled(revokeBox, "Revoke endpoint approval").click();
  currentDialog("Revoke approval").confirm.click();
  await pending;
  assert.match(notices[0], /cleared, if one existed/);
  ctx.loadOr = loadEnabledAccounts;

  let access = "full", uploadAvailable = true, failedMove = true, failedDelete = true;
  const mutations = [];
  ctx.field = (_, control) => control;
  ctx.errMsg = (result) => result.data.error;
  ctx.errorNote = (message) => ctx.h("p", {}, message);
  ctx.failIn = (slot, message) => ctx.setSlot(slot, ctx.errorNote(message));
  ctx.toast = () => {};
  ctx.api = async (method, url, body) => {
    if (url === "/api/file-accounts") return { ok: true, data: { "file-accounts": [{ id: "one", name: "One", enabled: true, access, owner_upload_available: uploadAvailable }] } };
    if (method === "GET" && url.includes("/browse?")) {
      const q = new URLSearchParams(url.split("?")[1]);
      const folder = q.get("folder_id");
      const items = folder === "folder2" ? [] : folder === "folder1"
        ? [{ id: "folder2", name: "Nested", kind: "folder" }]
        : [{ id: "file1", name: "Note", kind: "file", mutation_available: true },
          { id: "file2", name: "Unverified", kind: "file", mutation_available: false },
          { id: "file3", name: "Missing status", kind: "file" },
          { id: "folder1", name: "Folder", kind: "folder" }];
      return { ok: true, data: { items } };
    }
    mutations.push({ method, url, body });
    if (url.includes("/move/") && failedMove) return { ok: false, data: { error: "Move unavailable" } };
    if (url.includes("/delete/") && failedDelete) return { ok: false, data: { error: "Delete unavailable" } };
    return { ok: true, data: {} };
  };
  const tick = () => new Promise((resolve) => setImmediate(resolve));
  for (const [level, moveShown, deleteShown] of [["read", false, false], ["read_write", true, false], ["full", true, true]]) {
    access = level;
    const view = ctx.h("div", {});
    await ctx.filesView(view);
    await tick();
    const labels = buttons(view).map((button) => text(button));
    assert.equal(labels.includes("Move or rename"), moveShown, level + " move access");
    assert.equal(labels.includes("Delete"), deleteShown, level + " delete access");
    const actions = buttons(view).map((button) => button.attributes["aria-label"]);
    for (const name of ["Unverified", "Missing status"]) {
      assert.ok(actions.includes("Download " + name), level + " still offers download");
      assert.ok(!actions.includes("Move or rename " + name), level + " hides unsafe move");
      assert.ok(!actions.includes("Delete " + name), level + " hides unsafe delete");
    }
    if (moveShown) assert.ok(text(view).includes("Move and delete unavailable: file version unknown"), "unavailable file actions are explained");
  }
  uploadAvailable = false;
  const noUploadView = ctx.h("div", {});
  await ctx.filesView(noUploadView);
  await tick();
  assert.equal(labelled(noUploadView, "Upload file").disabled, true, "unsupported binary uploads are disabled");
  assert.ok(text(noUploadView).includes("Binary uploads are unavailable"), "unsupported uploads are explained");
  uploadAvailable = true;
  const view = ctx.h("div", {});
  await ctx.filesView(view);
  await tick();
  const downloads = [];
  ctx.fetch = async (url) => { downloads.push(url); return { ok: true, blob: async () => ({}) }; };
  ctx.URL = { createObjectURL: () => "blob:test", revokeObjectURL: () => {} };
  ctx.setTimeout = (fn) => fn();
  const downloadUnverified = buttons(view).find((button) => button.attributes["aria-label"] === "Download Unverified");
  await downloadUnverified.click();
  assert.deepEqual(downloads, ["/api/owner-files/one/download/file2"], "unversioned files can still be downloaded");
  pending = labelled(view, "Move or rename").click();
  await tick();
  let dialog = document.body.children.at(-1);
  labelled(dialog, "Folder").click();
  await tick();
  labelled(dialog, "Nested").click();
  await tick();
  elements(dialog, "input")[0].value = "renamed.txt";
  await elements(dialog, "form")[0].events.submit({ preventDefault() {} });
  assert.ok(text(dialog).includes("Move unavailable"), "move error stays inline");
  assert.equal(elements(dialog, "input")[0].value, "renamed.txt");
  failedMove = false;
  await elements(dialog, "form")[0].events.submit({ preventDefault() {} });
  await pending;
  assert.equal(mutations.at(-1).url, "/api/owner-files/one/move/file1");
  assert.equal(mutations.at(-1).body.destination_folder_id, "folder2");
  assert.equal(mutations.at(-1).body.name, "renamed.txt");

  pending = labelled(view, "Delete").click();
  currentDialog("Delete file").cancel.click();
  await pending;
  assert.ok(!mutations.some((call) => call.url.includes("/delete/")));
  pending = labelled(view, "Delete").click();
  currentDialog("Delete file").confirm.click();
  await pending;
  assert.ok(text(view).includes("Delete unavailable"), "delete error stays inline");
  failedDelete = false;
  pending = labelled(view, "Delete").click();
  currentDialog("Delete file").confirm.click();
  await pending;
  assert.equal(mutations.at(-1).url, "/api/owner-files/one/delete/file1");
  assert.equal(mutations.at(-1).body.confirm, true);

  let declaredRisk = true;
  const approvals = [];
  ctx.select = () => ({ el: ctx.h("div", {}), value: "no" });
  ctx.api = async (method, url, body) => {
    if (method === "GET") return { ok: true, data: {
      review_id: "revision", host: "files.example", port: 22, root: "/",
      non_atomic_mutations: declaredRisk, supports_create_only_writes: declaredRisk,
      requires_create_only_write_confirmation: declaredRisk,
      create_only_writes_accepted: false, approved: true,
    } };
    approvals.push({ url, body });
    return { ok: true };
  };
  const riskAccount = ctx.h("div", {});
  await ctx.accountsTab(riskAccount, { id: "file-accounts", url: "/api/file-accounts", list: "accounts", noun: "file account", article: "a" });
  await tick();
  assert.ok(text(riskAccount).includes("overwrite or remove those newer changes"), "risk remains visible on an approved account");
  const approval = ctx.reviewFileEndpoint({ id: "account", name: "Account" }, ctx.h("div", {}));
  await tick();
  dialog = document.body.children.at(-1);
  assert.ok(text(dialog).includes("another device") || text(dialog).includes("Another device"), "risk is explained in review");
  const checks = elements(dialog, "input");
  assert.equal(checks.length, 3);
  const riskCheck = checks.find((check) => (check.attributes["aria-describedby"] || "").startsWith("file-risk"));
  const createOnlyCheck = checks.find((check) => (check.attributes["aria-describedby"] || "").startsWith("file-create-only"));
  assert.equal(riskCheck.checked, false, "risk acknowledgement starts unchecked");
  assert.equal(createOnlyCheck.checked, false, "exclusive-create opt-in starts unchecked");
  const riskDescription = riskCheck.attributes["aria-describedby"];
  assert.ok(elements(dialog, "p").some((p) => p.attributes.id === riskDescription), "risk acknowledgement describes the warning");
  const createDescription = createOnlyCheck.attributes["aria-describedby"];
  assert.ok(elements(dialog, "p").some((p) => p.attributes.id === createDescription), "exclusive-create opt-in describes the warning");
  assert.ok(text(dialog).includes("owner to upload files, where supported"), "create-only warning includes grant-dependent uploads");
  checks.find((check) => check !== riskCheck && check !== createOnlyCheck).checked = true;
  await elements(dialog, "form")[0].events.submit({ preventDefault() {} });
  assert.equal(approvals.length, 0, "missing risk acknowledgement cannot approve");
  assert.ok(text(dialog).includes("confirm each required item"));
  riskCheck.checked = true;
  await elements(dialog, "form")[0].events.submit({ preventDefault() {} });
  await approval;
  assert.equal(approvals.length, 1);
  assert.equal(approvals[0].body.accept_non_atomic_mutations, true);
  assert.equal(approvals[0].body.accept_create_only_writes, false, "mutation-risk consent does not enable creation");
  const createApproval = ctx.reviewFileEndpoint({ id: "account", name: "Account" }, ctx.h("div", {}));
  await tick();
  dialog = document.body.children.at(-1);
  const createChecks = elements(dialog, "input");
  for (const check of createChecks) check.checked = true;
  await elements(dialog, "form")[0].events.submit({ preventDefault() {} });
  await createApproval;
  assert.equal(approvals.length, 2);
  assert.equal(approvals[1].body.accept_create_only_writes, true, "separate exclusive-create opt-in is sent");
  declaredRisk = false;
  const noRiskAccount = ctx.h("div", {});
  await ctx.accountsTab(noRiskAccount, { id: "file-accounts", url: "/api/file-accounts", list: "accounts", noun: "file account", article: "a" });
  await tick();
  assert.ok(!text(noRiskAccount).includes("overwrite or remove those newer changes"), "risk notice depends on backend declaration");
  const normalApproval = ctx.reviewFileEndpoint({ id: "account", name: "Account" }, ctx.h("div", {}));
  await tick();
  dialog = document.body.children.at(-1);
  const normalChecks = elements(dialog, "input");
  assert.equal(normalChecks.length, 1, "no risk acknowledgement is shown when not required");
  normalChecks[0].checked = true;
  await elements(dialog, "form")[0].events.submit({ preventDefault() {} });
  await normalApproval;
  assert.equal(approvals[2].body.accept_non_atomic_mutations, false);

  let health = { state: "unchecked" }, toolNames = null, checkFails = true;
  const checkCalls = [];
  ctx.loadOr = async () => ({
    plugins: [{ id: "local", settings: [] }],
    access_levels: [{ name: "read", label: "Read" }],
    accounts: [{ id: "account", name: "Account", plugin_id: "local", enabled: true, access: "read", settings: {}, tools: toolNames, health }],
  });
  ctx.settingsFacts = (pairs) => ctx.h("p", {}, pairs.map((pair) => pair.join(": ")).join(" "));
  ctx.relTime = () => "just now";
  ctx.api = async (method, url) => {
    if (method === "GET") return { ok: false, data: {} };
    checkCalls.push(url);
    if (checkFails) {
      health = { state: "error", checked_at: "2026-01-01T00:00:00Z" };
      return { ok: false, data: { error: "Check failed safely" } };
    }
    health = { state: "ok", checked_at: "2026-01-01T00:00:00Z" };
    toolNames = ["list_files"];
    return { ok: true, data: { checked: true } };
  };
  const statusBox = ctx.h("div", {});
  await ctx.accountsTab(statusBox, { id: "file-accounts", url: "/api/file-accounts", list: "accounts", noun: "file account", article: "a" });
  assert.match(text(statusBox), /Tools: Unavailable/);
  assert.match(text(statusBox), /Not checked for the current settings/);
  assert.match(text(statusBox), /Not checked/);
  await labelled(statusBox, "Check now").click();
  assert.deepEqual(checkCalls, ["/api/file-accounts/account/test"]);
  assert.match(text(statusBox), /Check failed safely/);
  assert.match(text(statusBox), /Last check failed/);
  checkFails = false;
  await labelled(statusBox, "Check now").click();
  assert.match(text(statusBox), /Last check passed/);
  assert.match(text(statusBox), /Settings or access may have changed since/);
  assert.match(text(statusBox), /Tools: list_files/);
  assert.ok(!text(statusBox).includes("Check failed safely"));
  health = { state: "ok", checked_at: "2026-01-01T00:00:00Z" };
  const unavailableBox = ctx.h("div", {});
  await ctx.accountsTab(unavailableBox, { id: "file-accounts", url: "/api/file-accounts", list: "accounts", noun: "file account", article: "a", checkUnavailable: true });
  assert.match(text(unavailableBox), /Not checked/);
  assert.match(text(unavailableBox), /Connection checks are unavailable/);
  assert.ok(!text(unavailableBox).includes("Last check passed"));
  assert.ok(!buttons(unavailableBox).some((button) => text(button) === "Check now"));
  console.log("dialogs.test.js: passed");
})().catch((err) => { console.error(err); process.exitCode = 1; });
