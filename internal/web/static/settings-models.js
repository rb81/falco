// Falco web UI: the Models tab of the settings screen: the chat, background and
// guardian models, the model picker and connection tests. Providers are in settings-providers.js, worker presets in settings-workers.js.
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
  if (i.window && i.window.tokens) rows.push(["Context", fmtTokens(i.window.tokens) + " tokens" + (i.window.source === "override" ? " (set by you)" : "")]);
  else if (i.context_length) rows.push(["Context", fmtTokens(i.context_length) + " tokens"]);
  // Each price side is printed only when the list knows it, so an unknown
  // side never reads as "$0.00".
  const price = [];
  if (i.input_per_million) price.push("$" + i.input_per_million.toFixed(2) + " in");
  if (i.output_per_million) price.push("$" + i.output_per_million.toFixed(2) + " out");
  rows.push(["Price", price.length ? price.join(" / ") + " per million tokens" : "Not listed, or free"]);
  if (i.features) rows.push(["Tools", i.features.tools ? "Can use tools" + (i.features.structured_output ? " · structured answers" : "") : "No tool support listed"]);
  if (!i.exact) rows.push(["Closest match", i.matched_id]);
  if (!i.from_provider) rows.push(["Source", "A public list, so figures are approximate"]);
  if (i.needs_update) rows.push(["Model list", "Saved copy. Update your provider under Providers to refresh it."]);
  return rows;
}

// contextWindowBox lets the user fix a model's context size. It shows nothing
// when the provider or the public list gave an exact answer. When the size is
// unknown it warns, offers the similar models that were found (each with its
// size) and a box to type one. Only the size is saved; the provider and model
// in use never change. Typing 0 or pressing Reset looks the size up again.
// A failed save shows inline, never as a toast alone.
function contextWindowBox(i, instanceID, model, refresh) {
  const w = i && i.window;
  if (!w || (w.source !== "unknown" && w.source !== "guess" && w.source !== "override")) return null;
  const out = slotEl();
  const save = async (tokens) => {
    const r = await api("PUT", "/api/models/context-window", { instance_id: instanceID, model, tokens });
    if (r.ok) { setSlot(out); toast("Saved the context size."); refresh(); } else failIn(out, errMsg(r));
  };
  const size = input("number", w.source === "override" ? w.tokens : "", { min: "1024", max: "10000000", placeholder: "Tokens, for example 131072" });
  const row = h("div", { class: "field-row" }, field("Context size in tokens", size), button("Save", () => save(parseInt(size.value, 10) || 0)),
    w.source === "override" ? button("Reset", () => save(0)) : null);
  const picks = (w.candidates || []).map((c) => button(fmtTokens(c.context_length) + " tokens: " + c.id, () => save(c.context_length)));
  const lead = w.source === "unknown"
    ? "Falco could not find this model's context size, so it assumes " + fmtTokens(8192) + " tokens. That is small and makes the agent re-read its own results. " +
      (picks.length ? "Several similar models are listed with different sizes. Pick yours, or type the size." : "Type the size, or leave it and keep the small default.")
    : w.source === "guess" ? "The size comes from the closest listed model (" + w.matched_id + "). Type a size if that is wrong." : null;
  return h("div", { class: "stack" }, out, lead ? h("p", { class: "notice warn", role: "status" }, lead) : null, picks.length ? h("div", { class: "row" }, picks) : null, row);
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
      // A failed lookup says so in muted text instead of showing nothing.
      if (!r.ok) { setSlot(facts, h("p", { class: "hint" }, "The size and price could not be loaded just now.")); return; }
      if (onInfo) onInfo(r.data);
      const noTools = r.data.features && !r.data.features.tools;
      setSlot(facts, settingsFacts(modelFactRows(r.data)), contextWindowBox(r.data, prov.value, name, showFacts),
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
    h("div", { class: "form-grid" }, field("Provider", prov.el), field("Model", model.el, { help: "The list loads from the provider. You can also type a model name it did not list." })),
    facts, settingRow("Stream replies", null, stream.el, "Show the reply as it is written instead of all at once."));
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

// modelsTab chooses the chat, background and guardian models from the providers
// that are connected. /api/models is fetched once per render, inside render
// itself, so opening the tab does not ask for it twice. With no enabled
// provider the page shows one empty state with the way to connect one, instead
// of one empty card per role.
async function modelsTab(box) {
  let models = null;
  const render = async () => {
    const m = await loadOr(box, "/api/models", render);
    if (!m) return;
    models = m;
    if (!(m.providers || []).some((p) => p.enabled)) {
      box.replaceChildren(emptyCard("chip", "No provider yet", "Connect a provider first, then choose the models your agent uses here.",
        h("a", { class: "btn primary", href: "#/settings/providers" }, "Open Providers")));
      return;
    }
    box.replaceChildren(h("div", { class: "stack-lg" },
      roleCard("Chat model", "The model that talks with you and decides what to do; it must be able to call tools.", "orchestrator"),
      roleCard("Background task model", "Used for background tasks; a cheaper, faster model often works well here.", "worker"),
      roleCard("Guardian model", "Checks incoming messages before the agent sees them and holds suspicious ones for you.", "guardian")));
  };

  // roleCard edits one role (chat, background or guardian) with test-then-save.
  // The pre-filled picker already shows the model in use, so the card repeats
  // it nowhere else. An optional role that is unset says so in muted text
  // rather than a pill, because its fallback is not a problem. The role's
  // explanation sits in a help tooltip beside the card title.
  function roleCard(title, desc, role) {
    const cur = models.roles[role];
    const pk = modelPicker(models, cur);
    const out = slotEl();
    let status;
    if (cur) status = pill("Active", "ok");
    else if (role === "orchestrator") status = pill("Not set", "");
    else status = h("span", { class: "hint" }, role === "worker" && models.roles.orchestrator ? "Using the chat model" : "Not set");
    const saveBtn = h("button", { type: "button", class: "btn primary" }, "Test and save");
    saveBtn.addEventListener("click", () => saveRole(role, pk, out, saveBtn));
    const chat = models.roles.orchestrator;
    const same = role !== "orchestrator" && chat && !(cur && cur.model === chat.model && cur.instance_id === chat.instance_id);
    const useChat = same ? button("Use the chat model", async () => {
      const r = await busy(useChat, "Testing…", () => api("PUT", "/api/roles/" + role, { instance_id: chat.instance_id, model: chat.model, stream: chat.stream }));
      if (r.ok) { toast("Saved. The model passed its checks and is in use now."); render(); } else failIn(out, errMsg(r));
    }) : null;
    // The guardian's consequences sit in a body notice, not in the card hint.
    const guardianNote = role === "guardian" && !cur ? h("p", { class: "notice info", role: "status" }, "No guardian model is set, so incoming messages are held for you. Any model that replies with text will do; a careful one is best.") : null;
    return card({ title, help: desc, status,
      body: [guardianNote, pk.el, out],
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

  await render();
}
