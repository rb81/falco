// Falco web UI: layout and form building blocks (page and card heads, setting
// rows, tables, fields, switches, badges, sub-tabs, buttons).
"use strict";

// docs/design-language.md. Screens use them instead of hand-made markup so
// that spacing and placement are identical everywhere.

// pageHead is the top of a page: title and one-line lede on the left, the
// page's one main action (a button node, optional) on the right.
function pageHead(title, lede, action) {
  return h("header", { class: "page-head" },
    h("div", {}, h("h1", {}, title), lede ? h("p", { class: "lede" }, lede) : null),
    action || null);
}

// sectionHead titles a group inside a page: title and hint left, an action
// right. help, when given, puts a helpTip beside the title.
function sectionHead(title, hint, action, help) {
  return h("div", { class: "section-head" },
    h("div", {}, h("div", { class: "title-row" }, h("h2", {}, title), help ? helpTip(help, "About " + title) : null), hint ? h("p", { class: "hint" }, hint) : null),
    action || null);
}

// helpTip is a small "?" button beside a label that shows an explanation in a
// floating tooltip. The tooltip is a manual popover placed by the shared
// popup (ui-listbox.js), so no card or scroll container can clip it. It opens
// on hover (after a short delay), keyboard focus or click/tap, stays open
// while the pointer is over the button or the tooltip, and closes on Escape,
// blur, a click outside or when the pointer leaves both (WCAG 2.2 AA 1.4.13).
function helpTip(text, label) {
  const tip = h("div", { class: "help-tip", role: "tooltip", id: nextId("tip"), popover: "manual", hidden: true }, text);
  const btn = h("button", { type: "button", class: "help-tip-btn", "aria-label": label || "Help", "aria-expanded": "false", "aria-controls": tip.id }, icon("help"));
  const pop = popup(tip, { fit: true });
  let open = false, showTimer = 0, hideTimer = 0;
  const outside = (e) => { if (!tip.contains(e.target) && !btn.contains(e.target)) hide(false); };
  function show() {
    clearTimeout(showTimer); clearTimeout(hideTimer);
    if (open) return;
    open = true;
    pop.show(btn);
    btn.setAttribute("aria-expanded", "true");
    document.addEventListener("pointerdown", outside, true);
  }
  function hide(refocus) {
    clearTimeout(showTimer); clearTimeout(hideTimer);
    if (!open) return;
    open = false;
    pop.hide();
    btn.setAttribute("aria-expanded", "false");
    document.removeEventListener("pointerdown", outside, true);
    if (refocus) btn.focus();
  }
  const later = (fn, ms) => { clearTimeout(hideTimer); hideTimer = setTimeout(fn, ms); };
  btn.addEventListener("mouseenter", () => { clearTimeout(showTimer); showTimer = setTimeout(show, 150); });
  btn.addEventListener("mouseleave", () => { clearTimeout(showTimer); later(() => hide(false), 120); });
  tip.addEventListener("mouseenter", () => clearTimeout(hideTimer));
  tip.addEventListener("mouseleave", () => later(() => hide(false), 120));
  btn.addEventListener("focus", show);
  btn.addEventListener("blur", () => hide(false));
  btn.addEventListener("click", () => (open ? hide(false) : show()));
  btn.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && open) { e.preventDefault(); e.stopPropagation(); hide(true); }
  });
  return h("span", { class: "help-tip-wrap" }, btn, tip);
}

