// Falco web UI: a remote voice (a text-to-speech service that runs online) as
// a card in the Voice tab. The card states plainly what is sent and what is
// not, takes the service key (write-only: it is never shown again), the
// plugin's own settings, and the user's agreement. Nothing is sent until the
// key is saved and the agreement box is ticked. The wording of what is sent
// comes from the plugin; this file names no provider.
"use strict";

// voiceRemoteCard shows one remote voice. ctx.refresh reloads the tab.
function voiceRemoteCard(p, ctx) {
  const r = p.remote;
  const ready = p.status.state === "ready";
  const host = r.hosts.join(", ");
  const rows = [["Sent to", host], ["What is sent", r.sends], ["What is not sent", r.not_sent]];
  if (r.tags.length) rows.push(["Expression tags", r.tags.join(" ")]);
  if (p.voices.length && !r.account_voices) rows.push(["Voices", p.voices.map((v) => v.label).join(", ")]);

  const out = slotEl();
  const controls = r.fields.map((f) => {
    if (f.type === "enum") {
      const sel = select([{ value: "", label: "Plugin default" }].concat(f.options.map((o) => ({ value: o, label: o }))), f.value, () => {}, f.label);
      return { f, el: field(f.label, sel.el, f.help), read: () => sel.value };
    }
    const secret = f.secret;
    const inp = input(secret ? "password" : "text", secret ? "" : f.value, {
      autocomplete: secret ? "new-password" : "off",
      placeholder: secret && f.configured ? "Saved. Leave empty to keep it." : "",
    });
    return { f, el: field(f.label, inp, f.help), read: () => inp.value.trim() };
  });
  const agree = checkbox("I agree to send the text described above to " + host + ".", r.consent);
  const save = h("button", { type: "submit", class: "btn primary" }, "Save");
  const keyField = r.fields.find((f) => f.secret);
  const form = h("form", { class: "stack", "aria-label": "Settings of " + p.name }, out, controls.map((c) => c.el), agree.el,
    h("div", { class: "record-actions" }, save,
      keyField && keyField.configured ? button("Remove key", () => remove(), "ghost danger", { "aria-label": "Remove the saved key of " + p.name }) : null));

  // send stores the entered values and the agreement, then reloads the tab.
  async function send(values, clear, consent, label) {
    const res = await busy(save, "Saving…", () => api("PUT", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/remote", { values, clear, consent }));
    if (!res.ok) { failIn(out, errMsg(res)); return; }
    setSlot(out);
    toast(label);
    ctx.refresh();
  }
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    const values = {};
    for (const c of controls) values[c.f.name] = c.read();
    send(values, [], agree.box.checked, agree.box.checked ? "Saved." : "Saved. Nothing is sent until you agree.");
  });
  async function remove() {
    if (!await confirmDialog("Remove the saved key?", "The key is deleted from this computer. The voice stops working until you add a key again.", "Remove", true)) return;
    send({}, [keyField.name], false, "Key removed.");
  }

  const status = [h("div", { class: "status-line" }, ready ? pill("Ready", "ok") : pill("Needs setup", "warn"),
    h("span", { class: "hint" }, ready ? "Spoken text is sent to " + host + " when this voice is chosen." : "Add the key and agree below to use it. Nothing is sent before then.")), form];
  return recordCard({ title: p.name, label: p.name, text: p.purpose, status, stacked: true, table: settingsFacts(rows),
    pills: [pill("Text to speech", "info"), pill("Online", "warn")] });
}
