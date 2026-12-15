// Falco web UI: pure helpers for the chat screen: explaining a failed reply,
// pairing tool calls with results and shortening long text.
"use strict";

// explain turns a server error into a title, plain advice and whether the
// problem is a limit (where "Continue" makes sense).
function explain(text) {
  const t = (text || "").toLowerCase();
  if (t.includes("limit")) {
    return { title: "This reply hit a safety limit", limit: true,
      body: "It stopped before it finished, but your chat is safe. Choose Continue to let it carry on, or raise the limits under Settings, Advanced." };
  }
  if (t.includes("timeout") || t.includes("deadline")) {
    return { title: "The model took too long to answer", body: "Nothing was lost. Try again, or pick a faster model under Settings, Models." };
  }
  return { title: "This reply failed", body: "Try again. If it keeps happening, check your model and tools under Settings." };
}

const OUTCOME_NOTES = {
  stopped: "You stopped this reply.",
  interrupted: "This reply was interrupted, for example by a restart. You can retry it.",
};

// pairSteps matches each tool result to the earliest call still waiting for
// one. Tools run one at a time, so results arrive in the order of the calls.
function pairSteps(msgs) {
  const steps = [], waiting = [];
  for (const m of msgs) {
    if (m.kind === "call") { const s = { call: m, result: null }; steps.push(s); waiting.push(s); }
    else if (waiting.length) waiting.shift().result = m;
    else steps.push({ call: null, result: m });
  }
  return steps;
}

// shorten cuts very long text for display; the full result stays stored.
const shorten = (s, n) => (s.length > n ? s.slice(0, n) + "\n… (" + (s.length - n).toLocaleString() + " more characters not shown)" : s);
