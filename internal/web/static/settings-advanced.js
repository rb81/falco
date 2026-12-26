// Falco web UI: the Advanced tab of the settings screen: safety limits and
// long-chat handling, the card templates the assistant saved, and the clean-up
// of data that deleted chats left behind.
"use strict";

const LIMIT_GROUPS = [
  { title: "Background workers", desc: "Background tasks are long jobs the agent runs on its own.", items: [
    ["max_concurrent_workers", "Tasks at the same time", "How many background tasks may run together."],
    ["default_worker_tool_calls", "Tool calls per task (default)", "Used when the agent does not choose a limit."],
    ["max_worker_tool_calls", "Tool calls per task (maximum)", "The most a single task may use."],
    ["default_worker_seconds", "Seconds per task (default)", "Used when the agent does not choose a limit."],
    ["max_worker_seconds", "Seconds per task (maximum)", "The longest a single task may run."]] },
  { title: "Conversation", desc: "How much the agent may do to answer one message.", items: [
    ["max_orchestrator_tool_calls", "Tool calls per reply", "The most tools the agent may use for one message. Reaching it stops the reply; you can then choose Continue."],
    ["max_model_retries", "Retries when a model fails", "Automatic tries before giving up."],
    ["loop_threshold", "Repeat detection", "Stops the agent if it repeats the same step this many times in a row."]] },
  { title: "Long chats", desc: "Models can only read so much at once. When a chat gets long, old tool output is shortened and old messages are summarised so the chat can go on.", items: [
    ["chunk_tokens", "Size of stored result pieces", "Large tool results are stored in pieces of about this many tokens and read piece by piece."],
    ["prune_trigger_percent", "Start shortening at (%)", "Begin shortening once the chat fills this share of the model's memory."],
    ["prune_target_percent", "Shorten down to (%)", "How full the chat should be afterwards. Must be lower than the start value."]] },
];

// advancedTab edits the numeric runtime limits, grouped by purpose inside one
// card whose foot holds the single save, lists the saved card templates,
// offers the clean-up of data from deleted chats, and shows the running
// binary's version next to the restart action. The limits share one form
// (the server saves all limits in one transaction and accepts no partial
// update). Each section loads on its own, so one failed request never blanks
// the others.
async function advancedTab(box) {
  const [limits, templates, version] = await Promise.all([api("GET", "/api/settings/runtime"), api("GET", "/api/card-templates"), api("GET", "/api/version")]);
  // Each failed load reports into the page's single error slot; the sections
  // that loaded still render (docs/design-language.md, "Load failures").
  const parts = [];
  if (limits.ok) parts.push(limitsForm(limits.data));
  else settingsLoadError("the safety limits", errMsg(limits));
  parts.push(cardTemplatesSection(templates));
  parts.push(await leftoverCard());
  parts.push(restartCard(version));
  fill(box, h("div", { class: "stack-lg" }, parts));
}

