// Falco web UI: the Skills tab of the settings screen. The list is one neat
// collection table (with a search toolbar once the list is long); clicking a
// row opens the skill's own page (#/settings/skills/<id>), which shows the
// built-in instructions and edits your own preferences in place, not in a
// modal. The card templates the assistant saved live on the Advanced tab
// (settings-advanced.js), not here.
"use strict";

// SKILLS_PAGE is where a skill's own page lives: #/settings/skills/<id>.
const SKILLS_PAGE = "#/settings/skills/";

// skillsTab lists the skills in a collection table; clicking a row opens the
// skill's own page. A search toolbar appears once the list is long enough to
// need one; it filters the loaded list, so it never fetches anything.
async function skillsTab(box) {
  const d = await loadOr(box, "/api/skills", () => skillsTab(box));
  if (!d) return;
  const skills = d.skills || [];
  const openSkill = (s) => { location.hash = SKILLS_PAGE + encodeURIComponent(s.id); };
  const q = input("search", "", { maxlength: 100, placeholder: "Search skills", "aria-label": "Search skills" });
  const listBox = h("div", {});
  // draw renders the table of the skills that match the search words, or an
  // empty state when there are none.
  const draw = () => {
    const words = q.value.trim().toLowerCase();
    const shown = skills.filter((s) => !words || (s.name || s.id).toLowerCase().includes(words));
    const table = dataTable([
      { label: "Name", cls: "main", cell: (s) => s.name || s.id },
      { label: "Version", cls: "muted", cell: (s) => s.version },
      { label: "Preferences", cell: (s) => (s.preferences && s.preferences.trim() ? pill("Customised", "info") : pill("Default")) },
      { label: "Actions", cls: "actions", cell: (s) => menuButton("more", "Actions for " + (s.name || s.id), [
        { label: "Open details", icon: "edit", onclick: () => openSkill(s) },
      ]) },
    ], shown, { caption: "Skills", onOpen: openSkill, pageSize: SETTINGS_PAGE });
    listBox.replaceChildren(shown.length ? table
      : words ? emptyState("book", "No skills match", "Try other words, or clear the search.")
      : emptyIn("book", "No skills installed", "Skills that Falco or its plugins ship with will appear here."));
  };
  q.addEventListener("input", draw);
  const head = sectionHead("Installed skills", "Open a skill to read what it does and add your own preferences.");
  fill(box, h("div", { class: "stack-lg" },
    skills.length > 5 ? h("div", { class: "toolbar", role: "search" }, h("div", { class: "grow" }, field("Search skills", q))) : null,
    h("section", { class: "section" }, head, listBox)));
  draw();
}

// skillPage is one skill's own page, #/settings/skills/<id>: the built-in
// instructions, rendered readably, and the form that edits your own
// preferences. Saving stays on the page; the back link returns to the list.
async function skillPage(box, sub) {
  const back = h("a", { class: "back", href: "#/settings/skills" }, icon("back"), h("span", {}, "All skills"));
  const d = await loadOr(box, "/api/skills", () => skillPage(box, sub));
  if (!d) return;
  const s = (d.skills || []).find((x) => x.id === sub || x.name === sub);
  if (!s) {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "This skill does not exist. It may have been removed.")));
    return;
  }
  document.title = (s.name || s.id) + " · Skills · Settings · Falco";
  const pref = textarea(s.preferences, 6, { maxlength: 8192, placeholder: "Your preferences for this skill" });
  const out = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const form = h("form", { class: "stack-lg" },
    card({ title: "Instructions", help: "The built-in text of this skill, shown as the agent reads it.", body: [renderMarkdown(s.core_text || "")] }),
    card({ title: "Your preferences",
      body: [field("Your preferences", pref, { help: "Added to this skill's instructions, for example your preferred sources or format." }), out],
      foot: [save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const r = await busy(save, "Saving…", () => api("PUT", "/api/skills/" + encodeURIComponent(s.id), { preferences: pref.value }));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    s.preferences = pref.value;
    toast("Saved. The skill uses it from the next reply.");
  });
  fill(box, h("div", { class: "stack-lg" }, back, form));
}
