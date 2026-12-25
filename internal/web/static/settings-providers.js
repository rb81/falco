// Falco web UI: the Providers page of the settings screen. A provider is an
// instance of an inference plugin. The list is one collection table whose rows
// open the provider's own page (#/settings/providers/<id>), where its name,
// address and key edit inline; #/settings/providers/new adds one. Choosing
// which model to use is in settings-models.js.
"use strict";

// PROVIDER_PAGE is where a provider's own page lives: #/settings/providers/<id>,
// or #/settings/providers/new for the add form.
const PROVIDER_PAGE = "#/settings/providers/";

// providersTab lists the connected providers as one collection table; clicking
// a row opens the provider's own page. The add action sits in the page head.
async function providersTab(box) {
  const m = await loadOr(box, "/api/models", () => providersTab(box));
  if (!m) return;
  const providers = m.providers || [];
  // openProvider navigates to the provider's own page.
  const openProvider = (p) => { location.hash = PROVIDER_PAGE + encodeURIComponent(p.id); };
  const addProvider = () => { location.hash = PROVIDER_PAGE + "new"; };
  setSettingsHeadAction(button("Add provider", addProvider, "primary"));

  // rowMenu is the one menu of a row: the link to the provider's page, then
  // the update when one waits, and the removal last and confirmed.
  function rowMenu(p) {
    const items = [{ label: "Open details", icon: "edit", onclick: () => openProvider(p) }];
    if (p.update) items.push({ label: "Review update", icon: "download", onclick: () => openUpdateReview(p.id) });
    if (p.deletable) items.push({ label: "Remove provider", icon: "trash", danger: true, onclick: () => removeProvider(p, () => providersTab(box)) });
    return menuButton("more", "Actions for " + p.name, items);
  }

  const out = slotEl();
  const table = dataTable([
    { label: "Name", cls: "main", cell: (p) => p.name },
    { label: "Endpoint", cell: (p) => (p.settings && p.settings.base_url) || "Not set" },
    { label: "API key", cell: (p) => (p.configured_secrets && p.configured_secrets.length ? "Saved" : "Not set") },
    { label: "Status", cell: (p) => [pill(p.enabled ? "Enabled" : "Off", p.enabled ? "ok" : ""), updatePill(p)] },
    { label: "Actions", cls: "actions", cell: (p) => rowMenu(p) },
  ], providers, { caption: "Connected providers", onOpen: openProvider, pageSize: SETTINGS_PAGE });

  fill(box, h("div", { class: "stack-lg" }, out,
    h("section", { class: "section" },
      sectionHead("Connected providers", "Services or programs that run models, including ones on your own computer. Your API key is stored on this computer."),
      providers.length ? table
        : emptyCard("server", "No providers yet", "Connect a provider to choose the models your agent uses.", button("Add provider", addProvider, "primary")))));

  // removeProvider deletes a provider after asking, then redraws the list.
  async function removeProvider(p, done) {
    if (!await confirmDialog("Remove " + p.name + "?", "Its saved key is deleted. This fails if a model still uses it.", "Remove", true)) return;
    const r = await api("DELETE", "/api/providers/" + encodeURIComponent(p.id));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    toast("Provider removed.");
    done();
  }
}

