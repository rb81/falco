// Falco web UI: the Models tab of the settings screen (providers, model
// picker, roles and connection tests). Worker presets are in settings-workers.js.
"use strict";

// hostOf returns the host part of a URL, or an empty string.
function hostOf(u) { try { return new URL(u).hostname; } catch (e) { return ""; } }

// modelFactRows turns a /model-info reply into label and value pairs: context
// size, price and tool support. It says so when nothing matched.
function modelFactRows(i) {
  if (i && i.unavailable) return [["Size and price", i.needs_update
    ? "Your provider needs updating before it can load the model list. Press Update next to it under Providers."
    : "Could not load the model list just now, so they are unknown."]];
  if (!i || !i.matched) return [["Size and price", "Nothing found for this model."]];
  const rows = [];
  if (i.context_length) rows.push(["Context", fmtTokens(i.context_length) + " tokens"]);
  rows.push(["Price", (i.input_per_million || i.output_per_million)
    ? "$" + (i.input_per_million || 0).toFixed(2) + " in / $" + (i.output_per_million || 0).toFixed(2) + " out per million tokens" : "Not listed, or free"]);
  if (i.features) rows.push(["Tools", i.features.tools ? "Can use tools" + (i.features.structured_output ? " · structured answers" : "") : "No tool support listed"]);
  if (!i.exact) rows.push(["Closest match", i.matched_id]);
  if (!i.from_provider) rows.push(["Source", "A public list, so figures are approximate"]);
  if (i.needs_update) rows.push(["Model list", "Saved copy. Update your provider under Providers to refresh it."]);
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

// modelsTab manages providers and the chat, background and guardian models.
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
      roleCard("Guardian model", "Checks incoming messages before the agent sees them, and holds suspicious ones for you. It only reads and answers, so any model that replies with text will do; a careful one is best. Without it, incoming messages are held for you.", "guardian")));
  };

  // providersCard lists connected providers, one card each with its actions.
  function providersCard() {
    const add = button("Add provider", addProvider, "small");
    const one = (p) => recordCard({ title: p.name,
      pills: [pill(p.enabled ? "Enabled" : "Off", p.enabled ? "ok" : ""), updatePill(p)],
      text: "Endpoint: " + (hostOf(p.settings && p.settings.base_url) || "not set"),
      facts: [p.configured_secrets && p.configured_secrets.length ? "Key saved" : "No key"],
      actions: [
        button(p.enabled ? "Turn off" : "Turn on", () => toggleProvider(p), "small ghost", { "aria-label": (p.enabled ? "Turn off " : "Turn on ") + p.name }),
        p.update ? button("Update", () => updateInstance(p, render), "small primary", { "aria-label": "Review the update for " + p.name }) : null,
        button("Change key", () => changeKey(p), "small ghost", { "aria-label": "Change key for " + p.name }),
        p.deletable ? button("Remove", () => removeProvider(p), "small ghost danger", { "aria-label": "Remove " + p.name }) : null] });
    return h("section", { class: "section" },
      sectionHead("Providers", "Services or programs that run models, including ones on your own computer. Your API key is stored on this computer.", add),
      models.providers.length ? recordList(models.providers, one, SETTINGS_PAGE)
        : emptyCard("sliders", "No providers yet", "Connect a provider to choose the models your agent uses.", button("Add provider", addProvider)));
  }

  // toggleProvider turns a provider on or off.
  async function toggleProvider(p) {
    const r = await api("PUT", "/api/providers/" + encodeURIComponent(p.id), { enabled: !p.enabled });
    if (!r.ok) toast(errMsg(r), "bad"); else render();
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