// card is the only card. spec: title, hint, help (a helpTip beside the title),
// status (a pill, shown top right), actions (nodes shown top right), body
// (node or array), foot (node or array of buttons, right-aligned, primary
// last), flush (true when the body is a table that should run edge to edge),
// cls (extra class). The container's gap spaces the body, so children never
// carry margins.
function card(spec) {
  const right = [spec.status, spec.actions].flat().filter(Boolean);
  const body = [spec.body].flat(Infinity).filter(Boolean);
  const foot = [spec.foot].flat(Infinity).filter(Boolean);
  return h("section", { class: "card" + (spec.flush ? " flush" : "") + (spec.cls ? " " + spec.cls : "") },
    h("header", { class: "card-head" },
      h("div", {}, h("div", { class: "title-row" }, h("h3", {}, spec.title), spec.help ? helpTip(spec.help, "About " + spec.title) : null), spec.hint ? h("p", { class: "hint" }, spec.hint) : null),
      right.length ? h("div", { class: "card-actions" }, right) : null),
    body.length ? h("div", { class: "card-body" }, body) : null,
    foot.length ? h("div", { class: "card-foot" }, foot) : null);
}

// settingRow is one on/off or choice setting: label and hint on the left, its
// control (usually a switch) on the right. Use it inside a card body. help,
// when given, puts a helpTip beside the label.
function settingRow(label, hint, control, help) {
  const name = h("span", { class: "setting-label" }, label);
  return h("div", { class: "setting" },
    h("div", { class: "setting-text" },
      help ? h("span", { class: "title-row" }, name, helpTip(help, typeof label === "string" ? "About " + label : "Help")) : name,
      hint ? h("span", { class: "hint" }, hint) : null),
    control);
}

// dataTable draws a list of records as a table: one record per row, one line
// per row, each fact in its own column. columns is [{label, cls, cell(item)}]
// where cls is main (name, grows, bold), text (long text, cut with an
// ellipsis), muted, num or actions (right-aligned buttons). opts: onOpen(item)
// makes rows clickable and keyboard-operable (Enter or Space opens the record;
// nested links, buttons and fields keep their own activation), caption names
// the table for screen readers, and pageSize (a number) splits a long list into
// pages with Previous and Next buttons; a list that fits on one page shows no pager.
function dataTable(columns, items, opts) {
  opts = opts || {};
  const head = h("tr", {}, columns.map((c) => h("th", { scope: "col", class: c.cls ? "col-" + c.cls : "" },
    c.cls === "actions" ? h("span", { class: "sr-only" }, c.label || "Actions") : c.label)));
  const rowOf = (item) => {
    const tr = h("tr", { class: opts.onOpen ? "clickable" : "", tabindex: opts.onOpen ? "0" : null }, columns.map((c) => {
      const v = c.cell(item);
      return h("td", { class: c.cls ? "col-" + c.cls : "", "data-label": c.cls === "actions" || c.cls === "main" ? null : c.label },
        c.cls === "actions" ? h("div", { class: "cell-actions" }, v) : v);
    }));
    if (opts.onOpen) {
      tr.addEventListener("click", (e) => { if (!e.target.closest("a, button, input, select, textarea")) opts.onOpen(item); });
      tr.addEventListener("keydown", (e) => {
        if (e.target !== tr || e.repeat || (e.key !== "Enter" && e.key !== " " && e.key !== "Spacebar")) return;
        e.preventDefault();
        opts.onOpen(item);
      });
    }
    return tr;
  };
  const body = h("tbody", {});
  const table = h("table", { class: "table", "aria-label": opts.caption || null }, h("thead", {}, head), body);
  const wrap = h("div", { class: "table-wrap" }, table);
  const size = opts.pageSize > 0 ? opts.pageSize : 0;
  if (!size || items.length <= size) {
    body.append(...items.map(rowOf));
    return wrap;
  }
  const pages = Math.ceil(items.length / size);
  let page = 0;
  const status = h("span", { class: "pager-status", "aria-live": "polite" });
  const prev = button("Previous", () => go(page - 1, next), "small ghost", { "aria-label": "Previous page" });
  const next = button("Next", () => go(page + 1, prev), "small ghost", { "aria-label": "Next page" });
  // go shows one page. If the pressed button is now disabled, focus moves to
  // its partner so keyboard users are not dropped at the top of the page.
  function go(n, partner) {
    page = Math.min(Math.max(n, 0), pages - 1);
    const from = page * size;
    body.replaceChildren(...items.slice(from, from + size).map(rowOf));
    status.textContent = (from + 1) + "–" + Math.min(from + size, items.length) + " of " + items.length;
    prev.disabled = page === 0;
    next.disabled = page === pages - 1;
    if (document.activeElement === document.body || document.activeElement.disabled) partner.focus();
  }
  go(0, next);
  wrap.append(h("div", { class: "pager" }, status, h("div", { class: "pager-buttons" }, prev, next)));
  return wrap;
}

