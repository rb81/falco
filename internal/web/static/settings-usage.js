// Falco web UI: the Usage tab of the settings screen. It shows model calls,
// tokens, estimated cost and tool calls for the agent and for each worker.
// Costs are estimates from public prices matched by model name. A worker row
// opens that worker's task page.
"use strict";

// usageCost writes a cost cell: an amount, or a dash when no price is known.
function usageCost(x) { return x == null ? "–" : fmtMoney(x); }

// usageTable lists one row per actor. withTools adds the Tool calls column
// (the agent's tool calls are not broken down by model, so its table omits it).
// onOpen, when given, makes every row open its record (a worker's task page).
function usageTable(caption, rows, withTools, onOpen) {
  const cols = [
    { label: caption.first, cls: "main", cell: (r) => r.name },
    { label: "Calls", cls: "num", cell: (r) => String(r.calls) },
    { label: "Tokens in", cls: "num", cell: (r) => fmtTokens(r.input_tokens) },
    { label: "Tokens out", cls: "num", cell: (r) => fmtTokens(r.output_tokens) },
  ];
  if (withTools) cols.push({ label: "Tool calls", cls: "num", cell: (r) => String(r.tool_calls) });
  cols.push({ label: "Est. cost", cls: "num", cell: (r) => usageCost(r.cost_usd) });
  return dataTable(cols, rows, { caption: caption.text, pageSize: SETTINGS_PAGE, onOpen });
}

// usageTab loads /api/usage and shows the totals, the agent's models and the workers.
async function usageTab(box) {
  const d = await loadOr(box, "/api/usage");
  if (!d) return;
  const workers = d.workers || [];
  // sum totals one counter across the agent and every listed worker.
  const sum = (k) => (d.agent[k] || 0) + workers.reduce((n, w) => n + (w[k] || 0), 0);
  const cards = [card({ title: "Overview",
    help: "Every model call since this was first recorded. Costs are estimates from public prices matched by model name; a model with no known price is not counted in the cost.",
    body: [settingsFacts([
      ["Total calls", String(sum("calls"))],
      ["Tokens", fmtTokens(sum("input_tokens")) + " in / " + fmtTokens(sum("output_tokens")) + " out"],
      ["Agent tool calls", String(d.agent.tool_calls || 0)],
      ["Estimated total", d.total_cost_usd == null ? "No model price is known yet" : usageCost(d.total_cost_usd)]])] })];
  const agentRows = (d.agent.models || []).map((m) => ({
    name: m.model, calls: m.calls, input_tokens: m.input_tokens, output_tokens: m.output_tokens, cost_usd: m.cost_usd,
  }));
  // A flushed card lets its table run edge to edge under the card head; an
  // empty state keeps the padded body.
  cards.push(card({ title: "Agent", hint: "The chat agent's own model calls, by model.", flush: agentRows.length > 0,
    body: agentRows.length
      ? [usageTable({ first: "Model", text: "Agent usage by model" }, agentRows, false)]
      : [emptyState("chart", "No model calls yet", "The agent's model calls will appear here once it has answered a message.")] }));
  // A worker is named by its goal; the raw worker id stays out of the table
  // but opens the worker's task page.
  const workerRows = workers.map((w) => ({
    id: w.id, name: w.goal || "Unnamed worker",
    calls: w.calls, input_tokens: w.input_tokens, output_tokens: w.output_tokens,
    tool_calls: w.tool_calls, cost_usd: w.cost_usd,
  }));
  const openWorker = (w) => { location.hash = "#/tasks/" + encodeURIComponent(w.id); };
  const more = d.workers_total > workers.length ? [h("p", { class: "hint" }, "Showing the newest " + workers.length + " of " + d.workers_total + " workers.")] : [];
  cards.push(card({ title: "Workers", hint: "Each background worker, newest first. Open a row for the worker's task.", flush: workers.length > 0,
    body: workers.length ? [usageTable({ first: "Worker", text: "Worker usage" }, workerRows, true, openWorker)]
      : [emptyState("chart", "No worker calls yet", "Background workers' model calls will appear here once a task has run.")],
    // The hint sits in the foot: a flushed body has no side padding.
    foot: more }));
  box.replaceChildren(h("div", { class: "stack-lg" }, ...cards));
}
