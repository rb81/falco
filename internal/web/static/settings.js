// Falco web UI: the settings screen. Settings are grouped into vertical tabs:
// Agent, Models, Tools, Calendars, Channels, Plugins, Skills and Advanced. Everyday choices live in the first
// tabs; limits that rarely need changing are kept in Advanced. Pages that hold
// technical data (Models, Tools, Skills) have a second "Technical" tab with the
// raw JSON, so the first tab stays simple.
"use strict";

const SETTINGS_TABS = [
  { id: "agent", label: "Agent", icon: "chat", sub: "Name, tone and standing rules", lede: "Who your agent is and how it behaves in every chat.", build: agentTab },
  { id: "models", label: "Models", icon: "sliders", sub: "Providers and model choices", lede: "Models are the AI engines behind your agent. Connect a provider, then choose which model chats with you and which one does background work.", build: modelsTab, raw: "/api/models" },
  { id: "tools", label: "Tools", icon: "tool", sub: "What the agent can do", lede: "Tools let the agent act: search the web, read files or call other services. They come from tool servers (MCP). The agent can only use a tool you have allowed.", build: toolsTab, raw: "/api/mcp" },
  { id: "calendars", label: "Calendars", icon: "tasks", sub: "Your calendar accounts", lede: "Connect a calendar account so the agent can look up your schedule. You choose per account whether it may only read, also add and change events, or also delete them.", build: calendarsTab, raw: "/api/calendars" },
  { id: "channels", label: "Channels", icon: "chat", sub: "Email and messaging accounts", lede: "Connect the accounts the agent uses to send and receive messages. Each service has its own section. Email needs two: an SMTP Service to send and an IMAP Service to receive.", build: channelsTab, raw: "/api/channels" },
  { id: "quarantine", label: "Review", icon: "tasks", sub: "Held and quarantined messages", lede: "Messages that wait for your decision. Outgoing messages to new people are held until you approve them. Incoming messages the guardian flagged are hidden from the agent until you release them.", build: reviewTab },
  { id: "contacts", label: "Contacts", icon: "chat", sub: "People the agent may message", lede: "The agent can only message approved contacts. Contacts work across every channel and stay here even if a plugin is removed.", build: contactsTab, raw: "/api/contacts" },
  { id: "timers", label: "Timers", icon: "tasks", sub: "Reminders and scheduled actions", lede: "Reminders and actions the agent has scheduled, such as sending a message later. Plugins can add their own scheduled actions.", build: timersTab, raw: "/api/timers" },
  { id: "plugins", label: "Plugins", icon: "tool", sub: "Install and remove", lede: "Plugins add support for providers and services. Install one when you need it; removing it deletes its accounts, secrets and skill from Falco. Built-in plugins cannot be removed.", build: pluginsTab, raw: "/api/plugins" },
  { id: "skills", label: "Skills", icon: "tasks", sub: "Built-in know-how", lede: "Skills are ready-made instructions for common jobs. You can read each one and add your own preferences.", build: skillsTab, raw: "/api/skills" },
  { id: "advanced", label: "Advanced", icon: "sliders", sub: "Limits and long chats", lede: "Safety limits and long-chat handling. The defaults suit most people.", build: advancedTab },
];

// settingsView builds the tabbed settings screen into root. tabId picks the open tab.
async function settingsView(root, tabId) {
  const tab = SETTINGS_TABS.find((t) => t.id === tabId) || SETTINGS_TABS[0];
  const list = h("div", { class: "tabs", role: "tablist", "aria-orientation": "vertical", "aria-label": "Settings sections" });
  const panel = h("div", { class: "tabpanel", role: "tabpanel", id: "tabpanel", "aria-labelledby": "tab-" + tab.id, tabindex: "-1" });
  const buttons = SETTINGS_TABS.map((t) => {
    const b = h("a", {
      role: "tab", id: "tab-" + t.id, class: "tab" + (t === tab ? " current" : ""), href: "#/settings/" + t.id,
      "aria-selected": String(t === tab), "aria-controls": "tabpanel", tabindex: t === tab ? "0" : "-1",
    }, icon(t.icon), h("span", { class: "tab-text" }, h("span", { class: "tab-name" }, t.label), h("span", { class: "tab-sub" }, t.sub)));
    return b;
  });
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
  panel.append(h("h2", { class: "panel-title" }, tab.label), h("p", { class: "lede" }, tab.lede),
    h("p", { class: "applied" }, statusLight("ok", "Changes take effect straight away. You do not need to restart Falco.")));
  const body = h("div", { class: "panel-body" }, h("p", { class: "loading" }, "Loading…"));
  panel.append(body);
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
  } catch (e) { body.replaceChildren(h("p", { class: "notice bad" }, "Could not load this page. " + (e && e.message || ""))); }
  return () => { if (typeof cleanup === "function") cleanup(); };
}

// rawDataTab shows a settings page's stored data as JSON for power users.
// Secrets such as API keys are never part of it; only whether one is saved.
async function rawDataTab(box, tab) {
  const d = await loadOr(box, tab.raw);
  if (!d) return;
  box.replaceChildren(card("Raw data", "The data behind this page, exactly as Falco stores it. This is read-only and meant for troubleshooting or scripting. API keys are never included.",
    codeBlock(JSON.stringify(d, null, 2), "json"), h("p", { class: "hint" }, "Endpoint: " + tab.raw)));
}

// card is a titled block used to group related settings.
function card(title, desc, ...children) {
  return h("section", { class: "card" }, h("header", { class: "card-head" }, h("h3", {}, title), desc ? h("p", { class: "hint" }, desc) : null), ...children);
}

// loadOr fetches a path and returns data, or shows the error inside box and returns null.
async function loadOr(box, path) {
  const r = await api("GET", path);
  if (!r.ok) { box.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r))); return null; }
  return r.data;
}

// ---- Agent tab ---------------------------------------------------------------

