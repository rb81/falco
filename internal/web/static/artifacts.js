// Falco web UI: generated images and audio (artifacts). A worker that makes
// media stores it on the server; the page shows it with plain <img> and <audio>
// elements that point at the authenticated /api/artifacts/{id} endpoint.
// Only artifacts the server listed are ever drawn, so a reply cannot make the
// page load anything else. See docs/artifacts.md.
"use strict";

// artifactMarker matches "![description](artifact:ID)" alone on a line.
const artifactMarker = /^!\[([^\]\n]*)\]\(artifact:([0-9a-f]{32})\)\s*$/;

// artifactLabel is the visible caption: the description, or a plain fallback.
function artifactLabel(a, alt) {
  const text = (alt || a.alt || "").trim();
  return text || (a.kind === "audio" ? "Generated audio" : "Generated image");
}

// artifactEl draws one artifact as a figure with an image or an audio player.
// alt is the description the reply gave; the stored one is the fallback.
function artifactEl(a, alt) {
  const label = artifactLabel(a, alt);
  const src = "/api/artifacts/" + a.id;
  const media = a.kind === "audio"
    ? h("audio", { class: "artifact-audio", controls: true, preload: "none", src, "aria-label": label })
    : h("img", { class: "artifact-img", src, alt: label, loading: "lazy" });
  const size = a.size >= 1048576 ? (a.size / 1048576).toFixed(1) + " MB" : Math.max(1, Math.round(a.size / 1024)) + " KB";
  return h("figure", { class: "artifact" }, media,
    h("figcaption", { class: "artifact-cap" }, label, h("span", { class: "hint" }, " (" + a.mime + ", " + size + ") "),
      h("a", { href: src, target: "_blank", rel: "noopener noreferrer" }, "Open")));
}

// artifactList draws a worker's artifacts, or nothing when it has none.
function artifactList(list) {
  return list && list.length ? h("div", { class: "artifacts" }, list.map((a) => artifactEl(a))) : null;
}

// artifactBook remembers the artifacts of one conversation, keyed by ID, so a
// marker in a reply is drawn only when the ID is known. refresh() asks the
// server again (once per unknown ID) and calls changed() when new ones arrive.
function artifactBook(convId, changed) {
  const known = new Map();
  const asked = new Set();
  let version = 0;
  async function refresh() {
    const r = await api("GET", "/api/conversations/" + convId + "/artifacts");
    if (!r.ok) return;
    let added = false;
    for (const a of r.data.artifacts || []) if (!known.has(a.id)) { known.set(a.id, a); added = true; }
    if (added) { version++; changed(); }
  }
  return {
    get version() { return version; },
    // find returns the artifact for an ID, or null (and fetches the list once if the ID is new).
    find(id) {
      const a = known.get(id);
      if (!a && !asked.has(id)) { asked.add(id); refresh(); }
      return a || null;
    },
    refresh,
  };
}
