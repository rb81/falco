// Falco web UI: the Agent tab of the settings screen.
"use strict";

// agentTab edits the agent's name, description, personality and general instructions.
// The three cards share one form; each card's Save button saves all of it.
async function agentTab(box) {
  const d = await loadOr(box, "/api/instructions");
  if (!d) return;
  const name = input("text", d.agent_name, { maxlength: 80, placeholder: "Falco" });
  const desc = textarea(d.agent_description, 3, { maxlength: 500, placeholder: "What this agent is for, in a sentence or two" });
  const pers = textarea(d.personality, 6, { maxlength: 16384, placeholder: "How the agent should sound and behave" });
  const gen = textarea(d.general_instructions, 8, { maxlength: 12288, placeholder: "Standing rules it should always follow" });
  const browserZone = (() => { try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (e) { return ""; } })();
  const zones = (typeof Intl.supportedValuesOf === "function") ? Intl.supportedValuesOf("timeZone") : [];
  const tz = input("text", d.timezone || browserZone, { maxlength: 64, placeholder: "Europe/London", list: "tz-list" });
  const tzList = h("datalist", { id: "tz-list" }, zones.map((z) => h("option", { value: z })));
  // Location is picked from a bundled list of places; any other short text may still be typed.
  const loc = combo(d.location, { maxlength: 200, placeholder: "Choose or type a city", "aria-label": "Location" });
  loadOr(h("div"), "/api/places").then((p) => { if (p) loc.setOptions(p.places.map((x) => ({ value: x, label: x }))); });
  const saves = [];
  const saveBtn = () => { const b = h("button", { type: "submit", class: "btn primary" }, "Save changes"); saves.push(b); return b; };
  const out = slotEl();
  const form = h("form", { class: "stack" }, out,
    card({ title: "Time and place", hint: "Sent to the agent and its workers with every request, so “today” and “near me” mean the right thing.",
      body: [field("Timezone", tz, "A name such as Europe/London. Starts as your browser’s zone."), tzList, field("Location", loc.el, "Optional. Pick a place from the list or type your own. A city and country help with searches and local questions.")], foot: saveBtn() }),
    card({ title: "Identity", hint: "How the agent is named and described.",
      body: [field("Name", name, "Shown in the chat. The agent also uses it to introduce itself."), field("Description", desc, "What this agent is for. It is shown to you and passed to the agent as background.")], foot: saveBtn() }),
    card({ title: "Behaviour", hint: "Instructions the agent reads at the start of every chat.",
      body: [field("Personality", pers, "How it should sound, for example brief and direct, or warm and detailed."), field("Standing rules", gen, "Things it should always or never do, for example “Ask before deleting anything”.")], foot: saveBtn() }));
  loc.input.id = loc.el.id; // the field label points at the text box, not its wrapper
  loc.el.removeAttribute("id");
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const r = await busy(e.submitter || saves[0], "Saving…", () => api("PUT", "/api/instructions", {
      personality: pers.value, general_instructions: gen.value, agent_name: name.value.trim(), agent_description: desc.value.trim(),
      timezone: tz.value.trim(), location: loc.value.trim() }));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    agentName = name.value.trim() || "Falco";
    toast("Saved. New chats and replies use it now.");
  });
  box.replaceChildren(form, await thoughtsCard());
}

// thoughtsCard is the switch for showing the agent's thoughts in the chat and
// the button that deletes the stored ones. It saves as soon as the switch moves.
async function thoughtsCard() {
  const d = await loadOr(h("div"), "/api/settings/thoughts");
  const on = !!(d && d.show);
  const sw = switchEl("Show the agent's thinking", on, async (next) => {
    const r = await api("PUT", "/api/settings/thoughts", { show: next });
    if (!r.ok) { toast(errMsg(r), "bad"); return false; }
    toast(next ? "Thinking is shown in chats." : "Thinking is hidden.");
    return true;
  });
  const clear = async () => {
    if (!(await confirmDialog("Delete stored thinking?", "Every stored thought is removed from this device. Chats are not changed.", "Delete", true))) return;
    const r = await api("DELETE", "/api/settings/thoughts");
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    toast("Stored thinking deleted.");
  };
  return card({ title: "Agent thinking", hint: "Some models return their thinking with a reply.",
    body: [settingRow("Show the agent's thinking", "Adds a collapsed “Thinking” note above replies and steps. The agent's thinking is always kept for 30 days on this device, even when hidden; this switch only decides whether it is shown. It is only what the provider returns, which may be a summary, and it may contain private details.", sw)],
    foot: [button("Delete stored thinking", clear, "ghost danger")] });
}
