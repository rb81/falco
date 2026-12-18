// Falco web UI: the core pages that are not tied to one plugin. Review has two
// tabs, each a table: outgoing messages waiting for approval, and incoming
// messages the guardian quarantined. A row opens a dialog with the whole
// message and the decision buttons. Contacts is the user's contact book:
// people, each with their contact details, a "This is me" mark and the edits
// the agent asked for. Timers lists scheduled reminders and actions. Each page works for
// every plugin. Components and spacing follow docs/design-language.md.
"use strict";

// PAGES describes the core pages. They belong to Falco itself, not to any
// plugin, so they sit beside Tasks and Settings in the sidebar.
const PAGES = {
  review: { title: "Review", lede: "Outgoing messages wait here for your approval, and incoming messages the guardian flagged wait for your release. Nothing is sent, and the agent sees nothing, until you decide.", sections: ["review"] },
  contacts: { title: "Contacts", lede: "Your people and how to reach them. The agent can only message approved addresses, and can ask to edit or delete contacts, but only you decide. Contacts are shared by every plugin and stay here even if a plugin is removed.", sections: ["contacts"] },
  timers: { title: "Timers", lede: "Reminders and actions the agent has scheduled, such as sending a message later.", sections: ["timers"] },
};

// pageView shows one core page (page head, then its sections) and returns a
// cleanup function. Only the Contacts page has a main action, "Add a person".
function pageView(root, id) {
  const page = PAGES[id];
  const actions = page.sections.includes("contacts") ? h("div", { class: "row" }) : null;
  const box = h("div", {});
  root.replaceChildren(h("div", { class: "page" }, pageHead(page.title, page.lede, actions), box));
  return coreSections(box, page.sections, actions);
}

// personLabel shows a person as "Name <address>" or just the address.
function personLabel(r) { return r.name ? r.name + " <" + r.identifier + ">" : r.identifier; }

