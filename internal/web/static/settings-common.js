// Falco web UI: helpers shared by the settings tabs (error and empty notices,
// result slots, fact lists, the secret-key dialog). Loaded before the tab files.
"use strict";

// SETTINGS_PAGE is how many rows a settings table shows before it adds pages.
const SETTINGS_PAGE = 10;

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

// privateHost says whether a host name is on the local machine or a private network.
function privateHost(host) {
  return /^(localhost|127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|\[?::1\]?$)/.test(host) || host.endsWith(".local");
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

// loadOr fetches a path and returns data, or shows the error inside box and returns null.
async function loadOr(box, path) {
  const r = await api("GET", path);
  if (!r.ok) { box.replaceChildren(errorNote(errMsg(r))); return null; }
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

// updateInstance shows what a newer plugin version changes (new destinations and
// permissions) and moves the instance (provider, tool server, calendar or
// channel account) to it only after the user agrees. after runs once it moved.
async function updateInstance(inst, after, note) {
  const u = inst.update;
  if (u.blocked) { const msg = inst.name + " cannot update yet: " + u.blocked; if (note) failIn(note, msg); else toast(msg, "bad"); return; }
  const from = u.current ? "from version " + u.current + " " : "";
  const adds = u.adds.length ? "The new version can also: " + u.adds.join("; ") + ". Update only if you accept this." : "The new version asks for no new destinations or permissions.";
  if (!await confirmDialog("Update " + inst.name + "?", "This moves it " + from + "to version " + u.version + ". " + adds, "Update")) return;
  const r = await api("POST", "/api/instances/" + encodeURIComponent(inst.id) + "/upgrade");
  if (!r.ok) { if (note) failIn(note, errMsg(r)); else toast(errMsg(r), "bad"); return; }
  toast("Updated " + inst.name + ".");
  after();
}

// updatesNotice fills slot with a notice at the top of Settings listing every
// instance that has an update waiting, each with its own Update button. It
// shows nothing when everything is current.
async function updatesNotice(slot) {
  const r = await api("GET", "/api/updates");
  if (!slot.isConnected) return;
  if (!r.ok || !r.data.updates.length) { slot.replaceChildren(); return; }
  const rows = r.data.updates.map((u) => h("li", {}, h("span", {}, u.name + " (to version " + u.update.version + ") "),
    button("Review update", () => updateInstance({ id: u.id, name: u.name, update: u.update }, () => location.reload()), "small", { "aria-label": "Review the update for " + u.name })));
  slot.replaceChildren(h("div", { class: "notice warn", role: "status" }, h("div", {},
    h("strong", {}, r.data.updates.length === 1 ? "1 account or provider has an update waiting." : r.data.updates.length + " accounts or providers have updates waiting."),
    h("p", {}, "Older versions can miss features, such as image generation. Review what each update changes, then approve it."), h("ul", {}, rows))));
}
