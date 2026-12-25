// Falco web UI: plugin updates. The update review page and the notice at the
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

// updateReturnTo remembers where an update review was opened from, so the
// review page can send the reader back there after updating or cancelling.
let updateReturnTo = "#/settings";

// openUpdateReview opens the update review page for one instance, remembering
// the current address as the way back.
function openUpdateReview(instanceID) {
  updateReturnTo = location.hash || "#/settings";
  location.hash = "#/settings/updates/" + encodeURIComponent(instanceID);
}

// updateReviewPage reviews a waiting plugin update on its own page
// (#/settings/updates/<instance id>): the version change, what the new
// version asks for, and the Update action. A blocked update is explained and
// cannot be started. An update that asks for new access focuses the way back
// rather than Update, so the extra access gets a conscious yes. Updating or
// cancelling returns to where the review was opened from; a failure stays
// inline next to the button.
async function updateReviewPage(root, id) {
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  const backHash = updateReturnTo || "#/settings";
  const back = h("a", { class: "back", href: backHash }, icon("back"), h("span", {}, "Back"));
  const r = await api("GET", "/api/updates");
  const found = r.ok ? (r.data.updates || []).find((u) => String(u.id) === String(id)) : null;
  if (!found) {
    page.replaceChildren(back, h("p", { class: "notice " + (r.ok ? "warn" : "bad"), role: r.ok ? "status" : "alert" },
      r.ok ? "This update is no longer waiting. It may have been applied or withdrawn." : errMsg(r)));
    return () => {};
  }
  const u = found.update;
  document.title = "Update " + found.name + " · Settings · Falco";
  const slot = slotEl();
  const consent = u.adds.length > 0;
  const go = button("Update", async () => {
    const res = await busy(go, "Updating…", () => api("POST", "/api/instances/" + encodeURIComponent(found.id) + "/upgrade"));
    if (res.ok) { toast("Updated " + found.name + "."); location.hash = backHash; return; }
    failIn(slot, errMsg(res));
  }, "primary");
  const cancel = button("Cancel", () => { location.hash = backHash; }, "ghost");
  const body = u.blocked
    ? [versionChange(u),
      h("div", { class: "notice bad", role: "alert" }, h("div", {}, h("strong", {}, "This update cannot be applied yet"), h("p", {}, u.blocked)))]
    : [h("p", { class: "hint" }, "Newer plugin versions can add features. Review what this one changes before you approve it."),
      versionChange(u), updateChanges(u), slot];
  page.replaceChildren(back,
    pageHead("Update " + found.name, "Review what this plugin update changes before applying it.", null),
    card({ title: found.name,
      body,
      foot: u.blocked ? [h("span", { class: "spacer" }), cancel] : [h("span", { class: "spacer" }), cancel, go] }));
  // Focus follows the old dialog: the way back when new access is asked for,
  // Update otherwise, so the extra access never gets a careless yes.
  if (!u.blocked) setTimeout(() => (consent ? cancel : go).focus(), 0);
  return () => {};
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
    button("Review", () => openUpdateReview(u.id), "small", { "aria-label": "Review the update for " + u.name })));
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