// runDecision runs one action for a message card. It locks the card's buttons
// while the request runs, shows a failure inline at the top of the card body
// (so it cannot be missed), and toasts okText on success. call returns an
// api() result. It resolves true when the action worked.
async function runDecision(el, call, okText) {
  const buttons = [...el.querySelectorAll(".card-foot .btn")];
  const body = el.querySelector(".card-body");
  const old = body.querySelector(".notice");
  if (old) old.remove();
  buttons.forEach((b) => { b.disabled = true; });
  let r;
  try { r = await call(); } finally { buttons.forEach((b) => { b.disabled = false; }); }
  if (r.ok) { toast(okText); return true; }
  body.prepend(h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
  return false;
}

// heldCard is the approval request for one outgoing message to people the
// user has not approved. It is used in the Review dialog and in the chat's
// approval dialog, so the decision looks and works the same in both places.
// onChange runs after the user decided or the decision failed; it receives true
// when the request succeeded. onLater, if given, adds a "Decide later" button.
function heldCard(m, onChange, onLater) {
  const decide = (call, okText) => async () => onChange(await runDecision(el, call, okText));
  const el = card({
    title: m.subject || "(no subject)",
    status: pill("Needs your approval", "warn"),
    body: [
      h("dl", { class: "facts" },
        h("dt", {}, "To"), h("dd", {}, m.recipients.map(personLabel).join(", ")),
        h("dt", {}, "Received"), h("dd", {}, relTime(m.created_at))),
      h("pre", { class: "msg-text" }, m.body),
      m.attachments && m.attachments.length ? h("div", { class: "stack" },
        h("h3", {}, "Attachments"),
        h("ul", {}, ...m.attachments.map((f) => h("li", {},
          f.name + " (" + f.size.toLocaleString() + " bytes; " + f.mime + ")"))),
        h("p", { class: "hint" }, "These exact files will be sent. A changed or deleted source stops the send.")) : null,
      h("p", { class: "hint" }, "Approving adds the recipients to your contacts and sends the message."),
    ],
    foot: [
      button("Discard", decide(() => api("POST", "/api/channel-messages/" + m.id + "/discard"), "Discarded."), "ghost danger"),
      h("span", { class: "spacer" }),
      onLater ? button("Decide later", onLater, "ghost") : null,
      button("Approve and send", decide(() => api("POST", "/api/channel-messages/" + m.id + "/release", { approve_recipients: true }), "Approved."), "primary"),
    ],
    cls: "approval",
  });
  el.setAttribute("aria-label", "Approval request: " + (m.subject || "message"));
  return el;
}

// contactChangeCard is the approval request for one edit or delete of a
// contact that the agent asked for. It is used in the approval dialog, so the
// decision looks like the one for held messages. onChange and onLater work as
// they do for heldCard.
function contactChangeCard(c, onChange, onLater) {
  const decide = (call, okText) => async () => onChange(await runDecision(el, call, okText));
  const el = card({
    title: c.action === "delete" ? "Delete a contact" : "Change a contact",
    status: pill("Needs your approval", "warn"),
    body: [
      h("p", {}, c.summary),
      h("p", { class: "hint" }, "Asked " + relTime(c.created_at) + ". Nothing changes until you approve."),
    ],
    foot: [
      button("Discard", decide(() => api("POST", "/api/contact-changes/" + c.id + "/reject"), "Discarded."), "ghost danger"),
      h("span", { class: "spacer" }),
      onLater ? button("Decide later", onLater, "ghost") : null,
      button("Approve", decide(() => api("POST", "/api/contact-changes/" + c.id + "/approve"), "Contact updated."), "primary"),
    ],
  });
  return el;
}

// coreSections draws the named sections into box and returns a cleanup function.
// actions is the page header's slot for buttons such as "Add a person".
function coreSections(box, which, actions) {
  const wrap = h("div", { class: "stack-lg" });
  box.append(wrap);
  let gone = false;
  let tab = null; // the open Review tab; chosen on the first draw, then kept
  let problem = ""; // the last failed row action, shown above the table until the next draw succeeds
  const load = (path) => api("GET", path).then((r) => (r.ok ? r.data : null));
  const notice = (text) => h("p", { class: "notice bad", role: "alert" }, text);

  // loadPeople reads the whole book page by page, because the search and group
  // filter on this page run in the browser and must see every person.
  async function loadPeople() {
    const people = [];
    for (let page = 0; page < 20; page++) {
      const r = await api("GET", "/api/people?limit=500&offset=" + people.length);
      if (!r.ok) return null;
      people.push(...r.data.people);
      if (!r.data.more) return { ...r.data, people, more: false };
    }
    return { people, more: true };
  }

  // emptyBox puts an empty state in the same bordered box a table would use.
  // add, if given, is the button that creates the first item.
  const emptyBox = (iconName, title, text, add) => {
    const e = emptyState(iconName, title, text);
    if (add) e.append(add);
    return h("div", { class: "table-wrap" }, e);
  };

  // draw loads everything the page needs and redraws the sections.
  async function draw() {
    const [held, quar, book, changes, tm, guard] = await Promise.all([
      load("/api/channel-messages?status=held"), load("/api/channel-messages?status=quarantined"), loadPeople(), load("/api/contact-changes?status=pending"), load("/api/timers"), load("/api/models")]);
    if (gone) return;
    if (!held || !quar || !book || !changes || !tm) { wrap.replaceChildren(notice("This page could not be loaded. Reload it to try again.")); return; }
    const noGuardian = !!(guard && guard.roles && !guard.roles.guardian);
    const details = book.people.flatMap((p) => p.details);
    const parts = {
      review: () => reviewSection(held.messages, quar.messages, details, noGuardian),
      contacts: () => contactSection(book, changes.changes),
      timers: () => timerSection(tm.timers),
    };
    wrap.replaceChildren(...(problem ? [notice(problem)] : []), ...which.map((k) => parts[k]()));
  }

  // act runs one row action (a contact or timer change), toasts okText when it
  // worked, remembers a failure so draw() shows it, and redraws.
  async function act(p, okText) {
    const r = await p;
    problem = r.ok ? "" : errMsg(r);
    if (r.ok && okText) toast(okText);
    draw();
  }

  // reviewSection shows the two Review tabs with counts. The open tab survives
  // a refresh, so deciding on one message does not jump to the other tab. It
  // is a hand-made strip (not subTabs) because subTabs cannot restore a tab.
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
    return h("div", { class: "subtabs-wrap" }, strip, panel);
  }

  // firstRecipient shortens a recipient list to one line: the first person and a count.
  const firstRecipient = (list) => (list.length ? personLabel(list[0]) + (list.length > 1 ? " +" + (list.length - 1) + " more" : "") : "");

  // openMessage shows one message's card in a dialog. When the user decides, the
  // dialog closes and every list (including the sidebar count) refreshes.
  function openMessage(title, make) {
    return openDialog(title, (close) => h("div", { class: "dialog-body" },
      make((ok) => { if (ok) { document.dispatchEvent(new Event("review-changed")); close(true); } }, () => close(null))), true);
  }

  // heldPanel lists outgoing messages waiting for approval, one per row.
  function heldPanel(list) {
    if (!list.length) return emptyBox("review", "Nothing is waiting for you", "When the agent writes to someone you have not approved, the message waits here before anything is sent.");
    const open = (m) => openMessage("Approval needed", (changed, later) => heldCard(m, changed, later));
    return dataTable([
      { label: "Subject", cls: "main", cell: (m) => m.subject || "(no subject)" },
      { label: "Status", cell: () => pill("Needs your approval", "warn") },
      { label: "To", cls: "muted", cell: (m) => firstRecipient(m.recipients) },
      { label: "Received", cls: "muted", cell: (m) => relTime(m.created_at) },
      { label: "Message", cls: "text", cell: (m) => m.body },
      { label: "Actions", cls: "actions", cell: (m) => button("Review", () => open(m), "primary small", { "aria-label": "Review " + (m.subject || "message") }) },
    ], list, { onOpen: open, caption: "Messages waiting for your approval" });
  }

  // quarantineCard is the decision card for one quarantined incoming message.
  // The text is shown as plain text only; the user decides to release, block or
  // discard. known is the sender's contact, when there is one.
  function quarantineCard(m, known, changed, later) {
    const from = m.recipients[0] || { identifier: "unknown" };
    const decide = (call, okText) => async () => changed(await runDecision(el, call, okText));
    const discard = () => api("POST", "/api/channel-messages/" + m.id + "/discard");
    // Offered only for a sender who is not yet approved.
    const trust = known && known.status === "pending" ? checkbox("Add " + from.identifier + " to trusted contacts", false) : null;
    const trustNote = h("p", { class: "notice warn", role: "note", hidden: true }, "All future email from this sender will go to the agent automatically after the guardian check, and mail already waiting from them is released too. You can undo this on the Contacts page.");
    if (trust) trust.box.addEventListener("change", () => { trustNote.hidden = !trust.box.checked; });
    const approve = async () => {
      const r = await api("POST", "/api/channel-messages/" + m.id + "/release", {});
      if (!r.ok || !trust || !trust.box.checked) return r;
      return api("PUT", "/api/details/" + known.id, { status: "approved", release_held: true });
    };
    const el = card({
      title: m.subject || "(no subject)",
      status: pill("Verdict: " + (m.verdict || "unchecked"), "warn"),
      body: [
        h("dl", { class: "facts" }, h("dt", {}, "From"), h("dd", {}, personLabel(from)), h("dt", {}, "Sender checks"), h("dd", {}, m.auth ? m.auth.toUpperCase().replace(/ /g, ", ") : "Unknown"), h("dt", {}, "Received"), h("dd", {}, relTime(m.created_at))),
        m.detail ? h("p", { class: "hint" }, m.detail) : null,
        h("pre", { class: "msg-text" }, m.body),
        trust ? trust.el : null,
        trust ? trustNote : null,
        h("p", { class: "hint" }, "The agent cannot see this message until you approve it."),
      ],
      foot: [
        button("Reject", decide(discard, "Rejected."), "ghost danger"),
        known && known.status !== "blocked" ? button("Block sender", decide(async () => {
          const b = await api("PUT", "/api/details/" + known.id, { status: "blocked" });
          return b.ok ? discard() : b;
        }, "Sender blocked and message rejected."), "ghost danger") : null,
        h("span", { class: "spacer" }),
        button("Decide later", later, "ghost"),
        button("Approve", decide(approve, trust && trust.box.checked ? "Approved; sender trusted." : "Approved."), "primary"),
      ],
    });
    el.setAttribute("aria-label", "Quarantined message: " + (m.subject || "message"));
    return el;
  }

  // quarantinePanel lists incoming messages the agent cannot see, one per row.
  function quarantinePanel(list, contacts, noGuardian) {
    const warn = noGuardian ? h("p", { class: "notice bad", role: "alert" }, "No guardian model is set, so every incoming message is quarantined. Choose one in Settings, Models.") : null;
    const sender = (m) => { const f = m.recipients[0]; return f && contacts.find((c) => c.identifier === f.identifier && c.identifier_type === f.identifier_type); };
    const open = (m) => openMessage("Quarantined message", (changed, later) => quarantineCard(m, sender(m), changed, later));
    const table = list.length ? dataTable([
      { label: "Subject", cls: "main", cell: (m) => m.subject || "(no subject)" },
      { label: "Status", cell: (m) => pill("Verdict: " + (m.verdict || "unchecked"), "warn") },
      { label: "From", cls: "muted", cell: (m) => (m.recipients[0] ? personLabel(m.recipients[0]) : "unknown") },
      { label: "Received", cls: "muted", cell: (m) => relTime(m.created_at) },
      { label: "Message", cls: "text", cell: (m) => m.body },
      { label: "Actions", cls: "actions", cell: (m) => button("Review", () => open(m), "primary small", { "aria-label": "Review " + (m.subject || "message") }) },
    ], list, { onOpen: open, caption: "Quarantined incoming messages" })
      : emptyBox("review", "Nothing is quarantined", "Incoming messages the guardian flags appear here.");
    return h("div", { class: "stack" }, warn, table);
  }

  // The contact search and group filter survive a redraw.
  let contactQuery = "";
  let contactGroup = "";

  // personName is a person's name for button labels.
  const personName = (p) => p.name || "this person";

  // statusText and friends describe a detail's approval state.
  const dKind = { approved: "ok", pending: "warn", blocked: "bad" };
  const dIcon = { approved: "check", pending: "timers", blocked: "hand" };
  const dLabel = { approved: "Approved", pending: "Waiting for a decision", blocked: "Blocked" };

  // changeSection lists the edits and deletes the agent asked for. Nothing
  // changes until the user approves.
  function changeSection(changes) {
    if (!changes.length) return null;
    const rows = changes.map((c) => h("div", { class: "row" },
      h("p", { class: "grow" }, c.summary),
      button("Discard", () => act(api("POST", "/api/contact-changes/" + c.id + "/reject"), "Discarded."), "small ghost danger", { "aria-label": "Discard: " + c.summary }),
      button("Approve", () => act(api("POST", "/api/contact-changes/" + c.id + "/approve"), "Change applied."), "small primary", { "aria-label": "Approve: " + c.summary })));
    return card({ title: "The agent asks to change your contacts", hint: "Nothing changes until you approve.", status: pill(changes.length + " waiting", "warn"), body: h("div", { class: "stack" }, rows) });
  }

  // contactSection is the contact book: a notice if nobody is marked "me", the
  // agent's pending requests, a search box and group filter, and one card per
  // person with their details.
  function contactSection(book, changes) {
    const people = book.people;
    const parts = [];
    if (people.length && !people.some((p) => p.is_me)) {
      parts.push(h("p", { class: "notice", role: "status" }, "Choose which person is you, so the agent knows who you are. Open yourself below and use Edit, then “This is me”."));
    }
    const pendingChanges = changeSection(changes);
    if (pendingChanges) parts.push(pendingChanges);
    if (!people.length) {
      parts.push(emptyBox("contacts", "No contacts yet", "People appear here when the agent first writes to them or they write to you. You can also add one yourself.", button("Add a person", addPerson, "primary")));
      return h("div", { class: "stack-lg" }, parts);
    }
    const list = h("div", { class: "stack" });
    const show = () => {
      const q = contactQuery.trim().toLowerCase();
      const match = (p) => (!contactGroup || p.group === contactGroup) && (!q || [p.name, p.notes, p.group].concat(p.details.flatMap((d) => [d.identifier, d.label])).some((t) => (t || "").toLowerCase().includes(q)));
      const shown = people.filter(match);
      list.replaceChildren(...(shown.length ? shown.map(personCard) : [emptyBox("contacts", "No matches", "No contact matches your search.")]));
    };
    const search = input("search", contactQuery, { placeholder: "Name, address, label or note", "aria-label": "Search contacts" });
    search.addEventListener("input", () => { contactQuery = search.value; show(); });
    const groups = [{ value: "", label: "All groups" }].concat((book.groups || []).map((g) => ({ value: g, label: g })));
    if (contactGroup && !groups.some((g) => g.value === contactGroup)) contactGroup = "";
    const groupPick = select(groups, contactGroup, (v) => { contactGroup = v; show(); }, "Group");
    parts.push(h("div", { class: "toolbar", role: "search" }, h("div", { class: "field grow" }, h("label", {}, "Search", search)), h("div", { class: "field" }, h("span", { class: "label" }, "Group"), groupPick.el)));
    show();
    parts.push(list);
    return h("div", { class: "stack-lg" }, parts);

    // personCard is one person with their details and the actions on them.
    function personCard(p) {
      const detailRows = p.details.length ? dataTable([
        { label: "Address", cls: "main", cell: (d) => d.identifier },
        { label: "Label", cls: "muted", cell: (d) => d.label || "" },
        { label: "Status", cell: (d) => stateIcon(dIcon[d.status] || "info", dLabel[d.status] || d.status, dKind[d.status]) },
        { label: "Approver", cell: (d) => d.is_approver ? stateIcon("review", "Approver: can approve messages for the agent", "info") : h("span", { class: "sr-only" }, "Not an approver") },
        { label: "Actions", cls: "actions", cell: (d) => [
          d.status !== "approved" ? iconButton("check", "Approve " + d.identifier, () => approveDetail(d, act)) : null,
          d.status === "approved" ? iconButton(d.is_approver ? "userminus" : "userplus", (d.is_approver ? "Remove approver: " : "Make approver: ") + d.identifier, () => act(api("PUT", "/api/details/" + d.id, { is_approver: !d.is_approver }), d.is_approver ? "Approver removed." : "Approver added.")) : null,
          d.status !== "blocked" ? iconButton("hand", "Block " + d.identifier, () => act(api("PUT", "/api/details/" + d.id, { status: "blocked" }), "Blocked " + d.identifier + ".")) : null,
          iconButton("edit", "Edit label of " + d.identifier, () => editLabel(d)),
          iconButton("trash", "Delete " + d.identifier, async () => {
            if (await confirmDialog("Delete " + d.identifier + "?", "The address is removed from " + personName(p) + ". Logged messages keep their copy.", "Delete", true)) act(api("DELETE", "/api/details/" + d.id), "Address deleted.");
          }, "danger"),
        ] },
      ], p.details, { caption: "Contact details of " + personName(p) }) : h("p", { class: "hint" }, "No contact details yet.");
      return card({
        title: p.name, hint: [p.group, p.notes].filter(Boolean).join(" · ") || null,
        status: p.is_me ? pill("This is me", "info") : null,
        body: detailRows,
        foot: [
          button("Delete", async () => {
            if (await confirmDialog("Delete " + personName(p) + "?", "The person and all their addresses are removed. Logged messages keep their copy.", "Delete", true)) act(api("DELETE", "/api/people/" + p.id), "Person deleted.");
          }, "ghost danger", { "aria-label": "Delete " + personName(p) }),
          h("span", { class: "spacer" }),
          button("Add an address", () => addDetail(p), "", { "aria-label": "Add an address to " + personName(p) }),
          button("Edit", () => editPerson(p), "primary", { "aria-label": "Edit " + personName(p) }),
        ],
      });
    }
  }

  // formDialog opens a small form dialog. build(close) returns the fields; send()
  // makes the request and returns an api() result. A failure stays in the dialog.
  async function formDialog(title, fields, submitText, send) {
    return openDialog(title, (close) => {
      const out = h("div", { "aria-live": "polite" });
      const f = h("form", { class: "dialog-body" }, fields, out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, submitText)));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        const r = await send();
        if (r.ok) close(true); else out.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(r)));
      });
      return f;
    }, true);
  }

  // typeOptions lists the address kinds the book accepts.
  const typeOptions = [{ value: "email", label: "Email address" }, { value: "phone", label: "Phone number" }, { value: "handle", label: "Handle" }, { value: "id", label: "Other id" }];

  // addPerson asks for a person's name, group and notes and a first address.
  async function addPerson() {
    const nm = input("text", "", { maxlength: 200 });
    const grp = input("text", "", { maxlength: 100 });
    const notes = textarea("", 3, { maxlength: 2000 });
    const type = select(typeOptions, "email", null, "Kind of address");
    const addr = input("text", "");
    const label = input("text", "", { maxlength: 100 });
    const me = checkbox("This is me", false);
    const done = await formDialog("Add a person", [field("Name", nm), field("Group (optional)", grp), field("Notes (optional)", notes),
      field("First address (optional)", addr), h("div", { class: "field" }, h("span", { class: "label" }, "Kind of address"), type.el), field("Label (optional)", label, "For example work or personal."), me.el], "Add", () => {
      const body = { name: nm.value.trim(), group: grp.value.trim(), notes: notes.value.trim(), is_me: me.box.checked, details: [] };
      if (addr.value.trim()) body.details.push({ identifier_type: type.value, identifier: addr.value.trim(), label: label.value.trim() });
      return api("POST", "/api/people", body);
    });
    if (done) { toast("Person added."); draw(); }
  }

  // editPerson changes a person's name, group, notes and the "me" mark.
  async function editPerson(p) {
    const nm = input("text", p.name, { maxlength: 200 });
    const grp = input("text", p.group, { maxlength: 100 });
    const notes = textarea(p.notes, 3, { maxlength: 2000 });
    const me = checkbox("This is me", p.is_me);
    const done = await formDialog("Edit " + personName(p), [field("Name", nm), field("Group (optional)", grp), field("Notes (optional)", notes), me.el], "Save",
      () => api("PUT", "/api/people/" + p.id, { name: nm.value.trim(), group: grp.value.trim(), notes: notes.value.trim(), is_me: me.box.checked }));
    if (done) { toast("Saved."); draw(); }
  }

  // addDetail adds one address to a person. The user adds it, so it is approved.
  async function addDetail(p) {
    const type = select(typeOptions, "email", null, "Kind of address");
    const addr = input("text", "");
    const label = input("text", "", { maxlength: 100 });
    const done = await formDialog("Add an address to " + personName(p), [h("div", { class: "field" }, h("span", { class: "label" }, "Kind of address"), type.el), field("Address", addr), field("Label (optional)", label, "For example work or personal.")], "Add",
      () => api("POST", "/api/people/" + p.id + "/details", { identifier_type: type.value, identifier: addr.value.trim(), label: label.value.trim() }));
    if (done) { toast("Address added."); draw(); }
  }

  // editLabel changes the label of one address.
  async function editLabel(d) {
    const label = input("text", d.label, { maxlength: 100 });
    const done = await formDialog("Label for " + d.identifier, [field("Label", label, "For example work or personal.")], "Save",
      () => api("PUT", "/api/details/" + d.id, { label: label.value.trim() }));
    if (done) { toast("Saved."); draw(); }
  }

  // whenText shows a timer's time in the user's locale.
  const whenText = (iso) => { const t = new Date(iso); return isNaN(t) ? iso : t.toLocaleString([], { dateStyle: "medium", timeStyle: "short" }); };

  // repeatText says how often a timer repeats, in plain words ("Once" if never).
  function repeatText(s) {
    if (!s) return "Once";
    const [unit, name] = s % 86400 === 0 ? [86400, "day"] : s % 3600 === 0 ? [3600, "hour"] : s % 60 === 0 ? [60, "minute"] : [1, "second"];
    const n = s / unit;
    return "Every " + (n === 1 ? name : n + " " + name + "s");
  }

  // timerSection lists timers as a table, scheduled ones first and soonest first.
  function timerSection(list) {
    if (!list.length) return emptyBox("timers", "No timers", "When the agent sets a reminder or schedules an action, it appears here.");
    const kind = { pending: "info", running: "info", done: "ok", failed: "bad", uncertain: "warn", missed: "warn", cancelled: "" };
    const label = { pending: "Scheduled", running: "Running", done: "Done", failed: "Failed", uncertain: "Outcome unknown", missed: "Missed", cancelled: "Cancelled" };
    const sorted = list.slice().sort((a, b) => (a.status === "pending" ? 0 : 1) - (b.status === "pending" ? 0 : 1) || Date.parse(a.run_at) - Date.parse(b.run_at));
    const columns = [
      { label: "Name", cls: "main", cell: (t) => t.title },
      { label: "Schedule", cls: "muted", cell: (t) => repeatText(t.every_seconds) },
      { label: "Next run", cell: (t) => whenText(t.run_at) },
      { label: "Status", cell: (t) => pill(label[t.status] || t.status, kind[t.status]) },
    ];
    if (sorted.some((t) => t.detail)) columns.push({ label: "Note", cls: "text", cell: (t) => t.detail || "" });
    columns.push({ label: "Actions", cls: "actions", cell: (t) => (t.status === "pending"
      ? button("Cancel", () => act(api("DELETE", "/api/timers/" + t.id), "Timer cancelled."), "small ghost danger", { "aria-label": "Cancel timer " + t.title }) : null) });
    return dataTable(columns, sorted, { caption: "Timers" });
  }

  if (actions && which.includes("contacts")) fill(actions, button("Add a person", addPerson, "primary"));
  draw();
  // The approval dialog can decide a request while this page is showing.
  document.addEventListener("review-changed", draw);
  return () => { gone = true; document.removeEventListener("review-changed", draw); wrap.remove(); };
}

// approveDetail approves an address. If received mail is waiting only for that
// approval, it first asks whether to release it too, so the user decides in
// one step. Cancelling changes nothing.
async function approveDetail(d, act) {
  const held = await api("GET", "/api/details/" + d.id + "/held");
  const n = held.ok ? held.data.count : 0;
  let release = false;
  if (n > 0) {
    const box = checkbox("Also release the " + n + (n === 1 ? " message" : " messages") + " from this address to the agent", true);
    const ok = await openDialog("Approve " + d.identifier, (done) => h("div", { class: "dialog-body" },
      h("p", {}, "The agent will see future messages from this address after the guardian check."),
      box.el,
      dialogFoot(button("Cancel", () => done(null), "ghost"), button("Approve", () => done(true), "primary", { autofocus: true }))));
    if (!ok) return;
    release = box.box.checked;
  }
  act(api("PUT", "/api/details/" + d.id, { status: "approved", release_held: release }), release ? "Approved " + d.identifier + "; mail released." : "Approved " + d.identifier + ".");
}
