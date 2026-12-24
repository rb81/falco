// Falco web UI: the Providers page of the settings screen. A provider is an
// instance of an inference plugin; the page lists them as cards and offers
// every installed plugin's own presets when adding one. Choosing which model
// to use is in settings-models.js.
"use strict";

// providersTab lists connected providers, one card each with its actions.
async function providersTab(box) {
  let models = null;
  // pageNote sits at the top of the section and carries messages that must
  // survive a redraw, such as the notice that no provider plugin is installed.
  const pageNote = slotEl();

  // render reloads the providers and redraws the page.
  const render = async () => {
    const m = await loadOr(box, "/api/models");
    if (!m) return;
    models = m;
    box.replaceChildren(h("div", { class: "stack" }, providersCard()));
  };

  // uniqueID keeps a new provider id free of clashes with existing providers.
  const uniqueID = (base) => {
    const taken = new Set((models.providers || []).map((p) => p.id));
    let id = base;
    for (let n = 2; taken.has(id); n++) id = base + "-" + n;
    return id;
  };

  // providersCard lists connected providers, one card each: the on/off switch
  // and the facts in the body, the actions in the foot.
  function providersCard() {
    const add = button("Add provider", addProvider, "small");
    const one = (p) => {
      const note = slotEl();
      const en = switchEl("Enabled", p.enabled, async (v) => {
        const r = await api("PUT", "/api/providers/" + encodeURIComponent(p.id), { enabled: v });
        if (!r.ok) { failIn(note, errMsg(r)); return false; }
        render();
      }, ["Off", "On"]);
      const keySet = p.configured_secrets && p.configured_secrets.length;
      // The Endpoint fact shows the full address, not just the host: two
      // providers on one host can still differ by path.
      const url = (p.settings && p.settings.base_url) || "";
      return card({
        title: p.name,
        status: [pill(p.enabled ? "Enabled" : "Off", p.enabled ? "ok" : ""), updatePill(p)],
        body: [note,
          settingRow("Enabled", "Turn off to stop the agent using this provider's models.", en.el),
          settingsFacts([["Endpoint", url || "Not set"], ["API key", keySet ? "Saved" : "Not set"]])],
        foot: [p.deletable ? [button("Remove", () => removeProvider(p, note), "small ghost danger", { "aria-label": "Remove " + p.name }), h("span", { class: "spacer" })] : null,
          p.update ? button("Update", () => updateInstance(p, render, note), "small", { "aria-label": "Review the update for " + p.name }) : null,
          button("Change key", () => changeKey(p, note), "small", { "aria-label": "Change key for " + p.name })] });
    };
    return h("section", { class: "section" }, pageNote,
      sectionHead("Connected providers", "Services or programs that run models, including ones on your own computer. Your API key is stored on this computer.", add),
      models.providers.length ? recordList(models.providers, one, SETTINGS_PAGE)
        : emptyCard("chip", "No providers yet", "Connect a provider to choose the models your agent uses.", button("Add provider", addProvider)));
  }

  // changeKey sets or removes a provider's API key.
  async function changeKey(p, note) {
    const done = await keyDialog(p.name, true, "Stored on this computer. It is never shown again.");
    if (!done) return;
    const body = done === "clear" ? { clear_api_key: true } : { api_key: done.slice(4) };
    const r = await api("PUT", "/api/providers/" + encodeURIComponent(p.id), body);
    if (!r.ok) failIn(note, errMsg(r)); else { toast("Key updated."); render(); }
  }

  // removeProvider deletes a provider after asking.
  async function removeProvider(p, note) {
    if (!await confirmDialog("Remove " + p.name + "?", "Its saved key is deleted. This fails if a model still uses it.", "Remove", true)) return;
    const r = await api("DELETE", "/api/providers/" + encodeURIComponent(p.id));
    if (!r.ok) failIn(note, errMsg(r)); else render();
  }

  // addProvider walks through connecting a new provider. The type lists every
  // installed provider plugin and the presets follow the chosen plugin;
  // "Other" is always offered for a custom address.
  async function addProvider() {
    const plugins = models.plugins || [];
    if (!plugins.length) {
      // With no plugin there is nothing to add: say so on the page, with the
      // way to fix it, instead of a toast that leads nowhere.
      setSlot(pageNote, h("div", { class: "notice info", role: "status" },
        h("div", {}, h("strong", {}, "No provider plugin installed"), h("p", {}, "Install a provider plugin in the Plugins tab, then add the provider here.")),
        h("div", { class: "row" }, h("a", { class: "btn", href: "#/settings/plugins" }, "Open Plugins"))));
      return;
    }
    setSlot(pageNote);
    // presetsOf lists one plugin's presets plus "Other" for a custom address.
    const presetsOf = (plugin) => (plugin.presets || []).map((p) => ({ value: p.id, label: p.label, detail: p.detail, name: p.name || p.label, url: (p.settings || {}).base_url || "" }))
      .concat([{ value: "custom", label: "Other", detail: "Your own address", name: "", url: "" }]);
    const done = await openDialog("Add a provider", (close) => {
      const nm = input("text", "", { maxlength: 60 });
      const url = input("url", "", { placeholder: "https://…/v1" });
      const key = input("password", "", { autocomplete: "new-password", placeholder: "Leave empty for local servers" });
      const trust = trustBox("");
      const upd = () => trust.set("I trust " + (hostOf(url.value) || "this address") + " to receive my messages and key.");
      upd(); url.addEventListener("input", upd);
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
      const f = h("form", { class: "dialog-body" }, field("Type", plug.el), field("Preset", pre.el), field("Name", nm), field("Address", url), field("API key", key, "Stored on this computer."), trust.el, out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
        const id = uniqueID(slugify(nm.value) || "provider");
        const r = await busy(save, "Adding…", () => api("POST", "/api/providers", {
          id, name: nm.value.trim(), plugin_id: plug.value, base_url: url.value.trim(), api_key: key.value, approve: true,
          allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: privateHost(hostOf(url.value)) }));
        if (r.ok) close(true); else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Provider added."); render(); }
  }
  await render();
}