// pagerBar builds the Previous and Next buttons and a status line for lists
// that fetch one page at a time. go(n) is called with the page to show; after
// loading it, the caller reports the result with set(page, text, hasNext).
// The bar hides itself while there is only one page. Pages replace each other,
// so the page never grows and the bar never moves.
function pagerBar(go) {
  let current = 0;
  const status = h("span", { class: "pager-status", "aria-live": "polite" });
  const prev = button("Previous", () => go(current - 1), "small ghost", { "aria-label": "Previous page" });
  const next = button("Next", () => go(current + 1), "small ghost", { "aria-label": "Next page" });
  const el = h("div", { class: "pager", hidden: true }, status, h("div", { class: "pager-buttons" }, prev, next));
  return {
    el,
    set(page, text, hasNext) {
      current = page;
      status.textContent = text;
      prev.disabled = page === 0;
      next.disabled = !hasNext;
      el.hidden = page === 0 && !hasNext;
      // A button that has just been disabled loses focus; hand it to its partner.
      if (document.activeElement === document.body || document.activeElement.disabled) (next.disabled ? prev : next).focus();
    },
  };
}

// menuButton is an icon button that opens a small menu of actions, for places
// too narrow to show each action as its own button. items is
// [{label, icon, onclick, danger}]. The menu floats beside the button (see
// popup in ui-listbox.js), opens with Enter, Space or the arrow keys, moves with
// the arrow keys, closes with Escape (focus returns to the button), Tab or a
// click elsewhere, and runs the chosen action after closing.
function menuButton(iconName, label, items, cls) {
  const menu = h("div", { role: "menu", class: "menu", id: nextId("menu"), "aria-label": label, popover: "manual", hidden: true });
  const btn = h("button", { type: "button", class: "icon-btn " + (cls || ""), title: label, "aria-label": label,
    "aria-haspopup": "menu", "aria-expanded": "false", "aria-controls": menu.id }, icon(iconName));
  const pop = popup(menu, { fit: true, end: true });
  const rows = () => [...menu.querySelectorAll('[role="menuitem"]')];
  const outside = (e) => { if (!menu.contains(e.target) && !btn.contains(e.target)) close(false); };
  function close(refocus) {
    pop.hide();
    btn.setAttribute("aria-expanded", "false");
    document.removeEventListener("pointerdown", outside, true);
    if (refocus) btn.focus();
  }
  function open(last) {
    menu.replaceChildren(...items.map((it) => h("button", {
      type: "button", role: "menuitem", tabindex: "-1", class: "menu-item" + (it.danger ? " danger" : ""),
      onclick: () => { close(true); it.onclick(); },
    }, it.icon ? icon(it.icon) : null, h("span", {}, it.label))));
    pop.show(btn);
    btn.setAttribute("aria-expanded", "true");
    document.addEventListener("pointerdown", outside, true);
    const all = rows();
    (last ? all[all.length - 1] : all[0]).focus();
  }
  btn.addEventListener("click", () => (pop.isOpen ? close(false) : open(false)));
  btn.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); if (!pop.isOpen) open(e.key === "ArrowUp"); }
  });
  menu.addEventListener("keydown", (e) => {
    const all = rows(), i = all.indexOf(document.activeElement);
    const to = { ArrowDown: i + 1, ArrowUp: i - 1, Home: 0, End: all.length - 1 }[e.key];
    if (to !== undefined) { e.preventDefault(); all[(to + all.length) % all.length].focus(); }
    else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); close(true); }
    else if (e.key === "Tab") close(false);
  });
  return h("span", { class: "menu-wrap" }, btn, menu);
}

