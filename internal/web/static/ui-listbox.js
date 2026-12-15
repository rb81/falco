// Falco web UI: the accessible listbox shared by the select and the combo box.
"use strict";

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
