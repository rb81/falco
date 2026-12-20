// Falco web UI: cards (small widgets). A plugin or the agent makes a card and
// the server keeps it. The page draws it as a core-made container around a
// sandboxed iframe that loads /api/conversations/{id}/cards/{id}/frame. Only cards the server
// listed are ever drawn, so a reply cannot make the page load anything else.
// See docs/cards.md.
"use strict";

// cardMarker matches "![label](card:ID)" alone on a line.
const cardMarker = /^!\[([^\]\n]*)\]\(card:([0-9a-f]{32})\)\s*$/;

// cardSourceName is the footer text: who made the card.
function cardSourceName(c) {
  if (c.source === "agent") return "Written by the assistant";
  return c.source.startsWith("plugin:") ? c.source.slice(7) : c.source;
}

// cardEl draws one card. The iframe allows no scripts; popups are allowed only
// so links (which the frame opens in a new tab) can work. The frame is same-origin
// (safe because no script can run in it) only so the page can measure it: a card
// is sized to its content (height too, unless declared; 1600 means none), never wider than the
// chat area or taller than its own width.
function cardEl(c, alt) {
  const label = (alt || c.label || "").trim() || "Card";
  const frame = h("iframe", {
    class: "card-frame", src: "/api/conversations/" + c.conversation_id + "/cards/" + c.id + "/frame", title: label, loading: "lazy",
    sandbox: "allow-same-origin allow-popups allow-popups-to-escape-sandbox", referrerpolicy: "no-referrer",
  });
  const box = h("div", { class: "card-box" }, frame);
  let ro = null;
  const fit = () => {
    // Stop observing once the card has been removed from the page.
    if (!box.isConnected) { if (ro) ro.disconnect(); return; }
    const doc = frame.contentDocument;
    if (!doc || !doc.body) return;
    // Width: lay the body out on one line to learn the width the content wants,
    // then use it, never wider than the chat area (the frame scrolls beyond that).
    doc.body.style.width = "max-content";
    const want = Math.ceil(doc.body.getBoundingClientRect().width) + 2;
    doc.body.style.width = "";
    box.style.setProperty("--card-w", Math.min(want, box.clientWidth) + "px");
    // Height: the body's own height at that width (the page's scrollHeight never
    // drops below the frame's height). An explicit height (below 1600) wins.
    if (c.height < 1600) box.style.setProperty("--card-h", c.height + "px");
    else box.style.setProperty("--card-h", Math.ceil(doc.body.getBoundingClientRect().height) + 2 + "px");
  };
  frame.addEventListener("load", fit);
  if (typeof ResizeObserver === "function") { ro = new ResizeObserver(fit); ro.observe(box); }
  return h("figure", { class: "card-widget" }, box,
    h("figcaption", { class: "card-caption" }, h("span", { class: "card-label" }, label), h("span", {}, cardSourceName(c))));
}

// cardBook remembers the cards of one conversation, keyed by ID, so a marker
// is drawn only when the ID is known. find() fetches the list once per unknown ID.
function cardBook(convId, changed) {
  const known = new Map();
  const asked = new Set();
  let version = 0;
  async function refresh() {
    const r = await api("GET", "/api/conversations/" + convId + "/cards");
    if (!r.ok) return;
    let added = false;
    for (const c of r.data.cards || []) if (!known.has(c.id)) { known.set(c.id, c); added = true; }
    if (added) { version++; changed(); }
  }
  return {
    get version() { return version; },
    find(id) {
      const c = known.get(id);
      if (!c && !asked.has(id)) { asked.add(id); refresh(); }
      return c || null;
    },
  };
}
