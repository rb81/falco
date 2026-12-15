// Falco web UI: the settings screen. Settings are grouped into vertical tabs:
// Agent, Models, Tools, Calendars, Channels, Plugins, Skills and Advanced. Everyday choices live in the first
// tabs; limits that rarely need changing are kept in Advanced. Pages that hold
// technical data (Models, Tools, Skills) have a second "Technical" tab with the
// raw JSON, so the first tab stays simple. Every group of settings is a card
// and follows docs/design-language.md: spacing comes from the containers,
// buttons live in the card foot (right, primary last, Remove far left), on/off
// settings are setting rows, and lists of simple records are tables.
"use strict";

const SETTINGS_TABS = [
  { id: "agent", label: "Agent", icon: "chat", lede: "Who your agent is and how it behaves in every chat.", build: agentTab },
  { id: "models", label: "Models", icon: "sliders", lede: "Models are the AI engines behind your agent. Connect a provider, then choose which model chats with you and which one does background work.", build: modelsTab, raw: "/api/models" },
  { id: "tools", label: "Tools", icon: "tool", lede: "Tools let the agent act: search the web, read files or call other services. They come from tool servers (MCP). The agent can only use a tool you have allowed.", build: toolsTab, raw: "/api/mcp" },
  { id: "calendars", label: "Calendars", icon: "tasks", lede: "Connect a calendar account so the agent can look up your schedule. You choose per account whether it may only read, also add and change events, or also delete them.", build: calendarsTab, raw: "/api/calendars" },
  { id: "channels", label: "Channels", icon: "chat", lede: "Connect the accounts the agent uses to send and receive messages. Each service has its own section. Some services need two accounts, one to send and one to receive.", build: channelsTab, raw: "/api/channels" },
  { id: "plugins", label: "Plugins", icon: "tool", lede: "Plugins add support for providers and services. Install one when you need it; removing it deletes its accounts, secrets and skill from Falco. Built-in plugins cannot be removed.", build: pluginsTab, raw: "/api/plugins" },
  { id: "skills", label: "Skills", icon: "tasks", lede: "Skills are ready-made instructions for common jobs. You can read each one and add your own preferences.", build: skillsTab, raw: "/api/skills" },
  { id: "advanced", label: "Advanced", icon: "sliders", lede: "Safety limits and long-chat handling. The defaults suit most people.", build: advancedTab },
];

// settingsView builds the tabbed settings screen into root. tabId picks the open tab.
async function settingsView(root, tabId) {
  const tab = SETTINGS_TABS.find((t) => t.id === tabId) || SETTINGS_TABS[0];
  const list = h("div", { class: "tabs", role: "tablist", "aria-orientation": "vertical", "aria-label": "Settings sections" });
  const panel = h("div", { class: "tabpanel panel", role: "tabpanel", id: "tabpanel", "aria-labelledby": "tab-" + tab.id, tabindex: "-1" });
  const buttons = SETTINGS_TABS.map((t) => h("a", {
    role: "tab", id: "tab-" + t.id, class: "tab" + (t === tab ? " current" : ""), href: "#/settings/" + t.id,
    "aria-selected": String(t === tab), "aria-controls": "tabpanel", tabindex: t === tab ? "0" : "-1",
  }, icon(t.icon), h("span", { class: "tab-text" }, h("span", { class: "tab-name" }, t.label))));
  list.append(...buttons);
  // Arrow keys move between tabs, as in the ARIA tabs pattern.
  list.addEventListener("keydown", (e) => {
    const keys = { ArrowDown: 1, ArrowUp: -1, ArrowRight: 1, ArrowLeft: -1 };
    const i = buttons.indexOf(document.activeElement);
    if (i < 0) return;
    let n = -1;
    if (keys[e.key]) n = (i + keys[e.key] + buttons.length) % buttons.length;
    else if (e.key === "Home") n = 0;
    else if (e.key === "End") n = buttons.length - 1;
    if (n < 0) return;
    e.preventDefault();
    buttons[n].focus();
  });
  root.replaceChildren(h("div", { class: "settings" }, h("div", { class: "settings-body" }, list, panel)));
  const body = h("div", { class: "panel-body" }, h("p", { class: "loading" }, "Loading…"));
  panel.append(pageHead(tab.label, tab.lede),
    h("p", { class: "applied" }, statusLight("ok", "Changes take effect straight away. You do not need to restart Falco.")), body);
  let cleanup = null;
  try {
    if (!tab.raw) cleanup = await tab.build(body);
    else {
      // Pages with technical data get a second tab for it, so the first stays simple.
      body.replaceChildren(subTabs([
        { id: "main", label: tab.label, build: async (b) => { cleanup = await tab.build(b); } },
        { id: "technical", label: "Technical", build: (b) => rawDataTab(b, tab) },
      ], tab.label + " sections"));
    }
  } catch (e) { body.replaceChildren(errorNote("Could not load this page. " + (e && e.message || ""))); }
  return () => { if (typeof cleanup === "function") cleanup(); };
}

// ---- shared helpers ------------------------------------------------------------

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

// ---- Agent tab ---------------------------------------------------------------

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
  const loc = input("text", d.location, { maxlength: 200, placeholder: "City, country" });
  const saves = [];
  const saveBtn = () => { const b = h("button", { type: "submit", class: "btn primary" }, "Save changes"); saves.push(b); return b; };
  const out = slotEl();
  const form = h("form", { class: "stack" }, out,
    card({ title: "Time and place", hint: "Sent to the agent and its workers with every request, so “today” and “near me” mean the right thing.",
      body: [field("Timezone", tz, "A name such as Europe/London. Starts as your browser’s zone."), tzList, field("Location", loc, "Optional. A city and country help with searches and local questions.")], foot: saveBtn() }),
    card({ title: "Identity", hint: "How the agent is named and described.",
      body: [field("Name", name, "Shown in the chat. The agent also uses it to introduce itself."), field("Description", desc, "What this agent is for. It is shown to you and passed to the agent as background.")], foot: saveBtn() }),
    card({ title: "Behaviour", hint: "Instructions the agent reads at the start of every chat.",
      body: [field("Personality", pers, "How it should sound, for example brief and direct, or warm and detailed."), field("Standing rules", gen, "Things it should always or never do, for example “Ask before deleting anything”.")], foot: saveBtn() }));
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
  box.replaceChildren(form);
}

// ---- Models tab --------------------------------------------------------------

// hostOf returns the host part of a URL, or an empty string.
function hostOf(u) { try { return new URL(u).hostname; } catch (e) { return ""; } }

// modelFactRows turns a /model-info reply into label and value pairs: context
// size, price and tool support. It says so when nothing matched.
function modelFactRows(i) {
  if (i && i.unavailable) return [["Size and price", "Could not load the model list just now, so they are unknown."]];
  if (!i || !i.matched) return [["Size and price", "Nothing found for this model."]];
  const rows = [];
  if (i.context_length) rows.push(["Context", fmtTokens(i.context_length) + " tokens"]);
  rows.push(["Price", (i.input_per_million || i.output_per_million)
    ? "$" + (i.input_per_million || 0).toFixed(2) + " in / $" + (i.output_per_million || 0).toFixed(2) + " out per million tokens" : "Not listed, or free"]);
  if (i.features) rows.push(["Tools", i.features.tools ? "Can use tools" + (i.features.structured_output ? " · structured answers" : "") : "No tool support listed"]);
  if (!i.exact) rows.push(["Closest match", i.matched_id]);
  if (!i.from_provider) rows.push(["Source", "A public list, so figures are approximate"]);
  return rows;
}

