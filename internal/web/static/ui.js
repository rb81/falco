// Falco web UI: shared building blocks. Plain JavaScript, no libraries and no
// network access beyond this server. All text from the server is inserted with
// textContent (never innerHTML), so model, worker and tool output cannot inject
// markup. This file has the API client, small components (switch, select,
// combo box, dialogs, toasts) and a safe Markdown renderer.
"use strict";

const $ = (id) => document.getElementById(id);
let csrf = ""; // session token sent with every state-changing request
let onUnauthorized = () => {}; // set by app.js

// h builds an element: h("button", {class: "x", onclick: fn}, "text", child).
// Children may be nested arrays; null, false and undefined are skipped.
function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (v === true) el.setAttribute(k, "");
    else el.setAttribute(k, v);
  }
  appendKids(el, kids);
  return el;
}

// appendKids adds children to an element, flattening arrays at any depth.
function appendKids(el, kids) {
  for (const kid of kids) {
    if (kid === undefined || kid === null || kid === false) continue;
    if (Array.isArray(kid)) appendKids(el, kid);
    else el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
}

// ---- icons ----------------------------------------------------------------

const ICONS = {
  send: "M12 19V5M5 12l7-7 7 7",
  stop: "M7 7h10v10H7z",
  plus: "M12 5v14M5 12h14",
  edit: "M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z",
  trash: "M3 6h18M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6M10 11v6M14 11v6",
  retry: "M23 4v6h-6M20.5 15a9 9 0 1 1-2.1-9.4L23 10",
  copy: "M9 9h11v11H9zM5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1",
  check: "M20 6L9 17l-5-5",
  down: "M6 9l6 6 6-6",
  back: "M15 18l-6-6 6-6",
  menu: "M3 12h18M3 6h18M3 18h18",
  x: "M18 6L6 18M6 6l12 12",
  sliders: "M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6",
  chat: "M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z",
  gear: "M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z",
  next: "M9 18l6-6-6-6",
  checks: "M2 12l5 5L17 7M12 16l1 1L22 7",
  bell: "M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9M13.7 21a2 2 0 0 1-3.4 0",
  tasks: "M9 11l3 3L22 4M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11",
  review: "M12 3l8 3v6c0 4.5-3.2 8.2-8 9-4.8-.8-8-4.5-8-9V6l8-3zM9 12l2 2 4-4",
  contacts: "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM22 21v-2a4 4 0 0 0-3-3.9M16 3.1a4 4 0 0 1 0 7.8",
  timers: "M12 22a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM12 8v4l3 2M9 2h6",
  mail: "M4 4h16a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2zM22 7l-10 7L2 7",
  out: "M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9",
  tool: "M14.7 6.3a4 4 0 0 0-5.4 5.4L3 18l3 3 6.3-6.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.4-.6-.6-2.4z",
  info: "M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20zM12 16v-5M12 8h.01",
  alert: "M12 3l10 18H2L12 3zM12 10v5M12 18h.01",
  hand: "M18 11V6a2 2 0 0 0-4 0M14 10V4a2 2 0 0 0-4 0v2M10 10.5V6a2 2 0 0 0-4 0v8M18 8a2 2 0 1 1 4 0v6a8 8 0 0 1-8 8h-2c-2.8 0-4.5-.86-6-2.34l-3.6-3.6a2 2 0 0 1 2.83-2.82L7 15",
  userplus: "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM19 8v6M22 11h-6",
  userminus: "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM22 11h-6",
  search: "M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16zM21 21l-4.3-4.3",
};

// fill replaces an element's children, skipping null and false so they never
// show up as the text "null".
function fill(el, ...kids) {
  el.replaceChildren(...kids.flat(Infinity).filter((k) => k !== null && k !== undefined && k !== false));
  return el;
}

// icon returns a small decorative SVG for a named shape.
function icon(name) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("class", "icon");
  svg.setAttribute("aria-hidden", "true");
  const path = document.createElementNS(ns, "path");
  path.setAttribute("d", ICONS[name] || "");
  svg.append(path);
  return svg;
}

// iconButton is a button that shows only an icon; the label is for screen
// readers and the hover tooltip.
function iconButton(name, label, onclick, cls) {
  return h("button", { type: "button", class: "icon-btn " + (cls || ""), title: label, "aria-label": label, onclick }, icon(name));
}

