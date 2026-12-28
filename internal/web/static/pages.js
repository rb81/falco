// Falco web UI: the core pages that are not tied to one plugin. Review shows
// every approval kind as one flat table with a Type column: outgoing messages
// waiting for approval, incoming messages the guardian quarantined, contact
// changes, Library file deletions, calendar invites and memories the agent
// saved after reading outside content. A row opens a dialog with the whole
// item and the decision buttons. Mailbox lists the whole message log under
// four tabs — Inbox, Sent, Archive and Trash — each one table; a row opens
// the message and the row's actions file it (archive, move to Trash, restore,
// delete forever). Contacts is the user's contact book:
// people, each with their contact details, a "This is me" mark and the edits
// the agent asked for. Timers lists reminders and scheduled actions under two
// tabs, each a table under a search toolbar with a status filter; a row opens
// the timer's own details page (#/timers/<id>) with the full reminder, every
// fact and the cancel and edit actions.
// Each page works for every plugin and fetches only the data its shown
// sections need, and each section loads and fails on its own. Components and
// spacing follow docs/design-language.md.
"use strict";

// PAGES describes the core pages. They belong to Falco itself, not to any
// plugin, so they sit beside Tasks and Settings in the sidebar. Each lede is
// one sentence; the rest of the explanation lives in section hints and empty
// states.
const PAGES = {
  review: { title: "Review", lede: "Everything waiting for your approval, in one list: messages, contact changes, Library files, calendar invites, memories and web addresses.", sections: ["review"] },
  mailbox: { title: "Mailbox", lede: "Every message the agent sent and received, filed in four boxes.", sections: ["mailbox"] },
  contacts: { title: "Contacts", lede: "Your people and how to reach them; the agent can only message approved addresses.", sections: ["contacts"] },
  timers: { title: "Timers", lede: "Reminders and actions the agent has scheduled, such as sending a message later.", sections: ["timers"] },
};

// pageView shows one core page (page head, then its sections) and returns a
// cleanup function. Only the Contacts page has a main action, "Add a person".
// With a record id it shows that record's page instead of the list: the
// timer's details or edit form, or the contact form at #/contacts/new and
// #/contacts/<id>/edit.
async function pageView(root, id, recordID, sub) {
  if (id === "timers" && recordID && sub === "edit") return scheduleEditPage(root, recordID);
  if (id === "timers" && recordID) return timerDetailPage(root, recordID);
  if (id === "contacts" && recordID === "new" && !sub) return personFormPage(root, null);
  if (id === "contacts" && recordID && sub === "edit") return personFormPage(root, recordID);
  const page = PAGES[id];
  const actions = page.sections.includes("contacts") ? h("div", { class: "row" }) : null;
  const box = h("div", {});
  root.replaceChildren(h("div", { class: "page" }, pageHead(page.title, page.lede, actions), box));
  return coreSections(box, page.sections, actions);
}