// contextMenu opens a small action menu at a point (a right-click) or beside an
// element (the keyboard's Menu key). at is {x, y} or an element; items are as
// for menuButton. It uses the same popup and keys as menuButton: arrows move,
// Escape returns focus to returnTo, Tab or a click elsewhere closes it, and the
// chosen action runs after the menu closes.
function contextMenu(at, label, items, returnTo) {
  const menu = h("div", { role: "menu", class: "menu", id: nextId("menu"), "aria-label": label, popover: "manual", hidden: true });
  document.body.append(menu);
  const trigger = at.getBoundingClientRect ? at : { getBoundingClientRect: () => ({ left: at.x, right: at.x, top: at.y, bottom: at.y }) };
  const pop = popup(menu, { fit: true });
  const rows = () => [...menu.querySelectorAll('[role="menuitem"]')];
  const outside = (e) => { if (!menu.contains(e.target)) close(false); };
  function close(refocus) {
    pop.hide();
    document.removeEventListener("pointerdown", outside, true);
    menu.remove();
    if (refocus && returnTo && returnTo.isConnected) returnTo.focus();
  }
  menu.replaceChildren(...items.map((it) => h("button", {
    type: "button", role: "menuitem", tabindex: "-1", class: "menu-item" + (it.danger ? " danger" : ""),
    onclick: () => { close(true); it.onclick(); },
  }, it.icon ? icon(it.icon) : null, h("span", {}, it.label))));
  pop.show(trigger);
  document.addEventListener("pointerdown", outside, true);
  rows()[0].focus();
  menu.addEventListener("keydown", (e) => {
    const all = rows(), i = all.indexOf(document.activeElement);
    const to = { ArrowDown: i + 1, ArrowUp: i - 1, Home: 0, End: all.length - 1 }[e.key];
    if (to !== undefined) { e.preventDefault(); all[(to + all.length) % all.length].focus(); }
    else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); close(true); }
    else if (e.key === "Tab") close(false);
  });
}

// ---- form pieces -----------------------------------------------------------

// field wraps a control with a visible label and an optional hint. The label
// and hint are linked to the focusable control (reaching inside a custom
// select or combo wrapper) for assistive technology. The third argument is
// either a hint string (existing callers) or { hint, help }: help puts a
// helpTip beside the label, inside a .field-head row.
function field(label, control, hintOrOpts) {
  const opts = hintOrOpts && typeof hintOrOpts === "object" && !(hintOrOpts instanceof Node) ? hintOrOpts : { hint: hintOrOpts };
  const id = nextId("f");
  const target = (control.matches && control.matches(".select, .combo"))
    ? (control.querySelector(".select-btn, .combo-input") || control)
    : control;
  if (!target.id) target.id = id;
  const head = h("div", { class: "field-head" },
    h("label", { for: target.id }, label),
    opts.help ? helpTip(opts.help, "About " + label) : null);
  const wrap = h("div", { class: "field" }, head, control);
  if (opts.hint) {
    const hid = target.id + "-h";
    wrap.append(h("p", { class: "hint", id: hid }, opts.hint));
    target.setAttribute("aria-describedby", hid);
  }
  return wrap;
}

// input builds a text-like input with an initial value.
function input(type, value, attrs) {
  const el = h("input", Object.assign({ type, autocomplete: "off", spellcheck: "false" }, attrs || {}));
  el.value = value == null ? "" : value;
  return el;
}

// textarea builds a multi-line input with an initial value.
function textarea(value, rows, attrs) {
  const el = h("textarea", Object.assign({ rows: rows || 4 }, attrs || {}));
  el.value = value || "";
  return el;
}

