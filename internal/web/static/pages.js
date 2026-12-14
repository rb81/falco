// Falco web UI: the core pages that are not tied to one plugin. Review holds
// outgoing messages waiting for approval and incoming messages the guardian
// quarantined. Contacts lists the people the agent may message. Timers lists
// scheduled reminders and actions. Each page works for every plugin.
"use strict";

// PAGES describes the core pages. They belong to Falco itself, not to any
// plugin, so they sit beside Tasks and Settings in the sidebar.
const PAGES = {
  review: { title: "Review", lede: "Messages that wait for your decision. Outgoing messages to people you have not approved are held until you approve them. Incoming messages the guardian flagged are hidden from the agent until you release them.", sections: ["held", "quarantine"] },
  contacts: { title: "Contacts", lede: "The agent can only message approved contacts. Contacts work across every channel and stay here even if a plugin is removed.", sections: ["contacts"] },
  timers: { title: "Timers", lede: "Reminders and actions the agent has scheduled, such as sending a message later. Plugins can add their own scheduled actions.", sections: ["timers"] },
};

// pageView shows one core page and returns a cleanup function.
function pageView(root, id) {
  const page = PAGES[id];
  const box = h("div", { class: "stack" });
  root.replaceChildren(h("div", { class: "page" }, h("h2", { class: "panel-title" }, page.title), h("p", { class: "lede" }, page.lede), box));
  return coreSections(box, page.sections);
}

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
