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
// share one form; each card's Save button saves all of it.
async function advancedTab(box) {
  const d = await loadOr(box, "/api/settings/runtime");
  if (!d) return;
  const inputs = {};
  const saves = [];
  const saveBtn = () => { const b = h("button", { type: "submit", class: "btn primary" }, "Save changes"); saves.push(b); return b; };
  const out = slotEl();
  const groups = LIMIT_GROUPS.map((g) => card({ title: g.title, hint: g.desc,
    body: h("div", { class: "form-grid" }, g.items.map(([key, label, hint]) => {
      inputs[key] = input("number", d[key], { min: "0", step: "1", inputmode: "numeric" });
      return field(label, inputs[key], hint);
    })), foot: saveBtn() }));
  const form = h("form", { class: "stack" }, h("p", { class: "notice info" }, "These limits protect you from runaway cost and time. Raise one only if you keep hitting it."), out, ...groups);
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const body = {};
    for (const k of Object.keys(inputs)) body[k] = parseInt(inputs[k].value, 10);
    const r = await busy(e.submitter || saves[0], "Saving…", () => api("PUT", "/api/settings/runtime", body));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    toast("Saved and applied.");
  });
  box.replaceChildren(form, await leftoverCard());
}

// leftoverCard offers to remove data that chats deleted by older versions left
// behind (their workers, summaries and markers). It shows how many deleted
// chats still have data, starts the clean-up job and follows its progress.
async function leftoverCard() {
  const out = slotEl();
  const btn = h("button", { type: "button", class: "btn" }, "Remove data from deleted chats");
  const show = (n) => {
    btn.disabled = n === 0;
    setSlot(out, h("p", { class: "hint" }, n === 0 ? "No data is left over from deleted chats."
      : n + (n === 1 ? " leftover item" : " leftover items") + " found: finished background tasks that belong to no chat, and data of chats that no longer exist. Records kept by plugins, such as sent mail, are not touched."));
  };
  const count = async () => { const r = await api("GET", "/api/deletions/leftover"); if (r.ok) show(r.data.chats); };
  btn.addEventListener("click", async () => {
    if (!await confirmDialog("Remove data from deleted chats?", "This removes it for good. It cannot be undone.", "Remove", true)) return;
    const r = await busy(btn, "Removing…", () => api("POST", "/api/deletions/leftover"));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    let job = r.data;
    while (job.pending > 0) {
      await new Promise((ok) => setTimeout(ok, 700));
      const s = await api("GET", "/api/deletions/" + job.id);
      if (!s.ok) break;
      job = s.data;
    }
    toast(job.failed ? job.failed + " could not be removed." : "Removed.", job.failed ? "bad" : undefined);
    await count();
  });
  await count();
  return card({ title: "Data from deleted chats", hint: "Older versions kept a chat's background tasks and summaries when the chat was deleted.", body: out, foot: btn });
}