// switchEl is an on/off toggle (role "switch"). onChange may be async and may
// return false to refuse the change, which reverts the switch. texts, if given,
// is [offText, onText] shown beside the switch; label is then read by screen
// readers only.
function switchEl(label, checked, onChange, texts) {
  let on = !!checked;
  const state = texts ? h("span", { class: "switch-state" }, texts[on ? 1 : 0]) : null;
  const btn = h("button", { type: "button", role: "switch", class: "switch", "aria-checked": String(on), "aria-label": texts ? label : null },
    h("span", { class: "switch-track", "aria-hidden": "true" }, h("span", { class: "switch-knob" })),
    texts ? state : h("span", { class: "switch-label" }, label));
  const set = (v) => { on = v; btn.setAttribute("aria-checked", String(on)); if (state) state.textContent = texts[on ? 1 : 0]; };
  btn.addEventListener("click", async () => {
    const want = !on;
    set(want);
    btn.disabled = true;
    let keep = true;
    try { if (onChange) keep = (await onChange(want)) !== false; } finally { btn.disabled = false; }
    if (!keep) set(!want);
  });
  return { el: btn, get value() { return on; }, set };
}

// statusLight shows a coloured dot plus a text label, so colour is never the
// only signal. state is one of ok, bad, warn, busy, off.
function statusLight(state, text) {
  return h("span", { class: "light light-" + state }, h("span", { class: "dot", "aria-hidden": "true" }), h("span", { class: "light-text" }, text));
}

// badge is a small neutral or coloured label.
function badge(text, kind) { return h("span", { class: "badge " + (kind || "") }, text); }

// pill is a short status word with a coloured dot (kind: ok, warn, bad, info
// or empty for neutral). The word always carries the meaning, not the colour.
function pill(text, kind) { return h("span", { class: "pill " + (kind || "") }, text); }

// stateIcon is a small read-only icon that stands for a state, for tables where
// a word would be too wide. The label is the hover tooltip and the accessible
// name, so the state is never shown by colour or shape alone.
function stateIcon(name, label, kind) {
  return h("span", { class: "state-icon " + (kind || ""), role: "img", title: label, "aria-label": label }, icon(name));
}

// metaLine joins small facts (who, when, where) into one quiet line.
function metaLine(...facts) {
  return h("div", { class: "meta" }, facts.flat().filter(Boolean).map((f) => h("span", {}, f)));
}

// emptyState explains an empty list and says what will appear there.
function emptyState(iconName, title, text) {
  return h("div", { class: "empty-state" }, icon(iconName), h("strong", {}, title), text ? h("p", {}, text) : null);
}