// ---- small helpers -------------------------------------------------------

let uid = 0;
// nextId returns a unique element id.
function nextId(prefix) { return (prefix || "x") + "-" + (++uid); }

// announce tells screen readers something happened without moving focus.
function announce(text) {
  const live = h("span", { class: "sr-only" }, text);
  $("toasts-polite").append(live);
  setTimeout(() => live.remove(), 1500);
}

// toast shows a confirmation of something that just happened. kind is ok
// (default), info, warn or bad. Each toast has an icon and words, so colour is
// never the only cue, and a dismiss button. ok and info are polite and fade
// after a few seconds; warn and bad are announced at once and stay until
// dismissed, so a problem is never missed. Hovering or focusing a toast
// keeps it open.
function toast(text, kind) {
  kind = kind || "ok";
  const urgent = kind === "bad" || kind === "warn";
  const shape = { ok: "check", info: "info", warn: "alert", bad: "alert" }[kind] || "check";
  const t = h("div", { class: "toast " + kind },
    icon(shape),
    h("span", { class: "toast-text" }, text),
    iconButton("x", "Dismiss message", () => t.remove(), "mini"));
  $(urgent ? "toasts-urgent" : "toasts-polite").append(t);
  if (urgent) return;
  let timer = 0;
  const start = () => { clearTimeout(timer); timer = setTimeout(() => t.remove(), 5000); };
  t.addEventListener("mouseenter", () => clearTimeout(timer));
  t.addEventListener("focusin", () => clearTimeout(timer));
  t.addEventListener("mouseleave", start);
  t.addEventListener("focusout", start);
  start();
}

// errMsg extracts a readable error from an api() result.
function errMsg(r) {
  return (r.data && r.data.error) || "Request failed (" + r.status + ").";
}

// relTime renders a timestamp as a short "5 min ago" style label.
function relTime(iso) {
  const t = Date.parse(iso);
  if (!t) return "";
  const s = Math.max(0, (Date.now() - t) / 1000);
  if (s < 60) return "just now";
  if (s < 3600) return Math.floor(s / 60) + " min ago";
  if (s < 86400) return Math.floor(s / 3600) + " h ago";
  if (s < 86400 * 7) return Math.floor(s / 86400) + " d ago";
  return new Date(t).toLocaleDateString();
}

// slugify turns a display name into a provider or server id.
function slugify(name) {
  const s = name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40);
  return s || "item";
}

// ---- API client ----------------------------------------------------------

// api calls the server and returns {ok, status, data}. Non-JSON error bodies
// are wrapped as {error}. A 401 outside the auth routes sends the user to log in.
async function api(method, path, body) {
  const headers = { "X-Falco-Request": "1" };
  if (csrf) headers["X-Falco-CSRF"] = csrf;
  const opts = { method, headers, credentials: "same-origin" };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(path, opts);
  } catch (e) {
    return { ok: false, status: 0, data: { error: "Cannot reach the server." } };
  }
  let data = null;
  const text = await res.text();
  if (text) {
    try { data = JSON.parse(text); } catch (e) { data = { error: text.trim() }; }
  }
  if (res.status === 401 && !path.startsWith("/api/auth/")) {
    csrf = "";
    onUnauthorized();
  }
  return { ok: res.ok, status: res.status, data: data || {} };
}

// ---- layout building blocks ---------------------------------------------
// These produce the page, section, card and table anatomy described in
// docs/design-language.md. Screens use them instead of hand-made markup so
// that spacing and placement are identical everywhere.

// pageHead is the top of a page: title and one-line lede on the left, the
// page's one main action (a button node, optional) on the right.
function pageHead(title, lede, action) {
  return h("header", { class: "page-head" },
    h("div", {}, h("h1", {}, title), lede ? h("p", { class: "lede" }, lede) : null),
    action || null);
}

// sectionHead titles a group inside a page: title and hint left, an action right.
function sectionHead(title, hint, action) {
  return h("div", { class: "section-head" },
    h("div", {}, h("h2", {}, title), hint ? h("p", { class: "hint" }, hint) : null),
    action || null);
}

