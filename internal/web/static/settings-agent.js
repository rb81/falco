// Falco web UI: the Agent tab of the settings screen.
"use strict";

// agentTab edits the agent's name, description, personality and general instructions.
// One card holds the whole profile: Identity, Behaviour and Time and place are
// bordered groups inside it (the .group pattern), and the single Save changes
// sits in the card's own foot, so it is unmistakable that one save keeps every
// group in step (the server saves all texts in one transaction and accepts no
// partial update). Explanations sit in help tooltips beside the labels,
// keeping the form scannable.
async function agentTab(box) {
  const d = await loadOr(box, "/api/instructions");
  if (!d) return;
  const name = input("text", d.agent_name, { maxlength: 80, placeholder: "Falco" });
  const desc = textarea(d.agent_description, 3, { maxlength: 500, placeholder: "What this agent is for, in a sentence or two" });
  const pers = textarea(d.personality, 6, { maxlength: 16384, placeholder: "How the agent should sound and behave" });
  const gen = textarea(d.general_instructions, 8, { maxlength: 12288, placeholder: "Standing rules it should always follow" });
  const browserZone = (() => { try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (e) { return ""; } })();
  const zones = (typeof Intl.supportedValuesOf === "function") ? Intl.supportedValuesOf("timeZone") : [];
  // Timezone is a combo like Location: pick a zone from the list or type one.
  const tz = combo(d.timezone || browserZone, { maxlength: 64, placeholder: "Europe/London", "aria-label": "Timezone" });
  tz.setOptions(zones.map((z) => ({ value: z, label: z })));
  // Location is picked from a bundled list of places; any other short text may still be typed.
  const loc = combo(d.location, { maxlength: 200, placeholder: "Choose or type a city", "aria-label": "Location" });
  loadOr(h("div"), "/api/places", true).then((p) => { if (p) loc.setOptions(p.places.map((x) => ({ value: x, label: x }))); });
  const out = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const form = h("form", {},
    card({ title: "Your agent",
      hint: "Name, behaviour, time and place save together with one Save changes.",
      body: [
        h("fieldset", { class: "group" }, h("legend", {}, "Identity"),
          field("Name", name, { help: "Shown in the chat. The agent also uses it to introduce itself." }),
          field("Description", desc, { help: "What this agent is for. It is shown to you and passed to the agent as background." })),
        h("fieldset", { class: "group" }, h("legend", {}, "Behaviour"),
          field("Personality", pers, { help: "How it should sound, for example brief and direct, or warm and detailed." }),
          field("Standing rules", gen, { help: "Things it should always or never do, for example “Ask before deleting anything”." })),
        h("fieldset", { class: "group" }, h("legend", {}, "Time and place"),
          h("div", { class: "form-grid" },
            field("Timezone", tz.el, { help: "A name such as Europe/London, sent with every request so “today” means the right thing. Starts as your browser’s zone." }),
            field("Location", loc.el, { help: "Optional. Pick a place from the list or type your own; a city and country help with searches and local questions." }))),
        out],
      foot: [save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const r = await busy(save, "Saving…", () => api("PUT", "/api/instructions", {
      personality: pers.value, general_instructions: gen.value, agent_name: name.value.trim(), agent_description: desc.value.trim(),
      timezone: tz.value.trim(), location: loc.value.trim() }));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    agentName = name.value.trim() || "Falco";
    toast("Saved. New chats and replies use it now.");
  });
  box.replaceChildren(form, await thoughtsCard(), await backOfficeCard());
}

// backOfficeCard is the switch for showing the Back Office workspace in the
// chat list. It saves as soon as the switch moves, like the thinking switch.
async function backOfficeCard() {
  const wrap = h("div", {});
  // draw fetches the setting and rebuilds the card; a failure clears the card
  // and reports into the page's single error slot.
  const draw = async () => {
    const r0 = await api("GET", "/api/settings/back-office");
    if (!r0.ok) { wrap.replaceChildren(); settingsLoadError("the Back Office setting", errMsg(r0)); return; }
    const out = slotEl();
    const sw = switchEl("Show the Back Office workspace", !!r0.data.show, async (next) => {
      const r = await api("PUT", "/api/settings/back-office", { show: next });
      if (!r.ok) { failIn(out, errMsg(r)); return false; }
      setSlot(out);
      toast(next ? "The Back Office workspace is shown in the sidebar." : "The Back Office workspace is hidden from the sidebar.");
      await Convs.load();
      return true;
    }, ["Hidden", "Shown"]);
    wrap.replaceChildren(card({ title: "Back Office",
      body: [out,
        settingRow("Show the Back Office workspace", null, sw.el,
          "Back Office is the agent's own workspace: inbound messages, timers and other triggers each open a fresh chat there. Hidden, those chats stay out of the sidebar; the agent keeps working in them."),
        h("p", { class: "hint" }, "The workspace cannot be renamed or deleted. Writing in one of its chats moves that chat to the global list, where it is kept.")],
    }));
  };
  await draw();
  return wrap;
}

// thoughtsCard is the switch for showing the agent's thoughts in the chat and
// the button that deletes the stored ones. It saves as soon as the switch moves.
async function thoughtsCard() {
  const wrap = h("div", {});
  // draw fetches the setting and rebuilds the card; a failure clears the card
  // and reports into the page's single error slot.
  const draw = async () => {
    const r0 = await api("GET", "/api/settings/thoughts");
    if (!r0.ok) { wrap.replaceChildren(); settingsLoadError("the thinking setting", errMsg(r0)); return; }
    const d = r0.data;
    const out = slotEl();
    const sw = switchEl("Show the agent's thinking", !!d.show, async (next) => {
      const r = await api("PUT", "/api/settings/thoughts", { show: next });
      if (!r.ok) { failIn(out, errMsg(r)); return false; }
      setSlot(out);
      toast(next ? "Thinking is shown in chats." : "Thinking is hidden.");
      return true;
    }, ["Off", "On"]);
    const body = [
      settingRow("Show the agent's thinking", null, sw.el,
        "Adds a collapsed “Thinking” note above replies and steps. It is only what the provider returns, which may be a summary and may contain private details."),
      h("p", { class: "hint" }, "Stored thinking is kept for 30 days on this device even when hidden; this switch only decides whether it is shown."),
    ];
    const clear = async () => {
      if (!(await confirmDialog("Delete stored thinking?", "Every stored thought is removed from this device. Chats are not changed.", "Delete", true))) return;
      const r = await api("DELETE", "/api/settings/thoughts");
      if (!r.ok) { failIn(out, errMsg(r)); return; }
      setSlot(out);
      toast("Stored thinking deleted.");
    };
    wrap.replaceChildren(card({ title: "Agent thinking",
      body: [out, ...body],
      foot: [button("Delete stored thinking", clear, "ghost danger"), h("span", { class: "spacer" })] }));
  };
  await draw();
  return wrap;
}
