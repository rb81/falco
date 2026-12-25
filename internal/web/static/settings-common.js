// Falco web UI: helpers shared by the settings tabs (error and empty notices,
// result slots, fact lists, the secret-key dialog). Loaded before the tab files.
"use strict";

// SETTINGS_PAGE is how many rows a settings table shows before it adds pages.
const SETTINGS_PAGE = 10;

// settingsHeadSlot is the row in the open tab's page head where the tab's own
// main action goes (its "Add …" button). settingsView (settings.js) fills it
// while a tab is open; a tab calls setSettingsHeadAction during its build to
// place its action. It lives here so every tab file can use it.
let settingsHeadSlot = null;
function setSettingsHeadAction(...nodes) {
  if (settingsHeadSlot) settingsHeadSlot.replaceChildren(...nodes.flat().filter(Boolean));
}

// errorNote builds an inline error notice that screen readers announce at once.
function errorNote(msg) { return h("p", { class: "notice bad", role: "alert" }, msg); }

// slotEl makes an empty area for results and notices. It stays hidden until it
// has content, so an empty area never adds an extra gap inside a card or dialog.
function slotEl() { return h("div", { class: "stack", "aria-live": "polite", hidden: true }); }

// setSlot fills a slot with content, or hides it again when given nothing.
function setSlot(slot, ...kids) {
  slot.replaceChildren(...kids.flat(Infinity).filter(Boolean));
  slot.hidden = !slot.childNodes.length;
}

// failIn shows a failed action as an inline error in a slot and also as a toast,
// because a long page may have scrolled the notice out of view.
function failIn(slot, msg) {
  setSlot(slot, errorNote(msg));
  toast(msg, "bad");
}

// emptyIn builds an empty state with the add button inside it, if there is one.
function emptyIn(iconName, title, text, action) {
  const e = emptyState(iconName, title, text);
  if (action) e.append(action);
  return e;
}

// emptyCard is a card that holds only an empty state, for a list with no items yet.
function emptyCard(iconName, title, text, action) {
  return h("section", { class: "card" }, h("div", { class: "card-body" }, emptyIn(iconName, title, text, action)));
}

// settingsFacts builds an aligned block of label and value pairs.
function settingsFacts(rows) {
  return h("dl", { class: "facts" }, rows.map(([k, v]) => [h("dt", {}, k), h("dd", {}, v)]));
}

