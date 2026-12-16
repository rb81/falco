// Falco web UI: the settings screen. Settings are grouped into vertical tabs:
// Agent, Models, Workers, Tools, Calendars, Channels, Plugins, Voice, Skills, Usage and Advanced. Everyday choices live in the first
// tabs; limits that rarely need changing are kept in Advanced. Pages that hold
// technical data (Models, Tools, Skills) have a second "Technical" tab with the
// raw JSON, so the first tab stays simple. Every group of settings is a card
// and follows docs/design-language.md: spacing comes from the containers,
// buttons live in the card foot (right, primary last, Remove far left), on/off
// settings are setting rows, and lists of simple records are tables. Each tab
// is built in its own settings-*.js file, loaded before this one because
// SETTINGS_TABS refers to the builders when it is created.

"use strict";

const SETTINGS_TABS = [
  { id: "agent", label: "Agent", icon: "bot", lede: "Who your agent is and how it behaves in every chat.", build: agentTab },
  { id: "models", label: "Models", icon: "chip", lede: "Models are the AI engines behind your agent. Connect a provider, then choose which model chats with you and which one does background work.", build: modelsTab, raw: "/api/models" },
  { id: "workers", label: "Workers", icon: "sliders", lede: "Workers do background tasks for the agent. The agent picks one by name when it hands over a task, so add a preset for each kind of job, such as a fast one for lookups and a careful one for hard problems.", build: workersTab, raw: "/api/models" },
  { id: "tools", label: "Tools", icon: "tool", lede: "Tools let the agent act: search the web, read files or call other services. They come from tool servers (MCP). The agent can only use a tool you have allowed.", build: toolsTab, raw: "/api/mcp" },
  { id: "calendars", label: "Calendars", icon: "calendar", lede: "Connect a calendar account so the agent can look up your schedule. You choose per account whether it may only read, also add and change events, or also delete them.", build: calendarsTab, raw: "/api/calendars" },
  { id: "channels", label: "Channels", icon: "mail", lede: "Connect the accounts the agent uses to send and receive messages. Each service has its own section. Some services need two accounts, one to send and one to receive.", build: channelsTab, raw: "/api/channels" },
  { id: "plugins", label: "Plugins", icon: "plug", lede: "Plugins add support for providers and services. Install one when you need it, or add a third-party plugin from a zip file after reviewing it. Removing a plugin deletes its accounts, secrets and skill from Falco. Required plugins cannot be removed.", build: pluginsTab, raw: "/api/plugins" },
  { id: "voice", label: "Voice", icon: "wave", lede: "Talk to your agent and hear it answer. Speech recognition and voices are small models that run on this device after a one-time download. Your audio never leaves your browser.", build: voiceTab, raw: "/api/voice" },
  { id: "skills", label: "Skills", icon: "book", lede: "Skills are ready-made instructions for common jobs. You can read each one and add your own preferences.", build: skillsTab, raw: "/api/skills" },
  { id: "usage", label: "Usage", icon: "chart", lede: "What your agent and its workers have used: model calls, tokens, estimated cost and tool calls.", build: usageTab, raw: "/api/usage" },
  { id: "advanced", label: "Advanced", icon: "gear", lede: "Safety limits and long-chat handling. The defaults suit most people.", build: advancedTab },
];

// settingsView builds the tabbed settings screen into root. tabId picks the open tab.
async function settingsView(root, tabId) {
  const tab = SETTINGS_TABS.find((t) => t.id === tabId) || SETTINGS_TABS[0];
  const list = h("div", { class: "tabs", role: "tablist", "aria-orientation": "vertical", "aria-label": "Settings sections" });
  const panel = h("div", { class: "tabpanel panel", role: "tabpanel", id: "tabpanel", "aria-labelledby": "tab-" + tab.id, tabindex: "-1" });
  const buttons = SETTINGS_TABS.map((t) => h("a", {
    role: "tab", id: "tab-" + t.id, class: "tab" + (t === tab ? " current" : ""), href: "#/settings/" + t.id,
    "aria-selected": String(t === tab), "aria-controls": "tabpanel", tabindex: t === tab ? "0" : "-1",
  }, icon(t.icon), h("span", { class: "tab-text" }, h("span", { class: "tab-name" }, t.label))));
  list.append(...buttons);
  // Arrow keys move between tabs, as in the ARIA tabs pattern.
  list.addEventListener("keydown", (e) => {
    const keys = { ArrowDown: 1, ArrowUp: -1, ArrowRight: 1, ArrowLeft: -1 };
    const i = buttons.indexOf(document.activeElement);
    if (i < 0) return;
    let n = -1;
    if (keys[e.key]) n = (i + keys[e.key] + buttons.length) % buttons.length;
    else if (e.key === "Home") n = 0;
    else if (e.key === "End") n = buttons.length - 1;
    if (n < 0) return;
    e.preventDefault();
    buttons[n].focus();
  });
  root.replaceChildren(h("div", { class: "settings" }, h("div", { class: "settings-body" }, list, panel)));
  const body = h("div", { class: "panel-body" }, h("p", { class: "loading" }, "Loading…"));
  panel.append(pageHead(tab.label, tab.lede),
    h("p", { class: "applied" }, statusLight("ok", "Changes take effect straight away. You do not need to restart Falco.")), body);
  const updates = h("div", { class: "update-slot" });
  panel.insertBefore(updates, body);
  updatesNotice(updates);
  let cleanup = null;
  try {
    if (!tab.raw) cleanup = await tab.build(body);
    else {
      // Pages with technical data get a second tab for it, so the first stays simple.
      body.replaceChildren(subTabs([
        { id: "main", label: tab.label, build: async (b) => { cleanup = await tab.build(b); } },
        { id: "technical", label: "Technical", build: (b) => rawDataTab(b, tab) },
      ], tab.label + " sections"));
    }
  } catch (e) { body.replaceChildren(errorNote("Could not load this page. " + (e && e.message || ""))); }
  return () => { if (typeof cleanup === "function") cleanup(); };
}
