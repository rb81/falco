// Falco web UI: the record card, the list of record cards and its pager. A
// record is one item (a model, a provider) that needs more than a table row can
// show: several facts, a status with progress or a reason, and several actions.
// See "Prefer cards when a table cannot show everything" in
// docs/design-language.md.
"use strict";

// recordCard builds one card for one record. spec: title (the name), pills
// (nodes shown beside the name), text (one muted line), facts (short strings
// joined in one quiet line), status (a node, shown in a tinted area under the
// text), actions (buttons, right-aligned), label (accessible name, defaults to
// the title) and cls (extra class). With stacked set, the text runs the full
// width and the actions sit in their own row at the bottom; table (a node, for
// example settingsFacts) shows labelled data as a two-column table instead of facts.
function recordCard(spec) {
  const facts = (spec.facts || []).filter(Boolean);
  const actions = (spec.actions || []).filter(Boolean);
  const stacked = !!spec.stacked;
  const table = spec.table || null;
  const actionsEl = actions.length ? h("div", { class: "record-actions" }, actions) : null;
  return h("section", { class: "card record" + (stacked ? " stacked" : "") + (spec.cls ? " " + spec.cls : ""), "aria-label": spec.label || spec.title },
    h("div", { class: "card-body" },
      h("div", { class: "record-head" },
        h("div", { class: "record-main" },
          h("div", { class: "record-title" }, h("h3", { class: "record-name" }, spec.title), (spec.pills || []).filter(Boolean)),
          spec.text ? h("p", { class: "hint" }, spec.text) : null,
          facts.length ? metaLine(facts) : null),
        stacked ? null : actionsEl),
      table,
      spec.status ? h("div", { class: "record-status" }, spec.status) : null,
      stacked ? actionsEl : null));
}

// recordList stacks record cards 16 apart and, when there are more than
// pageSize of them, adds the same Previous and Next pager the tables use.
// build(item) returns one card; the pager keeps the keyboard focus on a button
// that is still enabled.
function recordList(items, build, pageSize) {
  const list = h("div", { class: "stack" });
  const size = pageSize > 0 ? pageSize : 0;
  if (!size || items.length <= size) {
    list.append(...items.map(build));
    return list;
  }
  const pages = Math.ceil(items.length / size);
  let page = 0;
  const status = h("span", { class: "pager-status", "aria-live": "polite" });
  const prev = button("Previous", () => go(page - 1, next), "small ghost", { "aria-label": "Previous page" });
  const next = button("Next", () => go(page + 1, prev), "small ghost", { "aria-label": "Next page" });
  const cards = h("div", { class: "stack" });
  // go shows one page of cards and moves focus off a button that just got disabled.
  function go(n, partner) {
    page = Math.min(Math.max(n, 0), pages - 1);
    const from = page * size;
    cards.replaceChildren(...items.slice(from, from + size).map(build));
    status.textContent = (from + 1) + "–" + Math.min(from + size, items.length) + " of " + items.length;
    prev.disabled = page === 0;
    next.disabled = page === pages - 1;
    if (document.activeElement === document.body || document.activeElement.disabled) partner.focus();
  }
  go(0, next);
  list.append(cards, h("div", { class: "pager record-pager" }, status, h("div", { class: "pager-buttons" }, prev, next)));
  return list;
}
