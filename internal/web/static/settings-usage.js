// Falco web UI: the Usage tab of the settings screen. It shows model calls,
// tokens, estimated cost and tool calls for the agent and for each worker.
// Costs are estimates from public prices matched by model name.
"use strict";

// usageCost writes a cost cell: an amount, or a dash when no price is known.
function usageCost(x) { return x == null ? "–" : fmtMoney(x); }

// usageTable lists one row per actor. withTools adds the Tool calls column
// (the agent's tool calls are not broken down by model, so its table omits it).
function usageTable(caption, rows, withTools) {
  const cols = [
    { label: caption.first, cls: "main", cell: (r) => [r.name, r.sub ? h("span", { class: "sub" }, r.sub) : null] },
    { label: "Calls", cls: "num", cell: (r) => String(r.calls) },
    { label: "Tokens in", cls: "num", cell: (r) => fmtTokens(r.input_tokens) },
    { label: "Tokens out", cls: "num", cell: (r) => fmtTokens(r.output_tokens) },
  ];
  if (withTools) cols.push({ label: "Tool calls", cls: "num", cell: (r) => String(r.tool_calls) });
  cols.push({ label: "Est. cost", cls: "num", cell: (r) => usageCost(r.cost_usd) });
  return dataTable(cols, rows, { caption: caption.text, pageSize: SETTINGS_PAGE });
}

// usageTab loads /api/usage and shows the totals, the agent's models and the workers.
async function usageTab(box) {
  const d = await loadOr(box, "/api/usage");
  if (!d) return;
  const cards = [card({ title: "Overview", hint: "What the agent and the workers listed below have used since this was first recorded. Costs are estimates and cover models with a known price only.",
    body: [settingsFacts([["Estimated total", d.total_cost_usd == null ? "No model price is known yet" : usageCost(d.total_cost_usd)],
      ["Agent tool calls", String(d.agent.tool_calls)]])] })];
  const agentRows = d.agent.models.map((m) => ({
    name: m.model, calls: m.calls, input_tokens: m.input_tokens, output_tokens: m.output_tokens, cost_usd: m.cost_usd,
  }));
  const agentBody = d.agent.models.length
    ? [usageTable({ first: "Model", text: "Agent usage by model" }, agentRows, false)]
    : [emptyState("chart", "No model calls yet", "The agent's model calls will appear here once it has answered a message.")];
  cards.push(card({ title: "Agent", hint: "The chat agent's own model calls, by model.", body: agentBody }));
  const workerRows = d.workers.map((w) => ({
    name: w.goal || "Unnamed worker", sub: w.goal ? w.id : null,
    calls: w.calls, input_tokens: w.input_tokens, output_tokens: w.output_tokens,
    tool_calls: w.tool_calls, cost_usd: w.cost_usd,
  }));
  const more = d.workers_total > d.workers.length ? [h("p", { class: "hint" }, "Showing the newest " + d.workers.length + " of " + d.workers_total + " workers.")] : [];
  cards.push(card({ title: "Workers", hint: "Each background worker, newest first.",
    body: d.workers.length ? [usageTable({ first: "Worker", text: "Worker usage" }, workerRows, true), ...more]
      : [emptyState("chart", "No worker calls yet", "Background workers' model calls will appear here once a task has run.")] }));
  box.replaceChildren(h("div", { class: "stack-lg" }, ...cards));
}
