// Node test for the help tooltip (helpTip in ui-components.js): the button and
// its top-layer tooltip, opening on click, focus and hover, closing on Escape,
// blur, an outside click and pointer leave, and the help option of field,
// settingRow, card and sectionHead. It needs the jsdom package; without it the
// test prints "skipped" and passes (see voice-tab.test.js for FALCO_JSDOM).
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

let JSDOM;
try {
  const base = process.env.FALCO_JSDOM ? require("module").createRequire(path.join(process.env.FALCO_JSDOM, "x.js")) : require;
  ({ JSDOM } = base("jsdom"));
} catch (e) { console.log("skipped: jsdom is not installed"); process.exit(0); }

const dir = path.join(__dirname, "..", "static");
const dom = new JSDOM('<!doctype html><body><div id="toasts-polite"></div><div id="toasts-urgent"></div><div id="box"></div></body>', { runScripts: "outside-only", pretendToBeVisual: true });
const w = dom.window;
const ctx = dom.getInternalVMContext();
for (const f of ["ui.js", "ui-components.js", "ui-listbox.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }
const box = w.document.getElementById("box");
const sleep = (ms) => new Promise((ok) => setTimeout(ok, ms));

(async () => {
  // The button and its tooltip: labelled, linked, closed at first.
  const tip = w.helpTip("For example, Europe/London", "About Timezone");
  box.append(tip);
  const btn = tip.querySelector(".help-tip-btn");
  const pop = tip.querySelector(".help-tip");
  check(btn && pop, "helpTip renders a button and a tooltip");
  check(btn.getAttribute("aria-label") === "About Timezone", "the button carries the label");
  check(btn.getAttribute("aria-expanded") === "false" && pop.hidden, "starts closed");
  check(pop.getAttribute("role") === "tooltip" && pop.hasAttribute("popover"), "the tooltip is a manual popover with the tooltip role");
  check(btn.getAttribute("aria-controls") === pop.id, "the button names its tooltip");
  check(pop.textContent === "For example, Europe/London", "the tooltip holds the explanation");

  // Click opens and closes.
  btn.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  check(!pop.hidden && btn.getAttribute("aria-expanded") === "true", "click opens the tooltip");
  btn.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  check(pop.hidden && btn.getAttribute("aria-expanded") === "false", "a second click closes it");

  // Focus opens, blur closes.
  btn.focus();
  check(!pop.hidden, "focus opens the tooltip");
  btn.blur();
  check(pop.hidden, "blur closes it");

  // Escape closes and keeps focus on the button.
  btn.focus();
  btn.dispatchEvent(new w.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  check(pop.hidden && w.document.activeElement === btn, "Escape closes and focus stays on the button");

  // An outside pointerdown closes it.
  btn.dispatchEvent(new w.MouseEvent("click", { bubbles: true }));
  check(!pop.hidden, "open again for the outside click");
  w.document.dispatchEvent(new w.MouseEvent("pointerdown", { bubbles: true }));
  check(pop.hidden, "a pointerdown outside closes the tooltip");

  // Hover opens after a short delay and leaving both closes after a delay.
  btn.dispatchEvent(new w.MouseEvent("mouseenter", { bubbles: true }));
  check(pop.hidden, "hover does not open instantly");
  await sleep(200);
  check(!pop.hidden, "hover opens after the delay");
  // Moving the pointer from the button onto the tooltip fires the button's
  // leave first and the tooltip's enter second, which cancels the close.
  btn.dispatchEvent(new w.MouseEvent("mouseleave", { bubbles: true }));
  pop.dispatchEvent(new w.MouseEvent("mouseenter", { bubbles: true }));
  await sleep(160);
  check(!pop.hidden, "the tooltip stays open while the pointer is over it");
  pop.dispatchEvent(new w.MouseEvent("mouseleave", { bubbles: true }));
  await sleep(160);
  check(pop.hidden, "leaving both closes it after the delay");

  // field() takes a plain hint string (backwards compatible) or {hint, help}.
  const plain = w.field("Name", w.input("text", ""), "A short hint.");
  check(plain.querySelector(".field-head label") && !plain.querySelector(".help-tip-btn"), "a plain hint keeps the old shape, with no help button");
  check(plain.querySelector(".hint") && plain.querySelector(".hint").textContent === "A short hint.", "the plain hint still shows");
  const withHelp = w.field("Timezone", w.input("text", ""), { hint: "A name such as Europe/London.", help: "Sent with every request so today means the right thing." });
  check(withHelp.querySelector(".field-head .help-tip-btn"), "field with help puts the button beside the label");
  check(withHelp.querySelector(".hint").textContent === "A name such as Europe/London.", "field with help keeps its inline hint");
  const helpOnly = w.field("Location", w.input("text", ""), { help: "Optional. Pick a place from the list." });
  check(helpOnly.querySelector(".help-tip-btn") && !helpOnly.querySelector(".hint"), "help alone adds no hint line");

  // settingRow, card and sectionHead take a help explanation beside the title.
  const row = w.settingRow("Stream replies", "Show the reply as it is written.", w.switchEl("Stream replies", true, null, ["Off", "On"]).el, "Streams tokens as the model writes them.");
  check(row.querySelector(".setting-label") && row.querySelector(".help-tip-btn"), "settingRow with help shows the button beside the label");
  const noHelp = w.settingRow("Stream replies", null, w.switchEl("Stream replies", true, null, ["Off", "On"]).el);
  check(!noHelp.querySelector(".help-tip-btn"), "settingRow without help shows no button");
  const c = w.card({ title: "Identity", help: "How the agent is named.", body: "x" });
  check(c.querySelector(".card-head .title-row .help-tip-btn"), "card with help shows the button beside the title");
  const s = w.sectionHead("Your presets", null, null, "Presets you added yourself.");
  check(s.querySelector(".section-head .title-row .help-tip-btn"), "sectionHead with help shows the button beside the title");
  const sPlain = w.sectionHead("Your presets", "A hint.", null);
  check(!sPlain.querySelector(".help-tip-btn") && sPlain.querySelector(".hint"), "sectionHead without help keeps its hint and adds no button");

  console.log("help-tip.test.js: " + n + " checks passed");
  process.exit(0);
})().catch((e) => { console.error("FAIL: " + (e && e.stack || e)); process.exit(1); });
