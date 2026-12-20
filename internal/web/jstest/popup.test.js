// Node test for the floating popups (ui-listbox.js and menuButton in
// ui-components.js): placement maths, opening upward near the bottom of the
// screen, following scroll, keyboard use and focus return. It needs the jsdom
// package; without it the test prints "skipped" and passes (point FALCO_JSDOM at
// a folder that has jsdom in its node_modules to run it).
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
const dom = new JSDOM('<!doctype html><body><div id="box"></div></body>', { runScripts: "outside-only", pretendToBeVisual: true });
const w = dom.window;
const ctx = dom.getInternalVMContext();
for (const f of ["ui.js", "ui-components.js", "ui-listbox.js"]) {
  new vm.Script(fs.readFileSync(path.join(dir, f), "utf8"), { filename: f }).runInContext(ctx);
}
let n = 0;
function check(ok, what) { n++; if (!ok) { console.error("FAIL: " + what); process.exit(1); } }

// jsdom has no layout: give the screen a size and every popup a content height.
Object.defineProperty(w.document.documentElement, "clientHeight", { value: 720 });
Object.defineProperty(w.document.documentElement, "clientWidth", { value: 400 });
Object.defineProperty(w.HTMLElement.prototype, "scrollHeight", { get() { return 200; } });
Object.defineProperty(w.HTMLElement.prototype, "offsetWidth", { get() { return 180; } });
const rectAt = (top) => () => ({ left: 50, right: 250, top, bottom: top + 36, width: 200, height: 36 });
const key = (el, k) => el.dispatchEvent(new w.KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));

// Placement: below when it fits, above when the trigger is near the bottom.
const r = (top) => rectAt(top)();
let p = w.placePopup(r(100), { h: 200, w: 0 }, 400, 720, false);
check(!p.up && p.top === 140 && p.width === 200 && p.left === 50, "opens below with room: " + JSON.stringify(p));
p = w.placePopup(r(650), { h: 200, w: 0 }, 400, 720, false);
check(p.up && p.bottom === 720 - 650 + 4 && p.maxHeight === 280, "opens above near the bottom: " + JSON.stringify(p));
p = w.placePopup(r(20), { h: 200, w: 0 }, 400, 300, false);
check(!p.up, "stays below when above is smaller");
p = w.placePopup({ left: 300, right: 500, top: 100, bottom: 136, width: 200, height: 36 }, { h: 100, w: 0 }, 400, 720, false);
check(p.left + p.width <= 400 - 8, "kept inside the right edge");
p = w.placePopup(r(100), { h: 100, w: 150 }, 400, 720, true);
check(p.left === 100 && p.width === 150, "end alignment uses the popup's own width: " + JSON.stringify(p));

// A select near the bottom opens upward, follows scroll, and closes with Escape.
let picked = null, popped = 0;
w.HTMLElement.prototype.showPopover = function () { popped++; this.setAttribute("data-open", ""); };
w.HTMLElement.prototype.hidePopover = function () { this.removeAttribute("data-open"); };
w.Element.prototype.matches = (function (orig) { return function (q) { return q === ":popover-open" ? this.hasAttribute("data-open") : orig.call(this, q); }; })(w.Element.prototype.matches);
const sel = w.select([{ value: "", label: "None" }, { value: "a", label: "Alpha" }, { value: "b", label: "Beta" }], "", (v) => { picked = v; }, "Pick");
w.document.getElementById("box").append(sel.el);
let top = 650;
sel.btn.getBoundingClientRect = () => rectAt(top)();
const ul = sel.el.querySelector("ul");
check(ul.hasAttribute("popover") && ul.hidden, "list is a popover and starts closed");
sel.btn.focus();
key(sel.btn, "ArrowDown");
check(!ul.hidden && popped === 1, "ArrowDown opens the list in the top layer");
check(ul.style.top === "auto" && ul.style.bottom === "74px", "opens upward near the bottom: " + ul.style.bottom);
top = 600;
w.document.dispatchEvent(new w.Event("scroll"));
check(ul.style.bottom === "124px", "follows the trigger on scroll: " + ul.style.bottom);
top = 800; // scrolled out of view
w.document.dispatchEvent(new w.Event("scroll"));
check(ul.hidden, "closes when the trigger scrolls out of view");
top = 100;
key(sel.btn, "ArrowDown");
check(!ul.hidden && ul.style.top === "140px" && ul.style.bottom === "auto", "opens below when there is room");
key(sel.btn, "ArrowDown");
key(sel.btn, "Enter");
check(ul.hidden && picked === "a" && w.document.activeElement === sel.btn, "Enter picks and returns focus to the trigger");
key(sel.btn, "ArrowDown");
key(sel.btn, "Escape");
check(ul.hidden && !ul.hasAttribute("data-open"), "Escape closes the list");