// modelPicker builds a provider drop-down plus a model box that fills itself in
// from the chosen provider, then the chosen model's facts and a streaming
// setting row. onInfo, if given, is called with each /model-info answer so the
// caller can react (for example to suggest a worker mode).
// It returns {el, get(), hasProviders}.
function modelPicker(models, current, onInfo) {
  const providers = models.providers.filter((p) => p.enabled);
  const provOpts = providers.map((p) => ({ value: p.id, label: p.name, detail: hostOf(p.settings && p.settings.base_url) }));
  const start = current && providers.some((p) => p.id === current.instance_id) ? current.instance_id : (providers[0] ? providers[0].id : "");
  const model = combo(current ? current.model : "", { "aria-label": "Model", placeholder: "Choose or type a model" });
  const prov = select(provOpts, start, () => load(), "Provider");
  const stream = switchEl("Stream replies", current ? current.stream : true, null, ["Off", "On"]);
  let seq = 0;

  // facts shows the chosen model's context size and price a moment after the
  // name stops changing. The provider's own figures win; a public list, matched
  // by name, fills the gaps.
  const facts = slotEl();
  let factsTimer = 0, factsSeq = 0;
  function showFacts() {
    clearTimeout(factsTimer);
    const name = model.value.trim();
    if (!name) { setSlot(facts); return; }
    factsTimer = setTimeout(async () => {
      const n = ++factsSeq;
      setSlot(facts, h("p", { class: "hint" }, "Looking up size and price…"));
      const r = await api("GET", "/api/model-info?model=" + encodeURIComponent(name) + "&provider=" + encodeURIComponent(prov.value || ""));
      if (n !== factsSeq) return;
      if (!r.ok) { setSlot(facts); return; }
      if (onInfo) onInfo(r.data);
      const noTools = r.data.features && !r.data.features.tools;
      setSlot(facts, settingsFacts(modelFactRows(r.data)),
        noTools ? h("p", { class: "notice warn", role: "status" }, "Falco needs a model that can use tools, so this one may be refused when you save.") : null);
    }, 500);
  }
  model.el.addEventListener("input", showFacts);
  showFacts();

  // load asks the provider for its models and offers them as suggestions.
  async function load() {
    const id = prov.value;
    if (!id) return;
    const n = ++seq;
    model.setOptions([], "Loading models…");
    showFacts();
    const r = await api("POST", "/api/providers/" + encodeURIComponent(id) + "/list-models");
    if (n !== seq) return;
    const list = r.ok && r.data.models ? r.data.models : [];
    let note = "";
    if (!r.ok) note = errMsg(r) + " You can still type a model name.";
    else if (r.data.error) note = r.data.error + " You can still type a model name.";
    showFacts(); // the provider's list may now supply figures
    model.setOptions(list.map((m) => ({ value: m.id, label: m.name && m.name !== m.id ? m.name : m.id, detail: m.name && m.name !== m.id ? m.id : (m.context_length ? m.context_length.toLocaleString() + " tokens" : "") })), list.length ? "" : (note || "No models were listed. Type a model name."));
  }
  if (provOpts.length) load();
  const el = h("div", { class: "stack" },
    h("div", { class: "form-grid" }, field("Provider", prov.el), field("Model", model.el, "The list loads from the provider. You can also type a model name it did not list.")),
    facts, settingRow("Stream replies", "Show the reply as it is written instead of all at once.", stream.el));
  return { el, get: () => ({ instance_id: prov.value, model: model.value, stream: stream.value }), hasProviders: provOpts.length > 0 };
}

// testReport shows what the capability check found.
function testReport(test) {
  if (!test) return null;
  const row = (label, t) => h("li", {}, statusLight(t && t.passed ? "ok" : "bad", label + ": " + (t && t.passed ? "passed" : (t && t.detail) || "failed")));
  return h("ul", { class: "report" }, row("Replies with text", test.text), row("Can call tools", test.tool_call));
}

// failReport lists a failed model check: the error, its hint and the test results.
function failReport(r) {
  return [errorNote(errMsg(r)), r.data && r.data.hint ? h("p", { class: "hint" }, r.data.hint) : null, testReport(r.data && r.data.test)];
}

