// Falco web UI: the Providers page of the settings screen. A provider is an
// instance of an inference plugin; the page lists them and offers the plugin's
// own presets when adding one. Choosing which model to use is in settings-models.js.
"use strict";

// providersTab lists connected providers, one card each with its actions.
async function providersTab(box) {
  let models = await loadOr(box, "/api/models");
  if (!models) return;
  const render = async () => {
    const m = await loadOr(box, "/api/models");
    if (!m) return;
    models = m;
    box.replaceChildren(h("div", { class: "stack" }, providersCard()));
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
