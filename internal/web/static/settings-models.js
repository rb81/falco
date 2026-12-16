// Falco web UI: the Models tab of the settings screen (providers, model
// picker, roles and connection tests).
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

  // missedMedia lists the media types (images, audio) a preset's model is known
  // to make but the preset does not ask for.
  function missedMedia(w) {
    const caps = w.capabilities || [];
    const out = [];
    for (const [kind, word] of [["image", "images"], ["audio", "audio"]]) {
      if ((w.model_outputs || []).includes(kind) && !caps.includes(kind)) out.push(word);
    }
    return out;
  }

  // presetsCard manages named worker model presets, one card each.
  function presetsCard() {
    const add = () => presetDialog(null);
    const one = (w) => {
      const missed = missedMedia(w);
      return recordCard({ title: w.name,
        pills: [pill(w.mode === "one-shot" ? "One-shot" : "Uses tools", w.mode === "one-shot" ? "info" : ""),
          (w.capabilities || []).includes("image") ? pill("Images", "info") : null, (w.capabilities || []).includes("audio") ? pill("Audio", "info") : null,
          (w.inputs || []).includes("image") ? pill("Reads images", "info") : null, (w.inputs || []).includes("audio") ? pill("Hears audio", "info") : null],
        facts: ["Model: " + w.model],
        status: missed.length ? h("p", { class: "notice warn" }, "This model can make " + missed.join(" and ") + " but the preset only asks for text. Edit the preset to allow them.") : null,
        actions: [button("Edit", () => presetDialog(w), "small ghost", { "aria-label": "Edit " + w.name }),
          button("Remove", () => removePreset(w), "small ghost danger", { "aria-label": "Remove " + w.name })] });
    };
    return h("section", { class: "section" },
      sectionHead("Task model presets", "Named models the agent can choose for a particular task, for example “fast” for simple lookups and “deep” for hard problems. A built-in “general” worker, which uses the main agent’s model, is always available.", button("Add preset", add, "small")),
      models.worker_models.length ? recordList(models.worker_models, one, SETTINGS_PAGE)
        : emptyCard("sliders", "No presets yet", "Add one so the agent can pick a model by name for a task.", button("Add preset", add)));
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
    const outdated = models.providers.filter((p) => p.update);
    const done = await openDialog(cur ? "Edit " + cur.name : "Add a worker model preset", (close) => {
      const nm = input("text", cur ? cur.name : "", { maxlength: 64, placeholder: "fast" });
      if (cur) nm.disabled = true;
      // The mode follows the reference list's tool support until the user picks one.
      let touched = false;
      const mode = select([{ value: "agent", label: "Uses tools (searches, reads pages)" }, { value: "one-shot", label: "One-shot (a single reply, no tools)" }], cur ? (cur.mode || "agent") : "agent", () => { touched = true; }, "How it works");
      if (cur) touched = true;
      const structured = select([{ value: "auto", label: "Automatic (use what the model list says)" }, { value: "on", label: "Always ask for structured replies" }, { value: "off", label: "Never ask for structured replies" }],
        cur ? (cur.structured || "auto") : "auto", null, "Structured replies");
      // The output types the model makes. Images and audio need the one-shot mode.
      const have = (cur && cur.capabilities && cur.capabilities.length) ? cur.capabilities : ["text"];
      const outText = checkbox("Text", have.includes("text"));
      const outImage = checkbox("Images", have.includes("image"));
      const outAudio = checkbox("Audio", have.includes("audio"));
      // What the model can take in. Text is always accepted.
      const haveIn = (cur && cur.inputs) || [];
      const inImage = checkbox("Images", haveIn.includes("image"));
      const inAudio = checkbox("Audio", haveIn.includes("audio"));
      const makesMedia = () => outImage.box.checked || outAudio.box.checked;
      const syncMedia = () => {
        if (makesMedia()) { mode.value = "one-shot"; touched = true; }
      };
      for (const c of [outText, outImage, outAudio]) c.box.addEventListener("change", syncMedia);
      // The Images and Audio boxes follow the model list until the user touches them.
      let capsTouched = !!cur;
      for (const c of [outText, outImage, outAudio]) c.box.addEventListener("change", () => { capsTouched = true; });
      const mediaNote = slotEl();
      let made = [];
      const boxes = { text: outText, image: outImage, audio: outAudio };
      const words = { text: "text", image: "images", audio: "audio" };
      const labels = { text: "Text", image: "Images", audio: "Audio" };
      const list = (kinds, map) => kinds.map((k) => map[k]).join(" and ");
      // showMediaNote compares every output the model reports with the ticked
      // boxes. Providers can refuse a request that leaves one out (for example
      // image only, for a model that makes text and images).
      const showMediaNote = () => {
        if (!made.some((k) => k !== "text")) { setSlot(mediaNote, null); return; }
        const ticked = Object.keys(boxes).filter((k) => boxes[k].box.checked);
        const missing = made.filter((k) => !ticked.includes(k));
        const extra = ticked.filter((k) => !made.includes(k));
        if (!missing.length && !extra.length) setSlot(mediaNote, h("p", { class: "notice info", role: "status" }, "This model makes " + list(made, words) + ", so the matching boxes are ticked."));
        else if (!ticked.some((k) => k !== "text")) setSlot(mediaNote, h("p", { class: "notice warn", role: "status" }, "This model can make " + list(made.filter((k) => k !== "text"), words) + " but the preset only asks for text. Tick " + list(missing, labels) + " below, or it may fail."));
        else setSlot(mediaNote, h("p", { class: "notice warn", role: "status" }, "This model reports " + list(made, words) + ", but the preset asks for " + list(ticked, words) + ". " + (missing.length ? "Tick " + list(missing, labels) + " below" : "Untick " + list(extra, labels) + " below") + ", or the provider may refuse the request."));
      };
      for (const c of [outText, outImage, outAudio]) c.box.addEventListener("change", showMediaNote);
      const pk = modelPicker(models, cur, (info) => {
        made = ["text", "image", "audio"].filter((k) => (info.outputs || []).includes(k));
        if (made.some((k) => k !== "text") && !capsTouched) {
          for (const k of Object.keys(boxes)) boxes[k].box.checked = made.includes(k);
          syncMedia();
        }
        showMediaNote();
        if (touched || !info.features) return;
        mode.value = made.some((k) => k !== "text") ? "one-shot" : (info.features.tools ? "agent" : "one-shot");
      });
      const notes = textarea(cur ? (cur.notes || "") : "", 3, { maxlength: 1000, placeholder: "Optional. Tell the agent when to use this worker. A one-shot worker is described as having no tools and one reply unless you say more." });
      const out = slotEl();
      const label = () => (test.value ? (cur ? "Test and save changes" : "Test and save") : (cur ? "Save changes" : "Save"));
      const test = switchEl("Test the model before saving", true, () => { save.textContent = label(); }, ["Off", "On"]);
      const save = h("button", { type: "submit", class: "btn primary" }, label());
      const anyway = button("Save without this check", () => submit(true));
      anyway.hidden = true;
      const staleNote = outdated.length ? h("p", { class: "notice warn", role: "status" }, "A provider is out of date (" + outdated.map((p) => p.name).join(", ") + "), which can stop images and audio working. Close this and press Update next to it under Providers first.") : null;
      const f = h("form", { class: "dialog-body" }, staleNote, field("Name", nm, cur ? "The name cannot change. Remove the preset to rename it." : "Letters, digits, dot, underscore and hyphen."), pk.el, mediaNote,
        field("How it works", mode.el, "One-shot suits search models that cannot call tools. The agent gives it everything in the instructions and gets one reply back."),
        field("What it takes in", h("div", { class: "check-row" }, inImage.el, inAudio.el), "Text is always accepted. Tick Images or Audio if this model can read them. The agent only hands a worker the images or audio it can take."),
        field("What it makes", h("div", { class: "check-row" }, outText.el, outImage.el, outAudio.el), "Choose Images or Audio for a model that generates them. Files are saved with the task result and shown in the chat and on the task page. These presets are always one-shot, and the model check is skipped because it would create a file and may cost money."),
        field("Structured replies", structured.el, "Asks the provider to return answers in a fixed format, which makes them more reliable. Leave on Automatic unless a model fails because of it."),
        field("Advice for the agent", notes, "Shown to the agent when it chooses a worker."),
        settingRow("Test the model before saving", "The check sends two short requests. Turn it off for slow models, such as deep research, that cannot answer quickly.", test.el), out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), anyway, save));
      // submit tests and saves; force skips a test the provider refused for billing reasons.
      async function submit(force) {
        const caps = [outText.box.checked && "text", outImage.box.checked && "image", outAudio.box.checked && "audio"].filter(Boolean);
        if (!caps.length) { setSlot(out, errorNote("Choose at least one thing the model makes.")); return; }
        const v = Object.assign(pk.get(), { mode: mode.value, notes: notes.value, structured: structured.value, capabilities: caps, inputs: [inImage.box.checked && "image", inAudio.box.checked && "audio"].filter(Boolean) });
        if (makesMedia()) v.mode = "one-shot";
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
      syncMedia();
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