// card is the only card. spec: title, hint, status (a pill, shown top right),
// actions (nodes shown top right), body (node or array), foot (node or array of
// buttons, right-aligned, primary last), flush (true when the body is a table
// that should run edge to edge), cls (extra class). The container's gap spaces
// the body, so children never carry margins.
function card(spec) {
  const right = [spec.status, spec.actions].flat().filter(Boolean);
  const body = [spec.body].flat(Infinity).filter(Boolean);
  const foot = [spec.foot].flat(Infinity).filter(Boolean);
  return h("section", { class: "card" + (spec.flush ? " flush" : "") + (spec.cls ? " " + spec.cls : "") },
    h("header", { class: "card-head" },
      h("div", {}, h("h3", {}, spec.title), spec.hint ? h("p", { class: "hint" }, spec.hint) : null),
      right.length ? h("div", { class: "card-actions" }, right) : null),
    body.length ? h("div", { class: "card-body" }, body) : null,
    foot.length ? h("div", { class: "card-foot" }, foot) : null);
}

// settingRow is one on/off or choice setting: label and hint on the left, its
// control (usually a switch) on the right. Use it inside a card body.
function settingRow(label, hint, control) {
  return h("div", { class: "setting" },
    h("div", { class: "setting-text" }, h("span", { class: "setting-label" }, label), hint ? h("span", { class: "hint" }, hint) : null),
    control);
}

// dataTable draws a list of records as a table: one record per row, one line
// per row, each fact in its own column. columns is [{label, cls, cell(item)}]
// where cls is main (name, grows, bold), text (long text, cut with an
// ellipsis), muted, num or actions (right-aligned buttons). opts: onOpen(item)
// makes rows clickable, caption names the table for screen readers.
function dataTable(columns, items, opts) {
  opts = opts || {};
  const head = h("tr", {}, columns.map((c) => h("th", { scope: "col", class: c.cls ? "col-" + c.cls : "" },
    c.cls === "actions" ? h("span", { class: "sr-only" }, c.label || "Actions") : c.label)));
  const rows = items.map((item) => {
    const tr = h("tr", { class: opts.onOpen ? "clickable" : "" }, columns.map((c) => {
      const v = c.cell(item);
      return h("td", { class: c.cls ? "col-" + c.cls : "", "data-label": c.cls === "actions" || c.cls === "main" ? null : c.label },
        c.cls === "actions" ? h("div", { class: "cell-actions" }, v) : v);
    }));
    if (opts.onOpen) tr.addEventListener("click", (e) => { if (!e.target.closest("a, button")) opts.onOpen(item); });
    return tr;
  });
  const table = h("table", { class: "table", "aria-label": opts.caption || null }, h("thead", {}, head), h("tbody", {}, rows));
  return h("div", { class: "table-wrap" }, table);
}

// ---- form pieces -----------------------------------------------------------