// providerNewPage is the add form on its own page, #/settings/providers/new:
// the type lists every installed provider plugin and the presets follow the
// chosen plugin; "Other" is always offered for a custom address. Saving
// returns to the list.
async function providerNewPage(box) {
  const back = h("a", { class: "back", href: "#/settings/providers" }, icon("back"), h("span", {}, "All providers"));
  const m = await loadOr(box, "/api/models", () => providerNewPage(box));
  if (!m) return;
  const plugins = m.plugins || [];
  if (!plugins.length) {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("div", { class: "notice info", role: "status" },
        h("div", {}, h("strong", {}, "No provider plugin installed"), h("p", {}, "Install a provider plugin in the Plugins tab, then add the provider here.")),
        h("div", { class: "row" }, h("a", { class: "btn", href: "#/settings/plugins" }, "Open Plugins")))));
    return;
  }
  document.title = "New provider · Providers · Settings · Falco";
  const nm = input("text", "", { maxlength: 60 });
  const url = input("url", "", { placeholder: "https://…/v1" });
  const key = input("password", "", { autocomplete: "new-password", placeholder: "Leave empty for local servers" });
  const trust = trustBox("");
  const upd = () => trust.set("I trust " + (hostOf(url.value) || "this address") + " to receive my messages and key.");
  upd(); url.addEventListener("input", upd);
  // presetsOf lists one plugin's presets plus "Other" for a custom address.
  const presetsOf = (plugin) => (plugin.presets || []).map((p) => ({ value: p.id, label: p.label, detail: p.detail, name: p.name || p.label, url: (p.settings || {}).base_url || "" }))
    .concat([{ value: "custom", label: "Other", detail: "Your own address", name: "", url: "" }]);
  let presets = presetsOf(plugins[0]);
  // applyPreset copies the chosen preset's name and address into the fields.
  const applyPreset = (v) => {
    const p = presets.find((x) => x.value === v);
    if (!p) return;
    nm.value = p.name;
    url.value = p.url;
    upd();
  };
  const pre = select(presets, presets[0].value, applyPreset, "Preset");
  const plug = select(plugins.map((p) => ({ value: p.id, label: p.name })), plugins[0].id, (v) => {
    presets = presetsOf(plugins.find((p) => p.id === v) || plugins[0]);
    pre.setOptions(presets);
    applyPreset(pre.value);
  }, "Type");
  applyPreset(presets[0].value);
  const out = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, "Add provider");
  const form = h("form", { class: "stack-lg" },
    card({ title: "New provider",
      body: [field("Type", plug.el), field("Preset", pre.el, { help: "A preset fills in the name and address of a known service; Other lets you type your own." }),
        field("Name", nm), field("Address", url),
        field("API key", key, { help: "Stored on this computer and never shown again. Leave empty for local servers that need no key." }),
        trust.el, out],
      foot: [save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
    const taken = new Set((m.providers || []).map((p) => p.id));
    let id = slugify(nm.value) || "provider";
    for (let n = 2; taken.has(id); n++) id = (slugify(nm.value) || "provider") + "-" + n;
    const r = await busy(save, "Adding…", () => api("POST", "/api/providers", {
      id, name: nm.value.trim(), plugin_id: plug.value, base_url: url.value.trim(), api_key: key.value, approve: true,
      allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: privateHost(hostOf(url.value)) }));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    toast("Provider added.");
    location.hash = "#/settings/providers";
  });
  fill(box, h("div", { class: "stack-lg" }, back, form));
}

// providerPage is one provider's own page, #/settings/providers/<id>: its
// name, address and key edit inline in one form, the Enabled switch saves as
// soon as it moves, and Remove sits far left in the foot. Saving stays on the
// page; Remove returns to the list. #/settings/providers/new opens the add
// form, unless a provider whose id is "new" exists, which stays reachable.
async function providerPage(box, sub) {
  const back = h("a", { class: "back", href: "#/settings/providers" }, icon("back"), h("span", {}, "All providers"));
  const m = await loadOr(box, "/api/models", () => providerPage(box, sub));
  if (!m) return;
  const p = (m.providers || []).find((x) => x.id === sub);
  if (!p && sub === "new") { providerNewPage(box); return; }
  if (!p) {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "This provider does not exist. It may have been removed.")));
    return;
  }
  document.title = p.name + " · Providers · Settings · Falco";
  const out = slotEl();
  const note = slotEl();
  // The Enabled switch saves as soon as it moves, like every on/off setting.
  const en = switchEl("Enabled", p.enabled, async (v) => {
    const r = await api("PUT", "/api/providers/" + encodeURIComponent(p.id), { enabled: v });
    if (!r.ok) { failIn(note, errMsg(r)); return false; }
    setSlot(note);
    toast(v ? "Provider enabled." : "Provider off. Its models are not used.");
    return true;
  }, ["Off", "On"]);
  const nm = input("text", p.name, { maxlength: 100 });
  const url = input("url", (p.settings && p.settings.base_url) || "", { placeholder: "https://…/v1" });
  const keySet = !!(p.configured_secrets && p.configured_secrets.length);
  const key = input("password", "", { autocomplete: "new-password", placeholder: keySet ? "Saved. Leave empty to keep it." : "No key saved yet." });
  const clearKey = checkbox("Remove the saved key", false);
  clearKey.el.hidden = !keySet;
  // The trust confirmation appears only when the address changes, because the
  // agent's calls and key go to whatever address is saved.
  const firstUrl = url.value;
  const trust = trustBox("");
  const upd = () => {
    const changed = url.value.trim() !== firstUrl;
    trust.el.hidden = !changed;
    if (changed) trust.set("I trust " + (hostOf(url.value) || "this address") + " to receive my messages and key.");
  };
  upd(); url.addEventListener("input", upd);
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const form = h("form", { class: "stack-lg" },
    card({ title: p.name, status: [pill(p.enabled ? "Enabled" : "Off", p.enabled ? "ok" : ""), updatePill(p)],
      body: [note, out,
        settingRow("Enabled", null, en.el, "Turn off to stop the agent using this provider's models."),
        field("Name", nm, { help: "The display name only. Roles and worker presets keep pointing at this provider." }),
        field("Address", url),
        trust.el,
        field("API key", key, { hint: keySet ? "Saved. Leave empty to keep it." : "No key is saved yet.", help: "Stored on this computer and never shown again." }),
        clearKey.el],
      foot: [p.deletable ? [button("Remove", () => removeProvider(), "ghost danger", { "aria-label": "Remove " + p.name }), h("span", { class: "spacer" })] : null,
        p.update ? button("Update", () => openUpdateReview(p.id), "", { "aria-label": "Review the update for " + p.name }) : null,
        save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    setSlot(out);
    const body = {};
    if (nm.value.trim() && nm.value.trim() !== p.name) body.name = nm.value.trim();
    const addr = url.value.trim();
    if (addr !== firstUrl) {
      if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
      body.base_url = addr;
      body.allow_insecure_http = addr.startsWith("http://");
      body.allow_private_network = privateHost(hostOf(addr));
    }
    if (key.value) body.api_key = key.value;
    if (keySet && clearKey.box.checked) body.clear_api_key = true;
    if (!Object.keys(body).length) { toast("Nothing changed."); return; }
    const r = await busy(save, "Saving…", () => api("PUT", "/api/providers/" + encodeURIComponent(p.id), body));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    toast("Saved.");
    providerPage(box, sub);
  });
  // removeProvider deletes the provider after asking, then returns to the list.
  async function removeProvider() {
    if (!await confirmDialog("Remove " + p.name + "?", "Its saved key is deleted. This fails if a model still uses it.", "Remove", true)) return;
    const r = await api("DELETE", "/api/providers/" + encodeURIComponent(p.id));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    toast("Provider removed.");
    location.hash = "#/settings/providers";
  }
  fill(box, h("div", { class: "stack-lg" }, back, form));
}