// modelsTab manages providers, the chat, background and guardian models and the worker presets.
async function modelsTab(box) {
  let models = await loadOr(box, "/api/models");
  if (!models) return;
  const render = async () => {
    const m = await loadOr(box, "/api/models");
    if (!m) return;
    models = m;
    box.replaceChildren(h("div", { class: "stack" }, providersCard(),
      roleCard("Chat model", "The model that talks with you and decides what to do. It must be able to call tools; saving runs a quick check.", "orchestrator"),
      roleCard("Background task model", "Used for background tasks. Leave it unset to use the chat model. A cheaper, faster model often works well here.", "worker"),
      roleCard("Guardian model", "Checks incoming messages before the agent sees them, and holds suspicious ones for you. It only reads and answers, so any model that replies with text will do; a careful one is best. Without it, incoming messages are held for you.", "guardian"),
      presetsCard()));
  };

  // providersCard lists connected providers in a table with row actions.
  function providersCard() {
    const add = button("Add provider", addProvider, "small");
    const table = dataTable([
      { label: "Name", cls: "main", cell: (p) => p.name },
      { label: "Endpoint", cls: "text", cell: (p) => hostOf(p.settings && p.settings.base_url) || "Not set" },
      { label: "Key", cls: "muted", cell: (p) => (p.configured_secrets && p.configured_secrets.length ? "Key saved" : "No key") },
      { label: "Status", cell: (p) => pill(p.enabled ? "Enabled" : "Off", p.enabled ? "ok" : "") },
      { label: "Actions", cls: "actions", cell: (p) => [
        button(p.enabled ? "Turn off" : "Turn on", () => toggleProvider(p), "small ghost", { "aria-label": (p.enabled ? "Turn off " : "Turn on ") + p.name }),
        p.update ? button("Update", () => updateInstance(p, render), "small", { "aria-label": "Review the update for " + p.name }) : null,
        button("Change key", () => changeKey(p), "small ghost", { "aria-label": "Change key for " + p.name }),
        p.deletable ? button("Remove", () => removeProvider(p), "small ghost danger", { "aria-label": "Remove " + p.name }) : null] },
    ], models.providers, { caption: "Providers" });
    return card({ title: "Providers", hint: "Services or programs that run models, including ones on your own computer. Your API key is stored on this computer.",
      actions: add, flush: true,
      body: models.providers.length ? table : emptyIn("sliders", "No providers yet", "Connect a provider to choose the models your agent uses.", button("Add provider", addProvider)) });
  }

  // toggleProvider turns a provider on or off.
  async function toggleProvider(p) {
    const r = await api("PUT", "/api/providers/" + encodeURIComponent(p.id), { enabled: !p.enabled });
    if (!r.ok) toast(errMsg(r), "bad"); else render();
  }

  // updateInstance shows what a newer plugin version asks for and moves the
  // instance (provider, tool server or account) to it only after the user agrees.
  async function updateInstance(inst, after, note) {
    if (inst.update.blocked) { const msg = inst.name + " cannot update yet: " + inst.update.blocked; if (note) failIn(note, msg); else toast(msg, "bad"); return; }
    const adds = inst.update.adds.length ? "The new version can: " + inst.update.adds.join("; ") + "." : "The new version asks for nothing new.";
    if (!await confirmDialog("Update " + inst.name + "?", adds, "Update")) return;
    const r = await api("POST", "/api/instances/" + encodeURIComponent(inst.id) + "/upgrade");
    if (!r.ok) { if (note) failIn(note, errMsg(r)); else toast(errMsg(r), "bad"); return; }
    toast("Updated " + inst.name + ".");
    after();
  }

  // roleCard edits one role (chat, background or guardian) with test-then-save.
  function roleCard(title, desc, role) {
    const cur = models.roles[role];
    const pk = modelPicker(models, cur);
    const out = slotEl();
    const status = pill(cur ? "Active" : "Not set", cur ? "ok" : "");
    if (!pk.hasProviders) return card({ title, hint: desc, status, body: emptyIn("sliders", "No provider yet", "Add a provider above, then choose a model here.") });
    const saveBtn = h("button", { type: "button", class: "btn primary" }, "Test and save");
    saveBtn.addEventListener("click", () => saveRole(role, pk, out, saveBtn));
    const chat = models.roles.orchestrator;
    const same = role !== "orchestrator" && chat && !(cur && cur.model === chat.model && cur.instance_id === chat.instance_id);
    const useChat = same ? button("Use the chat model", async () => {
      const r = await busy(useChat, "Testing…", () => api("PUT", "/api/roles/" + role, { instance_id: chat.instance_id, model: chat.model, stream: chat.stream }));
      if (r.ok) { toast("Saved. The model passed its checks and is in use now."); render(); } else failIn(out, errMsg(r));
    }) : null;
    return card({ title, hint: desc, status,
      body: [settingsFacts([["In use", cur ? cur.model : "Not set"]]), pk.el, out],
      foot: [useChat, saveBtn] });
  }

  // saveRole tests the chosen model and saves it as the role's model.
  async function saveRole(role, pk, out, btn) {
    const v = pk.get();
    if (!v.model) { setSlot(out, errorNote("Enter or choose a model first.")); return; }
    setSlot(out, statusLight("busy", "Testing the model…"));
    const r = await busy(btn, "Testing…", () => api("PUT", "/api/roles/" + role, v));
    if (r.ok) { toast("Saved. The model passed its checks and is in use now."); render(); return; }
    setSlot(out, failReport(r));
  }

  // presetsCard manages named worker model presets in a table.
  function presetsCard() {
    const add = () => presetDialog(null);
    const table = dataTable([
      { label: "Name", cls: "main", cell: (w) => w.name },
      { label: "Model", cls: "text", cell: (w) => w.model },
      { label: "How it works", cell: (w) => pill(w.mode === "one-shot" ? "One-shot" : "Uses tools", w.mode === "one-shot" ? "info" : "") },
      { label: "Actions", cls: "actions", cell: (w) => [
        button("Edit", () => presetDialog(w), "small ghost", { "aria-label": "Edit " + w.name }),
        button("Remove", () => removePreset(w), "small ghost danger", { "aria-label": "Remove " + w.name })] },
    ], models.worker_models, { caption: "Task model presets" });
    return card({ title: "Task model presets", hint: "Named models the agent can choose for a particular task, for example “fast” for simple lookups and “deep” for hard problems.",
      actions: button("Add preset", add, "small"), flush: true,
      body: models.worker_models.length ? table : emptyIn("sliders", "No presets yet", "Add one so the agent can pick a model by name for a task.", button("Add preset", add)) });
  }

  // removePreset deletes a preset after asking.
  async function removePreset(w) {
    if (!await confirmDialog("Remove " + w.name + "?", "Tasks can no longer be given this model.", "Remove", true)) return;
    const r = await api("DELETE", "/api/worker-models/" + encodeURIComponent(w.name));
    if (!r.ok) toast(errMsg(r), "bad"); else render();
  }

  // presetDialog adds a preset, or edits one when cur is given (the name stays).
  async function presetDialog(cur) {
    if (!models.providers.some((p) => p.enabled)) { toast("Add a provider first.", "bad"); return; }
    const done = await openDialog(cur ? "Edit " + cur.name : "Add a worker model preset", (close) => {
      const nm = input("text", cur ? cur.name : "", { maxlength: 64, placeholder: "fast" });
      if (cur) nm.disabled = true;
      // The mode follows the reference list's tool support until the user picks one.
      let touched = false;
      const mode = select([{ value: "agent", label: "Uses tools (searches, reads pages)" }, { value: "one-shot", label: "One-shot (a single reply, no tools)" }], cur ? (cur.mode || "agent") : "agent", () => { touched = true; }, "How it works");
      if (cur) touched = true;
      const structured = select([{ value: "auto", label: "Automatic (use what the model list says)" }, { value: "on", label: "Always ask for structured replies" }, { value: "off", label: "Never ask for structured replies" }],
        cur ? (cur.structured || "auto") : "auto", null, "Structured replies");
      const pk = modelPicker(models, cur, (info) => {
        if (touched || !info.features) return;
        mode.value = info.features.tools ? "agent" : "one-shot";
      });
      const notes = textarea(cur ? (cur.notes || "") : "", 3, { maxlength: 1000, placeholder: "Optional. Tell the agent when to use this worker. A one-shot worker is described as having no tools and one reply unless you say more." });
      const out = slotEl();
      const label = () => (test.value ? (cur ? "Test and save changes" : "Test and save") : (cur ? "Save changes" : "Save"));
      const test = switchEl("Test the model before saving", true, () => { save.textContent = label(); }, ["Off", "On"]);
      const save = h("button", { type: "submit", class: "btn primary" }, label());
      const anyway = button("Save without this check", () => submit(true));
      anyway.hidden = true;
      const f = h("form", { class: "dialog-body" }, field("Name", nm, cur ? "The name cannot change. Remove the preset to rename it." : "Letters, digits, dot, underscore and hyphen."), pk.el,
        field("How it works", mode.el, "One-shot suits search models that cannot call tools. The agent gives it everything in the instructions and gets one reply back."),
        field("Structured replies", structured.el, "Asks the provider to return answers in a fixed format, which makes them more reliable. Leave on Automatic unless a model fails because of it."),
        field("Advice for the agent", notes, "Shown to the agent when it chooses a worker."),
        settingRow("Test the model before saving", "The check sends two short requests. Turn it off for slow models, such as deep research, that cannot answer quickly.", test.el), out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), anyway, save));
      // submit tests and saves; force skips a test the provider refused for billing reasons.
      async function submit(force) {
        const v = Object.assign(pk.get(), { mode: mode.value, notes: notes.value, structured: structured.value });
        if (cur) v.sort_order = cur.sort_order || 0;
        if (!nm.value.trim() || !v.model) { setSlot(out, errorNote("Enter a name and a model.")); return; }
        if (force) v.force = true;
        if (!test.value) v.skip_test = true;
        const r = await busy(save, test.value ? "Testing…" : "Saving…", () => api("PUT", "/api/worker-models/" + encodeURIComponent(nm.value.trim()), v));
        if (r.ok) { close(true); return; }
        anyway.hidden = !(r.data && r.data.can_save_anyway);
        setSlot(out, failReport(r));
      }
      f.addEventListener("submit", (e) => { e.preventDefault(); submit(false); });
      return f;
    }, true);
    if (done) { toast(cur ? "Preset updated." : "Preset saved."); render(); }
  }

  // changeKey sets or removes a provider's API key.
  async function changeKey(p) {
    const done = await keyDialog(p.name, true, "Stored on this computer. It is never shown again.");
    if (!done) return;
    const body = done === "clear" ? { clear_api_key: true } : { api_key: done.slice(4) };
    const r = await api("PUT", "/api/providers/" + encodeURIComponent(p.id), body);
    if (!r.ok) toast(errMsg(r), "bad"); else { toast("Key updated."); render(); }
  }

  // removeProvider deletes a provider after asking.
  async function removeProvider(p) {
    if (!await confirmDialog("Remove " + p.name + "?", "Its saved key is deleted. This fails if a model still uses it.", "Remove", true)) return;
    const r = await api("DELETE", "/api/providers/" + encodeURIComponent(p.id));
    if (!r.ok) toast(errMsg(r), "bad"); else render();
  }

  // addProvider walks through connecting a new provider. The presets come from
  // the provider plugin itself; "Other" is always offered for a custom address.
  async function addProvider() {
    const plugin = (models.plugins || [])[0];
    if (!plugin) { toast("No provider plugin is installed. Install one in the Plugins tab.", "bad"); return; }
    const presets = (plugin.presets || []).map((p) => ({ value: p.id, label: p.label, detail: p.detail, name: p.name || p.label, url: (p.settings || {}).base_url || "" }));
    presets.push({ value: "custom", label: "Other", detail: "Your own address", name: "", url: "" });
    const first = presets[0];
    const done = await openDialog("Add a provider", (close) => {
      const nm = input("text", first.name, { maxlength: 60 });
      const url = input("url", first.url, { placeholder: "https://…/v1" });
      const key = input("password", "", { autocomplete: "new-password", placeholder: "Leave empty for local servers" });
      const pre = select(presets, first.value, (v) => {
        const p = presets.find((x) => x.value === v);
        nm.value = p.name;
        url.value = p.url;
      }, "Preset");
      const trust = trustBox("");
      const upd = () => trust.set("I trust " + (hostOf(url.value) || "this address") + " to receive my messages and key.");
      upd(); url.addEventListener("input", upd);
      const out = slotEl();
      const save = h("button", { type: "submit", class: "btn primary" }, "Add provider");
      const f = h("form", { class: "dialog-body" }, field("Type", pre.el), field("Name", nm), field("Address", url), field("API key", key, "Stored on this computer."), trust.el, out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
        const id = slugify(nm.value) || "provider";
        const r = await busy(save, "Adding…", () => api("POST", "/api/providers", {
          id, name: nm.value.trim(), plugin_id: plugin.id, base_url: url.value.trim(), api_key: key.value, approve: true,
          allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: privateHost(hostOf(url.value)) }));
        if (r.ok) close(true); else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Provider added."); render(); }
  }
  await render();
}

// ---- Tools tab ---------------------------------------------------------------

// toolsTab lists tool servers as cards with a live status and per-tool approval.
async function toolsTab(box) {
  let data = await loadOr(box, "/api/mcp");
  if (!data) return;
  let gone = false;
  const lights = {};

  // healthPill turns a server's health into the status pill in its card head.
  const healthPill = (s) => {
    if (!s.enabled) return pill("Off");
    const hl = s.health || {};
    if (hl.state === "ok") return pill("Connected · " + s.tools.length + (s.tools.length === 1 ? " tool" : " tools"), "ok");
    if (hl.state === "error") return pill("Cannot connect", "bad");
    return pill("Not checked", "warn");
  };
  // healthDetail is the body line that explains an error; nothing otherwise.
  const healthDetail = (s) => {
    const hl = s.health || {};
    return s.enabled && hl.state === "error" ? statusLight("bad", hl.detail || "Cannot connect") : null;
  };
  const render = () => {
    const add = () => addServer();
    fill(box, h("section", { class: "section" },
      sectionHead("Tool servers", "Each server offers a set of tools. Allow the ones the agent may use.", button("Add a tool server", add)),
      data.servers.length ? h("div", { class: "stack" }, data.servers.map(serverCard))
        : emptyCard("tool", "No tool servers yet", "Add a tool server to give the agent more things to do.", button("Add a tool server", add))));
  };
  const refresh = async () => { const d = await loadOr(box, "/api/mcp"); if (d) { data = d; render(); } };

  // check runs discovery for one server and updates its status in place.
  async function check(s, slot) {
    setSlot(slot, statusLight("busy", "Checking…"));
    const r = await api("POST", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/discover");
    if (gone) return;
    await refresh();
    if (!r.ok) toast(s.name + ": " + errMsg(r), "bad");
  }

  // serverCard is one tool server: status in the head, switch and tools in the body, actions in the foot.
  function serverCard(s) {
    const slot = slotEl();
    setSlot(slot, healthDetail(s));
    lights[s.id] = slot;
    const note = slotEl();
    const en = switchEl("Enabled", s.enabled, async (v) => {
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), { enabled: v });
      if (!r.ok) { failIn(note, errMsg(r)); return false; }
      refresh();
    }, ["Off", "On"]);
    const keySet = s.configured_secrets && s.configured_secrets.length;
    const url = s.settings && s.settings.server_url ? hostOf(s.settings.server_url) : "";
    const tools = s.tools.length ? s.tools.map((t) => toolRow(s, t, note))
      : h("p", { class: "hint" }, s.enabled ? "No tools found yet. Choose “Check now” to look again." : "Turn the server on to see its tools.");
    return card({
      title: [s.name, s.builtin ? badge("Built-in") : null], hint: (url ? url + " · " : "") + (keySet ? "Key saved" : "No key"), status: healthPill(s),
      body: [note, slot, settingRow("Enabled", "Turn off to stop the agent using any tool from this server.", en.el),
        h("div", { class: "stack" }, h("span", { class: "setting-label" }, "Tools"), tools)],
      foot: [!s.builtin ? [button("Remove", () => removeServer(s, note), "ghost danger"), h("span", { class: "spacer" })] : null,
        s.update ? button("Update", () => updateInstance(s, refresh, note), "", { "aria-label": "Review the update for " + s.name }) : null,
        !s.builtin ? button("Change address", () => setUrl(s, note)) : null,
        button(keySet ? "Change key" : "Add key", () => setKey(s, keySet, note)),
        s.enabled ? button("Check now", () => check(s, slot), "primary") : null],
    });
  }

  // toolRow shows one tool with its approval switch.
  function toolRow(s, t, note) {
    const sw = switchEl("Approve " + t.name, t.approved, async (v) => {
      if (v && t.billable && !await confirmDialog("This tool may cost money", t.name + " is marked as billable. Allow the agent to use it?", "Allow", false)) return false;
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/tools/" + encodeURIComponent(t.name), { approved: v, version: t.version });
      if (!r.ok) { failIn(note, errMsg(r)); if (r.status === 409) refresh(); return false; }
      refresh();
    }, ["Not allowed", "Allowed"]);
    return settingRow([t.name, t.billable ? badge("May cost money", "warn") : null, t.recommended ? badge("Recommended") : null], t.description || "", sw.el);
  }

  // setKey sets, changes or removes a server's API key.
  async function setKey(s, has, note) {
    const done = await keyDialog(s.name, has, "Stored on this computer. It is never shown again.");
    if (!done) return;
    const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), done === "clear" ? { clear_api_key: true } : { api_key: done.slice(4) });
    if (!r.ok) failIn(note, errMsg(r)); else { toast("Key updated."); refresh(); }
  }

  // setUrl changes a server's address; that resets its tool approvals.
  async function setUrl(s, note) {
    const v = await promptDialog("Address for " + s.name, "Server address (changing it resets tool approvals)", s.settings.server_url, 500);
    if (v === null) return;
    const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), { server_url: v.trim() });
    if (!r.ok) failIn(note, errMsg(r)); else { toast("Address updated. Tool approvals were reset."); refresh(); }
  }

  // removeServer deletes a server after asking.
  async function removeServer(s, note) {
    if (!await confirmDialog("Remove " + s.name + "?", "The server, its key and its tool approvals are deleted.", "Remove", true)) return;
    const r = await api("DELETE", "/api/mcp/servers/" + encodeURIComponent(s.id));
    if (!r.ok) failIn(note, errMsg(r)); else refresh();
  }

  // addServer asks for a new tool server's details and adds it.
  async function addServer() {
    const done = await openDialog("Add a tool server", (close) => {
      const nm = input("text", "", { maxlength: 60 });
      const url = input("url", "", { placeholder: "https://example.com/mcp" });
      const key = input("password", "", { autocomplete: "new-password", placeholder: "Optional" });
      const trust = trustBox("");
      const upd = () => trust.set("I trust " + (hostOf(url.value) || "this address") + " with what the agent sends it.");
      upd(); url.addEventListener("input", upd);
      const out = slotEl();
      const save = h("button", { type: "submit", class: "btn primary" }, "Add server");
      const f = h("form", { class: "dialog-body" }, field("Name", nm), field("Address", url, "The web address of the tool server. After adding it, you choose which of its tools the agent may use."), field("API key", key), trust.el, out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
        const r = await busy(save, "Adding…", () => api("POST", "/api/mcp/servers", {
          id: slugify(nm.value) || "server", name: nm.value.trim(), server_url: url.value.trim(), api_key: key.value, approve: true,
          allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: privateHost(hostOf(url.value)) }));
        if (r.ok) close(true); else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Server added."); await refresh(); }
  }

  render();
  // Check each enabled server once on opening so the status is current.
  for (const s of data.servers.filter((x) => x.enabled)) {
    if (gone) break;
    const slot = lights[s.id];
    if (slot) await check(s, slot);
  }
  return () => { gone = true; };
}

// ---- Calendars tab -----------------------------------------------------------

// accountsTab lists accounts of one adapter (calendars or channels). Each account has an access level (set by
// you) that decides what the agent may do with it; choosing the level is the
// approval, so there is no per-tool review here. The account form is built from
// the settings the chosen plugin declares, so no provider is hard-coded here.
async function accountsTab(box, cfg) {
  let data = await loadOr(box, cfg.url);
  if (!data) return;
  let gone = false;

  const refresh = async () => { const d = await loadOr(box, cfg.url); if (d && !gone) { data = d; render(); if (cfg.onChange) cfg.onChange(); } };
  const levelOptions = () => data.access_levels.map((l) => ({ value: l.name, label: l.label }));
  const levelText = (name) => (data.access_levels.find((l) => l.name === name) || {}).description || "";
  const pluginOf = (id) => data.plugins.find((p) => p.id === id);
  const noPlugin = () => emptyCard("tool", "No " + cfg.noun + " plugin installed", "Install one in the Plugins tab first.", h("a", { class: "btn", href: "#/settings/plugins" }, "Open Plugins"));

  // healthPill is the status pill in an account's card head.
  const healthPill = (c) => {
    if (!c.enabled) return pill("Off");
    const hl = c.health || {};
    if (hl.state === "ok") return pill("Connected", "ok");
    if (hl.state === "error") return pill("Cannot connect", "bad");
    return pill("Not checked", "warn");
  };
  // healthLine is the body line with the last check: when it ran, or why it failed.
  const healthLine = (c) => {
    if (!c.enabled) return null;
    const hl = c.health || {};
    const when = hl.checked_at ? "Last checked " + relTime(hl.checked_at) : "";
    if (hl.state === "ok") return h("p", { class: "hint" }, when || "Connected");
    if (hl.state === "error") return statusLight("bad", (hl.detail || "Cannot connect") + (when ? " · " + when : ""));
    return h("p", { class: "hint" }, "Never checked. Run a check.");
  };

  const render = () => {
    if (cfg.group) { renderGroups(); return; }
    if (!data.plugins.length) { fill(box, noPlugin()); return; }
    const add = () => addAccount();
    const accounts = data[cfg.list];
    fill(box, h("section", { class: "section" },
      sectionHead(cfg.title, cfg.hint, button("Add " + cfg.article + " " + cfg.noun, add)),
      accounts.length ? h("div", { class: "stack" }, accounts.map(accountCard))
        : emptyCard("tasks", "No " + cfg.noun + "s yet", cfg.empty, button("Add " + cfg.article + " " + cfg.noun, add))));
  };
  // renderGroups shows one section per installed plugin: its own accounts and
  // its own "Add" button, so each service is set up on its own.
  const renderGroups = () => {
    if (!data.plugins.length) { fill(box, noPlugin()); return; }
    fill(box, h("div", { class: "stack-lg" }, data.plugins.map((p) => {
      const mine = data[cfg.list].filter((c) => c.plugin_id === p.id);
      const add = () => addAccount({ plugin_id: p.id, name: p.name });
      return h("section", { class: "section", "aria-label": p.name },
        sectionHead(p.name, p.purpose, button("Add " + p.name + " account", add)),
        mine.length ? h("div", { class: "stack" }, mine.map(accountCard))
          : emptyCard("mail", "No " + p.name + " account yet", "Add one to let the agent use this service.", button("Add " + p.name + " account", add)));
    })));
  };
  const put = (c, body) => api("PUT", cfg.url + "/" + encodeURIComponent(c.id), body);

  // test checks the login and updates the account's status.
  async function test(c, slot) {
    setSlot(slot, statusLight("busy", "Checking…"));
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test");
    if (gone) return;
    await refresh();
    if (!r.ok) toast(c.name + ": " + errMsg(r), "bad");
  }

  // testByMessage asks for an address, sends one test message to it and updates the status.
  async function testByMessage(c, slot) {
    const to = await openDialog("Send a test from " + c.name, (close) => {
      const addr = input("text", "", { autocomplete: "off" });
      const f = h("form", { class: "dialog-body" }, field("Send the test to", addr, "Use an address you can read. One short message is sent."),
        dialogFoot(button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Send test")));
      f.addEventListener("submit", (e) => { e.preventDefault(); if (addr.value.trim()) close(addr.value.trim()); });
      return f;
    });
    if (!to) return;
    setSlot(slot, statusLight("busy", "Sending…"));
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test", { recipient: to });
    if (gone) return;
    await refresh();
    toast(r.ok ? "Test sent to " + to + "." : c.name + ": " + errMsg(r), r.ok ? undefined : "bad");
  }

  // settingField builds one input for a declared plugin setting.
  function settingField(st, current) {
    if ((st.type === "select" || st.type === "enum") && st.options && st.options.length) {
      const sel = select(st.options.map((o) => ({ value: o, label: o })), current || st.default || st.options[0], null, st.label);
      return { el: field(st.label, sel.el, st.help), read: () => sel.value, name: st.name };
    }
    if (st.type === "integer" || st.type === "number") {
      const num = input("text", current != null ? String(current) : st.default != null ? String(st.default) : "", { autocomplete: "off", inputmode: "numeric" });
      return { el: field(st.label + (st.required ? "" : " (optional)"), num, st.help), read: () => (num.value.trim() === "" ? "" : Number(num.value.trim())), name: st.name };
    }
    const secret = st.type === "secret";
    const type = secret ? "password" : st.type === "url" ? "url" : "text";
    const inp = input(type, secret ? String(current || "") : (current == null ? (st.default == null ? "" : String(st.default)) : String(current)), { autocomplete: secret ? "new-password" : "off" });
    return { el: field(st.label + (st.required ? "" : " (optional)"), inp, st.help), read: () => inp.value.trim(), secret, name: st.name };
  }

  // accountCard is one account: status in the head; switch, access level and
  // tools in the body; actions in the foot (Remove far left, main action last).
  function accountCard(c) {
    const slot = slotEl();
    setSlot(slot, healthLine(c), c.receive_error ? h("p", { class: "notice warn", role: "status" }, "Receiving failed: " + c.receive_error) : null);
    const note = slotEl();
    const en = switchEl("Enabled", c.enabled, async (v) => {
      const r = await put(c, { enabled: v });
      if (!r.ok) { failIn(note, errMsg(r)); return false; }
      refresh();
    }, ["Off", "On"]);
    const sel = select(levelOptions(), c.access, async (v) => {
      const r = await put(c, { access: v });
      if (!r.ok) failIn(note, errMsg(r));
      refresh();
    }, "Access level for " + c.name);
    const p = pluginOf(c.plugin_id);
    const shown = (p ? p.settings : []).filter((st) => st.type !== "secret" && c.settings[st.name] != null && c.settings[st.name] !== "");
    const detail = [].concat(shown.map((st) => st.type === "url" ? hostOf(c.settings[st.name]) : String(c.settings[st.name]))).filter(Boolean).join(" · ");
    const byMessage = cfg.testPrompt && !c.receive_only;
    return card({
      title: c.name, hint: detail, status: healthPill(c),
      body: [note, slot, settingRow("Enabled", "Turn off to stop the agent using this account.", en.el),
        field("What the agent may do", sel.el, levelText(c.access)),
        settingsFacts([["Tools", c.tools.length ? c.tools.join(", ") : "None"]])],
      foot: [button("Remove", () => removeAccount(c, note), "ghost danger"), h("span", { class: "spacer" }),
        c.update ? button("Update", () => updateInstance(c, refresh, note), "", { "aria-label": "Review the update for " + c.name }) : null,
        button("Rename", () => renameAccount(c, note)),
        p && p.settings.length ? button("Edit settings", () => editSettings(c, p, note)) : null,
        c.enabled ? button(byMessage ? "Send a test" : "Check now", () => (byMessage ? testByMessage(c, slot) : test(c, slot)), "primary") : null],
    });
  }

  // editSettings changes any saved setting of an account, such as the server,
  // port or connection security. Secret fields start empty and keep their
  // stored value unless something is typed. Changing a setting needs the same
  // trust confirmation as adding the account, because the login is sent to
  // whatever server is saved.
  async function editSettings(c, p, note) {
    const fields = p.settings.map((st) => { const x = settingField(st, st.type === "secret" ? "" : c.settings[st.name]); x.type = st.type; x.url = st.type === "url"; return x; });
    const first = fields.map((x) => (x.type === "secret" ? "" : String(x.read())));
    const done = await openDialog("Edit " + c.name, (close) => {
      const trust = trustBox("I trust this server with my " + cfg.noun + " login and data.");
      const out = slotEl();
      const f = h("form", { class: "dialog-body" }, fields.map((x) => x.el),
        h("p", { class: "hint" }, "Secrets are stored on this computer and never shown. Leave a secret empty to keep it."), trust.el, out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save")));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        const settings = {};
        let changed = false;
        fields.forEach((x, i) => {
          const v = x.read();
          if (x.type === "secret") { if (v !== "") { settings[x.name] = v; changed = true; } return; }
          if (String(v) !== first[i]) changed = true;
          settings[x.name] = v;
        });
        if (!changed) { close(null); return; }
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this server.")); return; }
        const urlField = fields.find((x) => x.url);
        const addr = urlField ? String(urlField.read()) : "";
        const body = { settings };
        if (urlField) { body.allow_insecure_http = addr.startsWith("http://"); body.allow_private_network = privateHost(hostOf(addr)); }
        const r = await put(c, body);
        if (r.ok) close(true); else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Saved. Run a check to confirm it works."); refresh(); }
  }

  // renameAccount changes only the label of an account.
  async function renameAccount(c, note) {
    const done = await openDialog("Rename " + c.name, (close) => {
      const nm = input("text", c.name, { maxlength: 100 });
      const f = h("form", { class: "dialog-body" }, field("Name", nm, "Only the label changes. The agent’s tool names stay the same."),
        dialogFoot(button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save")));
      f.addEventListener("submit", (e) => { e.preventDefault(); if (nm.value.trim()) close(nm.value.trim()); });
      return f;
    });
    if (!done || done === c.name) return;
    const r = await put(c, { name: done });
    if (!r.ok) failIn(note, errMsg(r)); else { toast("Renamed."); refresh(); }
  }

  // removeAccount deletes an account after asking.
  async function removeAccount(c, note) {
    if (!await confirmDialog("Remove " + c.name + "?", "The account, its secrets and its tools are deleted from Falco. " + cfg.removeNote, "Remove", true)) return;
    const r = await api("DELETE", cfg.url + "/" + encodeURIComponent(c.id));
    if (!r.ok) failIn(note, errMsg(r)); else refresh();
  }

  // uniqueID keeps an account id free of clashes with existing accounts.
  const uniqueID = (base) => {
    const taken = new Set(data[cfg.list].map((c) => c.id));
    let id = base;
    for (let n = 2; taken.has(id); n++) id = base + "-" + n;
    return id;
  };
  // pairOther returns the other half of a pair (for example the receiving account for a sending one)
  // when the plugin names a pair group and nothing of the other plugin exists yet.
  const pairOther = (p) => (p && p.pair_group ? data.plugins.find((o) => o.id !== p.id && o.pair_group === p.pair_group && !data[cfg.list].some((c) => c.plugin_id === o.id)) : null);

  // addAccount opens the add dialog. pre (optional) fills in a plugin, a name
  // and settings; pre.step marks the second step of a pair set-up.
  async function addAccount(pre) {
    pre = pre && pre.plugin_id ? pre : {};
    let added = null;
    const fixed = pre.plugin_id ? pluginOf(pre.plugin_id) : null;
    const twoStep = !pre.step && pairOther(fixed);
    const base = fixed ? "Add " + fixed.name + " account" : "Add " + cfg.article + " " + cfg.noun;
    const done = await openDialog((pre.step ? "Step 2 of 2: " : twoStep ? "Step 1 of 2: " : "") + base, (close) => {
      const nm = input("text", pre.name || "", { maxlength: 60 });
      const plug = select(data.plugins.map((p) => ({ value: p.id, label: p.name })), pre.plugin_id || data.plugins[0].id, () => buildFields(), "Plugin");
      const sel = select(levelOptions(), data.default_access, () => upd(), "Access level");
      const level = field("What the agent may do", sel.el, levelText(data.default_access) || " ");
      const fieldBox = h("div", { class: "stack" });
      const trust = trustBox("");
      let fields = [];
      const urlValue = () => { const f = fields.find((x) => x.url); return f ? f.read() : ""; };
      function upd() {
        trust.set("I trust " + (hostOf(urlValue()) || "this server") + " with my " + cfg.noun + " login and data.");
        level.querySelector(".hint").textContent = levelText(sel.value);
      }
      function buildFields() {
        const p = pluginOf(plug.value);
        fields = p.settings.map((st) => { const x = settingField(st, (pre.settings || {})[st.name] || ""); x.url = st.type === "url"; x.type = st.type; x.name = st.name; return x; });
        fieldBox.replaceChildren(...fields.map((x) => x.el));
        fields.filter((x) => x.url).forEach((x) => x.el.querySelector("input").addEventListener("input", upd));
        upd();
      }
      buildFields();
      const out = slotEl();
      const save = h("button", { type: "submit", class: "btn primary" }, pre.step ? "Add and finish" : twoStep ? "Add and continue" : "Add " + cfg.noun);
      const f = h("form", { class: "dialog-body" },
        pre.step ? h("p", { class: "hint" }, "Your login is filled in. Add the server details to finish.") : null,
        field("Name", nm),
        !fixed && data.plugins.length > 1 ? field("Type", plug.el) : null, fieldBox,
        level, trust.el, out,
        dialogFoot(button(pre.step ? "Skip for now" : "Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
        const settings = {};
        fields.forEach((x) => { const v = x.read(); if (v !== "" && v != null) settings[x.name] = v; });
        const addr = String(urlValue());
        const newId = uniqueID(slugify(nm.value) || cfg.noun);
        const r = await busy(save, "Adding…", () => api("POST", cfg.url, {
          id: newId, name: nm.value.trim(), plugin_id: plug.value, settings,
          access: sel.value, approve: true, allow_insecure_http: addr.startsWith("http://"), allow_private_network: privateHost(hostOf(addr)) }));
        if (r.ok) { added = { id: newId, plugin_id: plug.value, name: nm.value.trim(), settings }; close(true); } else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (!done) return;
    await refresh();
    await checkNew(added);
    if (!pre.step) await offerPair(added);
  }

  // checkNew checks a new account's login right away when that needs no input
  // (a receive-only account), so a typo shows up now, not at first use.
  async function checkNew(a) {
    const c = data[cfg.list].find((x) => x.id === a.id);
    if (!c || !c.enabled || !c.receive_only) { toast("Added."); return; }
    toast("Added. Checking the connection…");
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test");
    if (gone) return;
    await refresh();
    toast(r.ok ? c.name + " is connected." : c.name + ": " + errMsg(r), r.ok ? undefined : "bad");
  }

  // offerPair continues straight into the other half of a pair (for example
  // receiving after sending email) when the plugin names a pair group and
  // nothing of the other plugin is set up yet. Only settings the plugin marks
  // shared (such as the login) are copied. "Skip for now" ends the set-up.
  async function offerPair(a) {
    const mine = pluginOf(a.plugin_id);
    const other = pairOther(mine);
    if (!other) return;
    const shared = {};
    other.settings.forEach((st) => {
      const mineSt = mine.settings.find((x) => x.name === st.name && x.type === st.type);
      if (st.shared && mineSt && mineSt.shared && a.settings[st.name] != null) shared[st.name] = a.settings[st.name];
    });
    await addAccount({ plugin_id: other.id, name: other.name, settings: shared, step: 2 });
  }

  render();
  const extra = cfg.extras ? cfg.extras(box, () => gone) : null;
  return () => { gone = true; if (extra) extra(); };
}

// calendarsTab shows the calendar accounts.
function calendarsTab(box) {
  return accountsTab(box, { url: "/api/calendars", list: "calendars", noun: "calendar", article: "a",
    title: "Calendar accounts", hint: "Each account has its own access level.",
    empty: "Add an account to let the agent read, and optionally change, your events.",
    removeNote: "Your calendar itself is not touched." });
}

// channelsTab shows messaging accounts. Above them it asks for a guardian
// model when mail can arrive without one, and reminds the user to mark which
// contact is them while no one is marked.
function channelsTab(box) {
  const top = slotEl();
  const meTop = slotEl();
  const body = h("div", {});
  box.replaceChildren(h("div", { class: "stack-lg" }, meTop, top, body));
  mePrompt(meTop);
  const prompt = guardianPrompt(top);
  return accountsTab(body, { url: "/api/channels", list: "channels", noun: "channel", article: "a", onChange: prompt,
    removeNote: "Your contacts and the message log stay.", testPrompt: true, group: true });
}

// mePrompt shows a notice in box (a slot) while no contact is marked "This is
// me", with a link to the Contacts page where the user can do it.
async function mePrompt(box) {
  const r = await api("GET", "/api/people");
  if (!r.ok || r.data.people.some((p) => p.is_me)) return;
  setSlot(box, h("div", { class: "notice info", role: "status" },
    h("div", {}, h("strong", {}, "Tell Falco who you are"),
      h("p", {}, "Mark which contact is you, so the agent knows your name and can tell your own addresses from other people's. ", h("a", { href: "#/contacts" }, "Open Contacts"), ", edit yourself (add yourself first if needed) and choose “This is me”."))));
}

// guardianPrompt shows a notice in box (a slot) while an account can receive
// messages but no guardian model is set, with a one-click choice in place. It
// returns a function that checks again, for use after accounts change.
function guardianPrompt(box) {
  const check = async () => {
    const [m, c] = await Promise.all([api("GET", "/api/models"), api("GET", "/api/channels")]);
    if (!m.ok || !c.ok) return;
    const needs = c.data.channels.some((x) => x.enabled && x.receive_only) && !(m.data.roles && m.data.roles.guardian);
    if (!needs) { setSlot(box); return; }
    const chat = m.data.roles && m.data.roles.orchestrator;
    const done = () => { toast("Guardian model set."); check(); };
    const use = button("Use the chat model (" + (chat ? chat.model : "") + ")", async () => {
      const r = await busy(use, "Testing…", () => api("PUT", "/api/roles/guardian", { instance_id: chat.instance_id, model: chat.model, stream: chat.stream }));
      if (r.ok) done(); else toast(errMsg(r), "bad");
    }, "primary");
    setSlot(box, h("div", { class: "notice warn", role: "status" },
      h("div", {}, h("strong", {}, "Choose a guardian model"), h("p", {}, "It checks incoming mail before the agent sees it. Until one is set, every incoming message is held for you.")),
      h("div", { class: "row" }, button(chat ? "Choose another" : "Choose a model", () => guardianDialog(m.data, done)), chat ? use : null)));
  };
  check();
  return check;
}

// guardianDialog picks the guardian model in a dialog, without leaving the
// page. The model is tested and saved the same way as in Settings, Models.
async function guardianDialog(models, onSaved) {
  const done = await openDialog("Guardian model", (close) => {
    const pk = modelPicker(models, models.roles && models.roles.guardian);
    const out = slotEl();
    const save = h("button", { type: "submit", class: "btn primary" }, "Test and save");
    const f = h("form", { class: "dialog-body" },
      h("p", { class: "hint" }, "It only reads and answers, so any model that replies with text will do. A careful one is best."),
      pk.hasProviders ? pk.el : h("p", { class: "notice info" }, "Add a provider in Settings, Models first."), out,
      dialogFoot(button("Cancel", () => close(null), "ghost"), pk.hasProviders ? save : null));
    f.addEventListener("submit", async (e) => {
      e.preventDefault();
      const v = pk.get();
      if (!v.model) { setSlot(out, errorNote("Choose a model first.")); return; }
      const r = await busy(save, "Testing…", () => api("PUT", "/api/roles/guardian", v));
      if (r.ok) close(true); else setSlot(out, failReport(r));
    });
    return f;
  }, true);
  if (done && onSaved) onSaved();
}

// ---- Plugins tab -------------------------------------------------------------

// pluginsTab lists the bundled plugins in a table. Optional ones can be
// installed and removed; built-in ones are marked and cannot be removed.
async function pluginsTab(box) {
  let gone = false;
  const draw = async () => {
    const d = await loadOr(box, "/api/plugins");
    if (!d || gone) return;
    const table = dataTable([
      { label: "Name", cls: "main", cell: (p) => p.name },
      { label: "Type", cls: "muted", cell: (p) => p.adapter },
      { label: "Version", cls: "muted", cell: (p) => p.version },
      { label: "Status", cell: (p) => (p.protected ? pill("Built in", "info") : p.installed ? pill("Installed", "ok") : pill("Not installed")) },
      { label: "Purpose", cls: "text", cell: (p) => p.purpose },
      { label: "Actions", cls: "actions", cell: (p) => [
        button("Details", () => details(p), "small ghost", { "aria-label": "Details of " + p.name }),
        p.protected ? null : p.installed ? button("Uninstall", () => uninstall(p), "small ghost danger", { "aria-label": "Uninstall " + p.name })
          : button("Install", () => install(p), "small", { "aria-label": "Install " + p.name })] },
    ], d.plugins, { caption: "Plugins", onOpen: details });
    fill(box, card({ title: "Available plugins", hint: "Built-in plugins are always installed. Optional ones are added or removed here.", flush: true,
      body: d.plugins.length ? table : emptyIn("tool", "No plugins available", "Plugins that Falco ships with will appear here.") }));
  };

  // details shows one plugin's full description in a dialog.
  function details(p) {
    return openDialog(p.name, (close) => h("div", { class: "dialog-body" },
      settingsFacts([["Type", p.adapter], ["Version", p.version], ["Status", p.protected ? "Built in" : p.installed ? "Installed" : "Not installed"]]),
      h("p", {}, p.purpose),
      dialogFoot(button("Close", () => close(null), "primary"))));
  }
  async function install(p) {
    const r = await api("POST", "/api/plugins/" + encodeURIComponent(p.id) + "/install");
    if (!r.ok) toast(errMsg(r), "bad"); else toast(p.name + " installed.");
    draw();
  }
  async function uninstall(p) {
    const what = p.instances ? " Its " + p.instances + " account(s), their secrets, tool approvals and skill are deleted." : " Its skill is deleted.";
    if (!await confirmDialog("Uninstall " + p.name + "?", "The plugin is removed from Falco." + what + " Past conversations keep their history.", "Uninstall", true)) return;
    const r = await api("DELETE", "/api/plugins/" + encodeURIComponent(p.id));
    if (!r.ok) toast(errMsg(r), "bad"); else toast(p.name + " uninstalled.");
    draw();
  }
  await draw();
  return () => { gone = true; };
}

// ---- Skills tab --------------------------------------------------------------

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
      { label: "Actions", cls: "actions", cell: (s) => button("Open", () => edit(s), "small ghost", { "aria-label": "Open " + (s.name || s.id) }) },
    ], d.skills, { caption: "Skills", onOpen: edit });
    fill(box, card({ title: "Skills", hint: "Open a skill to read what it does and add your own preferences.", flush: true,
      body: d.skills.length ? table : emptyIn("tasks", "No skills installed", "Skills that Falco or its plugins ship with will appear here.") }));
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

// ---- Advanced tab ------------------------------------------------------------

const LIMIT_GROUPS = [
  { title: "Background workers", desc: "Background tasks are long jobs the agent runs on its own.", items: [
    ["max_concurrent_workers", "Tasks at the same time", "How many background tasks may run together."],
    ["default_worker_tool_calls", "Tool calls per task (default)", "Used when the agent does not choose a limit."],
    ["max_worker_tool_calls", "Tool calls per task (maximum)", "The most a single task may use."],
    ["default_worker_seconds", "Seconds per task (default)", "Used when the agent does not choose a limit."],
    ["max_worker_seconds", "Seconds per task (maximum)", "The longest a single task may run."]] },
  { title: "Conversation", desc: "How much the agent may do to answer one message.", items: [
    ["max_orchestrator_tool_calls", "Tool calls per reply", "The most tools the agent may use for one message. Reaching it stops the reply; you can then choose Continue."],
    ["max_model_retries", "Retries when a model fails", "Automatic tries before giving up."],
    ["loop_threshold", "Repeat detection", "Stops the agent if it repeats the same step this many times in a row."]] },
  { title: "Long chats", desc: "Models can only read so much at once. When a chat gets long, old tool output is shortened and old messages are summarised so the chat can go on.", items: [
    ["chunk_tokens", "Size of stored result pieces", "Large tool results are stored in pieces of about this many tokens and read piece by piece."],
    ["prune_trigger_percent", "Start shortening at (%)", "Begin shortening once the chat fills this share of the model's memory."],
    ["prune_target_percent", "Shorten down to (%)", "How full the chat should be afterwards. Must be lower than the start value."]] },
];

// advancedTab edits the numeric runtime limits, grouped by purpose. The cards
// share one form; each card's Save button saves all of it.
async function advancedTab(box) {
  const d = await loadOr(box, "/api/settings/runtime");
  if (!d) return;
  const inputs = {};
  const saves = [];
  const saveBtn = () => { const b = h("button", { type: "submit", class: "btn primary" }, "Save changes"); saves.push(b); return b; };
  const out = slotEl();
  const groups = LIMIT_GROUPS.map((g) => card({ title: g.title, hint: g.desc,
    body: h("div", { class: "form-grid" }, g.items.map(([key, label, hint]) => {
      inputs[key] = input("number", d[key], { min: "0", step: "1", inputmode: "numeric" });
      return field(label, inputs[key], hint);
    })), foot: saveBtn() }));
  const form = h("form", { class: "stack" }, h("p", { class: "notice info" }, "These limits protect you from runaway cost and time. Raise one only if you keep hitting it."), out, ...groups);
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const body = {};
    for (const k of Object.keys(inputs)) body[k] = parseInt(inputs[k].value, 10);
    const r = await busy(e.submitter || saves[0], "Saving…", () => api("PUT", "/api/settings/runtime", body));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    toast("Saved and applied.");
  });
  box.replaceChildren(form);
}
