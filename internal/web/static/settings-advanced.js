// Falco web UI: the Advanced tab of the settings screen (safety limits and
// long-chat handling).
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

// advancedTab edits the numeric runtime limits, grouped by purpose. The cards
// share one form with one save bar at the bottom, so it is clear that "Save
// changes" saves every card (the server saves all limits in one transaction
// and accepts no partial update).
async function advancedTab(box) {
  const d = await loadOr(box, "/api/settings/runtime");
  if (!d) return;
  const inputs = {};
  const out = slotEl();
  const groups = LIMIT_GROUPS.map((g) => card({ title: g.title, hint: g.desc,
    body: h("div", { class: "form-grid" }, g.items.map(([key, label, hint]) => {
      inputs[key] = input("number", d[key], { min: "0", step: "1", inputmode: "numeric" });
      return field(label, inputs[key], hint);
    })) }));
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const form = h("form", { class: "stack-lg" }, h("p", { class: "notice info" }, "These limits protect you from runaway cost and time. Raise one only if you keep hitting it."), out, ...groups,
    h("div", { class: "row end" }, save));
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
  box.replaceChildren(form, await leftoverCard());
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
    else { btn.disabled = true; setSlot(out, errorNote("Could not check for leftover data. " + errMsg(r))); }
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
  return card({ title: "Data from deleted chats", hint: "Older versions kept a chat's background tasks, summaries, thoughts and markers when the chat was deleted.",
    body: out, foot: [btn, h("span", { class: "spacer" })] });
}
