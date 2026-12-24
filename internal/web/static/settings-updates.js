// Falco web UI: plugin updates. The update review dialog and the notice at the
// top of Settings that lists every provider, tool server, calendar or channel
// account whose plugin has a newer version waiting.
"use strict";

// versionChange shows "1.3.0 → 1.6.1" as two version chips with an arrow, so
// the move is readable at a glance. An unknown current version is said in
// words beside the arrow, never as a word inside a version chip.
function versionChange(u) {
  return h("div", { class: "version-change", role: "group", "aria-label": "Version change" },
    u.current ? h("span", { class: "version-chip" }, u.current) : h("span", { class: "hint" }, "Current version unknown"),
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
// started. An update that asks for new access focuses Cancel rather than
// Update, so the extra access gets a conscious yes. A failure inside the
// dialog appears next to the button; a failure after the dialog was closed
// goes to note, the caller's slot, when one is given. after runs once it moved.
async function updateInstance(inst, after, note) {
  const u = inst.update;
  const moved = await openDialog("Update " + inst.name, (close) => {
    const out = slotEl();
    const consent = u.adds.length > 0;
    const go = button("Update", async () => {
      const r = await busy(go, "Updating…", () => api("POST", "/api/instances/" + encodeURIComponent(inst.id) + "/upgrade"));
      if (r.ok) { close(true); return; }
      // The dialog may have been closed while the request ran; the failure
      // then goes to the caller's note slot, or to a toast when there is none.
      const msg = errMsg(r);
      if (out.isConnected) setSlot(out, errorNote(msg));
      else if (note) setSlot(note, errorNote(msg));
      else toast(msg, "bad");
    }, "primary", consent ? null : { autofocus: true });
    if (u.blocked) {
      return h("div", { class: "dialog-body" }, versionChange(u),
        h("div", { class: "notice bad", role: "alert" }, h("div", {}, h("strong", {}, "This update cannot be applied yet"), h("p", {}, u.blocked))),
        dialogFoot(button("Close", () => close(null), "ghost")));
    }
    return h("div", { class: "dialog-body" },
      h("p", { class: "hint" }, "Newer plugin versions can add features. Review what this one changes before you approve it."),
      versionChange(u), updateChanges(u), out,
      dialogFoot(button("Cancel", () => close(null), "ghost", consent ? { autofocus: true } : null), go));
  });
  if (!moved) return;
  toast("Updated " + inst.name + ".");
  after();
}

// updatesNotice fills slot with a compact notice at the top of Settings: a
// one-line summary of the instances that have an update waiting, each with a
// Review button. With more than two updates the rows wait behind a fold, so
// the banner never pushes the tab's content below the fold. It shows nothing
// when everything is current. A failed check shows an inline error with Retry
// instead, so a failure never looks like "no updates waiting".
async function updatesNotice(slot) {
  const r = await api("GET", "/api/updates");
  if (!slot.isConnected) return;
  if (!r.ok) {
    const retry = button("Retry", () => { retry.disabled = true; updatesNotice(slot); }, "small", { "aria-label": "Retry checking for updates" });
    slot.replaceChildren(h("div", { class: "notice bad", role: "alert" },
      h("div", {}, h("strong", {}, "Could not check for updates"), h("p", {}, errMsg(r))),
      h("div", { class: "row" }, retry)));
    return;
  }
  if (!r.data.updates.length) { slot.replaceChildren(); return; }
  const list = r.data.updates;
  const rows = list.map((u) => h("li", {},
    h("span", { class: "update-name" }, u.name),
    versionChange(u.update),
    button("Review", () => updateInstance({ id: u.id, name: u.name, update: u.update }, () => {
      // Refresh in place instead of reloading the page: re-run the check and
      // redraw the current tab (route rebuilds the settings view, which runs
      // updatesNotice again on its own slot).
      updatesNotice(slot);
      route();
    }), "small", { "aria-label": "Review the update for " + u.name })));
  const summary = h("div", { class: "notice warn update-notice", role: "status" },
    h("strong", {}, list.length === 1 ? "1 update is waiting" : list.length + " updates are waiting"),
    h("p", {}, "Review what each plugin update changes before applying it."));
  if (list.length > 2) {
    summary.append(h("details", { class: "fold" },
      h("summary", {}, "Review all " + list.length + " updates"),
      h("ul", { class: "update-rows" }, rows)));
  } else {
    summary.append(h("ul", { class: "update-rows" }, rows));
  }
  slot.replaceChildren(summary);
}
