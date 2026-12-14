// Falco web UI: the core pages that are not tied to one plugin. Review has two
// tabs: outgoing messages waiting for approval, and incoming messages the
// guardian quarantined. Contacts lists the people the agent may message.
// Timers lists scheduled reminders and actions. Each page works for every
// plugin. Components and spacing follow docs/design-language.md.
"use strict";

// PAGES describes the core pages. They belong to Falco itself, not to any
// plugin, so they sit beside Tasks and Settings in the sidebar.
const PAGES = {
  review: { title: "Review", lede: "Messages that wait for your decision before anything is sent or shown to the agent.", sections: ["review"] },
  contacts: { title: "Contacts", lede: "The agent can only message approved contacts. Contacts work across every channel and stay here even if a plugin is removed.", sections: ["contacts"] },
  timers: { title: "Timers", lede: "Reminders and actions the agent has scheduled, such as sending a message later.", sections: ["timers"] },
};

// pageView shows one core page and returns a cleanup function.
function pageView(root, id) {
  const page = PAGES[id];
  const actions = h("div", { class: "row" });
  const box = h("div", {});
  root.replaceChildren(h("div", { class: "page" },
    h("header", { class: "page-head" }, h("div", {}, h("h2", { class: "panel-title" }, page.title), h("p", { class: "lede" }, page.lede)), actions), box));
  return coreSections(box, page.sections, actions);
}

// personLabel shows a person as "Name <address>" or just the address.
function personLabel(r) { return r.name ? r.name + " <" + r.identifier + ">" : r.identifier; }

// heldCard is the approval request for one outgoing message to people the
// user has not approved. It is used on the Review page and in the chat, so the
// decision looks and works the same in both places. onChange runs after the
// user decided or the decision failed; it receives true when the request succeeded.
function heldCard(m, onChange) {
  const act = async (p) => { const r = await p; if (!r.ok) toast(errMsg(r), "bad"); onChange(r.ok); };
  return h("section", { class: "card flush approval", "aria-label": "Approval request: " + (m.subject || "message") },
    h("div", { class: "card-top" },
      h("div", {}, h("h3", {}, m.subject || "(no subject)"), metaLine("To " + m.recipients.map(personLabel).join(", "), relTime(m.created_at))),
      pill("Needs your approval", "warn")),
    h("div", { class: "card-body" },
      h("pre", { class: "msg-text" }, m.body),
      h("p", { class: "hint" }, "Approving adds the recipients to your contacts and sends the message.")),
    h("div", { class: "card-foot" },
      button("Approve and send", () => act(api("POST", "/api/channel-messages/" + m.id + "/release", { approve_recipients: true })), "primary small"),
      button("Discard", () => act(api("POST", "/api/channel-messages/" + m.id + "/discard")), "small ghost danger")));
}

