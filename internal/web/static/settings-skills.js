// Falco web UI: the Skills tab of the settings screen. The card templates the
// assistant saved live on the Advanced tab (settings-advanced.js), not here.
"use strict";

// skillsTab lists the skills in a table; each opens a dialog with the
// built-in text and a box for your own preferences.
async function skillsTab(box) {
  const d = await loadOr(box, "/api/skills");
  if (!d) return;

  // draw renders the table, or an empty state when there are no skills.
  const draw = () => {
    const table = dataTable([
      { label: "Name", cls: "main", cell: (s) => s.name || s.id },
      { label: "Version", cls: "muted", cell: (s) => s.version },
      { label: "Preferences", cell: (s) => (s.preferences && s.preferences.trim() ? pill("Customised", "info") : pill("Default")) },
    ], d.skills, { caption: "Skills", onOpen: edit, pageSize: SETTINGS_PAGE });
    fill(box, h("div", { class: "stack-lg" },
      card({ title: "Installed skills", hint: "Open a skill to read what it does and add your own preferences.", flush: true,
        body: d.skills.length ? table : emptyIn("book", "No skills installed", "Skills that Falco or its plugins ship with will appear here.") })));
  };

  // edit opens one skill: its built-in text (collapsed) and an editable preferences box.
  async function edit(s) {
    const done = await openDialog(s.name || s.id, (close) => {
      const pref = textarea(s.preferences, 4, { maxlength: 8192, placeholder: "Your preferences for this skill" });
      const out = slotEl();
      const save = h("button", { type: "submit", class: "btn primary" }, "Save");
      const f = h("form", { class: "dialog-body" },
        h("details", { class: "fold" }, h("summary", {}, "What this skill does"), renderMarkdown(s.core_text)),
        field("Your preferences", pref, "Added to this skill's instructions, for example your preferred sources or format."), out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        const r = await busy(save, "Saving…", () => api("PUT", "/api/skills/" + encodeURIComponent(s.id), { preferences: pref.value }));
        if (r.ok) { s.preferences = pref.value; close(true); } else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Saved. The skill uses it from the next reply."); draw(); }
  }
  draw();
}