// subTabs builds a horizontal tab strip with one panel per tab. Everyday
// content goes in the first tab; technical detail goes in a later one so it is
// easy to find but out of the way. Each tab is { id, label, build(box) }; the
// content is built the first time its tab is opened. Arrow keys move between tabs.
// opts.initial names the tab to open first (default the first), and
// opts.onPick(id) runs whenever a tab is picked, so a page that redraws itself
// can keep the reader's tab open.
function subTabs(tabs, label, opts) {
  opts = opts || {};
  const uid = "st" + Math.random().toString(36).slice(2, 7);
  const list = h("div", { class: "subtabs", role: "tablist", "aria-label": label || "Sections" });
  const panel = h("div", { class: "subpanel", role: "tabpanel", tabindex: "-1" });
  const built = new Map();
  const buttons = tabs.map((t) => h("button", { type: "button", role: "tab", id: uid + t.id, class: "subtab", "aria-controls": uid + "panel", onclick: () => pick(t) }, t.label));
  panel.id = uid + "panel";
  list.append(...buttons);
  // pick shows one tab's panel, building it on first use.
  function pick(t) {
    tabs.forEach((x, i) => { const on = x === t; buttons[i].classList.toggle("current", on); buttons[i].setAttribute("aria-selected", String(on)); buttons[i].tabIndex = on ? 0 : -1; });
    panel.setAttribute("aria-labelledby", uid + t.id);
    if (!built.has(t)) { const box = h("div", {}); built.set(t, box); Promise.resolve(t.build(box)); }
    panel.replaceChildren(built.get(t));
    if (opts.onPick) opts.onPick(t.id);
  }
  list.addEventListener("keydown", (e) => {
    const i = buttons.indexOf(document.activeElement);
    if (i < 0 || (e.key !== "ArrowRight" && e.key !== "ArrowLeft")) return;
    e.preventDefault();
    const n = (i + (e.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length;
    buttons[n].focus();
    pick(tabs[n]);
  });
  pick(opts.initial ? (tabs.find((t) => t.id === opts.initial) || tabs[0]) : tabs[0]);
  return h("div", { class: "subtabs-wrap" }, list, panel);
}

// TOOL_WORDS gives each built-in agent tool a short, friendly phrase. The
// first is shown while it is running, the second once it has finished.
const TOOL_WORDS = {
  spawn: ["Sending a worker off with a task…", "Worker spawned with a task"],
  list: ["Checking on the workers…", "Checked on the workers"],
  inspect: ["Peeking at a worker…", "Peeked at a worker"],
  logs: ["Reading a worker's notes…", "Read a worker's notes"],
  events: ["Checking a worker's progress…", "Checked a worker's progress"],
  resume: ["Giving a worker more room…", "Gave a worker more room to finish"],
  guide: ["Passing a note to a worker…", "Passed a note to a worker"],
  stop: ["Calling a worker back…", "Called a worker back"],
  result_info: ["Looking at the findings…", "Looked at the findings"],
  read_result: ["Reading the findings…", "Read the findings"],
  search: ["Searching everything…", "Searched everything"],
  read_chat: ["Rereading a chat…", "Reread a chat"],
  read_library: ["Reading a library file…", "Read a library file"],
  load_skill: ["Brushing up on a skill…", "Brushed up on a skill"],
};

// toolLabel turns a tool name into friendly words. Tools from tool servers are
// named server__tool; those get a plain guess from the name, never raw jargon.
function toolLabel(name, done) {
  const known = TOOL_WORDS[name];
  if (known) return known[done ? 1 : 0];
  const bare = String(name || "").split("__").pop().replace(/[_-]+/g, " ").trim();
  if (/search/i.test(bare)) return done ? "Searched around" : "Searching around…";
  if (/fetch|read|get|open/i.test(bare)) return done ? "Looked something up" : "Looking something up…";
  return done ? "Used a tool: " + bare : "Using a tool: " + bare + "…";
}

// checkbox is a labelled checkbox; read .box.checked.
function checkbox(label, checked) {
  const box = h("input", { type: "checkbox" });
  box.checked = !!checked;
  return { box, el: h("label", { class: "check" }, box, h("span", {}, label)) };
}

// button builds a button with optional kind (primary, danger, ghost).
function button(text, onclick, kind, attrs) {
  return h("button", Object.assign({ type: "button", class: "btn " + (kind || ""), onclick }, attrs || {}), text);
}

// busy runs an async action while disabling a button and showing a label, then
// restores it. It returns the action's result.
async function busy(btn, label, action) {
  const old = btn.textContent;
  btn.disabled = true;
  btn.textContent = label;
  try { return await action(); } finally { btn.disabled = false; btn.textContent = old; }
}

// loadErrorNotice builds the one standard notice for a failed load (rule:
// docs/design-language.md, "Load failures"): a bold "Could not load <what>."
// subject, the reason on its own line, and a small Retry inside the box, so
// the spacing always comes from the notice itself. onRetry re-runs the load;
// the button disables while it runs and the caller redraws on success; without
// onRetry no button is shown. Where
// the last good content is still on screen, the caller places this notice
// above it instead of replacing it.
function loadErrorNotice(what, reason, onRetry) {
  const kids = [h("div", {}, h("strong", {}, "Could not load " + what + "."), h("p", {}, reason))];
  if (onRetry) {
    const retry = button("Retry", async () => {
      retry.disabled = true;
      try { await onRetry(); } finally { retry.disabled = false; }
    }, "small");
    kids.push(h("div", { class: "row" }, retry));
  }
  return h("div", { class: "notice bad", role: "alert" }, kids);
}