// field wraps a control with a visible label and an optional hint. The label
// and hint are linked to the control for assistive technology.
function field(label, control, hint) {
  const id = nextId("f");
  control.id = id;
  const wrap = h("div", { class: "field" }, h("label", { for: id }, label), control);
  if (hint) {
    const hid = id + "-h";
    wrap.append(h("p", { class: "hint", id: hid }, hint));
    control.setAttribute("aria-describedby", hid);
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
function subTabs(tabs, label) {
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
  }
  list.addEventListener("keydown", (e) => {
    const i = buttons.indexOf(document.activeElement);
    if (i < 0 || (e.key !== "ArrowRight" && e.key !== "ArrowLeft")) return;
    e.preventDefault();
    const n = (i + (e.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length;
    buttons[n].focus();
    pick(tabs[n]);
  });
  pick(tabs[0]);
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
  search_results: ["Searching the findings…", "Searched the findings"],
  load_skill: ["Brushing up on a skill…", "Brushed up on a skill"],
  search_conversation: ["Flipping back through the chat…", "Flipped back through the chat"],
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

// ---- listbox (shared by select and combo) -------------------------------

// listbox builds the popup list used by the custom select and combo box. Items
// are {value, label, detail}. It tracks the highlighted option for keyboard use.
function listbox(onPick) {
  const ul = h("ul", { role: "listbox", class: "lb", id: nextId("lb"), tabindex: "-1" });
  let items = [], active = -1, emptyText = "Nothing to show";
  const mark = () => {
    [...ul.children].forEach((li, i) => {
      li.classList.toggle("active", i === active);
      if (i === active && li.scrollIntoView) li.scrollIntoView({ block: "nearest" });
    });
  };
  const api = {
    ul,
    // set replaces the options. selected is highlighted first.
    set(list, selected, empty) {
      items = list;
      emptyText = empty || emptyText;
      ul.replaceChildren(...list.map((it, i) => h("li", {
        role: "option", id: ul.id + "-" + i, class: "opt", "aria-selected": String(it.value === selected),
        onmousedown: (e) => { e.preventDefault(); onPick(it); },
      }, h("span", { class: "opt-main" }, it.label), it.detail ? h("span", { class: "opt-detail" }, it.detail) : null)));
      if (!list.length) ul.append(h("li", { class: "opt-empty", role: "presentation" }, emptyText));
      active = Math.max(0, list.findIndex((it) => it.value === selected));
      if (!list.length) active = -1;
      mark();
    },
    // move highlights the next or previous option (wrapping).
    move(d) {
      if (!items.length) return;
      active = (active + d + items.length) % items.length;
      mark();
    },
    // edge highlights the first (-1) or last (1) option.
    edge(side) { if (items.length) { active = side < 0 ? 0 : items.length - 1; mark(); } },
    current() { return items[active]; },
    get activeId() { return active >= 0 ? ul.id + "-" + active : ""; },
    get size() { return items.length; },
  };
  return api;
}

// select is a custom drop-down list. options are {value, label, detail}.
// It follows the ARIA "select-only combobox" pattern.
function select(options, value, onChange, label) {
  let opts = options, current = value;
  const lb = listbox((it) => pick(it));
  const btn = h("button", {
    type: "button", class: "select-btn", role: "combobox", "aria-haspopup": "listbox", "aria-expanded": "false",
    "aria-controls": lb.ul.id, "aria-label": label || null,
  });
  const wrap = h("div", { class: "select" }, btn, lb.ul);
  lb.ul.hidden = true;
  const show = () => {
    const it = opts.find((o) => o.value === current);
    btn.replaceChildren(h("span", { class: "select-text" }, it ? it.label : "Choose…"), icon("down"));
  };
  const open = () => { lb.set(opts, current); lb.ul.hidden = false; btn.setAttribute("aria-expanded", "true"); btn.setAttribute("aria-activedescendant", lb.activeId); };
  const close = () => { lb.ul.hidden = true; btn.setAttribute("aria-expanded", "false"); btn.removeAttribute("aria-activedescendant"); };
  function pick(it) { current = it.value; show(); close(); btn.focus(); if (onChange) onChange(current); }
  btn.addEventListener("click", () => (lb.ul.hidden ? open() : close()));
  btn.addEventListener("blur", close);
  btn.addEventListener("keydown", (e) => {
    const isOpen = !lb.ul.hidden;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      if (!isOpen) open(); else lb.move(e.key === "ArrowDown" ? 1 : -1);
      btn.setAttribute("aria-activedescendant", lb.activeId);
    } else if (e.key === "Home" || e.key === "End") {
      if (isOpen) { e.preventDefault(); lb.edge(e.key === "Home" ? -1 : 1); btn.setAttribute("aria-activedescendant", lb.activeId); }
    } else if ((e.key === "Enter" || e.key === " ") && isOpen) {
      e.preventDefault();
      if (lb.current()) pick(lb.current()); else close();
    } else if (e.key === "Escape" && isOpen) { e.preventDefault(); e.stopPropagation(); close(); }
  });
  show();
  return {
    el: wrap, btn,
    get value() { return current; },
    set value(v) { current = v; show(); },
    // setOptions swaps the choices, keeping the value if it still exists.
    setOptions(list) { opts = list; if (!list.some((o) => o.value === current)) current = list.length ? list[0].value : ""; show(); },
  };
}

// combo is a text box with a filtered suggestion list. Any typed value is
// allowed; suggestions only help. setState shows loading or a problem message.
function combo(value, attrs) {
  let all = [], note = "";
  const lb = listbox((it) => { inp.value = it.value; close(); inp.dispatchEvent(new Event("input", { bubbles: true })); });
  const inp = h("input", Object.assign({
    type: "text", class: "combo-input", role: "combobox", autocomplete: "off", spellcheck: "false", "aria-autocomplete": "list",
    "aria-expanded": "false", "aria-controls": lb.ul.id,
  }, attrs || {}));
  inp.value = value || "";
  const wrap = h("div", { class: "combo" }, inp, lb.ul);
  lb.ul.hidden = true;
  const noteEl = h("div", { class: "combo-note", hidden: true });
  lb.ul.after(noteEl);
  const refresh = () => {
    const q = inp.value.trim().toLowerCase();
    const list = all.filter((m) => !q || m.value.toLowerCase().includes(q) || (m.label || "").toLowerCase().includes(q)).slice(0, 200);
    lb.set(list, inp.value, note || (all.length ? "No match. Your text will be used as typed." : "No suggestions. Type a model name."));
    inp.setAttribute("aria-activedescendant", lb.activeId);
    noteEl.hidden = !note || !list.length;
    noteEl.textContent = note;
  };
  const open = () => { refresh(); lb.ul.hidden = false; inp.setAttribute("aria-expanded", "true"); };
  function close() { lb.ul.hidden = true; inp.setAttribute("aria-expanded", "false"); }
  inp.addEventListener("focus", open);
  inp.addEventListener("click", () => { if (lb.ul.hidden) open(); });
  inp.addEventListener("input", () => { if (lb.ul.hidden) open(); else refresh(); });
  inp.addEventListener("blur", close);
  inp.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      if (lb.ul.hidden) open(); else lb.move(e.key === "ArrowDown" ? 1 : -1);
      inp.setAttribute("aria-activedescendant", lb.activeId);
    } else if (e.key === "Enter" && !lb.ul.hidden && lb.current() && inp.value !== lb.current().value) {
      e.preventDefault();
      lb.current() && (inp.value = lb.current().value);
      close();
    } else if (e.key === "Escape" && !lb.ul.hidden) { e.preventDefault(); e.stopPropagation(); close(); }
  });
  return {
    el: wrap, input: inp,
    get value() { return inp.value.trim(); },
    set value(v) { inp.value = v; },
    // setOptions provides suggestions: [{value, label, detail}].
    setOptions(list, message) { all = list; note = message || ""; if (!lb.ul.hidden) refresh(); },
  };
}