// agentTab edits the agent's name, description, personality and general instructions.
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
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const form = h("form", { class: "stack" },
    card("Time and place", "Sent to the agent and its workers with every request, so “today” and “near me” mean the right thing.", field("Timezone", tz, "A name such as Europe/London. Starts as your browser’s zone."), tzList, field("Location", loc, "Optional. A city and country help with searches and local questions.")),
    card("Identity", "How the agent is named and described.", field("Name", name, "Shown in the chat. The agent also uses it to introduce itself."), field("Description", desc, "What this agent is for. It is shown to you and passed to the agent as background.")),
    card("Behaviour", "Instructions the agent reads at the start of every chat.", field("Personality", pers, "How it should sound, for example brief and direct, or warm and detailed."), field("Standing rules", gen, "Things it should always or never do, for example “Ask before deleting anything”.")),
    h("div", { class: "row end" }, save));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const r = await busy(save, "Saving…", () => api("PUT", "/api/instructions", {
      personality: pers.value, general_instructions: gen.value, agent_name: name.value.trim(), agent_description: desc.value.trim(),
      timezone: tz.value.trim(), location: loc.value.trim() }));
    if (!r.ok) { toast(errMsg(r), "bad"); return; }
    agentName = name.value.trim() || "Falco";
    toast("Saved. New chats and replies use it now.");
  });
  box.replaceChildren(form);
}

// ---- Models tab --------------------------------------------------------------

// hostOf returns the host part of a URL, or an empty string.
function hostOf(u) { try { return new URL(u).hostname; } catch (e) { return ""; } }

