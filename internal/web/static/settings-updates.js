// Falco web UI: plugin updates. The update review dialog and the notice at the
// top of Settings that lists every provider, tool server, calendar or channel
// account whose plugin has a newer version waiting.
"use strict";

// versionChange shows "1.3.0 → 1.6.1" as two version chips with an arrow, so
// the move is readable at a glance. An unknown current version shows "older".
function versionChange(u) {
  return h("div", { class: "version-change", role: "group", "aria-label": "Version change" },
    h("span", { class: "version-chip" }, u.current || "older"),
    h("span", { class: "version-arrow", "aria-hidden": "true" }, "→"),
    h("span", { class: "version-chip new" }, u.version));
}

// updateChanges explains what the new version asks for: a warning with a list
// when it adds destinations or permissions, or a calm note when it adds none.
function updateChanges(u) {
  if (!u.adds.length) {
    return h("div", { class: "notice ok" }, h("div", {}, h("strong", {}, "No new access"), h("p", {}, "This version asks for no new destinations or permissions.")));
  }
  return h("div", { class: "notice warn" }, h("div", {},
    h("strong", {}, "This version asks for more access"),
    h("ul", { class: "update-list" }, u.adds.map((a) => h("li", {}, a))),
    h("p", {}, "Update only if you accept this.")));
}

// updateInstance reviews a newer plugin version and moves the instance to it
// only after the user agrees. A blocked update is explained and cannot be
// started. note, when given, shows a failure after the dialog closed; inside
// the dialog a failure appears next to the button. after runs once it moved.
async function updateInstance(inst, after, note) {
  const u = inst.update;
  const moved = await openDialog("Update " + inst.name, (close) => {
    const out = slotEl();
    const go = button("Update", async () => {
      const r = await busy(go, "Updating…", () => api("POST", "/api/instances/" + encodeURIComponent(inst.id) + "/upgrade"));
      if (r.ok) { close(true); return; }
      setSlot(out, errorNote(errMsg(r)));
    }, "primary", { autofocus: true });
    if (u.blocked) {
      return h("div", { class: "dialog-body" }, versionChange(u),
        h("div", { class: "notice bad", role: "alert" }, h("div", {}, h("strong", {}, "This update cannot be applied yet"), h("p", {}, u.blocked))),
        dialogFoot(button("Close", () => close(null), "ghost")));
    }
    return h("div", { class: "dialog-body" },
      h("p", { class: "hint" }, "Newer plugin versions can add features. Review what this one changes before you approve it."),
      versionChange(u), updateChanges(u), out,
      dialogFoot(button("Cancel", () => close(null), "ghost"), go));
  });
  if (!moved) return;
  toast("Updated " + inst.name + ".");
  after();
}

// updatesNotice fills slot with a notice at the top of Settings listing every
// instance that has an update waiting, each with a Review button. It shows
// nothing when everything is current.
async function updatesNotice(slot) {
  const r = await api("GET", "/api/updates");
  if (!slot.isConnected) return;
  if (!r.ok || !r.data.updates.length) { slot.replaceChildren(); return; }
  const list = r.data.updates;
  const rows = list.map((u) => h("li", {},
    h("span", { class: "update-name" }, u.name),
    versionChange(u.update),
    button("Review", () => updateInstance({ id: u.id, name: u.name, update: u.update }, () => location.reload()), "small", { "aria-label": "Review the update for " + u.name })));
  slot.replaceChildren(h("div", { class: "notice warn update-notice", role: "status" },
    h("strong", {}, list.length === 1 ? "1 update is waiting" : list.length + " updates are waiting"),
    h("p", {}, "Older versions can miss features, such as image generation. Review what each update changes, then approve it."),
    h("ul", { class: "update-rows" }, rows)));
}