// ---- model size and cost ---------------------------------------------------

// fmtTokens writes a token count compactly: 950, 12.4k, 1.05M.
function fmtTokens(n) {
  if (n >= 1e6) return (n / 1e6).toFixed(n >= 1e7 ? 0 : 2).replace(/\.?0+$/, "") + "M";
  if (n >= 1e3) return (n / 1e3).toFixed(n >= 1e4 ? 0 : 1).replace(/\.0$/, "") + "k";
  return String(Math.round(n));
}

// fmtMoney writes an approximate dollar amount with enough digits to be useful
// for very small sums.
function fmtMoney(x) {
  if (x === 0) return "$0";
  if (x < 0.01) return "<$0.01";
  return "$" + (x < 1 ? x.toFixed(3) : x.toFixed(2));
}

// usageSummary turns the /usage reply into what the top bar shows: the short
// label, how full the context is (null if the size is unknown) and a level
// (ok, warn or bad) used for colour and a text cue.
function usageSummary(u) {
  if (!u || !u.models || !u.models.length) return null;
  const limit = u.context_limit || 0, used = u.context_used || 0;
  const pct = limit ? Math.min(100, Math.round(used / limit * 100)) : null;
  const parts = [];
  if (pct !== null) parts.push(pct + "% of context");
  else parts.push(fmtTokens(used) + " tokens in context");
  if (u.total_cost_usd !== null && u.total_cost_usd !== undefined) parts.push("about " + fmtMoney(u.total_cost_usd));
  return { label: parts.join(" · "), pct, level: pct === null ? "ok" : pct >= 90 ? "bad" : pct >= 70 ? "warn" : "ok" };
}

