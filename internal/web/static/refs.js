// Falco web UI: reference cards. When the agent points at a stored item
// (a message, a file, a contact) with "![label](ref:TYPE/ID)" alone on a line,
// the chat draws a small card instead of the agent copying the item out. The
// card opens in a dialog with the whole item. Cards come from
// GET /api/refs/TYPE/ID and are drawn as plain text only. See docs/refs.md.
"use strict";

// refMarker matches one "![label](ref:TYPE/ID)" marker anywhere in a line.
const refMarker = /!\[([^\]\n]*)\]\(ref:([a-z]{1,16})\/([A-Za-z0-9_-]{1,64})\)/g;

// refSeparators is what may sit between markers on one line (space, middle dot,
// bullet, comma, semicolon, bar). Models often join two markers this way.
const refSeparators = /^[\s\u00b7\u2022,;|]*$/;

// refMarkers returns [label, type, id] for every marker on a line that holds
// only markers and separators, or null for any other line (which stays text).
function refMarkers(line) {
  const found = [...line.matchAll(refMarker)];
  if (!found.length || !refSeparators.test(line.replace(refMarker, ""))) return null;
  return found.map((m) => [m[1], m[2], m[3]]);
}

// REF_KINDS gives each item type its icon and the name shown in the dialog title.
const REF_KINDS = { message: { icon: "mail", name: "Message" }, contact: { icon: "contacts", name: "Contact" }, file: { icon: "clip", name: "File" } };

// refKind returns a copy of the icon and name for a type. Types a plugin
// declares get a plain icon; the card's own name replaces the name.
function refKind(type) { return { ...(REF_KINDS[type] || { icon: "info", name: "Item" }) }; }

// refBook remembers the cards of one chat, keyed by "type/id". find() returns
// the card, false for an item that is gone, or undefined while it is loading
// (it starts the request once and calls changed() when the answer arrives).
function refBook(changed) {
  const known = new Map();
  const asked = new Set();
  let version = 0;
  return {
    get version() { return version; },
    find(type, id) {
      const key = type + "/" + id;
      if (!known.has(key) && !asked.has(key)) {
        asked.add(key);
        api("GET", "/api/refs/" + type + "/" + id).then((r) => { known.set(key, r.ok ? r.data : false); version++; changed(); });
      }
      return known.get(key);
    },
  };
}

// refEl draws one item in the thread as a full-width card: the item type on
// top, then title, sender or detail and a short preview, and a footer that
// opens the item. While loading, or if the item is gone, it shows a quiet
// card of the same shape so the thread does not jump.
function refEl(type, card) {
  const kind = refKind(type);
  if (card && card.name) kind.name = card.name;
  const head = h("div", { class: "ref-head" }, h("span", { class: "ref-icon" }, icon(kind.icon)), h("span", {}, kind.name));
  if (card === undefined || card === false) {
    return h("div", { class: "ref-card" }, head,
      h("div", { class: "ref-main" }, h("span", { class: "ref-sub" }, card === false ? kind.name + " no longer available" : "Loading…")));
  }
  return h("div", { class: "ref-card" }, head,
    h("div", { class: "ref-main" },
      h("span", { class: "ref-title" }, card.title),
      card.subtitle ? h("span", { class: "ref-sub" }, card.subtitle) : null,
      card.preview ? h("span", { class: "ref-preview" }, card.preview) : null),
    h("div", { class: "ref-foot" },
      h("button", { class: "btn small", type: "button", onclick: () => refViewer(card), "aria-label": "Open " + kind.name.toLowerCase() + ": " + card.title }, "Open")));
}

// refViewer opens the whole item in a dialog. Every value is set as text, never
// as markup, because messages and names come from outside.
function refViewer(card) {
  const kind = refKind(card.type);
  if (card.name) kind.name = card.name;
  return openDialog(kind.name, (done) => h("div", { class: "dialog-body ref-view" },
    h("h3", { class: "ref-heading" }, card.title),
    card.fields && card.fields.length ? h("dl", { class: "facts" }, card.fields.flatMap((f) => [h("dt", {}, f.label), h("dd", {}, f.value)])) : null,
    card.media && card.media.kind === "image" && (card.media.preview_url || card.media.url) ? h("img", { class: "artifact-large", src: card.media.preview_url || card.media.url, alt: card.media.name }) : null,
    card.body ? h("pre", { class: "msg-text ref-body" }, card.body) : null,
    card.truncated ? h("p", { class: "hint" }, "Only the first part is shown.") : null,
    dialogFoot(
      card.media && card.media.kind !== "image" && card.media.preview_url ? h("a", { class: "btn", href: card.media.preview_url, target: "_blank", rel: "noopener noreferrer" }, "View") : null,
      card.media && card.media.url ? h("a", { class: "btn", href: card.media.url, download: card.media.name }, icon("download"), h("span", {}, "Download")) : null,
      card.media && card.media.kind === "image" && !card.media.url && card.media.preview_url ? h("a", { class: "btn", href: card.media.preview_url + "?download=1", download: "processed-" + card.media.name }, "Download processed image") : null,
      button("Close", () => done(null), "primary"))), true);
}