// noticeEls draws the notices an adapter put on its page. The text comes from
// the adapter (the server), never from a plugin, and goes in as plain text. A
// link only points inside the app.
function noticeEls(list) {
  return (list || []).map((n) => h("div", { class: "notice " + (n.level === "warn" ? "warn" : "info"), role: "status" },
    h("div", {}, h("strong", {}, n.title), h("p", {}, n.text)),
    n.link && /^#\//.test(n.link.href) ? h("div", { class: "row" }, h("a", { class: "btn", href: n.link.href }, n.link.label)) : null));
}

// adapterNotices fetches the current notices of one adapter page, or none if
// the page cannot be loaded.
async function adapterNotices(id) {
  const r = await api("GET", "/api/adapters");
  const page = r.ok ? (r.data.adapters || []).find((a) => a.id === id) : null;
  return page ? page.notices || [] : [];
}

// privateHost says whether a host name is on the local machine or a private
// network. Every alternative is fully anchored: a public name that merely
// starts like a private one (localhost.evil.com, 10.anything.com) must not
// match, because the answer sets the allow_private_network flag sent to the
// server.
function privateHost(host) {
  return /^(localhost|127\.\d{1,3}\.\d{1,3}\.\d{1,3}|10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}|\[?::1\]?)$/.test(host) || host.endsWith(".local");
}

// trustBox is the "I trust this address" checkbox. set() changes its sentence.
function trustBox(text) {
  const ok = checkbox("", false);
  const note = h("span", {});
  ok.el.querySelector("span").replaceWith(note);
  note.textContent = text;
  return { el: ok.el, box: ok.box, set: (t) => { note.textContent = t; } };
}

// keyDialog asks for a new API key. It resolves with "set:<key>", "clear" (when
// canClear is true and the user removes the key) or null. Remove key sits far left.
function keyDialog(name, canClear, hint) {
  return openDialog("Key for " + name, (close) => {
    const key = input("password", "", { autocomplete: "new-password", placeholder: "Paste a key" });
    const f = h("form", { class: "dialog-body" }, field("API key", key, hint),
      dialogFoot(canClear ? [button("Remove key", () => close("clear"), "ghost danger"), h("span", { class: "spacer" })] : null,
        button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save key")));
    f.addEventListener("submit", (e) => { e.preventDefault(); if (key.value) close("set:" + key.value); });
    return f;
  });
}

// Settings pages show ONE load-failure box per page (docs/design-language.md,
// "Settings pages: one error box per page"). The shell registers the slot, the
// page reload and the content the box replaces with setSettingsErrorSlot; tabs
// report failures with settingsLoadError instead of rendering their own
// notices, so a dead server never stacks boxes.
let settingsErrSlot = null;
let settingsErrWhat = "";
let settingsErrReason = "";
let settingsReload = null;
let settingsErrContent = null;

// setSettingsErrorSlot registers the page's error slot, its reload (re-running
// the tab build) and the content hidden while the box shows (one element or an
// array), clearing the slot and revealing the content for a new attempt.
function setSettingsErrorSlot(slot, reload, content) {
  settingsErrSlot = slot;
  settingsErrWhat = "";
  settingsErrReason = "";
  settingsReload = reload;
  settingsErrContent = content || null;
  slot.replaceChildren();
  showSettingsContent();
}

// clearSettingsErrorSlot detaches the slot when the settings view closes.
function clearSettingsErrorSlot() {
  settingsErrSlot = null;
  settingsReload = null;
  settingsErrContent = null;
}

// showSettingsContent reveals the content hidden behind the error box.
function showSettingsContent() {
  if (!settingsErrContent) return;
  for (const el of [settingsErrContent].flat()) el.hidden = false;
}

// hideSettingsContent hides the page content below the error box. The box
// replaces the page, so a half-rendered tab — a form with no data, an empty
// section — never shows under it (docs/design-language.md).
function hideSettingsContent() {
  if (!settingsErrContent) return;
  for (const el of [settingsErrContent].flat()) el.hidden = true;
}

// settingsLoadError reports a failed load into the page's single error slot.
// The first failure renders the full notice — subject, reason, and a Retry
// that reloads the whole page — and hides the page content below the box. A
// later failure with the same reason is ignored; one with a different reason
// is appended as a compact line without a button. Without a registered slot
// (tabs built outside the shell, as in tests) it does nothing.
function settingsLoadError(what, reason) {
  if (!settingsErrSlot) return;
  let box = settingsErrSlot.firstChild;
  if (!box) {
    const retry = button("Retry", async () => {
      retry.disabled = true;
      try { if (settingsReload) await settingsReload(); } finally { retry.disabled = false; }
    }, "small");
    settingsErrWhat = what;
    settingsErrReason = reason;
    settingsErrSlot.replaceChildren(h("div", { class: "notice bad", role: "alert" },
      h("div", {}, h("strong", {}, "Could not load " + what + "."), h("p", {}, reason)),
      h("div", { class: "row" }, retry)));
    hideSettingsContent();
    return;
  }
  if (reason === settingsErrReason) return;
  let lines = box.querySelector(".err-lines");
  if (!lines) {
    lines = h("div", { class: "err-lines stack" });
    box.insertBefore(lines, box.querySelector(".row"));
  }
  lines.append(h("p", { class: "hint" }, "Also could not load " + what + "."));
}

// settingsLoadClear clears the page's error slot after the subject it names
// loads successfully (a refresh that recovers), but only when that subject
// heads the slot; a slot headed by another subject keeps its notice. Clearing
// reveals the page content again.
function settingsLoadClear(what) {
  if (!settingsErrSlot || settingsErrWhat !== what) return;
  settingsErrSlot.replaceChildren();
  settingsErrWhat = "";
  settingsErrReason = "";
  showSettingsContent();
}

// loadOr fetches one GET and answers its data. On failure it clears the box
// and reports into the page's error slot (unless optional, for data the page
// can degrade without, which fails silently), then answers null.
async function loadOr(box, path, optional) {
  const r = await api("GET", path);
  if (!r.ok) {
    if (!optional) { box.replaceChildren(); settingsLoadError("this page", errMsg(r)); }
    return null;
  }
  return r.data;
}

// rawDataTab shows a settings page's stored data as JSON for power users.
// Secrets such as API keys are never part of it; only whether one is saved.
async function rawDataTab(box, tab) {
  const d = await loadOr(box, tab.raw);
  if (!d) return;
  box.replaceChildren(card({
    title: "Raw data",
    hint: "The data behind this page, exactly as Falco stores it. This is read-only and meant for troubleshooting or scripting. API keys are never included.",
    body: [codeBlock(JSON.stringify(d, null, 2), "json"), h("p", { class: "hint" }, "Endpoint: " + tab.raw)],
  }));
}

// updatePill marks an instance whose plugin has a newer version waiting. It is
// empty for a current instance, so it can sit in any status cell.
function updatePill(inst) {
  if (!inst.update) return null;
  return pill(inst.update.blocked ? "Update blocked" : "Update available", "warn");
}

// dataPanel fetches the data facts of an instance and resolves to the body
// rows and foot buttons for the card that shows them, or to null when the
// plugin declares no records (or the fetch failed — the facts are optional
// information, so a failure stays quiet). The Clear data action sits in the
// returned foot, far left as a ghost danger button, and is confirmed.
async function dataPanel(instanceId, name) {
  const url = "/api/instances/" + encodeURIComponent(instanceId) + "/records";
  const slot = slotEl();
  const note = slotEl();
  // draw fetches the facts and fills the slot; it resolves to the data or to
  // null when the plugin declares no records.
  const draw = async () => {
    const r = await api("GET", url);
    if (!r.ok || !r.data.declared) { setSlot(slot); return null; }
    const d = r.data;
    const full = d.quota_bytes > 0 && d.used_bytes >= d.quota_bytes;
    setSlot(slot, h("p", { class: "hint" }, h("strong", {}, "Data")),
      settingsFacts([
        ["Records", String(d.records)],
        ["Space used", fmtBytes(d.used_bytes) + " of " + fmtBytes(d.quota_bytes)],
        ["Agent can search", d.searchable.length ? d.searchable.join(", ") : "Nothing"],
        ["Private to the plugin", d.private.length ? d.private.join(", ") : "Nothing"]]),
      h("progress", { max: String(d.quota_bytes), value: String(Math.min(d.used_bytes, d.quota_bytes)), "aria-label": "Space used by " + name }),
      full ? h("p", { class: "notice warn", role: "status" }, "The space is full. The plugin cannot store more until you clear data.") : null,
      note);
    return d;
  };
  if (!await draw()) return null;
  const clear = button("Clear data", async () => {
    if (!await confirmDialog("Clear the data of " + name + "?", "Every record it stored is deleted, and the agent can no longer search it. The plugin and its settings stay. This cannot be undone.", "Clear data", true)) return;
    const c = await api("DELETE", url);
    if (!c.ok) { failIn(note, errMsg(c)); return; }
    toast("Data cleared.");
    await draw();
  }, "ghost danger", { "aria-label": "Clear the data of " + name });
  return { body: [slot], foot: [clear, h("span", { class: "spacer" })] };
}
