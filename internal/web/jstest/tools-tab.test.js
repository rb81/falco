// Node test for Settings > Tools: the server list as a table (address as host,
// one menu per row, Remove last and confirmed), the discovery check that runs
// when the tab opens with its failures shown once, and the server's own page
// (#/settings/tools/<id>): full address fact, tools with their approval
// switches, badges kept off the tool name, Check now, a 409 shown once, and
// Remove returning to the list. It needs the jsdom package; without it the
// test prints "skipped" and passes.
"use strict";
const fs = require("fs"), path = require("path"), vm = require("vm");
let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (_) { console.log("skipped: jsdom is not installed"); process.exit(0); }
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><div id="box"></div></body>', { runScripts: "outside-only", url: "https://falco.test/" });
const w = dom.window, ctx = dom.getInternalVMContext(), dir = path.join(__dirname, "..", "static");
for (const f of ["ui.js", "ui-components.js", "ui-records.js", "ui-listbox.js", "ui-format.js", "ui-dialogs.js", "settings-common.js", "settings-models.js", "settings-tools.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
w.HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
w.HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
const must = (c, msg) => { if (!c) { console.error("FAIL: " + msg); process.exit(1); } };
const wait = () => new Promise((r) => setTimeout(r, 30));
const sent = [];
const servers = [
  { id: "core", name: "Core tools", builtin: true, enabled: true, settings: { server_url: "https://tools.example.com/mcp" },
    tools: [{ name: "search", description: "Searches the web", approved: true, version: 3 },
            { name: "pay", description: "Costs money", approved: false, version: 1, billable: true, recommended: true }],
    health: { state: "ok" }, configured_secrets: [] },
  { id: "extra", name: "Extra tools", builtin: false, enabled: true, settings: { server_url: "https://extra.example.com/mcp" },
    tools: [], health: { state: "error", detail: "dial timeout" }, configured_secrets: ["api_key"] },
];
let discoverReplies = {}; // server id -> queued replies for POST .../discover
let toolPutReplies = []; // queued replies for PUT .../tools/<name>
w.api = async (m, p, b) => {
  sent.push(m + " " + p + (b ? " " + JSON.stringify(b) : ""));
  if (m === "GET" && p === "/api/mcp") return { ok: true, data: { servers } };
  const dis = p.match(/^\/api\/mcp\/servers\/([^/]+)\/discover$/);
  if (m === "POST" && dis) return (discoverReplies[dis[1]] || []).shift() || { ok: true, status: 200, data: {} };
  if (m === "PUT" && p.includes("/tools/")) return toolPutReplies.shift() || { ok: true, status: 200, data: {} };
  return { ok: true, status: 200, data: {} };
};
const click = (el) => el.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
const page = { id: "tools", title: "Tools" };
const count = (hay, needle) => hay.split(needle).length - 1;
(async () => {
  const box = w.document.getElementById("box");

  // --- the list: a table, discovery on open, failures shown once ---
  discoverReplies = { core: [{ ok: true, status: 200, data: {} }], extra: [{ ok: false, status: 500, data: { error: "discovery broke" } }] };
  await w.toolsTab(box, page);
  must(box.querySelector("table"), "the server list is not a table: " + box.textContent);
  must(box.textContent.includes("Core tools") && box.textContent.includes("Extra tools"), "servers missing from the table: " + box.textContent);
  // The Address cell shows the host; the full address waits on the server's page.
  must(box.textContent.includes("tools.example.com") && !box.textContent.includes("https://tools.example.com"), "the table shows more than the host: " + box.textContent);
  must(sent.includes("POST /api/mcp/servers/core/discover") && sent.includes("POST /api/mcp/servers/extra/discover"),
    "discovery did not run for the enabled servers on open: " + sent.join("; "));
  must(count(box.textContent, "discovery broke") === 1, "a failed check is not shown exactly once: " + box.textContent);

  // One menu per row: Open details, then Remove last and marked danger — and
  // no Remove at all for a built-in server.
  const menuOf = (name) => {
    const trigger = [...box.querySelectorAll("button")].find((b) => b.getAttribute("aria-label") === "Actions for " + name);
    must(trigger, "row menu missing for " + name);
    click(trigger);
    return [...trigger.closest(".menu-wrap").querySelectorAll("[role=menuitem]")];
  };
  const coreItems = menuOf("Core tools").map((b) => b.textContent);
  must(coreItems.length === 1 && coreItems[0] === "Open details", "a built-in server offers more than Open details: " + coreItems.join(", "));
  const extraMenu = menuOf("Extra tools");
  const extraItems = extraMenu.map((b) => b.textContent);
  must(extraItems.join(", ") === "Open details, Remove server", "row menu items out of order: " + extraItems.join(", "));
  must(extraMenu[1].className.includes("danger"), "Remove is not marked danger in the row menu");

  // Remove in the row menu is confirmed; the kept check error clears on the redraw.
  click(extraMenu[1]);
  await wait();
  const dlg = w.document.querySelector("dialog");
  must(dlg && /Remove Extra tools\?/.test(dlg.textContent), "row Remove was not confirmed: " + (dlg && dlg.textContent));
  click([...dlg.querySelectorAll("button")].find((b) => b.textContent === "Remove"));
  await wait();
  must(sent.includes("DELETE /api/mcp/servers/extra"), "row Remove did not delete: " + sent.join("; "));
  must(!box.textContent.includes("discovery broke"), "the kept check error was shown more than once: " + box.textContent);

  // Clicking a row opens the server's own page.
  const row = [...box.querySelectorAll("tr")].find((tr) => tr.textContent.includes("Core tools"));
  click(row);
  await wait();
  must(w.location.hash === "#/settings/tools/core", "row click did not open the server page: " + w.location.hash);

  // --- the server's own page ---
  await w.toolServerPage(box, "core", page);
  const text = box.textContent;
  must(text.includes("Core tools") && text.includes("Enabled"), "server page lacks its card: " + text);
  // The address edits inline: the input holds the full address.
  const addrInput = box.querySelector('input[type="url"]');
  must(addrInput && addrInput.value === "https://tools.example.com/mcp", "the address does not edit inline: " + (addrInput && addrInput.value));
  must(text.includes("API key") && text.includes("No key is saved yet"), "API key field missing: " + text);
  const back = box.querySelector("a.back");
  must(back && back.getAttribute("href") === "#/settings/tools", "back link missing or wrong: " + (back && back.getAttribute("href")));
  must(text.includes("search") && text.includes("pay") && text.includes("May cost money") && text.includes("Recommended"),
    "tools or their badges missing: " + text);
  // The tools card carries its count badge in the head.
  must(/1 of 2/.test(box.textContent), "the tools card lacks its count badge: " + box.textContent);
  // The badges sit in their own row beside the name, in the tool-text column
  // next to the fixed switch column.
  const labelRow = [...box.querySelectorAll(".tool-text .row")].find((r) => r.textContent.includes("pay"));
  must(labelRow && labelRow.querySelector(".badge"), "badges are not in their own row span: " + text);
  must(labelRow.childNodes[0].nodeType === 3 && labelRow.childNodes[0].textContent === "pay",
    "the tool name is not a separate node from its badges");

  // An approval switch saves approved and version; a billable tool confirms first.
  const swOf = (name) => [...box.querySelectorAll("[role=switch]")].find((e) => e.getAttribute("aria-label") === "Approve " + name);
  click(swOf("search"));
  await wait();
  must(sent.some((s) => s.startsWith("PUT /api/mcp/servers/core/tools/search ") && s.includes('"approved":false') && s.includes('"version":3')),
    "approval not saved: " + sent.join("; "));
  click(swOf("pay"));
  await wait();
  const dlg2 = w.document.querySelector("dialog");
  must(dlg2 && /may cost money/.test(dlg2.textContent), "a billable tool was approved without a confirmation");
  click([...dlg2.querySelectorAll("button")].find((b) => b.textContent === "Allow"));
  await wait();
  must(sent.some((s) => s.startsWith("PUT /api/mcp/servers/core/tools/pay ") && s.includes('"approved":true') && s.includes('"version":1')),
    "billable approval not saved: " + sent.join("; "));

  // A 409 (another screen changed the approval first) is shown once, then clears.
  toolPutReplies = [{ ok: false, status: 409, data: { error: "changed elsewhere" } }];
  click(swOf("search"));
  await wait();
  must(count(box.textContent, "changed elsewhere") === 1, "the 409 is not shown exactly once: " + box.textContent);
  const discoverBefore = sent.filter((s) => s.includes("discover")).length;
  click([...box.querySelectorAll("button")].find((b) => b.textContent === "Check now"));
  await wait();
  must(sent.filter((s) => s.includes("discover")).length > discoverBefore, "Check now did not run discovery: " + sent.join("; "));
  must(!box.textContent.includes("changed elsewhere"), "the 409 outlived its one redraw: " + box.textContent);

  // Remove on the page is confirmed and returns to the list.
  await w.toolServerPage(box, "extra", page);
  const footButtons = [...box.querySelector(".card-foot").querySelectorAll("button")];
  must(footButtons[0] && footButtons[0].textContent === "Remove", "Remove is not the far-left foot action: " + footButtons.map((b) => b.textContent).join(", "));
  click(footButtons[0]);
  await wait();
  const dlg3 = w.document.querySelector("dialog");
  must(dlg3 && /Remove Extra tools\?/.test(dlg3.textContent), "page Remove was not confirmed");
  click([...dlg3.querySelectorAll("button")].find((b) => b.textContent === "Remove"));
  await wait();
  must(sent.filter((s) => s === "DELETE /api/mcp/servers/extra").length === 2, "page Remove did not delete: " + sent.join("; "));
  must(w.location.hash === "#/settings/tools", "removing did not return to the list: " + w.location.hash);

  // An address that no longer exists says so instead of blanking the page.
  await w.toolServerPage(box, "nope", page);
  must(box.textContent.includes("This tool server does not exist"), "missing server not reported: " + box.textContent);

  console.log("tools-tab.test.js: passed");
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
