// Falco web UI: the floating popup, and the accessible listbox shared by the
// select and the combo box. A popup (a list or a menu) is placed with fixed
// coordinates taken from its trigger, so a dialog or scrolling card around the
// trigger can never clip it. Where the browser supports the Popover API the
// popup is also put in the top layer, which ignores every ancestor's overflow,
// clipping and stacking. It opens upward when there is more room above the
// trigger and follows scrolling and resizing.
"use strict";

// Popup placement constants, in CSS pixels: the gap between trigger and popup,
// the margin kept to the screen edge, the tallest popup and the shortest one
// worth showing before the other side is used.
const POPUP_GAP = 4, POPUP_EDGE = 8, POPUP_MAX = 280, POPUP_MIN = 96;

// placePopup decides where a popup goes. r is the trigger's rectangle, size the
// popup's natural {h, w} (w 0 means as wide as the trigger), vw and vh the
// visible area, and end aligns the popup's right edge with the trigger's. It
// opens below the trigger unless that is too short and there is more room
// above. The result has the left edge, width, tallest height that fits,
// whether it opens upward, and top (below) or bottom (above) offsets for fixed
// positioning.
function placePopup(r, size, vw, vh, end) {
  const below = vh - r.bottom - POPUP_GAP - POPUP_EDGE;
  const above = r.top - POPUP_GAP - POPUP_EDGE;
  const up = size.h > below && above > below;
  const room = up ? above : below;
  const width = Math.min(size.w || r.width, vw - 2 * POPUP_EDGE);
  const left = Math.max(POPUP_EDGE, Math.min(end ? r.right - width : r.left, vw - width - POPUP_EDGE));
  return {
    left, width, up,
    maxHeight: Math.min(POPUP_MAX, Math.max(room, POPUP_MIN)),
    top: r.bottom + POPUP_GAP,
    bottom: vh - r.top + POPUP_GAP,
  };
}

// popup controls one floating element (a list or a menu) that must carry the
// popover attribute. opts.fit sizes it to its content instead of the trigger,
// and opts.end aligns it to the trigger's right edge. show(trigger) opens it
// and keeps it in place while the page scrolls or resizes; hide() closes it. A
// trigger that has scrolled out of view or been removed closes it too.
function popup(el, opts) {
  opts = opts || {};
  let trigger = null, follow = null;
  const api = {
    // place puts the open popup next to its trigger.
    place() {
      if (!trigger || !el.isConnected) { api.hide(); return; }
      const r = trigger.getBoundingClientRect();
      const vv = window.visualViewport;
      const vw = vv ? vv.width : document.documentElement.clientWidth, vh = vv ? vv.height : document.documentElement.clientHeight;
      if (r.bottom < 0 || r.top > vh) { api.hide(); return; }
      const p = placePopup(r, { h: el.scrollHeight, w: opts.fit ? el.offsetWidth : 0 }, vw, vh, opts.end);
      el.style.left = p.left + "px";
      if (!opts.fit) el.style.width = p.width + "px";
      el.style.maxHeight = p.maxHeight + "px";
      el.style.top = p.up ? "auto" : p.top + "px";
      el.style.bottom = p.up ? p.bottom + "px" : "auto";
    },
    show(t) {
      trigger = t;
      el.hidden = false;
      try { if (el.showPopover && !el.matches(":popover-open")) el.showPopover(); } catch (e) { /* fixed positioning alone still works */ }
      api.place();
      if (!follow) {
        follow = (e) => { if (!e || e.target !== el) api.place(); };
        window.addEventListener("resize", follow);
        document.addEventListener("scroll", follow, true);
        if (window.visualViewport) window.visualViewport.addEventListener("resize", follow);
      }
    },
    hide() {
      try { if (el.hidePopover && el.matches(":popover-open")) el.hidePopover(); } catch (e) { /* already closed */ }
      el.hidden = true;
      trigger = null;
      if (follow) {
        window.removeEventListener("resize", follow);
        document.removeEventListener("scroll", follow, true);
        if (window.visualViewport) window.visualViewport.removeEventListener("resize", follow);
        follow = null;
      }
    },
    get isOpen() { return !el.hidden; },
    get following() { return !!follow; },
  };
  return api;
}

// listbox builds the popup list used by the custom select and combo box. Items
// are {value, label, detail}. It tracks the highlighted option for keyboard use.
function listbox(onPick) {
  const ul = h("ul", { role: "listbox", class: "lb", id: nextId("lb"), tabindex: "-1", popover: "manual" });
  const pop = popup(ul);
  let items = [], active = -1, emptyText = "Nothing to show";
  const mark = () => {
    [...ul.children].forEach((li, i) => {
      li.classList.toggle("active", i === active);
      if (i === active && li.scrollIntoView) li.scrollIntoView({ block: "nearest" });
    });
  };
  const api = {
    ul,
    // show opens the list next to the trigger element and keeps it there.
    show: (trigger) => pop.show(trigger),
    // hide closes the list and stops following the page.
    hide: () => pop.hide(),
    get isOpen() { return pop.isOpen; },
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
      if (pop.following) pop.place();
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
  const open = () => { lb.set(opts, current); lb.show(btn); btn.setAttribute("aria-expanded", "true"); btn.setAttribute("aria-activedescendant", lb.activeId); };
  const close = () => { lb.hide(); btn.setAttribute("aria-expanded", "false"); btn.removeAttribute("aria-activedescendant"); };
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
  const open = () => { refresh(); lb.show(inp); inp.setAttribute("aria-expanded", "true"); };
  function close() { lb.hide(); inp.setAttribute("aria-expanded", "false"); }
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
      inp.value = lb.current().value;
      close();
      inp.dispatchEvent(new Event("input", { bubbles: true }));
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
