// Falco web UI: the Usage tab of the settings screen. It shows model calls,
// tokens, estimated cost and tool calls for the agent and for each worker.
// Costs are estimates from public prices matched by model name.
"use strict";

// usageCost writes a cost cell: an amount, or a dash when no price is known.
function usageCost(x) { return x == null ? "–" : fmtMoney(x); }

// usageTable lists one row per actor with the same columns for all of them.
function usageTable(caption, rows) {
  return dataTable([
    { label: caption.first, cls: "main", cell: (r) => r.name },
    { label: "Calls", cls: "num", cell: (r) => String(r.calls) },
    { label: "In", cls: "num", cell: (r) => fmtTokens(r.input_tokens) },
    { label: "Out", cls: "num", cell: (r) => fmtTokens(r.output_tokens) },
    { label: "Tool calls", cls: "num", cell: (r) => String(r.tool_calls) },
    { label: "Est. cost", cls: "num", cell: (r) => usageCost(r.cost_usd) },
  ], rows, { caption: caption.text, pageSize: SETTINGS_PAGE });
}

// usageTab loads /api/usage and shows the totals, the agent's models and the workers.
async function usageTab(box) {
  const d = await loadOr(box, "/api/usage");
  if (!d) return;
  const total = h("p", {}, "Estimated total: ", h("strong", {}, usageCost(d.total_cost_usd)),
    d.total_cost_usd == null ? " (no model price is known yet)" : "");
  const cards = [card({ title: "Overview", hint: "What the agent and its workers have used since this was first recorded. Costs are estimates and cover models with a known price only.", body: [total] })];
  const agentRows = d.agent.models.map((m) => ({
    name: m.model, calls: m.calls, input_tokens: m.input_tokens, output_tokens: m.output_tokens, tool_calls: "–", cost_usd: m.cost_usd,
  }));
  const agentBody = d.agent.models.length
    ? [usageTable({ first: "Model", text: "Agent usage by model" }, agentRows),
      h("p", { class: "hint" }, "Agent tool calls: " + d.agent.tool_calls + ".")]
    : [h("p", { class: "hint" }, "The agent has not used a model yet.")];
  cards.push(card({ title: "Agent", hint: "The chat agent's own model calls, by model.", body: agentBody }));
  const workerRows = d.workers.map((w) => ({
    name: w.goal || w.id, calls: w.calls, input_tokens: w.input_tokens, output_tokens: w.output_tokens,
    tool_calls: w.tool_calls, cost_usd: w.cost_usd,
  }));
  const more = d.workers_total > d.workers.length ? [h("p", { class: "hint" }, "Showing the newest " + d.workers.length + " of " + d.workers_total + " workers. The total above covers only the ones shown.")] : [];
  cards.push(card({ title: "Workers", hint: "Each background worker, newest first.",
    body: d.workers.length ? [usageTable({ first: "Worker", text: "Worker usage" }, workerRows), ...more] : [h("p", { class: "hint" }, "No worker has used a model yet.")] }));
  box.replaceChildren(h("div", { class: "stack" }, ...cards));
}