// limitsForm builds the one form that saves every runtime limit. The card
// holds one bordered group per purpose (the .group pattern) and the single
// Save changes sits in the card's own foot, so it is clear that one save keeps
// every limit in step (the server saves all limits in one transaction and
// accepts no partial update). Each limit's explanation sits in a help tooltip
// beside its label, so the groups stay scannable grids.
function limitsForm(d) {
  const inputs = {};
  const out = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const form = h("form", {}, card({ title: "Safety limits",
    hint: "These limits protect against runaway cost and time. Raise one only when you keep hitting it.",
    body: [out, ...LIMIT_GROUPS.map((g) => h("fieldset", { class: "group" }, h("legend", {}, g.title),
      h("p", { class: "hint" }, g.desc),
      h("div", { class: "form-grid" }, g.items.map(([key, label, help]) => {
        inputs[key] = input("number", d[key], { min: "0", step: "1", inputmode: "numeric" });
        return field(label, inputs[key], { help });
      }))))],
    foot: [save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const body = {};
    for (const k of Object.keys(inputs)) {
      const v = Number(inputs[k].value);
      if (!Number.isInteger(v) || v < 0) { failIn(out, "Every limit must be a whole number of zero or more. Check the highlighted fields."); inputs[k].focus(); return; }
      body[k] = v;
    }
    if (body.prune_target_percent >= body.prune_trigger_percent) {
      failIn(out, "“Shorten down to” must be lower than “Start shortening at”.");
      inputs.prune_target_percent.focus();
      return;
    }
    const r = await busy(save, "Saving…", () => api("PUT", "/api/settings/runtime", body));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    toast("Saved and applied.");
  });
  return form;
}

// cardTemplatesSection lists the card templates the assistant saved as one
// collection table: name (with its description under it), when it was last
// updated, the data fields it reads and a menu whose only action is Delete,
// last and confirmed. The list reply carries only the name, description,
// height, the data fields the template reads and its updated date — no created
// date, no usage count and no template HTML — so the table shows exactly
// those, and nothing it cannot know. A failed fetch reports into the page's
// single error slot and leaves the other sections alone.
function cardTemplatesSection(reply) {
  const out = slotEl();
  const list = h("div", {});
  const head = sectionHead("Card templates", "Layouts the assistant saved for showing data as cards. Deleting one does not change cards already shown.");
  const count = h("span", { class: "count" });
  head.querySelector("h2").append(count);
  let templates = reply.ok ? ((reply.data && reply.data.templates) || []) : [];

  // draw fills the section with the table or the empty state. When the fetch
  // failed it fills nothing: the page's error slot explains the failure.
  const draw = () => {
    count.hidden = templates.length === 0;
    fill(count, String(templates.length), h("span", { class: "sr-only" }, templates.length === 1 ? " template" : " templates"));
    if (!reply.ok) { settingsLoadError("the card templates", errMsg(reply)); return; }
    fill(list, templates.length ? dataTable([
      { label: "Name", cls: "main", cell: (t) => [t.name, t.description ? h("span", { class: "sub" }, t.description) : null] },
      { label: "Updated", cell: (t) => (t.updated_at ? relTime(t.updated_at) : "–") },
      { label: "Data fields", cell: (t) => (t.fields && t.fields.length ? t.fields.join(", ") : "None listed") },
      { label: "Actions", cls: "actions", cell: (t) => menuButton("more", "Actions for " + t.name, [{ label: "Delete template", icon: "trash", danger: true, onclick: () => remove(t) }]) },
    ], templates, { caption: "Card templates", pageSize: SETTINGS_PAGE }) : emptyIn("layers", "No card templates", "Templates the assistant saves for showing data as cards will appear here."));
  };

  // remove deletes one template after a confirmation and redraws the list.
  async function remove(t) {
    if (!await confirmDialog("Delete card template", "Delete the template \"" + t.name + "\"? Cards already shown keep their copy.", "Delete", true)) return;
    const r = await api("DELETE", "/api/card-templates/" + encodeURIComponent(t.name));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    templates = templates.filter((x) => x.name !== t.name);
    setSlot(out); // the next successful delete clears the earlier error
    toast("Template deleted.");
    draw();
  }

  draw();
  return h("section", { class: "section" }, head, out, list);
}

// leftoverCard offers to remove data that chats deleted by older versions left
// behind (their workers, summaries, thoughts, markers, local reminders and
// links from plugin records). It shows how many leftover items remain, starts
// the clean-up job and follows its progress. A failed count shows the error
// and keeps the button disarmed. A failed status check keeps the job and
// offers Retry, which resumes following it, and never reports success.
async function leftoverCard() {
  const out = slotEl();
  const btn = h("button", { type: "button", class: "btn ghost danger" }, "Remove data from deleted chats");
  const show = (n) => {
    btn.disabled = n === 0;
    setSlot(out, h("p", { class: "hint" }, n === 0 ? "No data is left over from deleted chats."
      : n + (n === 1 ? " leftover item" : " leftover items") + " found: finished background tasks that belong to no chat, and data of chats that no longer exist. Plugin records stay, unlinked from the deleted chat."));
  };
  // count fetches how many leftover items remain. A failed count shows the
  // error and disarms the button, so an unknown count never leaves an armed
  // button next to it.
  const count = async () => {
    const r = await api("GET", "/api/deletions/leftover");
    if (r.ok) show(r.data.chats);
    else { btn.disabled = true; settingsLoadError("the leftover data count", errMsg(r)); }
  };

  const pollFailed = (job, message) => {
    btn.disabled = true;
    const retry = button("Retry", () => { retry.disabled = true; follow(job, true); }, "small", { "aria-label": "Retry checking clean-up progress" });
    const dismiss = button("Dismiss", () => { btn.disabled = false; count(); }, "small ghost");
    setSlot(out, h("div", { class: "notice bad", role: "alert" },
      h("div", {}, h("strong", {}, "Could not check the clean-up progress"),
        h("p", {}, message + " The clean-up is still running on the server.")),
      h("div", { class: "row" }, retry, dismiss)));
  };

  // follow watches one clean-up job. immediate skips the first delay when Retry resumes it.
  const follow = async (start, immediate) => {
    let job = start;
    btn.disabled = true;
    let wait = !immediate;
    while (job && job.pending > 0) {
      setSlot(out, h("div", { class: "status-line" }, statusLight("busy", "Removing leftover data… " + job.pending + " left")));
      if (wait) await new Promise((ok) => setTimeout(ok, 700));
      wait = true;
      const s = await api("GET", "/api/deletions/" + job.id);
      if (!s.ok) { pollFailed(job, errMsg(s)); return; }
      job = s.data;
    }
    btn.disabled = false;
    await count();
    if (job && job.failed) {
      setSlot(out, errorNote(job.failed + (job.failed === 1 ? " item could not be removed." : " items could not be removed.")));
      toast(job.failed + " could not be removed.", "bad");
    } else {
      toast("Removed.");
    }
  };

  btn.addEventListener("click", async () => {
    if (!await confirmDialog("Remove data from deleted chats?", "This removes it for good. It cannot be undone.", "Remove", true)) return;
    const r = await busy(btn, "Removing…", () => api("POST", "/api/deletions/leftover"));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    await follow(r.data, false);
  });
  await count();
  return card({ title: "Data from deleted chats",
    help: "Older versions kept a chat's background tasks, summaries, thoughts and markers when the chat was deleted. This clean-up removes what is left; plugin records stay, unlinked.",
    body: out, foot: [btn, h("span", { class: "spacer" })] });
}

// restartCard builds the card that restarts Falco from the UI — the same flow
// the staged-restore notice uses — for owners who want a fresh start (for
// example after replacing the binary) without a terminal. It also shows the
// running binary's version, stamped at build time and reported by
// GET /api/version; a failed fetch reports into the page's single error slot
// and leaves the fact out, like the other sections.
function restartCard(v) {
  const facts = [];
  if (v.ok && v.data && v.data.version) facts.push(settingsFacts([["Version", v.data.version]]));
  else if (!v.ok) settingsLoadError("the version", errMsg(v));
  return card({ title: "Restart Falco",
    help: "Restarts the Falco process from here. Running work gets a short grace period; a staged restore, if one waits, is applied during startup, and this page reloads when Falco is back.",
    body: [...facts, h("p", { class: "hint" }, "If the process cannot restart itself, the page says how to start it again.")],
    foot: [button("Restart Falco", () => restartFalco("Falco stops and starts itself again; a staged restore, if one waits, is applied at startup."), "ghost")] });
}
