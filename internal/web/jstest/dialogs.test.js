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
document.activeElement = document.body; // pagerBar hands focus to a pager button
const ctx = vm.createContext({ document, Node: Element, URLSearchParams });
for (const name of ["ui.js", "ui-components.js", "ui-dialogs.js", "files.js", "settings-common.js", "settings-accounts.js"]) {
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
  for (const label of ["Delete file data", "Remove"]) {
    const { result, cancel, confirm } = rendered(label, true);
    assert.ok(Object.hasOwn(cancel.attributes, "autofocus"));
    assert.ok(!Object.hasOwn(confirm.attributes, "autofocus"));
    cancel.click();
    assert.equal(await result, false);
  }
  const accepted = rendered("Remove", true);
  accepted.confirm.click();
  assert.equal(await accepted.result, true);

  const dismissed = rendered("Delete file data", true);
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
  let pending;
  // The accounts payload answers both the opening loadOr and the api() GET that
  // refresh() now makes directly, so a reload keeps rendering the same list.
  const accountsPayload = {
    plugins: [{ id: "local", settings: [] }],
    access_levels: [{ name: "read", label: "Read" }],
    accounts: [{ id: "account", name: "Account", plugin_id: "local", enabled: true, access: "read", settings: {}, tools: [] }],
  };
  ctx.slotEl = () => ctx.h("div", {});
  ctx.setSlot = (slot, ...children) => slot.replaceChildren(...children.filter(Boolean));
  ctx.api = async (method, url) => {
    calls.push(method + " " + url);
    return { ok: true, data: method === "GET" && url === "/api/file-accounts" ? accountsPayload : {} };
  };
  ctx.loadOr = async () => accountsPayload;
  ctx.noticeEls = () => null;
  ctx.adapterNotices = async () => [];
  ctx.switchEl = () => ({ el: ctx.h("div", {}) });
  ctx.select = () => ({ el: ctx.h("div", {}) });
  ctx.field = () => ctx.h("div", {});
  ctx.settingsFacts = () => null;
  ctx.dataPanel = () => null;
  // menuButton stub: the real one needs the popup module and a live DOM, which
  // this stub document does not have (popup.test.js and the jsdom tests cover
  // it). It renders the trigger and one button per item, so the tests below
  // press the same actions a row menu offers. The accounts list keeps its
  // Remove action in the row menu since the list became a table.
  ctx.menuButton = (iconName, label, items) => ctx.h("span", { class: "menu-wrap" },
    ctx.h("button", { type: "button", "aria-haspopup": "menu", "aria-label": label }),
    items.map((item) => ctx.h("button", { type: "button", role: "menuitem", class: item.danger ? "danger" : "", onclick: item.onclick }, item.label)));
  const box = ctx.h("div", {});
  await ctx.accountsTab(box, { id: "file-accounts", url: "/api/file-accounts", list: "accounts", noun: "file account", article: "a" });
  // The list is a table now; Remove lives in the row's menu, last and confirmed.
  const removeItem = buttons(box).find((button) => button.attributes.role === "menuitem" && text(button) === "Remove file account");
  assert.ok(removeItem, "missing Remove menu item in the account row");
  pending = removeItem.click();
  currentDialog("Remove").cancel.click();
  await pending;
  assert.ok(!calls.some((call) => call.startsWith("DELETE ")));
  pending = removeItem.click();
  currentDialog("Remove").confirm.click();
  await pending;
  assert.ok(calls.includes("DELETE /api/file-accounts/account"));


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
  // rowMenu returns the action items of the menu of the row holding `name`;
  // the stubbed menuButton renders each item as a button with role="menuitem".
  const rowMenu = (root, name) => {
    const row = elements(root, "tr").find((tr) => text(tr).includes(name));
    assert.ok(row, "missing row: " + name);
    return buttons(row).filter((button) => button.attributes.role === "menuitem");
  };
  const rowItem = (root, name, label) => {
    const found = rowMenu(root, name).find((button) => text(button) === label);
    assert.ok(found, "missing menu item " + label + " for " + name);
    return found;
  };
  for (const [level, moveShown, deleteShown] of [["read", false, false], ["read_write", true, false], ["full", true, true]]) {
    access = level;
    const view = ctx.h("div", {});
    await ctx.filesView(view);
    await tick();
    // One menu per file row: Download always, Move or rename and Delete only
    // when the account allows them, Delete last.
    const expected = ["Download"].concat(moveShown ? ["Move or rename…"] : [], deleteShown ? ["Delete"] : []);
    assert.deepEqual(rowMenu(view, "Note").map((button) => text(button)), expected, level + " row menu");
    for (const name of ["Unverified", "Missing status"]) {
      assert.deepEqual(rowMenu(view, name).map((button) => text(button)), ["Download"], level + " hides unsafe actions for " + name);
    }
    const triggers = buttons(view).filter((button) => button.attributes["aria-haspopup"] === "menu").map((button) => button.attributes["aria-label"]);
    assert.ok(triggers.includes("Actions for Note"), level + " names the row menu for screen readers");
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
  const crumbBar = elements(view, "nav").find((nav) => nav.attributes["aria-label"] === "Folder breadcrumb");
  assert.ok(crumbBar && crumbBar.className === "crumbs", "the folder path is its own encapsulated bar");
  const downloads = [];
  ctx.fetch = async (url) => { downloads.push(url); return { ok: true, blob: async () => ({}) }; };
  ctx.URL = { createObjectURL: () => "blob:test", revokeObjectURL: () => {} };
  ctx.setTimeout = (fn) => fn();
  const downloadUnverified = rowItem(view, "Unverified", "Download");
  await downloadUnverified.click();
  assert.deepEqual(downloads, ["/api/owner-files/one/download/file2"], "unversioned files can still be downloaded");
  pending = rowItem(view, "Note", "Move or rename…").click();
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

  pending = rowItem(view, "Note", "Delete").click();
  currentDialog("Delete file").cancel.click();
  await pending;
  assert.ok(!mutations.some((call) => call.url.includes("/delete/")));
  pending = rowItem(view, "Note", "Delete").click();
  currentDialog("Delete file").confirm.click();
  await pending;
  assert.ok(text(view).includes("Delete unavailable"), "delete error stays inline");
  failedDelete = false;
  pending = rowItem(view, "Note", "Delete").click();
  currentDialog("Delete file").confirm.click();
  await pending;
  assert.equal(mutations.at(-1).url, "/api/owner-files/one/delete/file1");
  assert.equal(mutations.at(-1).body.confirm, true);

  console.log("dialogs.test.js: passed");
})().catch((err) => { console.error(err); process.exitCode = 1; });