// coreSections draws the named sections into box and returns a cleanup function.
// actions is the page header's slot for buttons such as "Add a contact".
function coreSections(box, which, actions) {
  const wrap = h("div", { class: "stack-lg" });
  box.append(wrap);
  let gone = false;
  let tab = null; // the open Review tab; chosen on the first draw, then kept
  const load = (path) => api("GET", path).then((r) => (r.ok ? r.data : null));

  async function draw() {
    const [held, quar, contacts, tm, guard, chans] = await Promise.all([
      load("/api/channel-messages?status=held"), load("/api/channel-messages?status=quarantined"), load("/api/contacts"), load("/api/timers"), load("/api/models"), load("/api/channels")]);
    if (gone || !held || !quar || !contacts || !tm) return;
    const noGuardian = !!(guard && guard.roles && !guard.roles.guardian);
    const names = {};
    ((chans && chans.channels) || []).forEach((c) => { names[c.id] = c.name; });
    const parts = {
      review: () => reviewSection(held.messages, quar.messages, contacts.contacts, noGuardian),
      contacts: () => contactSection(contacts.contacts, names),
      timers: () => timerSection(tm.timers),
    };
    wrap.replaceChildren(...which.map((k) => parts[k]()));
    if (actions && which.includes("contacts")) fill(actions, button("Add a contact", addContact, "primary"));
  }
  const act = async (p) => { const r = await p; if (!r.ok) toast(errMsg(r), "bad"); draw(); };

  // reviewSection shows the two Review tabs with counts. The open tab survives
  // a refresh, so deciding on one message does not jump to the other tab.
  function reviewSection(heldList, quarList, contacts, noGuardian) {
    if (!tab) tab = heldList.length || !quarList.length ? "held" : "quarantine";
    const defs = [
      { id: "held", label: "Waiting for you", n: heldList.length, alert: true },
      { id: "quarantine", label: "Quarantined", n: quarList.length, alert: true },
    ];
    const panel = h("div", { class: "subpanel", role: "tabpanel", id: "review-panel", tabindex: "-1" });
    const strip = h("div", { class: "subtabs", role: "tablist", "aria-label": "Review" });
    const buttons = defs.map((d) => h("button", { type: "button", role: "tab", id: "review-tab-" + d.id, class: "subtab", "aria-controls": "review-panel", onclick: () => pick(d.id) },
      d.label, h("span", { class: "count" + (d.n && d.alert ? " alert" : ""), "aria-label": d.n + " messages" }, String(d.n))));
    strip.append(...buttons);
    function pick(id, focus) {
      tab = id;
      defs.forEach((d, i) => { const on = d.id === id; buttons[i].classList.toggle("current", on); buttons[i].setAttribute("aria-selected", String(on)); buttons[i].tabIndex = on ? 0 : -1; if (on && focus) buttons[i].focus(); });
      panel.setAttribute("aria-labelledby", "review-tab-" + id);
      panel.replaceChildren(id === "held" ? heldPanel(heldList) : quarantinePanel(quarList, contacts, noGuardian));
    }
    strip.addEventListener("keydown", (e) => {
      if (e.key !== "ArrowRight" && e.key !== "ArrowLeft") return;
      e.preventDefault();
      pick(tab === "held" ? "quarantine" : "held", true);
    });
    pick(tab);
    return h("div", {}, strip, panel);
  }

  function heldPanel(list) {
    if (!list.length) return emptyState("review", "Nothing is waiting for you", "When the agent writes to someone you have not approved, the message waits here before anything is sent.");
    return h("div", { class: "stack" }, list.map((m) => heldCard(m, draw)));
  }

  // quarantinePanel lists incoming messages the agent cannot see. The text is
  // shown as plain text only; the user decides to release, block or discard.
  function quarantinePanel(list, contacts, noGuardian) {
    const notice = noGuardian ? h("p", { class: "notice bad", role: "alert" }, "No guardian model is set, so every incoming message is quarantined. Choose one in Settings, Models.") : null;
    const cards = list.map((m) => {
      const from = m.recipients[0] || { identifier: "unknown" };
      const known = contacts.find((c) => c.identifier === from.identifier && c.plugin_id === m.plugin_id);
      return h("section", { class: "card flush" },
        h("div", { class: "card-top" },
          h("div", {}, h("h3", {}, m.subject || "(no subject)"), metaLine("From " + personLabel(from), relTime(m.created_at))),
          pill("Verdict: " + (m.verdict || "unchecked"), "warn")),
        h("div", { class: "card-body" }, m.detail ? h("p", { class: "hint" }, m.detail) : null, h("pre", { class: "msg-text" }, m.body)),
        h("div", { class: "card-foot" },
          button("Release to the agent", () => act(api("POST", "/api/channel-messages/" + m.id + "/release", {})), "primary small"),
          known && known.status !== "blocked" ? button("Block sender and discard", async () => {
            await api("PUT", "/api/contacts/" + known.id, { status: "blocked" });
            act(api("POST", "/api/channel-messages/" + m.id + "/discard"));
          }, "small") : null,
          h("span", { class: "spacer" }),
          button("Discard", () => act(api("POST", "/api/channel-messages/" + m.id + "/discard")), "small ghost danger")));
    });
    return h("div", { class: "stack" }, notice,
      h("p", { class: "hint" }, "Incoming messages the guardian flagged. The agent cannot see them until you release one."),
      cards.length ? cards : emptyState("review", "Nothing is quarantined", "Incoming messages the guardian flags appear here."));
  }

  // contactSection lists contacts, people who need a decision first. Each row
  // has the person, their status and channel as separate facts, and actions.
  function contactSection(list, names) {
    if (!list.length) return emptyState("contacts", "No contacts yet", "People appear here when the agent first writes to them or they write to you. You can also add one yourself.");
    const order = { pending: 0, approved: 1, blocked: 2 };
    const sorted = list.slice().sort((a, b) => (order[a.status] - order[b.status]) || (a.name || a.identifier).localeCompare(b.name || b.identifier));
    const kind = { approved: "ok", pending: "warn", blocked: "bad" };
    const label = { approved: "Approved", pending: "Waiting for a decision", blocked: "Blocked" };
    const put = (c, body) => act(api("PUT", "/api/contacts/" + c.id, body));
    const rows = sorted.map((c) => h("li", {},
      h("div", { class: "row-main" },
        h("span", { class: "row-title" }, c.name || c.identifier),
        c.name ? h("span", { class: "row-sub" }, c.identifier) : null,
        h("div", { class: "row-facts" }, pill(label[c.status] || c.status, kind[c.status]), c.is_approver ? pill("Approver", "info") : null,
          h("span", { class: "row-sub" }, names[c.instance_id] || c.plugin_id))),
      h("div", { class: "row-actions" },
        c.status !== "approved" ? button("Approve", () => put(c, { status: "approved", is_approver: c.is_approver }), "small") : null,
        c.status === "approved" ? button(c.is_approver ? "Remove approver" : "Make approver", () => put(c, { status: "approved", is_approver: !c.is_approver }), "small ghost") : null,
        c.status !== "blocked" ? button("Block", () => put(c, { status: "blocked" }), "small ghost") : null,
        button("Delete", async () => {
          if (await confirmDialog("Delete " + (c.name || c.identifier) + "?", "The contact is removed. Logged messages keep their copy.", "Delete", true)) act(api("DELETE", "/api/contacts/" + c.id));
        }, "small ghost danger"))));
    return h("ul", { class: "rows" }, rows);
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

  // whenText shows a timer's time in the user's locale.
  const whenText = (iso) => { const t = new Date(iso); return isNaN(t) ? iso : t.toLocaleString([], { dateStyle: "medium", timeStyle: "short" }); };
  const everyText = (s) => (s % 86400 === 0 ? "day" : s % 3600 === 0 ? "hour" : s % 60 === 0 ? "minute" : "second");
  function repeatText(s) {
    if (!s) return "";
    const unit = s % 86400 === 0 ? 86400 : s % 3600 === 0 ? 3600 : s % 60 === 0 ? 60 : 1;
    const n = s / unit;
    return "Repeats every " + (n === 1 ? "" : n + " ") + everyText(s) + (n === 1 ? "" : "s");
  }

  // timerSection lists timers soonest first, with a status word and the time.
  function timerSection(list) {
    if (!list.length) return emptyState("timers", "No timers", "When the agent sets a reminder or schedules an action, it appears here.");
    const kind = { pending: "info", running: "info", done: "ok", failed: "bad", uncertain: "warn", missed: "warn", cancelled: "" };
    const label = { pending: "Scheduled", running: "Running", done: "Done", failed: "Failed", uncertain: "Outcome unknown", missed: "Missed", cancelled: "Cancelled" };
    const rows = list.slice().sort((a, b) => (a.status === "pending" ? 0 : 1) - (b.status === "pending" ? 0 : 1) || Date.parse(a.run_at) - Date.parse(b.run_at)).map((t) => h("li", {},
      h("div", { class: "row-main" },
        h("span", { class: "row-title" }, t.title),
        h("div", { class: "row-facts" }, pill(label[t.status] || t.status, kind[t.status]),
          h("span", { class: "row-sub" }, whenText(t.run_at)), t.every_seconds ? h("span", { class: "row-sub" }, repeatText(t.every_seconds)) : null),
        t.detail ? h("span", { class: "row-sub" }, t.detail) : null),
      h("div", { class: "row-actions" },
        t.status === "pending" ? button("Cancel", () => act(api("DELETE", "/api/timers/" + t.id)), "small ghost danger") : null)));
    return h("ul", { class: "rows" }, rows);
  }

  draw();
  // The approval dialog can decide a request while this page is showing.
  document.addEventListener("review-changed", draw);
  return () => { gone = true; document.removeEventListener("review-changed", draw); wrap.remove(); };
}
