// Falco web UI: shared building blocks. Plain JavaScript, no libraries and no
// network access beyond this server. All text from the server is inserted with
// textContent (never innerHTML), so model, worker and tool output cannot inject
// markup. This file has the API client and the core helpers. Components (switch, select,
// combo box, dialogs, toasts) and a safe Markdown renderer. Core pieces (element
// builder, icons, toasts, API client) are here; the rest is split into
// ui-components.js, ui-listbox.js, ui-format.js, ui-dialogs.js and ui-markdown.js.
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
  mic: "M12 2a3 3 0 0 0-3 3v6a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3zM19 10v1a7 7 0 0 1-14 0v-1M12 18v4M8 22h8",
  wave: "M3 12h2M7 8v8M11 4v16M15 7v10M19 10v4",
  plus: "M12 5v14M5 12h14",
  clip: "M21.4 11.1l-9.2 9.2a5.5 5.5 0 0 1-7.8-7.8l9.2-9.2a3.7 3.7 0 0 1 5.2 5.2l-9.2 9.2a1.8 1.8 0 0 1-2.6-2.6l8.5-8.5",
  edit: "M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z",
  trash: "M3 6h18M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6M10 11v6M14 11v6",
  retry: "M23 4v6h-6M20.5 15a9 9 0 1 1-2.1-9.4L23 10",
  copy: "M9 9h11v11H9zM5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1",
  check: "M20 6L9 17l-5-5",
  down: "M6 9l6 6 6-6",
  up: "M18 15l-6-6-6 6",
  back: "M15 18l-6-6 6-6",
  menu: "M3 12h18M3 6h18M3 18h18",
  x: "M18 6L6 18M6 6l12 12",
  sliders: "M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6",
  chat: "M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z",
  eyeOff: "M3 3l18 18M10.5 10.5a2.1 2.1 0 0 0 3 3M6 6.7a17 17 0 0 0-4 5.3s3.6 6 10 6a10 10 0 0 0 5.3-1.6M10 6.2A10 10 0 0 1 12 6c6.4 0 10 6 10 6a15 15 0 0 1-2.2 2.7",
  gear: "M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z",
  next: "M9 18l6-6-6-6",
  checks: "M2 12l5 5L17 7M12 16l1 1L22 7",
  bell: "M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9M13.7 21a2 2 0 0 1-3.4 0",
  tasks: "M9 11l3 3L22 4M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11",
  review: "M12 3l8 3v6c0 4.5-3.2 8.2-8 9-4.8-.8-8-4.5-8-9V6l8-3zM9 12l2 2 4-4",
  contacts: "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM22 21v-2a4 4 0 0 0-3-3.9M16 3.1a4 4 0 0 1 0 7.8",
  timers: "M12 22a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM12 8v4l3 2M9 2h6",
  mail: "M4 4h16a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2zM22 7l-10 7L2 7",
  inbox: "M22 12h-6l-2 3h-4l-2-3H2M5.45 5.11L2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z",
  out: "M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9",
  tool: "M14.7 6.3a4 4 0 0 0-5.4 5.4L3 18l3 3 6.3-6.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.4-.6-.6-2.4z",
  info: "M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20zM12 16v-5M12 8h.01",
  alert: "M12 3l10 18H2L12 3zM12 10v5M12 18h.01",
  hand: "M18 11V6a2 2 0 0 0-4 0M14 10V4a2 2 0 0 0-4 0v2M10 10.5V6a2 2 0 0 0-4 0v8M18 8a2 2 0 1 1 4 0v6a8 8 0 0 1-8 8h-2c-2.8 0-4.5-.86-6-2.34l-3.6-3.6a2 2 0 0 1 2.83-2.82L7 15",
  userplus: "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM19 8v6M22 11h-6",
  userminus: "M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM22 11h-6",
  layers: "M12 2l10 5-10 5L2 7l10-5zM2 17l10 5 10-5M2 12l10 5 10-5",
  search: "M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16zM21 21l-4.3-4.3",
  bot: "M12 8V4H8M4 8h16a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2v-8a2 2 0 0 1 2-2zM2 14h2M20 14h2M15 13v2M9 13v2",
  chip: "M6 6h12v12H6zM9 9h6v6H9zM9 1v3M15 1v3M9 20v3M15 20v3M20 9h3M20 14h3M1 9h3M1 14h3",
  calendar: "M19 4H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2V6a2 2 0 0 0-2-2zM16 2v4M8 2v4M3 10h18",
  globe: "M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20zM2 12h20M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z",
  plug: "M12 22v-5M9 8V2M15 8V2M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8z",
  book: "M2 3h6a4 4 0 0 1 4 4v14a3 3 0 0 0-3-3H2zM22 3h-6a4 4 0 0 0-4 4v14a3 3 0 0 1 3-3h7z",
  pilot: "M3 11l19-9-9 19-2-8-8-2z",
  more: "M12 12h.01M19 12h.01M5 12h.01",
  folder: "M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z",
  fileAccounts: "M5 3h10l4 4v14H5zM15 3v5h4M8 12h8M8 16h8",
  library: "M4 3v18M9 3v18M14.5 4.5l4.2 16.7M2 21h20",
  chart: "M18 20V10M12 20V4M6 20v-6",
  speaker: "M11 5L6 9H2v6h4l5 4V5zM15.5 8.5a5 5 0 0 1 0 7M19 5a10 10 0 0 1 0 14",
  download: "M12 3v12M7 10l5 5 5-5M5 21h14",
  expand: "M15 3h6v6M9 21H3v-6M21 3l-7 7M3 21l7-7",
  help: "M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20zM9.2 9a2.8 2.8 0 0 1 5.5.7c0 1.8-2.7 2.3-2.7 3.8M12 17h.01",
  code: "M8 6l-6 6 6 6M16 6l6 6-6 6",
  archive: "M3 3h18v4H3zM5 7v14h14V7M10 11h4",
  bookmark: "M6 3h12v18l-6-4-6 4z",
  server: "M3 4h18v6H3zM3 14h18v6H3zM7 7h.01M7 17h.01",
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