// modelFacts describes a model's size and price in one plain sentence from a
// /model-info reply, saying so when nothing matched.
function modelFacts(i) {
  if (i && i.unavailable) return "Could not load the model list just now, so size and price are unknown";
  if (!i || !i.matched) return "No size or price found for this model";
  const bits = [];
  if (i.context_length) bits.push(fmtTokens(i.context_length) + " token context");
  if (i.input_per_million || i.output_per_million) bits.push("$" + (i.input_per_million || 0).toFixed(2) + " in / $" + (i.output_per_million || 0).toFixed(2) + " out per million tokens");
  else bits.push("price not listed or free");
  if (i.features) {
    const f = i.features;
    bits.push(f.tools ? "can use tools" : "no tool support listed");
    if (f.tools && f.structured_output) bits.push("structured answers");
  }
  return bits.join(" · ") + (i.exact ? "" : " (closest match: " + i.matched_id + ")");
}

// ---- dialogs -------------------------------------------------------------

// openDialog shows content in a modal <dialog> and resolves with what the
// content passes to close(). Escape or the close button resolves with null.
function openDialog(title, build, wide) {
  return new Promise((resolve) => {
    const dlg = h("dialog", { class: "dialog" + (wide ? " wide" : ""), "aria-labelledby": "dlg-title" });
    const done = (v) => { if (dlg.open) dlg.close(); dlg.remove(); resolve(v); };
    dlg.addEventListener("cancel", (e) => { e.preventDefault(); done(null); });
    dlg.addEventListener("click", (e) => { if (e.target === dlg) done(null); });
    dlg.append(h("div", { class: "dialog-head" }, h("h2", { id: "dlg-title" }, title), iconButton("x", "Close", () => done(null))), build(done));
    document.body.append(dlg);
    dlg.showModal();
  });
}

// dialogFoot is the right-aligned button row at the bottom of a dialog:
// Cancel (ghost) first, the main action last.
function dialogFoot(...buttons) { return h("div", { class: "row end" }, buttons.flat().filter(Boolean)); }

// confirmDialog asks a yes/no question. It resolves true only on confirm.
async function confirmDialog(title, body, confirmLabel, danger) {
  const ok = await openDialog(title, (done) => h("div", { class: "dialog-body" },
    h("p", {}, body),
    dialogFoot(button("Cancel", () => done(null), "ghost"), button(confirmLabel || "Confirm", () => done(true), danger ? "danger" : "primary", { autofocus: true }))));
  return ok === true;
}