// modelPicker builds a provider drop-down plus a model box that fills itself in
// from the chosen provider. onInfo, if given, is called with each /model-info
// answer so the caller can react (for example to suggest a worker mode).
// It returns {el, get(), setBusy()}.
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
  const facts = h("p", { class: "hint", "aria-live": "polite" });
  let factsTimer = 0, factsSeq = 0;
  function showFacts() {
    clearTimeout(factsTimer);
    const name = model.value.trim();
    if (!name) { facts.textContent = ""; return; }
    factsTimer = setTimeout(async () => {
      const n = ++factsSeq;
      facts.textContent = "Looking up size and price…";
      const r = await api("GET", "/api/model-info?model=" + encodeURIComponent(name) + "&provider=" + encodeURIComponent(prov.value || ""));
      if (n !== factsSeq) return;
      if (r.ok && onInfo) onInfo(r.data);
      const noTools = r.ok && r.data.features && !r.data.features.tools;
      facts.textContent = r.ok ? modelFacts(r.data) + (r.data.matched && !r.data.from_provider ? ". Figures are approximate (from a public list)." : ".") +
        (noTools ? " Falco needs a model that can use tools, so this one may be refused when you save." : "") : "";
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
    let list = r.ok && r.data.models ? r.data.models : [];
    let note = "";
    if (!r.ok) note = errMsg(r) + " You can still type a model name.";
    else if (r.data.error) note = r.data.error + " You can still type a model name.";
    showFacts(); // the provider's list may now supply figures
    model.setOptions(list.map((m) => ({ value: m.id, label: m.name && m.name !== m.id ? m.name : m.id, detail: m.name && m.name !== m.id ? m.id : (m.context_length ? m.context_length.toLocaleString() + " tokens" : "") })), list.length ? "" : (note || "No models were listed. Type a model name."));
  }
  if (provOpts.length) load();
  const el = h("div", { class: "picker" }, field("Provider", prov.el), field("Model", model.el, "The list loads from the provider. You can also type a model name it did not list."), facts,
    h("div", { class: "field" }, stream.el));
  return { el, get: () => ({ instance_id: prov.value, model: model.value, stream: stream.value }), hasProviders: provOpts.length > 0 };
}

// testReport shows what the capability check found.
function testReport(test) {
  if (!test) return null;
  const row = (label, t) => h("li", {}, statusLight(t && t.passed ? "ok" : "bad", label + ": " + (t && t.passed ? "passed" : (t && t.detail) || "failed")));
  return h("ul", { class: "report" }, row("Replies with text", test.text), row("Can call tools", test.tool_call));
}

// modelsTab manages providers, the main model, the default worker and worker presets.
async function modelsTab(box) {
  let models = await loadOr(box, "/api/models");
  if (!models) return;
  const render = async () => {
    const m = await loadOr(box, "/api/models");
    if (!m) return;
    models = m;
    box.replaceChildren(providersCard(), roleCard("Chat model", "The model that talks with you and decides what to do. It must be able to call tools; saving runs a quick check.", "orchestrator"),
      roleCard("Background task model", "Used for background tasks. Leave it unset to use the chat model. A cheaper, faster model often works well here.", "worker"),
      roleCard("Guardian model", "Checks incoming messages before the agent sees them, and holds suspicious ones for you. It only reads and answers, so any model that replies with text will do; a careful one is best. Without it, incoming messages are held for you.", "guardian"), presetsCard());
  };

  // providersCard lists connected providers with add, key and remove actions.
  function providersCard() {
    const rows = models.providers.map((p) => {
      const host = hostOf(p.settings && p.settings.base_url);
      const keyState = p.configured_secrets && p.configured_secrets.length ? "Key saved" : "No key";
      const en = switchEl("Enabled", p.enabled, async (v) => {
        const r = await api("PUT", "/api/providers/" + encodeURIComponent(p.id), { enabled: v });
        if (!r.ok) { toast(errMsg(r), "bad"); return false; }
        render();
      }, ["Off", "On"]);
      const actions = h("div", { class: "row" }, button("Change key", () => changeKey(p), "small ghost"),
        p.deletable ? button("Remove", () => removeProvider(p), "small ghost danger") : null);
      return h("li", { class: "item" }, h("div", { class: "item-main" }, h("strong", {}, p.name), h("span", { class: "hint" }, host + " · " + keyState)), en.el, actions);
    });
    return card("Providers", "Services or programs that run models, including ones on your own computer. Your API key is stored on this computer.", h("ul", { class: "items" }, rows.length ? rows : h("li", { class: "hint" }, "No providers yet.")),
      h("div", { class: "row" }, button("Add a provider", addProvider, "primary")));
  }

  // roleCard edits one role (main or worker) with test-then-save.
  function roleCard(title, desc, role) {
    const cur = models.roles[role];
    const pk = modelPicker(models, cur);
    const out = h("div", { class: "report-slot", "aria-live": "polite" });
    const saveBtn = h("button", { type: "button", class: "btn primary" }, "Test and save");
    saveBtn.addEventListener("click", () => saveRole(role, pk, out, saveBtn));
    const active = cur ? statusLight("ok", "Active: " + cur.model) : statusLight("off", "Not set");
    const children = [h("div", { class: "row between" }, active), pk.hasProviders ? pk.el : h("p", { class: "hint" }, "Add a provider first."), out];
    if (pk.hasProviders) children.push(h("div", { class: "row end" }, saveBtn));
    return card(title, desc, ...children);
  }
  async function saveRole(role, pk, out, btn) {
    const v = pk.get();
    if (!v.model) { out.replaceChildren(h("p", { class: "notice bad" }, "Enter or choose a model first.")); return; }
    out.replaceChildren(statusLight("busy", "Testing the model…"));
    const r = await busy(btn, "Testing…", () => api("PUT", "/api/roles/" + role, v));
    if (r.ok) { toast("Saved. The model passed its checks and is in use now."); render(); return; }
    fill(out, h("p", { class: "notice bad", role: "alert" }, errMsg(r)), r.data && r.data.hint ? h("p", { class: "hint" }, r.data.hint) : null, testReport(r.data && r.data.test));
  }

  // presetsCard manages named worker model presets.
  function presetsCard() {
    const rows = models.worker_models.map((w) => h("li", { class: "item" },
      h("div", { class: "item-main" }, h("strong", {}, w.name), h("span", { class: "hint" }, w.model + (w.mode === "one-shot" ? " · one-shot (a single reply, no tools)" : ""))),
      button("Edit", () => presetDialog(w), "small ghost"),
      button("Remove", async () => {
        if (!await confirmDialog("Remove " + w.name + "?", "Tasks can no longer be given this model.", "Remove", true)) return;
        const r = await api("DELETE", "/api/worker-models/" + encodeURIComponent(w.name));
        if (!r.ok) toast(errMsg(r), "bad"); else render();
      }, "small ghost danger")));
    return card("Task model presets", "Named models the agent can choose for a particular task, for example “fast” for simple lookups and “deep” for hard problems.",
      h("ul", { class: "items" }, rows.length ? rows : h("li", { class: "hint" }, "None yet.")),
      h("div", { class: "row" }, button("Add a preset", () => presetDialog(null), "primary")));
  }
  // presetDialog adds a preset, or edits one when cur is given (the name stays).
  async function presetDialog(cur) {
    if (!models.providers.some((p) => p.enabled)) { toast("Add a provider first.", "bad"); return; }
    const done = await openDialog(cur ? "Edit " + cur.name : "Add a worker model preset", (close) => {
      const nm = input("text", cur ? cur.name : "", { maxlength: 64, placeholder: "fast" });
      if (cur) nm.disabled = true;
      // The mode follows OpenRouter's tool support until the user picks one.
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
      const out = h("div", { "aria-live": "polite" });
      const test = checkbox("Test the model before saving", true);
      const label = () => (test.box.checked ? (cur ? "Test and save changes" : "Test and save") : (cur ? "Save changes" : "Save"));
      const save = h("button", { type: "submit", class: "btn primary" }, label());
      test.box.addEventListener("change", () => { save.textContent = label(); });
      const f = h("form", { class: "dialog-body stack" }, field("Name", nm, cur ? "The name cannot change. Remove the preset to rename it." : "Letters, digits, dot, underscore and hyphen."), pk.el,
        field("How it works", mode.el, "One-shot suits search models that cannot call tools. The agent gives it everything in the instructions and gets one reply back."),
        field("Structured replies", structured.el, "Asks the provider to return answers in a fixed format, which makes them more reliable. Leave on Automatic unless a model fails because of it."),
        field("Advice for the agent", notes, "Shown to the agent when it chooses a worker."),
        field("Check", test.el, "The check sends two short requests. Turn it off for slow models, such as deep research, that cannot answer quickly."), out,
        h("div", { class: "row end" }, button("Cancel", () => close(null), "ghost"), save));
      // submit tests and saves; force skips a test the provider refused for billing reasons.
      async function submit(force) {
        const v = Object.assign(pk.get(), { mode: mode.value, notes: notes.value, structured: structured.value });
        if (cur) v.sort_order = cur.sort_order || 0;
        if (!nm.value.trim() || !v.model) { out.replaceChildren(h("p", { class: "notice bad" }, "Enter a name and a model.")); return; }
        if (force) v.force = true;
        if (!test.box.checked) v.skip_test = true;
        const r = await busy(save, test.box.checked ? "Testing…" : "Saving…", () => api("PUT", "/api/worker-models/" + encodeURIComponent(nm.value.trim()), v));
        if (r.ok) { close(true); return; }
        fill(out, h("p", { class: "notice bad", role: "alert" }, errMsg(r)), r.data && r.data.hint ? h("p", { class: "hint" }, r.data.hint) : null, testReport(r.data && r.data.test),
          r.data && r.data.can_save_anyway ? h("div", { class: "row" }, button("Save without this check", () => submit(true), "small")) : null);
      }
      f.addEventListener("submit", (e) => { e.preventDefault(); submit(false); });
      return f;
    }, true);
    if (done) { toast(cur ? "Preset updated." : "Preset saved."); render(); }
  }
  async function changeKey(p) {
    const done = await openDialog("Key for " + p.name, (close) => {
      const key = input("password", "", { autocomplete: "new-password", placeholder: "Paste a new key" });
      const f = h("form", { class: "dialog-body stack" }, field("API key", key, "Stored on this computer. It is never shown again."),
        h("div", { class: "row end" }, button("Remove key", () => close("clear"), "ghost danger"), button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save key")));
      f.addEventListener("submit", (e) => { e.preventDefault(); if (key.value) close("set:" + key.value); });
      return f;
    });
    if (!done) return;
    const body = done === "clear" ? { clear_api_key: true } : { api_key: done.slice(4) };
    const r = await api("PUT", "/api/providers/" + encodeURIComponent(p.id), body);
    if (!r.ok) toast(errMsg(r), "bad"); else { toast("Key updated."); render(); }
  }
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
      const ok = checkbox("", false);
      const hostNote = h("span", {});
      const upd = () => { hostNote.textContent = "I trust " + (hostOf(url.value) || "this address") + " to receive my messages and key."; };
      upd(); url.addEventListener("input", upd);
      ok.el.querySelector("span").replaceWith(hostNote);
      const out = h("div", { "aria-live": "polite" });
      const save = h("button", { type: "submit", class: "btn primary" }, "Add provider");
      const f = h("form", { class: "dialog-body stack" }, field("Type", pre.el), field("Name", nm), field("Address", url), field("API key", key, "Stored on this computer."), ok.el, out,
        h("div", { class: "row end" }, button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!ok.box.checked) { out.replaceChildren(h("p", { class: "notice bad" }, "Please confirm you trust this address.")); return; }
        const host = hostOf(url.value);
        const id = slugify(nm.value) || "provider";
        const priv = /^(localhost|127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|\[?::1\]?$)/.test(host) || host.endsWith(".local");
        const r = await busy(save, "Adding…", () => api("POST", "/api/providers", {
          id, name: nm.value.trim(), plugin_id: plugin.id, base_url: url.value.trim(), api_key: key.value, approve: true,
          allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: priv }));
        if (r.ok) close(true); else out.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Provider added."); render(); }
  }
  await render();
}

// ---- Tools tab ---------------------------------------------------------------

// toolsTab lists tool servers with a live status light and per-tool approval.
async function toolsTab(box) {
  let data = await loadOr(box, "/api/mcp");
  if (!data) return;
  let gone = false;
  const lights = {};

  // healthLight turns a server's health into a status light.
  const healthLight = (s) => {
    if (!s.enabled) return statusLight("off", "Off");
    const hl = s.health || {};
    if (hl.state === "ok") return statusLight("ok", "Connected · " + s.tools.length + (s.tools.length === 1 ? " tool" : " tools"));
    if (hl.state === "error") return statusLight("bad", hl.detail || "Cannot connect");
    return statusLight("warn", "Not checked yet");
  };
  const render = () => {
    fill(box, data.servers.map(serverCard),
      h("div", { class: "row" }, button("Add a tool server", addServer, "primary")));
  };
  const refresh = async () => { const d = await loadOr(box, "/api/mcp"); if (d) { data = d; render(); } };

  // check runs discovery for one server and updates its light in place.
  async function check(s, slot) {
    slot.replaceChildren(statusLight("busy", "Checking…"));
    const r = await api("POST", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/discover");
    if (gone) return;
    await refresh();
    if (!r.ok) toast(s.name + ": " + errMsg(r), "bad");
  }

  function serverCard(s) {
    const slot = h("div", { class: "light-slot", "aria-live": "polite" }, healthLight(s));
    lights[s.id] = slot;
    const en = switchEl("Enabled", s.enabled, async (v) => {
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), { enabled: v });
      if (!r.ok) { toast(errMsg(r), "bad"); return false; }
      refresh();
    }, ["Off", "On"]);
    const keySet = s.configured_secrets && s.configured_secrets.length;
    const url = s.settings && s.settings.server_url ? hostOf(s.settings.server_url) : "";
    const tools = s.tools.length ? h("ul", { class: "tools" }, s.tools.map((t) => toolRow(s, t))) : h("p", { class: "hint" }, s.enabled ? "No tools found yet. Choose “Check now” to look again." : "Turn the server on to see its tools.");
    const actions = h("div", { class: "row" }, s.enabled ? button("Check now", () => check(s, slot), "small") : null,
      button(keySet ? "Change key" : "Add key", () => setKey(s, keySet), "small ghost"),
      !s.builtin ? button("Change address", () => setUrl(s), "small ghost") : null,
      !s.builtin ? button("Remove", () => removeServer(s), "small ghost danger") : null);
    return h("section", { class: "card server" }, h("header", { class: "card-head row between" }, h("div", {}, h("h3", {}, s.name, s.builtin ? badge("Built-in") : null), h("p", { class: "hint" }, url + (keySet ? " · Key saved" : " · No key"))), en.el),
      slot, tools, actions);
  }

  // toolRow shows one tool with its approval switch.
  function toolRow(s, t) {
    const sw = switchEl("Approve " + t.name, t.approved, async (v) => {
      if (v && t.billable && !await confirmDialog("This tool may cost money", t.name + " is marked as billable. Allow the agent to use it?", "Allow", false)) return false;
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/tools/" + encodeURIComponent(t.name), { approved: v, version: t.version });
      if (!r.ok) { toast(errMsg(r), "bad"); if (r.status === 409) refresh(); return false; }
      refresh();
    }, ["Not allowed", "Allowed"]);
    return h("li", { class: "tool" }, h("div", { class: "item-main" }, h("strong", {}, t.name, t.billable ? badge("May cost money", "warn") : null, t.recommended ? badge("Recommended") : null), h("span", { class: "hint" }, t.description || "")), sw.el);
  }
  async function setKey(s, has) {
    const done = await openDialog("Key for " + s.name, (close) => {
      const key = input("password", "", { autocomplete: "new-password", placeholder: "Paste a key" });
      const f = h("form", { class: "dialog-body stack" }, field("API key", key, "Stored on this computer. It is never shown again."),
        h("div", { class: "row end" }, has ? button("Remove key", () => close("clear"), "ghost danger") : null, button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save key")));
      f.addEventListener("submit", (e) => { e.preventDefault(); if (key.value) close("set:" + key.value); });
      return f;
    });
    if (!done) return;
    const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), done === "clear" ? { clear_api_key: true } : { api_key: done.slice(4) });
    if (!r.ok) toast(errMsg(r), "bad"); else { toast("Key updated."); refresh(); }
  }
  async function setUrl(s) {
    const v = await promptDialog("Address for " + s.name, "Server address (changing it resets tool approvals)", s.settings.server_url, 500);
    if (v === null) return;
    const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), { server_url: v.trim() });
    if (!r.ok) toast(errMsg(r), "bad"); else { toast("Address updated. Tool approvals were reset."); refresh(); }
  }
  async function removeServer(s) {
    if (!await confirmDialog("Remove " + s.name + "?", "The server, its key and its tool approvals are deleted.", "Remove", true)) return;
    const r = await api("DELETE", "/api/mcp/servers/" + encodeURIComponent(s.id));
    if (!r.ok) toast(errMsg(r), "bad"); else refresh();
  }
  async function addServer() {
    const done = await openDialog("Add a tool server", (close) => {
      const nm = input("text", "", { maxlength: 60 });
      const url = input("url", "", { placeholder: "https://example.com/mcp" });
      const key = input("password", "", { autocomplete: "new-password", placeholder: "Optional" });
      const ok = checkbox("", false);
      const hostNote = h("span", {});
      const upd = () => { hostNote.textContent = "I trust " + (hostOf(url.value) || "this address") + " with what the agent sends it."; };
      upd(); url.addEventListener("input", upd);
      ok.el.querySelector("span").replaceWith(hostNote);
      const out = h("div", { "aria-live": "polite" });
      const save = h("button", { type: "submit", class: "btn primary" }, "Add server");
      const f = h("form", { class: "dialog-body stack" }, field("Name", nm), field("Address", url, "The web address of the tool server. After adding it, you choose which of its tools the agent may use."), field("API key", key), ok.el, out,
        h("div", { class: "row end" }, button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!ok.box.checked) { out.replaceChildren(h("p", { class: "notice bad" }, "Please confirm you trust this address.")); return; }
        const host = hostOf(url.value);
        const priv = /^(localhost|127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|\[?::1\]?$)/.test(host) || host.endsWith(".local");
        const r = await busy(save, "Adding…", () => api("POST", "/api/mcp/servers", {
          id: slugify(nm.value) || "server", name: nm.value.trim(), server_url: url.value.trim(), api_key: key.value, approve: true,
          allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: priv }));
        if (r.ok) close(true); else out.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Server added."); await refresh(); }
  }

  render();
  // Check each enabled server once on opening so the lights are current.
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

  const refresh = async () => { const d = await loadOr(box, cfg.url); if (d && !gone) { data = d; render(); } };
  const levelOptions = () => data.access_levels.map((l) => ({ value: l.name, label: l.label }));
  const levelText = (name) => (data.access_levels.find((l) => l.name === name) || {}).description || "";
  const pluginOf = (id) => data.plugins.find((p) => p.id === id);
  const lightFor = (c) => {
    if (!c.enabled) return statusLight("off", "Off");
    const hl = c.health || {};
    const when = hl.checked_at ? " · Last checked " + relTime(hl.checked_at) : "";
    if (hl.state === "ok") return statusLight("ok", "Connected" + when);
    if (hl.state === "error") return statusLight("bad", (hl.detail || "Cannot connect") + when);
    return statusLight("warn", "Never checked. Run a check.");
  };
  const render = () => {
    if (cfg.group) { renderGroups(); return; }
    const cards = data[cfg.list].map(accountCard);
    const empty = data.plugins.length
      ? cfg.empty
      : "No " + cfg.noun + " plugin is installed. Install one in the Plugins tab first.";
    fill(box, cards.length ? cards : h("p", { class: "hint" }, empty),
      data.plugins.length ? h("div", { class: "row" }, button("Add " + cfg.article + " " + cfg.noun, () => addAccount(), "primary")) : null);
  };
  // renderGroups shows one section per installed plugin: its own accounts and
  // its own "Add" button, so each service is set up on its own.
  const renderGroups = () => {
    if (!data.plugins.length) {
      fill(box, h("p", { class: "hint" }, "No " + cfg.noun + " plugin is installed. Install one in the Plugins tab first."));
      return;
    }
    fill(box, ...data.plugins.map((p) => {
      const mine = data[cfg.list].filter((c) => c.plugin_id === p.id);
      return h("div", { class: "stack" },
        h("h3", {}, p.name),
        p.purpose ? h("p", { class: "hint" }, p.purpose) : null,
        mine.length ? mine.map(accountCard) : h("p", { class: "hint" }, "No account yet."),
        h("div", { class: "row" }, button("Add " + p.name + " account", () => addAccount({ plugin_id: p.id, name: p.name }), "primary")));
    }));
  };
  const put = (c, body) => api("PUT", cfg.url + "/" + encodeURIComponent(c.id), body);

  // test checks the login and updates the account's light.
  async function test(c, slot) {
    slot.replaceChildren(statusLight("busy", "Checking…"));
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test");
    if (gone) return;
    await refresh();
    if (!r.ok) toast(c.name + ": " + errMsg(r), "bad");
  }

  // testByMessage asks for an address, sends one test message to it and updates the light.
  async function testByMessage(c, slot) {
    const to = await openDialog("Send a test from " + c.name, (close) => {
      const addr = input("text", "", { autocomplete: "off" });
      const f = h("form", { class: "dialog-body stack" }, field("Send the test to", addr, "Use an address you can read. One short message is sent."),
        h("div", { class: "row end" }, button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Send test")));
      f.addEventListener("submit", (e) => { e.preventDefault(); if (addr.value.trim()) close(addr.value.trim()); });
      return f;
    });
    if (!to) return;
    slot.replaceChildren(statusLight("busy", "Sending…"));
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

  function accountCard(c) {
    const slot = h("div", { class: "light-slot", "aria-live": "polite" }, lightFor(c));
    const en = switchEl("Enabled", c.enabled, async (v) => {
      const r = await put(c, { enabled: v });
      if (!r.ok) { toast(errMsg(r), "bad"); return false; }
      refresh();
    }, ["Off", "On"]);
    const sel = select(levelOptions(), c.access, async (v) => {
      const r = await put(c, { access: v });
      if (!r.ok) toast(errMsg(r), "bad");
      refresh();
    }, "Access level for " + c.name);
    const p = pluginOf(c.plugin_id);
    const shown = (p ? p.settings : []).filter((st) => st.type !== "secret" && c.settings[st.name] != null && c.settings[st.name] !== "");
    const detail = [p ? p.name : ""].concat(shown.map((st) => st.type === "url" ? hostOf(c.settings[st.name]) : String(c.settings[st.name]))).concat(c.receive_error ? ["Receiving failed: " + c.receive_error] : []).filter(Boolean).join(" · ");
    const secrets = p ? p.settings.filter((st) => st.type === "secret") : [];
    const actions = h("div", { class: "row" }, c.enabled ? button(cfg.testPrompt && !c.receive_only ? "Send a test" : "Check now", () => (cfg.testPrompt && !c.receive_only ? testByMessage(c, slot) : test(c, slot)), "small") : null,
      button("Rename", () => renameAccount(c), "small ghost"),
      secrets.length ? button("Change " + secrets.map((st) => st.label.toLowerCase()).join(" / "), () => setSecrets(c, secrets), "small ghost") : null,
      button("Remove", () => removeAccount(c), "small ghost danger"));
    return h("section", { class: "card server" },
      h("header", { class: "card-head row between" }, h("div", {}, h("h3", {}, c.name), h("p", { class: "hint" }, detail)), en.el),
      slot,
      field("What the agent may do", sel.el, levelText(c.access)),
      h("p", { class: "hint" }, "Tools: " + (c.tools.length ? c.tools.join(", ") : "none")),
      actions);
  }
  async function setSecrets(c, secrets) {
    const fields = secrets.map((st) => settingField(st, ""));
    const done = await openDialog("Update " + c.name, (close) => {
      const f = h("form", { class: "dialog-body stack" }, ...fields.map((x) => x.el),
        h("p", { class: "hint" }, "Stored on this computer. Never shown again. Leave a field empty to keep its current value."),
        h("div", { class: "row end" }, button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save")));
      f.addEventListener("submit", (e) => {
        e.preventDefault();
        const settings = {};
        fields.forEach((x) => { const v = x.el.querySelector("input").value; if (v) settings[x.name] = v; });
        if (Object.keys(settings).length) close(settings);
      });
      return f;
    });
    if (!done) return;
    const r = await put(c, { settings: done });
    if (!r.ok) toast(errMsg(r), "bad"); else { toast("Updated."); refresh(); }
  }
  async function renameAccount(c) {
    const done = await openDialog("Rename " + c.name, (close) => {
      const nm = input("text", c.name, { maxlength: 100 });
      const f = h("form", { class: "dialog-body stack" }, field("Name", nm, "Only the label changes. The agent’s tool names stay the same."),
        h("div", { class: "row end" }, button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save")));
      f.addEventListener("submit", (e) => { e.preventDefault(); if (nm.value.trim()) close(nm.value.trim()); });
      return f;
    });
    if (!done || done === c.name) return;
    const r = await put(c, { name: done });
    if (!r.ok) toast(errMsg(r), "bad"); else { toast("Renamed."); refresh(); }
  }
  async function removeAccount(c) {
    if (!await confirmDialog("Remove " + c.name + "?", "The account, its secrets and its tools are deleted from Falco. " + cfg.removeNote, "Remove", true)) return;
    const r = await api("DELETE", cfg.url + "/" + encodeURIComponent(c.id));
    if (!r.ok) toast(errMsg(r), "bad"); else refresh();
  }
  // uniqueID keeps an account id free of clashes with existing accounts.
  const uniqueID = (base) => {
    const taken = new Set(data[cfg.list].map((c) => c.id));
    let id = base;
    for (let n = 2; taken.has(id); n++) id = base + "-" + n;
    return id;
  };
  // addAccount opens the add dialog. pre (optional) fills in a plugin, a name
  // and settings, used when setting up the paired half of an account.
  async function addAccount(pre) {
    pre = pre && pre.plugin_id ? pre : {};
    let added = null;
    const fixed = pre.plugin_id ? pluginOf(pre.plugin_id) : null;
    const done = await openDialog(fixed ? "Add " + fixed.name + " account" : "Add " + cfg.article + " " + cfg.noun, (close) => {
      const nm = input("text", pre.name || "", { maxlength: 60 });
      const plug = select(data.plugins.map((p) => ({ value: p.id, label: p.name })), pre.plugin_id || data.plugins[0].id, () => buildFields(), "Plugin");
      const sel = select(levelOptions(), data.default_access, () => upd(), "Access level");
      const levelNote = h("p", { class: "hint" });
      const fieldBox = h("div", { class: "stack" });
      const ok = checkbox("", false);
      const hostNote = h("span", {});
      let fields = [];
      const urlValue = () => { const f = fields.find((x) => x.url); return f ? f.read() : ""; };
      function upd() {
        const host = hostOf(urlValue());
        hostNote.textContent = "I trust " + (host || "this server") + " with my " + cfg.noun + " login and data.";
        levelNote.textContent = levelText(sel.value);
      }
      function buildFields() {
        const p = pluginOf(plug.value);
        fields = p.settings.map((st) => { const x = settingField(st, (pre.settings || {})[st.name] || ""); x.url = st.type === "url"; x.type = st.type; x.name = st.name; return x; });
        fieldBox.replaceChildren(...fields.map((x) => x.el));
        fields.filter((x) => x.url).forEach((x) => x.el.querySelector("input").addEventListener("input", upd));
        upd();
      }
      buildFields();
      ok.el.querySelector("span").replaceWith(hostNote);
      const out = h("div", { "aria-live": "polite" });
      const save = h("button", { type: "submit", class: "btn primary" }, "Add " + cfg.noun);
      const f = h("form", { class: "dialog-body stack" }, field("Name", nm),
        !fixed && data.plugins.length > 1 ? field("Type", plug.el) : null, fieldBox,
        field("What the agent may do", sel.el), levelNote, ok.el, out,
        h("div", { class: "row end" }, button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!ok.box.checked) { out.replaceChildren(h("p", { class: "notice bad" }, "Please confirm you trust this address.")); return; }
        const settings = {};
        fields.forEach((x) => { const v = x.read(); if (v !== "" && v != null) settings[x.name] = v; });
        const addr = urlValue();
        const host = hostOf(addr);
        const priv = /^(localhost|127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|\[?::1\]?$)/.test(host) || host.endsWith(".local");
        const r = await busy(save, "Adding…", () => api("POST", cfg.url, {
          id: uniqueID(slugify(nm.value) || cfg.noun), name: nm.value.trim(), plugin_id: plug.value, settings,
          access: sel.value, approve: true, allow_insecure_http: addr.startsWith("http://"), allow_private_network: priv }));
        if (r.ok) { added = { plugin_id: plug.value, name: nm.value.trim(), settings }; close(true); } else out.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Added."); await refresh(); if (added) await offerPair(added); }
  }

  // offerPair suggests the other half of a pair (for example sending after
  // receiving email) when the plugin names a pair group, and nothing of the
  // other plugin is set up yet. Only settings the plugin marks shared (such as
  // the login) are copied.
  async function offerPair(a) {
    const mine = pluginOf(a.plugin_id);
    if (!mine || !mine.pair_group) return;
    const other = data.plugins.find((p) => p.id !== mine.id && p.pair_group === mine.pair_group && !data[cfg.list].some((c) => c.plugin_id === p.id));
    if (!other) return;
    if (!await confirmDialog("Set up " + other.name + " too?", "You added " + mine.name + ". Email needs both services. Your login is filled in; you add the server details for " + other.name + ".", "Continue")) return;
    const shared = {};
    other.settings.forEach((st) => {
      const mineSt = mine.settings.find((x) => x.name === st.name && x.type === st.type);
      if (st.shared && mineSt && mineSt.shared && a.settings[st.name] != null) shared[st.name] = a.settings[st.name];
    });
    await addAccount({ plugin_id: other.id, name: other.name, settings: shared });
  }

  render();
  const extra = cfg.extras ? cfg.extras(box, () => gone) : null;
  return () => { gone = true; if (extra) extra(); };
}

// calendarsTab shows the calendar accounts.
function calendarsTab(box) {
  return accountsTab(box, { url: "/api/calendars", list: "calendars", noun: "calendar", article: "a",
    empty: "No calendars yet. Add an account to let the agent read, and optionally change, your events.",
    removeNote: "Your calendar itself is not touched." });
}

// channelsTab shows messaging accounts, then the people and messages around them.
function channelsTab(box) {
  return accountsTab(box, { url: "/api/channels", list: "channels", noun: "channel", article: "a",
    empty: "No messaging accounts yet. Add an account so the agent can send messages for you.",
    removeNote: "Your contacts and the message log stay.", testPrompt: true, group: true });
}

// reviewTab, contactsTab and timersTab are core pages that work across all
// plugins. They share one builder and differ in the sections they show.
function reviewTab(box) { return coreSections(box, ["held", "quarantine"]); }
function contactsTab(box) { return coreSections(box, ["contacts"]); }
function timersTab(box) { return coreSections(box, ["timers"]); }

// coreSections draws the named sections into box and returns a cleanup function.
function coreSections(box, which) {
  const wrap = h("div", { class: "stack" });
  box.append(wrap);
  let gone = false;
  const isGone = () => false;
  const load = (path) => api("GET", path).then((r) => (r.ok ? r.data : null));
  const who = (m) => m.recipients.map((r) => (r.name ? r.name + " <" + r.identifier + ">" : r.identifier)).join(", ");

  async function draw() {
    const [held, quar, contacts, tm, guard] = await Promise.all([
      load("/api/channel-messages?status=held"), load("/api/channel-messages?status=quarantined"), load("/api/contacts"), load("/api/timers"), load("/api/models")]);
    if (gone || isGone() || !held || !quar || !contacts || !tm) return;
    const noGuardian = !!(guard && guard.roles && !guard.roles.guardian);
    const parts = {
      held: () => heldSection(held.messages),
      quarantine: () => quarantineSection(quar.messages, contacts.contacts, noGuardian),
      contacts: () => contactSection(contacts.contacts),
      timers: () => timerSection(tm.timers),
    };
    wrap.replaceChildren(...which.map((k) => parts[k]()));
  }
  const act = async (p) => { const r = await p; if (!r.ok) toast(errMsg(r), "bad"); draw(); };

  function heldSection(list) {
    const cards = list.map((m) => h("section", { class: "card" },
      h("h3", {}, m.subject || "(no subject)"), h("p", { class: "hint" }, "To: " + who(m)),
      h("pre", { class: "plain" }, m.body),
      h("div", { class: "row" },
        button("Approve contacts and send", () => act(api("POST", "/api/channel-messages/" + m.id + "/release", { approve_recipients: true })), "primary small"),
        button("Discard", () => act(api("POST", "/api/channel-messages/" + m.id + "/discard")), "small ghost danger"))));
    return h("div", { class: "stack" }, h("h3", {}, "Waiting for you"),
      cards.length ? cards : h("p", { class: "hint" }, "Nothing is waiting. Messages to people you have not approved yet appear here before anything is sent."));
  }

  // quarantineSection lists incoming messages the agent cannot see. The text
  // is shown as plain text only; the user decides to release, block or discard.
  function quarantineSection(list, contacts, noGuardian) {
    const cards = list.map((m) => {
      const from = m.recipients[0] || { identifier: "unknown" };
      const known = contacts.find((c) => c.identifier === from.identifier && c.plugin_id === m.plugin_id);
      return h("section", { class: "card" },
        h("h3", {}, m.subject || "(no subject)"),
        h("p", { class: "hint" }, "From: " + (from.name ? from.name + " <" + from.identifier + ">" : from.identifier) + " · verdict: " + (m.verdict || "unchecked")),
        m.detail ? h("p", { class: "hint" }, m.detail) : null,
        h("pre", { class: "plain" }, m.body),
        h("div", { class: "row" },
          button("Release to the agent", () => act(api("POST", "/api/channel-messages/" + m.id + "/release", {})), "primary small"),
          known && known.status !== "blocked" ? button("Block sender and discard", async () => {
            await api("PUT", "/api/contacts/" + known.id, { status: "blocked" });
            act(api("POST", "/api/channel-messages/" + m.id + "/discard"));
          }, "small ghost") : null,
          button("Discard", () => act(api("POST", "/api/channel-messages/" + m.id + "/discard")), "small ghost danger")));
    });
    return h("div", { class: "stack" }, h("h3", {}, "Quarantined"),
      noGuardian ? h("p", { class: "notice bad" }, "No guardian model is set, so every incoming message is quarantined. Choose one in Settings, Models.") : null,
      h("p", { class: "hint" }, "Incoming messages the guardian flagged. The agent cannot see them until you release one."),
      cards.length ? cards : h("p", { class: "hint" }, "Nothing is quarantined."));
  }

  function contactSection(list) {
    const rows = list.map((c) => h("div", { class: "row between" },
      h("span", {}, (c.name ? c.name + " " : "") + c.identifier + " · " + c.status + (c.is_approver ? " · approver" : "") + " · " + c.plugin_id),
      h("span", { class: "row" },
        c.status !== "approved" ? button("Approve", () => act(api("PUT", "/api/contacts/" + c.id, { status: "approved", is_approver: c.is_approver })), "small") : null,
        c.status === "approved" ? button(c.is_approver ? "Not an approver" : "Make approver", () => act(api("PUT", "/api/contacts/" + c.id, { status: "approved", is_approver: !c.is_approver })), "small ghost") : null,
        c.status !== "blocked" ? button("Block", () => act(api("PUT", "/api/contacts/" + c.id, { status: "blocked" })), "small ghost") : null,
        button("Delete", () => act(api("DELETE", "/api/contacts/" + c.id)), "small ghost danger"))));
    return h("div", { class: "stack" },
      rows.length ? rows : h("p", { class: "hint" }, "No contacts yet."),
      h("div", { class: "row" }, button("Add a contact", addContact, "small")));
  }

  async function addContact() {
    const inst = await load("/api/channels");
    if (!inst || !inst.channels.length) { toast("Add a messaging account first.", "bad"); return; }
    const done = await openDialog("Add a contact", (close) => {
      const acct = select(inst.channels.map((c) => ({ value: c.id, label: c.name })), inst.channels[0].id, null, "Account");
      const id = input("text", "", { autocomplete: "off" });
      const nm = input("text", "", { maxlength: 100 });
      const out = h("div", { "aria-live": "polite" });
      const f = h("form", { class: "dialog-body stack" }, field("Account", acct.el), field("Address", id), field("Name (optional)", nm), out,
        h("div", { class: "row end" }, button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Add")));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        const r = await api("POST", "/api/contacts", { instance_id: acct.value, identifier: id.value.trim(), name: nm.value.trim() });
        if (r.ok) close(true); else out.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
      });
      return f;
    }, true);
    if (done) draw();
  }

  function timerSection(list) {
    const rows = list.map((t) => h("div", { class: "row between" },
      h("span", {}, t.title + " · " + t.status + " · " + t.run_at + (t.every_seconds ? " · repeats" : "")),
      t.status === "pending" ? button("Cancel", () => act(api("DELETE", "/api/timers/" + t.id)), "small ghost danger") : null));
    return h("div", { class: "stack" },
      rows.length ? rows : h("p", { class: "hint" }, "No timers. The agent can set reminders and schedule actions."));
  }

  draw();
  return () => { gone = true; wrap.remove(); };
}

// ---- Plugins tab -------------------------------------------------------------

// pluginsTab lists the bundled plugins. Optional ones can be installed and
// removed; built-in ones are marked and cannot be removed.
async function pluginsTab(box) {
  let gone = false;
  const draw = async () => {
    const d = await loadOr(box, "/api/plugins");
    if (!d || gone) return;
    const cards = d.plugins.map((p) => {
      const action = p.protected ? h("span", { class: "hint" }, "Built in")
        : p.installed ? button("Uninstall", () => uninstall(p), "small ghost danger")
        : button("Install", () => install(p), "small primary");
      return h("section", { class: "card server" },
        h("header", { class: "card-head row between" },
          h("div", {}, h("h3", {}, p.name), h("p", { class: "hint" }, p.adapter + " · version " + p.version + (p.installed ? " · installed" : ""))), action),
        h("p", {}, p.purpose));
    });
    fill(box, cards.length ? cards : h("p", { class: "hint" }, "No plugins are available."));
  };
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

// skillsTab shows each skill's built-in text and lets you add preferences.
async function skillsTab(box) {
  const d = await loadOr(box, "/api/skills");
  if (!d) return;
  if (!d.skills.length) { box.replaceChildren(h("p", { class: "hint" }, "There are no skills installed.")); return; }
  box.replaceChildren(...d.skills.map((s) => {
    const pref = textarea(s.preferences, 4, { maxlength: 8192, placeholder: "Your preferences for this skill" });
    const save = h("button", { type: "submit", class: "btn primary small" }, "Save");
    const f = h("form", { class: "stack" }, h("details", { class: "fold" }, h("summary", {}, "What this skill does"), h("div", { class: "fold-text" }, renderMarkdown(s.core_text))),
      field("Your preferences", pref, "Added to this skill's instructions, for example your preferred sources or format."), h("div", { class: "row end" }, save));
    f.addEventListener("submit", async (e) => {
      e.preventDefault();
      const r = await busy(save, "Saving…", () => api("PUT", "/api/skills/" + encodeURIComponent(s.id), { preferences: pref.value }));
      if (!r.ok) toast(errMsg(r), "bad"); else toast("Saved. The skill uses it from the next reply.");
    });
    return card(s.name || s.id, "Version " + s.version, f);
  }));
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

// advancedTab edits the numeric runtime limits, grouped by purpose.
async function advancedTab(box) {
  const d = await loadOr(box, "/api/settings/runtime");
  if (!d) return;
  const inputs = {};
  const groups = LIMIT_GROUPS.map((g) => card(g.title, g.desc, ...g.items.map(([key, label, hint]) => {
    inputs[key] = input("number", d[key], { min: "0", step: "1", inputmode: "numeric" });
    return field(label, inputs[key], hint);
  })));
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const form = h("form", { class: "stack" }, h("p", { class: "notice info" }, "These limits protect you from runaway cost and time. Raise one only if you keep hitting it."), ...groups, h("div", { class: "row end" }, save));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const body = {};
    for (const k of Object.keys(inputs)) body[k] = parseInt(inputs[k].value, 10);
    const r = await busy(save, "Saving…", () => api("PUT", "/api/settings/runtime", body));
    if (!r.ok) toast(errMsg(r), "bad"); else toast("Saved and applied.");
  });
  box.replaceChildren(form);
}