// The action menu: opens on click, moves with arrows, Escape returns focus.
let ran = "";
const mb = w.menuButton("more", "Options", [
  { label: "One", onclick: () => { ran = "one"; } },
  { label: "Two", onclick: () => { ran = "two"; }, danger: true },
]);
w.document.getElementById("box").append(mb);
const trigger = mb.querySelector("button");
const menu = mb.querySelector('[role="menu"]');
menu.removeAttribute("popover"); // this jsdom treats a closed popover as unfocusable; the stub tracks open state itself
trigger.getBoundingClientRect = () => rectAt(10)();
check(menu.hidden && trigger.getAttribute("aria-expanded") === "false", "menu starts closed");
trigger.click();
const items = [...menu.querySelectorAll('[role="menuitem"]')];
check(!menu.hidden && trigger.getAttribute("aria-expanded") === "true" && w.document.activeElement === items[0], "click opens and focuses the first item");
check(menu.style.left === "70px", "menu is right-aligned to its button: " + menu.style.left);
key(items[0], "ArrowDown");
check(w.document.activeElement === items[1], "ArrowDown moves to the next item");
key(items[1], "ArrowDown");
check(w.document.activeElement === items[0], "arrows wrap around");
key(items[0], "Escape");
check(menu.hidden && w.document.activeElement === trigger && trigger.getAttribute("aria-expanded") === "false", "Escape closes and returns focus");
key(trigger, "ArrowUp");
const again = [...menu.querySelectorAll('[role="menuitem"]')];
check(w.document.activeElement === again[1], "ArrowUp on the button opens at the last item");
again[1].click();
check(ran === "two" && menu.hidden, "choosing an item closes the menu and runs it");
trigger.click();
w.document.body.dispatchEvent(new w.Event("pointerdown", { bubbles: true }));
check(menu.hidden, "a click elsewhere closes the menu");

// field() connects <label for> and aria-describedby to the focusable control
// inside custom select() and combo() wrappers rather than the outer <div>.
const fSel = w.select([{ value: "x", label: "Ex" }], "x", null, "Test");
const fSelWrap = w.field("My select", fSel.el, "Pick one");
w.document.getElementById("box").append(fSelWrap);
const fSelLbl = fSelWrap.querySelector("label");
check(fSelLbl.getAttribute("for") === fSel.btn.id && fSel.btn.id !== "", "field label points to select button");
check(fSel.btn.getAttribute("aria-describedby") === fSelWrap.querySelector(".hint").id, "field hint points to select button");

const fCombo = w.combo("", { placeholder: "Type" });
const fComboWrap = w.field("My combo", fCombo.el, "Choose or type");
w.document.getElementById("box").append(fComboWrap);
const fComboLbl = fComboWrap.querySelector("label");
check(fComboLbl.getAttribute("for") === fCombo.input.id && fCombo.input.id !== "", "field label points to combo input");
check(fCombo.input.getAttribute("aria-describedby") === fComboWrap.querySelector(".hint").id, "field hint points to combo input");

// Pressing Enter on a combo suggestion dispatches an input event.
fCombo.setOptions([{ value: "model-alpha", label: "Model Alpha" }]);
fCombo.input.getBoundingClientRect = () => rectAt(100)();
let comboInputs = 0;
fCombo.input.addEventListener("input", () => { comboInputs++; });
fCombo.input.focus();
key(fCombo.input, "Enter");
check(fCombo.value === "model-alpha" && comboInputs === 1, "combo Enter selects option and fires input event");

console.log("popup.test.js: " + n + " checks passed");
