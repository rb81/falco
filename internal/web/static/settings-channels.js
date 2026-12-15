// Falco web UI: the Channels tab of the settings screen, with the guardian
// model and "who is me" prompts. Uses accountsTab from settings-calendars.js.
"use strict";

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