// personFormPage shows the add or edit form for one person on its own page:
// #/contacts/new adds a person and #/contacts/<id>/edit edits one. A back link
// returns to the contact book, and saving returns there too. Adding may
// include a first address; editing changes the name, group, notes and the
// "me" mark (addresses keep their own actions on the contact book page). A
// failure stays inline next to the save button. Person ids are integers, so
// the new and edit segments never collide with a real id.
async function personFormPage(root, id) {
  const editing = id !== null;
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  const back = h("a", { class: "back", href: "#/contacts" }, icon("back"), h("span", {}, "All contacts"));
  let p = null;
  if (editing) {
    const r = await api("GET", "/api/people/" + encodeURIComponent(id));
    if (!r.ok) {
      page.replaceChildren(back, loadErrorNotice("this person", errMsg(r), () => personFormPage(root, id)));
      return () => {};
    }
    p = r.data;
  }
  const nm = input("text", p ? p.name : "", { maxlength: 200 });
  const grp = input("text", p ? (p.group || "") : "", { maxlength: 100 });
  const notes = textarea(p ? (p.notes || "") : "", 3, { maxlength: 2000 });
  const me = checkbox("This is me", p ? !!p.is_me : false);
  const type = select([{ value: "email", label: "Email address" }, { value: "phone", label: "Phone number" },
    { value: "handle", label: "Handle" }, { value: "id", label: "Other id" }], "email", null, "Kind of address");
  const addr = input("text", "");
  const label = input("text", "", { maxlength: 100 });
  const slot = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, editing ? "Save changes" : "Add person");
  const form = h("form", { class: "stack-lg" },
    card({ title: editing ? (p.name || "Edit person") : "New person",
      hint: "Shared by every plugin that has access to the contact book.",
      body: [
        field("Name", nm),
        field("Group (optional)", grp),
        field("Notes (optional)", notes),
        me.el,
        editing ? null : [
          field("First address (optional)", addr),
          field("Kind of address", type.el),
          field("Label (optional)", label, "For example work or personal."),
        ],
        slot,
      ],
      foot: [h("span", { class: "spacer" }), button("Cancel", () => { location.hash = "#/contacts"; }, "ghost"), save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const body = { name: nm.value.trim(), group: grp.value.trim(), notes: notes.value.trim(), is_me: me.box.checked };
    if (!editing && addr.value.trim()) {
      body.details = [{ identifier_type: type.value, identifier: addr.value.trim(), label: label.value.trim() }];
    }
    const r = await busy(save, "Saving…", () => editing
      ? api("PUT", "/api/people/" + encodeURIComponent(p.id), body)
      : api("POST", "/api/people", body));
    if (r.ok) {
      toast(editing ? "Saved." : "Person added.");
      location.hash = "#/contacts";
    } else failIn(slot, errMsg(r));
  });
  page.replaceChildren(back,
    pageHead(editing ? "Edit person" : "Add a person",
      editing ? "Changes apply everywhere this person is used." : "Someone the agent can write to, shared by every plugin.", null),
    form);
  setTimeout(() => nm.focus(), 0);
  return () => {};
}

// personLabel shows a person as "Name <address>" or just the address.
function personLabel(r) { return r.name ? r.name + " <" + r.identifier + ">" : r.identifier; }

// whenText shows an ISO timestamp in the user's locale, or the raw value when
// it cannot be parsed.
const whenText = (iso) => { const t = new Date(iso); return isNaN(t) ? iso : t.toLocaleString([], { dateStyle: "medium", timeStyle: "short" }); };

// VERDICT_WORDS gives the guardian's verdicts in plain words. Each channel
// plugin declares its own scale, so verdictText uses a generic phrase for a
// verdict outside this table, never the raw value.
const VERDICT_WORDS = {
  unchecked: "Not checked by the guardian",
  malicious: "Flagged as malicious",
  suspicious: "Flagged as suspicious",
  undetermined: "Flagged for review",
  benign: "Passed the guardian check",
};

// verdictText turns a stored verdict into plain words.
function verdictText(v) { return VERDICT_WORDS[v] || "Flagged by the guardian"; }

// senderChecksText turns the stored sender-check line ("spf=pass dkim=none
// dmarc=none") into one plain sentence, the same decision the core makes:
// passed when DMARC passed or SPF and DKIM both passed, failed when DMARC
// failed or both failed, inconclusive otherwise.
function senderChecksText(auth) {
  if (!auth) return "No sender checks were reported.";
  const got = {};
  auth.split(/\s+/).forEach((f) => { const kv = f.split("="); if (kv.length === 2) got[kv[0]] = kv[1]; });
  if (got.dmarc === "pass" || (got.spf === "pass" && got.dkim === "pass")) return "The sender's domain checks passed.";
  if (got.dmarc === "fail" || (got.spf === "fail" && got.dkim === "fail")) return "The sender's domain checks failed.";
  return "The sender's domain checks were inconclusive.";
}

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
      m.timer_id ? h("p", {}, "Scheduled for " + whenText(m.timer_run_at) + ". ", h("a", { href: "#/timers" }, "View timers")) : null,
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

// calendarInviteCard is the approval request for an event the agent wants to
// save with attendees who are not approved contacts yet. Approving adds them to
// the contacts and the invitations go out by themselves.
function calendarInviteCard(a, onChange, onLater) {
  const decide = (call, okText) => async () => onChange(await runDecision(el, call, okText));
  const el = card({
    title: a.summary || "Invite attendees",
    status: pill("Needs your approval", "warn"),
    body: [
      h("dl", { class: "facts" },
        h("dt", {}, "Calendar"), h("dd", {}, a.calendar),
        h("dt", {}, "Invite"), h("dd", {}, a.attendees.join(", "))),
      h("p", { class: "hint" }, "Approving adds these addresses to your contacts and sends the invitations."),
    ],
    foot: [
      button("Discard", decide(() => api("POST", "/api/calendar-invites/" + a.id + "/discard"), "Discarded."), "ghost danger"),
      h("span", { class: "spacer" }),
      onLater ? button("Decide later", onLater, "ghost") : null,
      button("Approve and invite", decide(() => api("POST", "/api/calendar-invites/" + a.id + "/approve"), "Approved. Invitations are going out."), "primary"),
    ],
    cls: "approval",
  });
  el.setAttribute("aria-label", "Approval request: " + (a.summary || "invitation"));
  return el;
}

// readingApprovalCard is the approval request for one web address the agent
// asked to read. Approving can cover exactly this page or the whole site; the
// page scope is the smaller grant and stays the primary action. It is used in
// the approval dialog and on the Review page like the other decision cards.
function readingApprovalCard(q, onChange, onLater) {
  const decide = (call, okText) => async () => onChange(await runDecision(el, call, okText));
  const host = (() => { try { return new URL(q.url).host; } catch (e) { return q.host || q.url; } })();
  const el = card({
    title: "Read a web page",
    status: pill("Needs your approval", "warn"),
    body: [
      h("dl", { class: "facts" },
        h("dt", {}, "Address"), h("dd", {}, q.url)),
      h("p", { class: "hint" }, "The agent asked to read this address. Approving this page allows exactly this address, query included; approving the whole site allows any page on " + host + ". You can revoke either later in Settings, Web reading."),
    ],
    foot: [
      button("Reject", decide(() => api("POST", "/api/reading-requests/" + q.id + "/decide", { decision: "rejected" }), "Rejected."), "ghost danger"),
      h("span", { class: "spacer" }),
      onLater ? button("Decide later", onLater, "ghost") : null,
      button("Approve whole site", decide(() => api("POST", "/api/reading-requests/" + q.id + "/decide", { decision: "approved", scope: "host" }), "Approved. The agent can read any page on " + host + "."), "ghost"),
      button("Approve this page", decide(() => api("POST", "/api/reading-requests/" + q.id + "/decide", { decision: "approved", scope: "page" }), "Approved. The agent can read this page."), "primary"),
    ],
    cls: "approval",
  });
  el.setAttribute("aria-label", "Approval request: read " + q.url);
  return el;
}

// libraryDeleteCard is the approval request for a change the agent wants to
// make to a Library file it did not add: deleting it or replacing its text. It
// is used in the approval dialog like contactChangeCard.
function libraryDeleteCard(r, onChange, onLater) {
  const decide = (call, okText) => async () => onChange(await runDecision(el, call, okText));
  const edit = r.kind === "edit";
  const el = card({
    title: edit ? "Edit a Library file" : "Delete a Library file",
    status: pill("Needs your approval", "warn"),
    body: [
      h("p", {}, r.summary),
      edit && r.preview ? h("p", { class: "msg-text" }, r.preview) : null,
      h("p", { class: "hint" }, "Asked " + relTime(r.created_at) + ". The file " + (edit ? "stays as it is" : "stays in the Library") + " until you approve."),
    ],
    foot: [
      button(edit ? "Keep the file as it is" : "Keep the file", decide(() => api("POST", "/api/library-deletions/" + r.id + "/reject"), "Kept."), "ghost"),
      h("span", { class: "spacer" }),
      onLater ? button("Decide later", onLater, "ghost") : null,
      edit
        ? button("Apply the edit", decide(() => api("POST", "/api/library-deletions/" + r.id + "/approve"), "File updated."), "primary")
        : button("Delete the file", decide(() => api("POST", "/api/library-deletions/" + r.id + "/approve"), "File deleted."), "primary danger"),
    ],
  });
  return el;
}

// statusKind, statusLabel and detailText give a timer's state and note in
// plain words; a value outside the maps gets a human fallback, never the raw
// value. They sit at the top level so the timers list and the timer details
// page say the same thing.
const statusKind = { pending: "info", running: "info", review: "warn", done: "ok", failed: "bad", uncertain: "warn", missed: "warn", cancelled: "" };
const statusLabel = { pending: "Scheduled", running: "Running", review: "Waiting for review", done: "Done", failed: "Failed", uncertain: "Outcome unknown", missed: "Missed", cancelled: "Cancelled" };
// The delivery states of a scheduled send, in the same words the list, the
// details page and the review cards use.
const sendLabel = { pending: "Scheduled", running: "Sending", sending: "Sending", review: "Waiting for review", sent: "Sent", held: "Held — contact approval needed",
  failed: "Failed", uncertain: "Outcome uncertain", missed: "Missed", cancelled: "Cancelled", discarded: "Discarded", done: "Done" };
const sendKind = { pending: "info", sending: "info", review: "warn", sent: "ok", held: "warn", failed: "bad", uncertain: "warn", missed: "warn" };

// timerStateOf returns the status word and pill kind of one timer, scheduled
// sends included, so the list and the details page never disagree.
function timerStateOf(t) {
  if (t.scheduled_send) {
    const s = t.scheduled_send;
    return [sendLabel[s.state] || "Outcome unknown", sendKind[s.state] || ""];
  }
  return [statusLabel[t.status] || "Unknown status", statusKind[t.status] || ""];
}

// timerPhase groups a timer for the list's status filter: upcoming, problems
// (needs attention), finished or cancelled.
function timerPhase(t) {
  const st = t.scheduled_send ? t.scheduled_send.state : t.status;
  if (st === "pending" || st === "running" || st === "sending") return "upcoming";
  if (st === "review" || st === "failed" || st === "uncertain" || st === "missed" || st === "held") return "problems";
  if (st === "cancelled" || st === "discarded") return "cancelled";
  return "finished";
}
const detailText = {
  missed: "An occurrence was missed.",
  account: "The sending account needs attention.",
  approval: "A recipient needs approval first.",
  recipient: "A recipient needs attention.",
  attachment_missing: "An attachment is unavailable.",
  attachment_changed: "An attachment changed.",
  attachment_unsupported: "This account no longer supports attachments.",
  attachment_limit: "An attachment exceeds the supported limit.",
  rejected: "The provider rejected the message or a recipient.",
  uncertain: "The outcome is unknown.",
  unknown: "The outcome is unknown.",
};

// repeatText says how often a timer repeats, in plain words ("Once" if never).
function repeatText(s) {
  if (!s) return "Once";
  const [unit, name] = s % 86400 === 0 ? [86400, "day"] : s % 3600 === 0 ? [3600, "hour"] : s % 60 === 0 ? [60, "minute"] : [1, "second"];
  const n = s / unit;
  return "Every " + (n === 1 ? name : n + " " + name + "s");
}

// scheduleTime reports the saved wall time and the offset at its instant,
// with the run instant in the user's locale rather than raw ISO.
function scheduleTime(t) {
  if (!t.local_time || !t.time_zone) return whenText(t.run_at) + " (original time zone unknown)";
  const seconds = Math.round((Date.parse(t.local_time + "Z") - Date.parse(t.run_at)) / 1000);
  let offset = "offset unavailable";
  if (Number.isFinite(seconds)) {
    const n = Math.abs(seconds), pad = (v) => String(v).padStart(2, "0");
    offset = "UTC" + (seconds < 0 ? "-" : "+") + pad(Math.floor(n / 3600)) + ":" + pad(Math.floor(n % 3600 / 60)) +
      (n % 60 ? ":" + pad(n % 60) : "");
  }
  return t.local_time.replace("T", " ") + " " + t.time_zone + " (" + offset + "; " + whenText(t.run_at) + ")";
}

// scheduleDetails shows every fact needed to approve a scheduled message. It
// sits at the top level so the scheduled-send cards and the timer details page
// show the same facts.
function scheduleDetails(t, s) {
  return [
    settingsFacts([["Account", s.account + " (" + t.instance_id + ")"], ["Scheduled time", scheduleTime(t)],
      ["Recipients", h("div", { class: "stack" }, ...s.recipients.map((r) =>
        h("span", {}, (r.role || "to").toUpperCase() + ": " + personLabel(r) + " — " + r.contact_status)))],
      ["Subject", s.subject || "(no subject)"], ...(s.reply_to ? [["Reply to message", String(s.reply_to)]] : [])]),
    h("pre", { class: "msg-text" }, s.body),
    s.attachments && s.attachments.length ? h("div", { class: "stack" },
      h("h3", {}, "Attachments"), h("ul", {}, ...s.attachments.map((f) =>
        h("li", {}, f.name + " (" + Number(f.size || 0).toLocaleString() + " bytes; " + f.mime + "; " +
          f.source + " " + f.id + "; SHA-256 " + f.sha256 + ")")))) : h("p", { class: "hint" }, "No attachments."),
    s.recipients.some((r) => r.contact_status !== "approved")
      ? h("p", { class: "notice warn" }, "Approving a contact before the scheduled time only changes trust; it does not send this message. ", h("a", { href: "#/contacts" }, "Contacts")) : null,
  ];
}

// coreSections draws the named sections into box and returns a cleanup function.
// actions is the page header's slot for buttons such as "Add a person".
function coreSections(box, which, actions) {
  const wrap = h("div", { class: "stack-lg" });
  box.append(wrap);
  let gone = false;
  let problem = ""; // the last failed row action, shown above the table until the next draw succeeds
  // lastLoadError carries the reason of the most recent failed load, so a
  // section's failure notice can say why.
  let lastLoadError = "";
  const load = (path) => api("GET", path).then((r) => {
    if (r.ok) { lastLoadError = ""; return r.data; }
    lastLoadError = errMsg(r);
    return null;
  });
  const notice = (text) => h("p", { class: "notice bad", role: "alert" }, text);

  // loadMailboxPage fetches one box's newest or older messages, never the whole log.
  async function loadMailboxPage(box, before = 0) {
    const url = "/api/channel-messages?box=" + box + "&limit=50" + (before ? "&before_id=" + before : "");
    const r = await api("GET", url);
    if (!r.ok) throw new Error(errMsg(r));
    const next = r.data.next_before_id;
    return {
      list: r.data.messages || [],
      next: Number.isSafeInteger(next) && next > 0 && (!before || next < before) ? next : 0,
    };
  }

  // loadPeople reads the whole book page by page, because the search and group
  // filter on this page run in the browser and must see every person.
  async function loadPeople() {
    const people = [];
    for (let page = 0; page < 20; page++) {
      const r = await api("GET", "/api/people?limit=500&offset=" + people.length);
      if (!r.ok) { lastLoadError = errMsg(r); return null; }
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

  // loaders fetch exactly the datasets one shown section needs. A failed
  // request resolves null so the section shows its own notice instead of
  // blanking the others. The guardian model is optional on Review: without it
  // the page simply cannot warn that none is set. Review fetches every
  // approval kind so the flat list shows them all in one table.
  const loaders = {
    review: async () => {
      const [held, quar, changes, deletions, invites, memories, readingReq, guard, receipts] = await Promise.all([
        load("/api/channel-messages?status=held"),
        load("/api/channel-messages?status=quarantined"),
        load("/api/contact-changes?status=pending"),
        load("/api/library-deletions?status=pending"),
        load("/api/calendar-invites"),
        load("/api/memory?status=pending&offset=0"),
        load("/api/reading-requests"),
        load("/api/models"),
        load("/api/approval-receipts?limit=100"),
      ]);
      if (!held || !quar) return null;
      return {
        held: held.messages || [],
        quar: quar.messages || [],
        changes: changes ? changes.changes || [] : [],
        deletions: deletions ? deletions.requests || [] : [],
        invites: invites ? invites.invites || [] : [],
        memories: memories ? memories.memories || [] : [],
        reading: readingReq ? readingReq.requests || [] : [],
        receipts: receipts ? receipts.receipts || [] : [],
        noGuardian: !!(guard && guard.roles && !guard.roles.guardian),
      };
    },
    contacts: async () => {
      const [book, changes] = await Promise.all([loadPeople(), load("/api/contact-changes?status=pending")]);
      return book && changes ? { book, changes: changes.changes } : null;
    },
    timers: async () => {
      const tm = await load("/api/timers");
      return tm ? { timers: tm.timers } : null;
    },
    mailbox: async () => {
      return Object.fromEntries(await Promise.all(["inbox", "sent", "archive", "trash"].map(async (box) =>
        [box, await loadMailboxPage(box)])));
    },
  };

  // renderers turn one section's loaded data into its content.
  const renderers = {
    review: (d) => reviewSection(d),
    mailbox: (d) => mailboxSection(d),
    contacts: (d) => contactSection(d.book, d.changes),
    timers: (d) => timerSection(d.timers),
  };

  // Each section keeps its own slot, so a redraw replaces only what changed
  // and one section's failure never blanks the others.
  const slots = new Map(which.map((k) => [k, h("div", { class: "stack" })]));
  let drawSeq = 0;

  // reload fills one section's slot: a loading line on the first load, the old
  // content kept while a refresh runs, and its own failure notice with Retry.
  async function reload(k, seq) {
    const slot = slots.get(k);
    if (!slot.childNodes.length) slot.replaceChildren(h("p", { class: "hint" }, "Loading…"));
    let data = null, reason = "";
    try {
      data = await loaders[k]();
      if (!data) reason = lastLoadError || "The request failed.";
    } catch (e) { reason = (e && e.message) || "The request failed."; }
    if (gone || seq !== drawSeq) return;
    slot.replaceChildren(data ? renderers[k](data) : loadErrorNotice("this section", reason, () => draw()));
  }

  // draw reloads only the datasets the shown sections need and redraws each
  // section in its own slot.
  async function draw() {
    if (gone) return;
    const seq = ++drawSeq;
    wrap.replaceChildren(...(problem ? [notice(problem)] : []), ...which.map((k) => slots.get(k)));
    await Promise.all(which.map((k) => reload(k, seq)));
  }

  // act runs one row action (a contact or timer change), toasts okText when it
  // worked, remembers a failure so draw() shows it, and redraws.
  async function act(p, okText) {
    const r = await p;
    problem = r.ok ? "" : errMsg(r);
    if (r.ok && okText) toast(okText);
    draw();
  }

  // reviewSection shows every approval kind as one flat table with a Type
  // column, newest first. A row opens the same decision card the approval
  // carousel uses, so the decision looks and works the same everywhere.
  function reviewSection(d) {
    const rows = [];
    d.held.forEach((m) => rows.push({
      typeLabel: "Message", typeKind: "info",
      title: m.subject || "(no subject)",
      detail: "To: " + firstRecipient(m.recipients),
      created: m.created_at,
      open: () => openMessage("Approval needed", (ch, lat) => heldCard(m, ch, lat)),
    }));
    d.quar.forEach((m) => rows.push({
      typeLabel: "Quarantined", typeKind: "warn",
      title: m.subject || "(no subject)",
      detail: "From: " + (m.recipients[0] ? personLabel(m.recipients[0]) : "unknown"),
      created: m.created_at,
      open: () => openQuarantined(m),
    }));
    d.changes.forEach((c) => rows.push({
      typeLabel: "Contact", typeKind: "info",
      title: c.action === "delete" ? "Delete a contact" : "Change a contact",
      detail: c.summary,
      created: c.created_at,
      open: () => openMessage("Approval needed", (ch, lat) => contactChangeCard(c, ch, lat)),
    }));
    d.deletions.forEach((r) => rows.push({
      typeLabel: "Library", typeKind: "info",
      title: r.kind === "edit" ? "Edit a Library file" : "Delete a Library file",
      detail: r.summary,
      created: r.created_at,
      open: () => openMessage("Approval needed", (ch, lat) => libraryDeleteCard(r, ch, lat)),
    }));
    d.invites.forEach((a) => rows.push({
      typeLabel: "Calendar", typeKind: "info",
      title: a.summary || "Invite attendees",
      detail: a.calendar,
      created: a.created_at,
      open: () => openMessage("Approval needed", (ch, lat) => calendarInviteCard(a, ch, lat)),
    }));
    d.memories.forEach((m) => rows.push({
      typeLabel: "Memory", typeKind: "warn",
      title: m.title,
      detail: m.description,
      created: m.created_at,
      open: () => openMessage("Approval needed", (ch, lat) => memoryApprovalCard(m, ch, lat)),
    }));
    (d.reading || []).forEach((q) => rows.push({
      typeLabel: "Web", typeKind: "info",
      title: "Read a web page",
      detail: q.url,
      created: q.created_at,
      open: () => openMessage("Approval needed", (ch, lat) => readingApprovalCard(q, ch, lat)),
    }));
    rows.sort((a, b) => Date.parse(b.created) - Date.parse(a.created));

    const warn = d.noGuardian && d.quar.length
      ? h("p", { class: "notice bad", role: "alert" }, "No guardian model is set, so every incoming message is quarantined. Choose one in Settings, Models.")
      : null;
    if (!rows.length) {
      return h("div", { class: "stack" }, warn,
        emptyBox("review", "Nothing is waiting for you",
          "When the agent needs your approval — a message to a new contact, a contact change, a Library file, a calendar invite, a memory or a web address — it waits here."),
        decidedSection(d.receipts));
    }
    const table = dataTable([
      { label: "Type", cell: (r) => pill(r.typeLabel, r.typeKind) },
      { label: "Summary", cls: "main", cell: (r) => r.title },
      { label: "Detail", cls: "text", cell: (r) => r.detail },
      { label: "Received", cls: "muted", cell: (r) => relTime(r.created) },
    ], rows, { onOpen: (r) => r.open(), caption: "Items waiting for your approval" });
    return h("div", { class: "stack" }, warn, table, decidedSection(d.receipts));
  }

  // RECEIPT_KIND and RECEIPT_DECISION give the stored receipt values human
  // words, and RECEIPT_ASKER says who asked for the approval.
  const RECEIPT_KIND = { message: "Message", quarantine: "Quarantined", contact: "Contact", library: "Library", calendar: "Calendar", memory: "Memory", reading: "Web" };
  const RECEIPT_DECISION = { approved: "Approved", rejected: "Rejected", discarded: "Discarded", deleted: "Deleted", superseded: "Superseded" };
  const RECEIPT_ASKER = { agent: "Asked by the agent", guardian: "Flagged by the guardian" };

  // decidedSection lists past approval decisions below the waiting list: the
  // immutable receipts, newest first, each with what was asked, who asked, the
  // decision and when. It shows nothing while there are no receipts.
  function decidedSection(receipts) {
    if (!receipts || !receipts.length) return null;
    const head = sectionHead("Decided", "Past approval decisions, kept as an unchangeable record.");
    const table = dataTable([
      { label: "Type", cell: (r) => pill(RECEIPT_KIND[r.kind] || r.kind, "info") },
      { label: "Summary", cls: "main", cell: (r) => [r.summary, h("span", { class: "sub" },
        (RECEIPT_ASKER[r.requested_by] || r.requested_by) + (r.note ? " — " + r.note : ""))] },
      { label: "Decision", cell: (r) => pill(RECEIPT_DECISION[r.decision] || r.decision,
        r.decision === "approved" ? "ok" : r.decision === "rejected" || r.decision === "discarded" || r.decision === "deleted" ? "bad" : "warn") },
      { label: "When", cls: "muted", cell: (r) => relTime(r.decided_at) },
    ], receipts, { caption: "Past approval decisions", pageSize: 10 });
    return h("div", { class: "stack" }, head, table);
  }

  // firstRecipient shortens a recipient list to one line: the first person and a count.
  const firstRecipient = (list) => (list.length ? personLabel(list[0]) + (list.length > 1 ? " +" + (list.length - 1) + " more" : "") : "");

  // openMessage shows one message's card in a dialog. When the user decides, the
  // dialog closes and every list (including the sidebar count) refreshes.
  function openMessage(title, make) {
    return openDialog(title, (close) => h("div", { class: "dialog-body" },
      make((ok) => { if (ok) { document.dispatchEvent(new Event("review-changed")); close(true); } }, () => close(null))), true);
  }

  // openQuarantined opens one quarantined message's decision card. The Review
  // page does not load the contact book, so the sender's contact is looked up
  // on demand: the card offers trusting or blocking the sender when the lookup
  // finds a contact, and a failed lookup simply leaves those actions out.
  async function openQuarantined(m) {
    const from = m.recipients[0];
    let known = null;
    if (from) {
      try {
        const r = await api("GET", "/api/people?q=" + encodeURIComponent(from.identifier));
        if (r.ok) known = (r.data.people || []).flatMap((p) => p.details || [])
          .find((d) => d.identifier === from.identifier && d.identifier_type === from.identifier_type) || null;
      } catch (e) { known = null; }
    }
    if (gone) return;
    openMessage("Quarantined message", (changed, later) => quarantineCard(m, known, changed, later));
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
    // Reject and Block sender cannot be undone, so each asks first. Reject is
    // the single ghost danger at the far left; Block sender is a confirmed
    // secondary action with the other decisions.
    const reject = async () => {
      if (await confirmDialog("Reject this message?", "The message is discarded and the agent never sees it. This cannot be undone.", "Reject", true)) await decide(discard, "Rejected.")();
    };
    const block = async () => {
      if (await confirmDialog("Block " + from.identifier + "?", "Future messages from this sender are rejected automatically and this message is discarded. You can unblock the sender on the Contacts page.", "Block sender", true)) await decide(async () => {
        const b = await api("PUT", "/api/details/" + known.id, { status: "blocked" });
        return b.ok ? discard() : b;
      }, "Sender blocked and message rejected.")();
    };
    const el = card({
      title: m.subject || "(no subject)",
      status: pill(verdictText(m.verdict), "warn"),
      body: [
        h("dl", { class: "facts" }, h("dt", {}, "From"), h("dd", {}, personLabel(from)), h("dt", {}, "Sender checks"), h("dd", {}, senderChecksText(m.auth)), h("dt", {}, "Received"), h("dd", {}, relTime(m.created_at))),
        m.auth ? h("details", { class: "tech" }, h("summary", {}, "Technical detail"), h("p", { class: "hint" }, m.auth)) : null,
        m.detail ? h("p", { class: "hint" }, m.detail) : null,
        h("pre", { class: "msg-text" }, m.body),
        trust ? trust.el : null,
        trust ? trustNote : null,
        h("p", { class: "hint" }, "The agent cannot see this message until you approve it."),
      ],
      foot: [
        button("Reject", reject, "ghost danger"),
        h("span", { class: "spacer" }),
        known && known.status !== "blocked" ? button("Block sender", block, "") : null,
        button("Decide later", later, "ghost"),
        button("Approve", decide(approve, trust && trust.box.checked ? "Approved; sender trusted." : "Approved."), "primary"),
      ],
    });
    el.setAttribute("aria-label", "Quarantined message: " + (m.subject || "message"));
    return el;
  }

  // The contact search and group filter survive a redraw.
  let contactQuery = "";
  let contactGroup = "";
  // Each timer tab keeps its own search words and status filter on redraw.
  const timerFilters = {
    reminders: { query: "", status: "" },
    actions: { query: "", status: "" },
  };
  let timerTab = "reminders";
  let timerList = [];
  // The open Mailbox tab survives a redraw, as the timer tab does.
  let mailboxTab = "inbox";

  // personName is a person's name for button labels.
  const personName = (p) => p.name || "this person";

  // statusText and friends describe a detail's approval state.
  const dKind = { approved: "ok", pending: "warn", blocked: "bad" };
  const dIcon = { approved: "check", pending: "timers", blocked: "hand" };
  const dLabel = { approved: "Approved", pending: "Waiting for a decision", blocked: "Blocked" };

  // changeSection lists the edits and deletes the agent asked for as approval
  // cards stacked 16 apart, so the decision looks and works like the approval
  // dialog. Nothing changes until the user approves.
  function changeSection(changes) {
    if (!changes.length) return null;
    return h("div", { class: "stack" },
      sectionHead("The agent asks to change your contacts", "The agent can ask to edit or delete a contact, but nothing changes until you approve.",
        pill(changes.length + " waiting", "warn")),
      ...changes.map((c) => contactChangeCard(c, (ok) => { if (ok) document.dispatchEvent(new Event("review-changed")); })));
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
      parts.push(emptyBox("contacts", "No contacts yet", "People appear here when the agent first writes to them or they write to you; contacts are shared by every plugin. You can also add one yourself.", button("Add a person", () => { location.hash = "#/contacts/new"; }, "primary")));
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
    parts.push(h("div", { class: "toolbar", role: "search" }, h("div", { class: "grow" }, field("Search", search)), field("Group", groupPick.el)));
    show();
    parts.push(list);
    return h("div", { class: "stack-lg" }, parts);

    // personCard is one person with their details and the actions on them. The
    // title falls back to the first address when the name is empty, and the
    // notes sit in the body so a long note cannot wrap the card head.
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
        title: p.name || (p.details.length ? p.details[0].identifier : "Unnamed person"),
        hint: p.group || null,
        status: p.is_me ? pill("This is me", "info") : null,
        body: [p.notes ? h("p", { class: "hint" }, p.notes) : null, detailRows],
        foot: [
          button("Delete", async () => {
            if (await confirmDialog("Delete " + personName(p) + "?", "The person and all their addresses are removed. Logged messages keep their copy.", "Delete", true)) act(api("DELETE", "/api/people/" + p.id), "Person deleted.");
          }, "ghost danger", { "aria-label": "Delete " + personName(p) }),
          h("span", { class: "spacer" }),
          button("Add an address", () => addDetail(p), "", { "aria-label": "Add an address to " + personName(p) }),
          button("Edit", () => { location.hash = "#/contacts/" + p.id + "/edit"; }, "primary", { "aria-label": "Edit " + personName(p) }),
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

  // addDetail adds one address to a person. The user adds it, so it is approved.
  async function addDetail(p) {
    const type = select(typeOptions, "email", null, "Kind of address");
    const addr = input("text", "");
    const label = input("text", "", { maxlength: 100 });
    const done = await formDialog("Add an address to " + personName(p), [field("Kind of address", type.el), field("Address", addr), field("Label (optional)", label, "For example work or personal.")], "Add",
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

  // reminderPreview cuts a reminder's text for the table. The cut is marked
  // with an ellipsis and never splits a character in half.
  function reminderPreview(s) {
    const chars = Array.from(s);
    return chars.length > 120 ? chars.slice(0, 120).join("") + "…" : s;
  }

  // timerSection lists the timers under two tabs — Reminders and Scheduled
  // actions — each with its own encapsulated toolbar (a search box and a
  // status filter) above one table, so the page scales to many timers. A row
  // opens the timer's details page (#/timers/<id>) with the full text, every
  // fact and the cancel and edit actions; the list itself stays one line per
  // timer. The search words, the filter and the open tab survive a redraw, as
  // the contact search does.
  function timerSection(list) {
    timerList = list;
    const kinds = [
      { id: "reminders", label: "Reminders", of: (t) => !t.instance_id,
        empty: ["timers", "No reminders", "When the agent sets a reminder, it appears here."] },
      { id: "actions", label: "Scheduled actions", of: (t) => !!t.instance_id,
        empty: ["timers", "No scheduled actions", "When the agent schedules an action, such as sending a message later, it appears here."] },
    ];
    return subTabs(kinds.map((k) => ({
      id: k.id,
      label: k.label,
      build: (box) => box.replaceChildren(timerKindPanel(k)),
    })), "Timer kinds", { initial: timerTab, onPick: (id) => { timerTab = id; } });
  }

  // timerKindPanel builds one tab's content: the search box and status filter
  // in an encapsulated toolbar, then the tab's table.
  function timerKindPanel(kind) {
    const filter = timerFilters[kind.id];
    const q = input("search", filter.query, { maxlength: 100, placeholder: "Search timers", "aria-label": "Search timers" });
    q.addEventListener("input", () => { filter.query = q.value; drawTimerList(); });
    const st = select([
      { value: "", label: "Any status" }, { value: "upcoming", label: "Upcoming" },
      { value: "problems", label: "Needs attention" }, { value: "finished", label: "Finished" },
      { value: "cancelled", label: "Cancelled" },
    ], filter.status, (v) => { filter.status = v; drawTimerList(); }, "Show");
    const listBox = h("div", {});
    const drawTimerList = () => { listBox.replaceChildren(timerTable(kind)); };
    drawTimerList();
    return h("div", { class: "stack" },
      h("div", { class: "toolbar", role: "search" },
        h("div", { class: "grow" }, field("Search", q)),
        field("Show", st.el)),
      listBox);
  }

  // timerTable draws one tab's filtered, sorted timers as one table, or the
  // empty state when the tab has no timers or nothing matches.
  function timerTable(kind) {
    const mine = timerList.filter(kind.of);
    if (!mine.length) return emptyBox(...kind.empty);
    const { query, status } = timerFilters[kind.id];
    const words = query.trim().toLowerCase();
    const shown = mine.filter((t) => {
      if (status && timerPhase(t) !== status) return false;
      if (!words) return true;
      const hay = [t.title, t.reminder, t.scheduled_send ? t.scheduled_send.subject : ""].join(" ").toLowerCase();
      return hay.includes(words);
    });
    if (!shown.length) return emptyBox("timers", "No timers match", "Try other words, or show every status.");
    const rank = (t) => (timerPhase(t) === "upcoming" ? 0 : 1);
    const sorted = shown.slice().sort((a, b) => rank(a) - rank(b) || Date.parse(a.run_at) - Date.parse(b.run_at));
    const columns = [
      // The preview line under the name is omitted when there is no text, so
      // a timer without a reminder or subject shows no empty line.
      { label: "Name", cls: "main", cell: (t) => {
        const preview = t.scheduled_send ? (t.scheduled_send.subject || "Scheduled message") : reminderPreview(t.reminder || "");
        return preview ? [t.title, h("span", { class: "sub" }, preview)] : t.title;
      } },
      { label: "Schedule", cls: "muted", cell: (t) => repeatText(t.every_seconds) },
      // One header serves every status, so it stays neutral: the Status pill
      // says whether the time is upcoming, past or cancelled. The details page
      // spells the difference out per timer ("Next run", "Last run", …).
      { label: "Run at", cell: (t) => whenText(t.run_at) },
      { label: "Status", cell: (t) => { const s = timerStateOf(t); return pill(s[0], s[1]); } },
    ];
    if (sorted.some((t) => t.detail)) columns.push({ label: "Note", cls: "text", cell: (t) => detailText[t.detail] || "Check the timer outcome before taking further action." });
    return dataTable(columns, sorted, { caption: kind.label, onOpen: (t) => { location.hash = "#/timers/" + t.id; } });
  }

  // MAIL_WORDS gives each delivery state its word and pill kind in the
  // Mailbox, in the same words the Review cards and the timer pages use.
  const MAIL_WORDS = { received: ["Received", "ok"], sent: ["Sent", "ok"], sending: ["Sending", "info"],
    pending: ["Pending", "info"], failed: ["Failed", "bad"], uncertain: ["Outcome uncertain", "warn"],
    held: ["Held", "warn"], quarantined: ["Quarantined", "warn"], discarded: ["Discarded", ""] };

  // mailState returns the status word and pill kind of one message.
  function mailState(m) {
    return MAIL_WORDS[m.status] || ["Unknown", ""];
  }

  // mailboxSection lists the message log under four tabs — Inbox, Sent,
  // Archive and Trash — each one table under the tab strip, so the page
  // scales to a long history. A row opens the message in a dialog; the row's
  // actions file it and redraw. The open tab survives a redraw, as the timer
  // tab does.
  function mailboxSection(d) {
    const boxes = [
      { id: "inbox", label: "Inbox",
        empty: ["inbox", "Inbox is empty", "Accepted incoming mail appears here."] },
      { id: "sent", label: "Sent",
        empty: ["out", "No sent messages", "Messages the agent sent appear here, with their delivery state."] },
      { id: "archive", label: "Archive",
        empty: ["archive", "Nothing archived", "Archive files a message away; it stays visible to the agent and searchable."] },
      { id: "trash", label: "Trash",
        empty: ["trash", "Trash is empty", "Messages you move to the Trash wait here until you restore or delete them."] },
    ];
    return subTabs(boxes.map((b) => ({
      id: b.id,
      label: b.label,
      build: (box) => box.replaceChildren(mailboxPanel(b, d[b.id])),
    })), "Mailboxes", { initial: mailboxTab, onPick: (id) => { mailboxTab = id; } });
  }

  // mailboxPanel keeps navigation in its own tab and retains the current
  // page when a request fails. A full redraw starts with the newest messages.
  function mailboxPanel(b, first) {
    const seq = drawSeq;
    let page = 0, current = first, loading = false;
    const cursors = [0];
    const results = h("div", {}, mailboxTable(b, first.list));
    const errors = h("div", { hidden: true });
    const pager = pagerBar(go);
    pager.set(page, "Page 1", !!first.next);

    // go uses the next cursor from the response or an earlier cursor we visited.
    async function go(target) {
      if (loading || gone || seq !== drawSeq || target < 0 || Math.abs(target - page) !== 1) return;
      const before = target > page ? current.next : cursors[target];
      if (target > page && !before) return;
      loading = true;
      results.setAttribute("aria-busy", "true");
      try {
        const data = await loadMailboxPage(b.id, before);
        if (gone || seq !== drawSeq) return;
        current = data;
        page = target;
        cursors[page] = before;
        const hadFocus = errors.contains(document.activeElement) || pager.el.contains(document.activeElement);
        results.replaceChildren(mailboxTable(b, data.list));
        errors.replaceChildren();
        errors.hidden = true;
        pager.set(page, "Page " + (page + 1), !!data.next);
        if (hadFocus && pager.el.hidden) results.closest('[role="tabpanel"]')?.focus();
      } catch (e) {
        if (gone || seq !== drawSeq) return;
        const wasRetry = errors.contains(document.activeElement);
        errors.replaceChildren(loadErrorNotice("this page of messages", e.message || "The request failed.", () => go(target)));
        errors.hidden = false;
        if (wasRetry) errors.querySelector("button").focus();
      } finally {
        loading = false;
        results.removeAttribute("aria-busy");
      }
    }

    return h("div", { class: "stack" }, results, errors, pager.el);
  }

  // mailboxTable draws one box's messages as one table, or the empty state
  // when the box has none.
  function mailboxTable(b, list) {
    if (!list.length) return emptyBox(...b.empty);
    const columns = [
      { label: "Message", cls: "main", cell: (m) => {
        const who = m.direction === "in"
          ? "From: " + ((m.recipients || [])[0] ? personLabel(m.recipients[0]) : "unknown")
          : "To: " + firstRecipient(m.recipients || []);
        return [m.subject || "(no subject)", h("span", { class: "sub" }, who)];
      } },
      { label: "Status", cell: (m) => { const s = mailState(m); return pill(s[0], s[1]); } },
      { label: "When", cls: "muted", cell: (m) => relTime(m.created_at) },
      { label: "Actions", cls: "actions", cell: (m) => mailRowActions(b.id, m) },
    ];
    return dataTable(columns, list, { caption: b.label, onOpen: (m) => openMailDetail(m) });
  }

  // mailRowActions builds one row's actions for its box: the common safe
  // action sits in the row as an icon button, everything else lives in the
  // row's menu, safest first, destructive last and confirmed.
  function mailRowActions(box, m) {
    const name = m.subject || "(no subject)";
    const url = "/api/channel-messages/" + m.id;
    // trash asks first only if there is a linked inbound chat that could be
    // deleted. Restoring mail does not recreate that chat.
    const trash = async () => {
      const linked = m.direction === "in" && !!m.conversation_id;
      if (linked && !(await confirmDialog("Move to Trash?",
        "If the linked working chat is still unpublished, it will be deleted. Restoring the message later does not recreate the chat.",
        "Move to Trash", true))) return;
      act(api("POST", url + "/trash"), "Moved to Trash.");
    };
    // remove asks first: deleting forever cannot be undone.
    const remove = async () => {
      const ok = await confirmDialog("Delete forever?",
        "The message, its files and its search text are deleted. This cannot be undone.", "Delete forever", true);
      if (ok) act(api("DELETE", url), "Deleted forever.");
    };
    if (box === "trash") {
      return [
        iconButton("retry", "Restore " + name, () => act(api("POST", url + "/restore"), "Restored.")),
        menuButton("menu", "More actions for " + name, [
          { label: "Delete forever", icon: "trash", danger: true, onclick: remove },
        ]),
      ];
    }
    const file = box === "archive"
      ? iconButton("retry", "Unarchive " + name, () => act(api("POST", url + "/unarchive"), "Returned to its box."))
      : iconButton("archive", "Archive " + name, () => act(api("POST", url + "/archive"), "Archived."));
    return [
      file,
      menuButton("menu", "More actions for " + name, [
        { label: "Move to Trash", icon: "trash", onclick: trash },
      ]),
    ];
  }

  // openMailDetail shows one message in a dialog: who it is from or to, when,
  // its delivery state and the whole body. Mail is untrusted, so the body is
  // plain text, never markup.
  function openMailDetail(m) {
    const state = mailState(m);
    const people = (m.recipients || []).map(personLabel).join(", ");
    openDialog(m.subject || "(no subject)", (close) => h("div", { class: "dialog-body" },
      card({
        title: m.subject || "(no subject)",
        status: pill(state[0], state[1]),
        body: [
          h("dl", { class: "facts" },
            h("dt", {}, m.direction === "in" ? "From" : "To"), h("dd", {}, people || "unknown"),
            h("dt", {}, "When"), h("dd", {}, whenText(m.created_at))),
          m.detail ? h("p", { class: "hint" }, m.detail) : null,
          (m.attachments || []).length
            ? h("p", { class: "hint" }, "Attachments: " + m.attachments.map((f) => f.name).join(", "))
            : null,
          h("pre", { class: "msg-text" }, m.body),
        ],
        foot: [h("span", { class: "spacer" }), button("Close", () => close(null), "ghost")],
      })), true);
  }

  if (actions && which.includes("contacts")) fill(actions, button("Add a person", () => { location.hash = "#/contacts/new"; }, "primary"));
  draw();
  // The approval dialog can decide a request while this page is showing.
  document.addEventListener("review-changed", draw);
  return () => { gone = true; document.removeEventListener("review-changed", draw); wrap.remove(); };
}

// scheduleEditPage shows the edit form for a scheduled send on its own page
// (#/timers/<id>/edit): every field of the message, then a review step that
// shows the complete replacement before it is confirmed. Confirming cancels
// the old schedule and creates a new timer with a new id, so a saved
// replacement returns to the list. A timer that can no longer be edited says
// so instead of showing a form that would fail.
async function scheduleEditPage(root, id) {
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  const backHash = "#/timers/" + id;
  const back = h("a", { class: "back", href: backHash }, icon("back"), h("span", {}, "Back to the timer"));
  const list = await api("GET", "/api/timers");
  const t = list.ok ? (list.data.timers || []).find((x) => String(x.id) === String(id)) : null;
  if (!t) {
    page.replaceChildren(back, h("p", { class: "notice " + (list.ok ? "warn" : "bad"), role: list.ok ? "status" : "alert" },
      list.ok ? "This timer is not in the list any more. It may have run or been cancelled." : errMsg(list)));
    return () => {};
  }
  if (!t.scheduled_send || !t.scheduled_send.can_edit) {
    page.replaceChildren(back, h("p", { class: "notice warn", role: "status" }, "This schedule can no longer be edited."));
    return () => {};
  }
  const raw = t.args || {}, original = t.scheduled_send;
  const bad = (text) => h("p", { class: "notice bad", role: "alert" }, text);
  const accounts = await api("GET", "/api/channels");
  if (!accounts.ok) {
    page.replaceChildren(back, bad(errMsg(accounts)));
    return () => {};
  }
  const options = (accounts.data.channels || []).filter((a) => a.enabled && !a.receive_only && (a.tools || []).includes("send"))
    .map((a) => ({ value: a.id, label: a.name + " (" + a.id + ")" }));
  if (!options.length) {
    page.replaceChildren(back, h("p", { class: "notice warn", role: "status" }, "No channel account is available for sending."));
    return () => {};
  }
  const title = input("text", t.title, { maxlength: 200 });
  const account = select(options, options.some((a) => a.value === t.instance_id) ? t.instance_id : options[0].value, null, "Channel account");
  const local = input("datetime-local", t.local_time || "");
  const zone = input("text", t.time_zone || "UTC", { maxlength: 128 });
  const fold = select([{ value: "", label: "Not repeated" }, { value: "first", label: "First occurrence" },
    { value: "second", label: "Second occurrence" }], "", null, "Clock-change occurrence");
  const subject = input("text", original.subject, { maxlength: 998 });
  const body = textarea(original.body, 8, {});
  const recipients = h("div", { class: "stack" }), files = h("div", { class: "stack" });
  function addRecipient(r) {
    const name = input("text", r.name || ""), address = input("text", r.identifier || "");
    const type = input("text", r.identifier_type || "", { maxlength: 32 });
    const role = select([{ value: "to", label: "To" }, { value: "cc", label: "Cc" }, { value: "bcc", label: "Bcc" }], r.role || "to", null, "Recipient role");
    const row = h("div", { class: "stack" }, field("Name (optional)", name), field("Address", address),
      field("Address type", type), field("Role", role.el), button("Remove recipient", () => row.remove(), "ghost danger"));
    row.readRecipient = () => ({ name: name.value, identifier: address.value, identifier_type: type.value, role: role.value });
    recipients.append(row);
  }
  function addFile(f) {
    const source = input("text", f.source || "", { maxlength: 32 }), fid = input("text", f.id || "", { maxlength: 256 });
    const row = h("div", { class: "stack" }, field("File source (library, attachment or artifact)", source),
      field("File ID", fid), button("Remove attachment", () => row.remove(), "ghost danger"));
    row.readFile = () => ({ source: source.value, id: fid.value });
    files.append(row);
  }
  original.recipients.forEach(addRecipient);
  (original.attachments || []).forEach(addFile);
  const error = h("div", { "aria-live": "polite" });
  const preview = h("button", { type: "submit", class: "btn primary" }, "Preview replacement");
  const form = h("form", { class: "stack-lg" },
    card({ title: "Schedule",
      body: [
        field("Title", title), field("Channel account", account.el),
        field("Local date and time", local), field("IANA time zone", zone), field("Clock-change occurrence", fold.el),
      ] }),
    card({ title: "Message",
      body: [
        h("fieldset", { class: "group" }, h("legend", {}, "Recipients"), recipients,
          button("Add recipient", () => addRecipient({}), "ghost")),
        field("Subject", subject), field("Message", body),
        h("fieldset", { class: "group" }, h("legend", {}, "Attachments"), files,
          button("Add attachment", () => addFile({}), "ghost")),
        error,
      ],
      foot: [h("span", { class: "spacer" }), button("Cancel", () => { location.hash = backHash; }, "ghost"), preview] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const message = { recipients: [...recipients.children].map((r) => r.readRecipient()),
      subject: subject.value, body: body.value, attachments: [...files.children].map((f) => f.readFile()) };
    if (raw.in_reply_to) message.in_reply_to = raw.in_reply_to;
    const request = { account_id: account.value, title: title.value, local_time: local.value,
      time_zone: zone.value, fold: fold.value, message };
    const r = await api("POST", "/api/timers/" + t.id + "/replacement-preview", request);
    if (!r.ok) { error.replaceChildren(bad(errMsg(r))); return; }
    request.message = r.data.message;
    request.title = r.data.title;
    request.review_token = r.data.review_token;
    const previewTimer = { instance_id: request.account_id, local_time: request.local_time, time_zone: request.time_zone, run_at: r.data.run_at };
    const previewError = h("div", { "aria-live": "polite" });
    const confirm = async () => {
      const result = await api("POST", "/api/timers/" + t.id + "/replace", { ...request, confirmed: true });
      // A confirmed replacement creates a new timer with a new id, so the
      // old timer's page would no longer exist: return to the list.
      if (result.ok) { toast("Schedule replaced."); location.hash = "#/timers"; }
      else previewError.replaceChildren(bad(errMsg(result)));
    };
    const heading = h("h3", { tabindex: "-1" }, "Review the complete replacement");
    // scheduleDetails returns a list that can hold a null and the reply line
    // is conditional; native replaceChildren would render both as text, so
    // the children are spread and filtered first.
    const review = h("div", { class: "stack-lg" },
      card({ title: "Review the replacement",
        body: [
          heading, h("p", {}, "Title: " + request.title),
          ...scheduleDetails(previewTimer, r.data.schedule),
          raw.in_reply_to ? h("p", {}, "Reply to message " + raw.in_reply_to) : null,
          h("p", {}, "Confirming cancels the old schedule and creates this new version."), previewError,
        ].filter(Boolean),
        foot: [h("span", { class: "spacer" }),
          button("Back to editing", () => { page.replaceChildren(back, pageHead("Edit scheduled message", "Changes apply when you confirm the replacement.", null), form); title.focus(); }, "ghost"),
          button("Confirm replacement", confirm, "primary")] }));
    page.replaceChildren(back, pageHead("Review the replacement", "Check every fact before confirming.", null), review);
    heading.focus();
  });
  page.replaceChildren(back,
    pageHead("Edit scheduled message", "Changes apply when you confirm the replacement.", null),
    form);
  setTimeout(() => title.focus(), 0);
  return () => {};
}

// timerDetailPage shows one timer on its own page (#/timers/<id>): a back
// link, the timer's title as the heading, its status and schedule facts, the
// full reminder text (the list cuts it to one line) and, for a scheduled
// send, the whole message with its delivery state. Cancel and Delete sit far
// left in the card foot as ghost danger buttons, each confirmed; Edit or
// reschedule sits right for a send that allows it; a failed action stays as
// an inline notice.
async function timerDetailPage(root, id) {
  const page = h("div", { class: "page" });
  root.replaceChildren(page);
  const back = h("a", { class: "back", href: "#/timers" }, icon("back"), h("span", {}, "All timers"));
  const r = await api("GET", "/api/timers");
  const t = r.ok ? (r.data.timers || []).find((x) => String(x.id) === String(id)) : null;
  if (!t) {
    page.replaceChildren(back, h("p", { class: "notice " + (r.ok ? "warn" : "bad"), role: r.ok ? "status" : "alert" },
      r.ok ? "This timer is not in the list any more. It may have run or been cancelled." : errMsg(r)));
    return () => {};
  }
  const errBox = h("div", { hidden: true });
  // cancel asks first; on success it returns to the list, on failure the
  // notice stays on the page next to the action that failed.
  const cancel = async () => {
    const ok = await confirmDialog("Cancel " + (t.title || "this timer") + "?",
      t.scheduled_send
        ? "The scheduled message is cancelled if it has not started. This cannot be undone."
        : "The timer is cancelled and will not run. This cannot be undone.", "Cancel timer", true);
    if (!ok) return;
    const res = await api("DELETE", "/api/timers/" + t.id);
    if (!res.ok) {
      errBox.replaceChildren(h("p", { class: "notice bad", role: "alert" }, errMsg(res)));
      errBox.hidden = false;
      return;
    }
    toast("Timer cancelled.");
    location.hash = "#/timers";
  };
  const canCancel = t.scheduled_send ? !!t.scheduled_send.can_cancel : (t.status === "pending" || t.status === "review");
  const canEdit = !!(t.scheduled_send && t.scheduled_send.can_edit);
  const canDelete = t.status !== "running";
  // showErr keeps a failed action visible next to the button that caused it.
  const showErr = (msg) => { errBox.replaceChildren(h("p", { class: "notice bad", role: "alert" }, msg)); errBox.hidden = false; };
  // delete hard-deletes the timer with its history; it asks first and, like
  // cancel, returns to the list on success and keeps the notice on failure.
  const remove = async () => {
    const ok = await confirmDialog("Delete " + (t.title || "this timer") + "?",
      "The timer and its history are deleted. This cannot be undone.", "Delete timer", true);
    if (!ok) return;
    const res = await api("POST", "/api/timers/" + t.id + "/delete");
    if (!res.ok) { showErr(errMsg(res)); return; }
    toast("Timer deleted.");
    location.hash = "#/timers";
  };
  const when = t.status === "pending" ? "Next run" : t.status === "cancelled" ? "Was scheduled for" : "Last run";
  const facts = [
    ["Schedule", repeatText(t.every_seconds)],
    [when, whenText(t.run_at)],
    ...(t.detail ? [["Note", detailText[t.detail] || "Check the timer outcome before taking further action."]] : []),
  ];
  const state = timerStateOf(t);
  const head = pageHead(t.title || "Timer",
    t.status === "pending" ? "Scheduled to run " + whenText(t.run_at) + "." : state[0] + ".", null);
  const send = t.scheduled_send;
  page.replaceChildren(back, head, card({
    title: send ? "Scheduled message" : t.reminder ? "Reminder" : "Timer",
    status: pill(state[0], state[1]),
    body: [
      errBox,
      settingsFacts(facts),
      send ? [
        scheduleDetails(t, send),
        send.reason ? h("p", { class: "notice " + (send.state === "failed" ? "bad" : "warn") }, send.reason) : null,
        send.state === "held" ? h("p", {}, h("a", { href: "#/review" }, "Review held message"), " or ", h("a", { href: "#/contacts" }, "manage contacts")) : null,
        send.state === "failed" && (t.detail === "account" || t.detail === "approval") ? h("p", {}, h("a", { href: "#/settings/channels" }, "Review channel settings")) : null,
        send.state === "failed" && t.detail === "recipient" ? h("p", {}, h("a", { href: "#/contacts" }, "Review contacts")) : null,
        send.latest ? h("p", {}, "Previous occurrence: " + whenText(send.latest.run_at) + " — " + (sendLabel[send.latest.status] || "Outcome unknown") + ".") : null,
      ] : null,
      t.reminder ? h("pre", { class: "msg-text" }, t.reminder) : null,
    ],
    foot: (canCancel || canEdit || canDelete) ? [
      canCancel ? button("Cancel timer", cancel, "ghost danger") : null,
      canDelete ? button("Delete timer", remove, "ghost danger") : null,
      h("span", { class: "spacer" }),
      canEdit ? button("Edit or reschedule", () => { location.hash = "#/timers/" + t.id + "/edit"; }, "primary") : null,
    ].filter(Boolean) : null,
  }));
  return () => {};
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