// promptDialog asks for one line of text. It resolves with the text or null.
async function promptDialog(title, label, value, maxlength) {
  return openDialog(title, (done) => {
    const inp = input("text", value, { maxlength: maxlength || 120 });
    const form = h("form", { class: "dialog-body" }, field(label, inp),
      dialogFoot(button("Cancel", () => done(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save")));
    form.addEventListener("submit", (e) => { e.preventDefault(); done(inp.value); });
    setTimeout(() => inp.select(), 0);
    return form;
  });
}

// ---- Markdown ------------------------------------------------------------

// safeUrl allows only web and mail links, so a reply cannot smuggle a
// javascript: or data: URL into the page.
function safeUrl(u) { return /^(https?:\/\/|mailto:)/i.test(u) ? u : null; }

// inlineMd turns **bold**, *italic*, `code` and [text](url) into DOM nodes.
function inlineMd(text) {
  const out = [];
  const re = /(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(\[[^\]\n]+\]\([^\s)]+\))|(\*[^*\n]+\*)/g;
  let last = 0, m;
  while ((m = re.exec(text))) {
    if (m.index > last) out.push(text.slice(last, m.index));
    const t = m[0];
    if (m[1]) out.push(h("code", {}, t.slice(1, -1)));
    else if (m[2]) out.push(h("strong", {}, t.slice(2, -2)));
    else if (m[4]) out.push(h("em", {}, t.slice(1, -1)));
    else {
      const i = t.indexOf("](");
      const href = safeUrl(t.slice(i + 2, -1));
      out.push(href ? h("a", { href, target: "_blank", rel: "noopener noreferrer" }, t.slice(1, i)) : t);
    }
    last = m.index + t.length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

// codeBlock renders a fenced code block with a copy button.
function codeBlock(code, lang) {
  const copy = h("button", { type: "button", class: "code-copy", onclick: async () => {
    try { await navigator.clipboard.writeText(code); copy.textContent = "Copied"; setTimeout(() => { copy.textContent = "Copy"; }, 1500); } catch (e) { toast("Copy is not available here.", "bad"); }
  } }, "Copy");
  return h("div", { class: "code" }, h("div", { class: "code-bar" }, h("span", {}, lang || "text"), copy), h("pre", {}, h("code", {}, code)));
}

// pretty re-indents text that is valid JSON; anything else is returned as is.
function pretty(text) {
  const t = String(text == null ? "" : text);
  const c = t.trimStart()[0];
  if ((c !== "{" && c !== "[") || t.length > 400000) return t;
  try { return JSON.stringify(JSON.parse(t), null, 2); } catch (e) { return t; }
}

// tableCells splits one table row into trimmed cell texts. A pipe written as
// \| stays part of the cell.
function tableCells(line) {
  const t = line.trim().replace(/^\|/, "").replace(/(^|[^\\])\|$/, "$1");
  return t.split(/(?<!\\)\|/).map((c) => c.replace(/\\\|/g, "|").trim());
}

// isTableStart is true when a line is a header row and the next line is the
// "---|---" divider that makes it a table.
function isTableStart(line, next) {
  return line.includes("|") && next !== undefined && /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/.test(next) && next.includes("-") && (next.includes("|") || tableCells(line).length === 1);
}

// tableBlock builds a table from its header, divider and body lines. Cells
// follow the divider's alignment (:--, :-:, --:). The wrapper scrolls sideways
// so a wide table never breaks the page.
function tableBlock(head, divider, rows) {
  const align = tableCells(divider).map((c) => (c.startsWith(":") && c.endsWith(":") ? "center" : c.endsWith(":") ? "right" : "left"));
  const cell = (tag, text, n) => h(tag, { class: "al-" + (align[n] || "left") }, inlineMd(text));
  const header = tableCells(head);
  const body = rows.map((r) => { const c = tableCells(r); return h("tr", {}, header.map((_, n) => cell("td", c[n] || "", n))); });
  return h("div", { class: "md-table" }, h("table", {}, h("thead", {}, h("tr", {}, header.map((t, n) => cell("th", t, n)))), h("tbody", {}, body)));
}

// renderMarkdown converts a reply to safe DOM. It supports paragraphs,
// headings, lists, quotes, tables and code blocks; anything else shows as plain text.
function renderMarkdown(src) {
  const root = h("div", { class: "md" });
  const lines = src.replace(/\r\n/g, "\n").split("\n");
  let i = 0, para = [];
  const flush = () => { if (para.length) { root.append(h("p", {}, inlineMd(para.join("\n")))); para = []; } };
  while (i < lines.length) {
    const line = lines[i];
    const fence = line.match(/^```\s*([\w+-]*)\s*$/);
    if (fence) {
      flush();
      const body = [];
      i++;
      while (i < lines.length && !/^```\s*$/.test(lines[i])) body.push(lines[i++]);
      i++;
      root.append(codeBlock(body.join("\n"), fence[1]));
      continue;
    }
    const head = line.match(/^(#{1,4})\s+(.*)$/);
    if (head) { flush(); root.append(h("h" + Math.min(6, head[1].length + 2), {}, inlineMd(head[2]))); i++; continue; }
    if (/^\s*([-*]|\d+\.)\s+/.test(line)) {
      flush();
      const ordered = /^\s*\d+\./.test(line);
      const items = [];
      while (i < lines.length && /^\s*([-*]|\d+\.)\s+/.test(lines[i])) items.push(h("li", {}, inlineMd(lines[i++].replace(/^\s*([-*]|\d+\.)\s+/, ""))));
      root.append(h(ordered ? "ol" : "ul", {}, items));
      continue;
    }
    if (/^>\s?/.test(line)) {
      flush();
      const q = [];
      while (i < lines.length && /^>\s?/.test(lines[i])) q.push(lines[i++].replace(/^>\s?/, ""));
      root.append(h("blockquote", {}, inlineMd(q.join("\n"))));
      continue;
    }
    if (isTableStart(line, lines[i + 1])) {
      flush();
      const rows = [];
      let j = i + 2;
      while (j < lines.length && lines[j].trim() !== "" && lines[j].includes("|")) rows.push(lines[j++]);
      root.append(tableBlock(line, lines[i + 1], rows));
      i = j;
      continue;
    }
    if (line.trim() === "") { flush(); i++; continue; }
    para.push(line);
    i++;
  }
  flush();
  return root;
}