// relTime renders a timestamp as a short "5 min ago" style label. Future
// timestamps read "in 5 min" instead, so an expiry never looks already passed.
function relTime(iso) {
  const t = Date.parse(iso);
  if (!t) return "";
  const s = (Date.now() - t) / 1000;
  const a = Math.abs(s);
  const pre = s < 0 ? "in " : "";
  const post = s < 0 ? "" : " ago";
  if (a < 60) return s < 0 ? "in under a minute" : "just now";
  if (a < 3600) return pre + Math.floor(a / 60) + " min" + post;
  if (a < 86400) return pre + Math.floor(a / 3600) + " h" + post;
  if (a < 86400 * 7) return pre + Math.floor(a / 86400) + " d" + post;
  return new Date(t).toLocaleDateString();
}

// reloadPage reloads the app; kept as its own name so tests can stub it.
function reloadPage() { location.reload(); }

// restartFalco asks the owner to confirm, posts the restart request and then
// watches /api/status until a NEW process answers — its "started" time changes
// — or the session is gone (an applied restore invalidates it), then reloads.
// The old process keeps answering while it drains, so only a changed started
// time (or a 401) means the restart actually happened. If no new process
// answers within the deadline, the page says how to start Falco again.
// opts carries pollMs and deadlineMs; tests shrink them.
async function restartFalco(reason, opts) {
  opts = opts || {};
  const pollMs = opts.pollMs || 400, deadlineMs = opts.deadlineMs || 45000;
  if (!await confirmDialog("Restart Falco", (reason ? reason + " " : "") + "Running work gets a short grace period; then Falco stops and starts itself again.", "Restart now", false)) return;
  const before = await api("GET", "/api/status");
  const seen = before.ok ? before.data.started : "";
  if (!seen) { toast(before.ok ? "Could not read the server state." : errMsg(before), "bad"); return; }
  const r = await api("POST", "/api/restart", {});
  if (!r.ok) { toast(errMsg(r), "bad"); return; }
  fill(document.body, emptyState("retry", "Falco is restarting…", "This page reloads when Falco is back."));
  const deadline = Date.now() + deadlineMs;
  for (;;) {
    await new Promise((res) => setTimeout(res, pollMs));
    if (Date.now() > deadline) {
      fill(document.body, emptyState("alert", "Falco did not come back", "Start it the way you usually do — the same command or icon as today — then reload this page."));
      return;
    }
    let res = null;
    try { res = await fetch("/api/status", { headers: { "X-Falco-Request": "1" }, credentials: "same-origin" }); } catch (e) { continue; }
    // A 401 means the new process is up but the session did not survive (an
    // applied restore brings an older database); the reload sends the owner
    // to log in.
    if (res.status === 401) { reloadPage(); return; }
    if (!res.ok) continue;
    let data = {};
    try { data = await res.json(); } catch (e) { continue; }
    if (data.started && data.started !== seen) { reloadPage(); return; }
  }
}

// slugify turns a display name into a provider or server id.
function slugify(name) {
  const s = name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40);
  return s || "item";
}

// ---- API client ----------------------------------------------------------

// api calls the server and returns {ok, status, data}. Non-JSON error bodies
// are wrapped as {error}. A 401 outside the auth routes sends the user to log in.
// With rawType set, body is sent as is (for example a zip file) with that Content-Type.
async function api(method, path, body, rawType) {
  const headers = { "X-Falco-Request": "1" };
  if (csrf) headers["X-Falco-CSRF"] = csrf;
  const opts = { method, headers, credentials: "same-origin" };
  if (body !== undefined) {
    headers["Content-Type"] = rawType || "application/json";
    opts.body = rawType ? body : JSON.stringify(body);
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
