// Falco web UI: plain-language formatting of model size, token counts and cost.
"use strict";

// fmtTokens writes a token count compactly: 950, 12.4k, 1.05M.
function fmtTokens(n) {
  if (n >= 1e6) return (n / 1e6).toFixed(n >= 1e7 ? 0 : 2).replace(/\.?0+$/, "") + "M";
  if (n >= 1e3) return (n / 1e3).toFixed(n >= 1e4 ? 0 : 1).replace(/\.0$/, "") + "k";
  return String(Math.round(n));
}

// fmtMoney writes an approximate dollar amount with enough digits to be useful
// for very small sums.
function fmtMoney(x) {
  if (x === 0) return "$0";
  if (x < 0.01) return "<$0.01";
  return "$" + (x < 1 ? x.toFixed(3) : x.toFixed(2));
}

// fmtBytes writes a byte count in plain words: 500 bytes, 12 KB, 1.5 MB, 3 GB.
// One decimal is kept only when it adds information (1.5 MB, not 100.0 MB).
function fmtBytes(n) {
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1).replace(/\.0$/, "") + " GB";
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1).replace(/\.0$/, "") + " MB";
  if (n >= 1 << 10) return Math.round(n / (1 << 10)) + " KB";
  return n + " bytes";
}

// usageSummary turns the /usage reply into what the top bar shows: the short
// label, how full the context is (null if the size is unknown) and a level
// (ok, warn or bad) used for colour and a text cue.
function usageSummary(u) {
  if (!u || !u.models || !u.models.length) return null;
  const limit = u.context_limit || 0, used = u.context_used || 0;
  const pct = limit ? Math.min(100, Math.round(used / limit * 100)) : null;
  const parts = [];
  if (pct !== null) parts.push(pct + "% of context");
  else parts.push(fmtTokens(used) + " tokens in context");
  if (u.total_cost_usd !== null && u.total_cost_usd !== undefined) parts.push("about " + fmtMoney(u.total_cost_usd));
  return { label: parts.join(" · "), pct, level: pct === null ? "ok" : pct >= 90 ? "bad" : pct >= 70 ? "warn" : "ok" };
}

// modelFacts describes a model's size and price in one plain sentence from a
// /model-info reply, saying so when nothing matched.
function modelFacts(i) {
  if (i && i.unavailable) return "Could not load the model list just now, so size and price are unknown";
  if (!i || !i.matched) return "No size or price found for this model";
  const bits = [];
  if (i.context_length) bits.push(fmtTokens(i.context_length) + " token context");
  if (i.input_per_million || i.output_per_million) bits.push("$" + (i.input_per_million || 0).toFixed(2) + " in / $" + (i.output_per_million || 0).toFixed(2) + " out per million tokens");
  else bits.push("price not listed or free");
  if (i.features) {
    const f = i.features;
    bits.push(f.tools ? "can use tools" : "no tool support listed");
    if (f.tools && f.structured_output) bits.push("structured answers");
  }
  return bits.join(" · ") + (i.exact ? "" : " (closest match: " + i.matched_id + ")");
}
