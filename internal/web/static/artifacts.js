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
// Images carry their controls over the top-right corner; audio's caption
// line ends in plain Download and Save to Library actions, so nothing sits on
// its own row below the player. Saving copies the bytes into the Library and
// happens only when the user asks: nothing is preserved automatically.
function artifactEl(a, alt) {
  const label = artifactLabel(a, alt);
  const src = "/api/artifacts/" + a.id;
  const save = () => saveToLibrary("/api/artifacts/" + a.id + "/library", label);
  const cap = () => h("figcaption", { class: "artifact-cap" }, h("span", { class: "artifact-text" }, label), h("span", { class: "hint artifact-meta" }, artifactMeta(a)));
  if (a.kind === "audio") {
    const caption = cap();
    caption.append(artifactDownloadLink(a, label));
    caption.append(h("button", { class: "btn small ghost", type: "button", onclick: save, "aria-label": "Save to Library " + label }, "Save to Library"));
    return h("figure", { class: "artifact" }, h("audio", { class: "artifact-audio", controls: true, preload: "none", src, "aria-label": label }), caption);
  }
  const img = h("img", { class: "artifact-img", src, alt: label, loading: "lazy" });
  // The controls sit over the top-right corner of the image.
  const bar = h("div", { class: "artifact-bar" },
    iconButton("expand", "View larger", () => artifactViewer(a, label), "artifact-btn"),
    iconButton("bookmark", "Save to Library", save, "artifact-btn"),
    artifactDownload(a, label));
  return h("figure", { class: "artifact" }, h("div", { class: "artifact-frame" }, img, bar), cap());
}

// saveToLibrary asks the server to copy an object's bytes (an attachment or a
// generated image or audio file) into the Library, then says what happened.
// Nothing is preserved automatically: this only runs when the user presses the
// Save to Library control in the chat view.
async function saveToLibrary(url, label) {
  const r = await api("POST", url);
  if (!r.ok) { toast(errMsg(r), "bad"); return; }
  toast(r.data && r.data.duplicate ? "Already in the Library." : "Saved " + label + " to the Library.");
}

// artifactMeta is the small "type, size" text under a caption.
function artifactMeta(a) {
  const size = a.size >= 1048576 ? (a.size / 1048576).toFixed(1) + " MB" : Math.max(1, Math.round(a.size / 1024)) + " KB";
  return a.mime + ", " + size;
}

// artifactName is the file name offered when saving: a short ID plus an
// extension from the type, so saved files open in the right app. It matches the
// name the server puts in Content-Disposition.
function artifactName(a) {
  const sub = (a.mime.split("/")[1] || "").replace(/[^a-z0-9]/gi, "").slice(0, 8);
  const ext = ({ mpeg: "mp3", jpeg: "jpg" })[sub] || sub || "bin";
  return "falco-" + a.id.slice(0, 8) + "." + ext;
}

// artifactDownload is a download link styled as an icon button, for the image
// overlay and the viewer. The file is served from the same origin, so the
// browser saves it instead of opening it.
function artifactDownload(a, label) {
  return h("a", { class: "icon-btn artifact-btn", href: "/api/artifacts/" + a.id, download: artifactName(a), title: "Download", "aria-label": "Download " + label }, icon("download"));
}

// artifactDownloadLink is the audio caption's download: a plain text link at
// the end of the metadata line.
function artifactDownloadLink(a, label) {
  return h("a", { class: "artifact-dl", href: "/api/artifacts/" + a.id, download: artifactName(a), "aria-label": "Download " + label }, "Download");
}

// artifactViewer shows an image large, in a modal over the page.
function artifactViewer(a, label) {
  return openDialog("Generated image", (done) => h("div", { class: "dialog-body artifact-view" },
    h("img", { class: "artifact-large", src: "/api/artifacts/" + a.id, alt: label }),
    h("p", { class: "artifact-cap" }, label, h("span", { class: "hint artifact-meta" }, artifactMeta(a))),
    dialogFoot(h("a", { class: "btn", href: "/api/artifacts/" + a.id, download: artifactName(a) }, icon("download"), h("span", {}, "Download")),
      button("Close", () => done(null), "primary"))), true);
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
