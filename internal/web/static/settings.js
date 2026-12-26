// Falco web UI: the settings screen. Settings are grouped into vertical tabs in
// three groups, drawn in a full-screen two-pane workspace: a navigation rail
// with a back link on the left and the content stage on the right (the chat
// sidebar hides while Settings is open; see docs/design-language.md). "Agent"
// holds the core choices (agent, models, workers, skills). "Connections" holds
// one tab for each adapter that has an installed plugin; the server lists them
// in GET /api/adapters and the browser draws each by its layout, so removing
// the last plugin of a kind removes its tab (the rules are in
// docs/adapters.md). "System" holds plugins, usage and advanced limits. Pages
// that hold technical data offer a quiet Technical toggle in the page head
// with the raw JSON. Every group of settings is a card and follows
// docs/design-language.md. Each tab is built in its own settings-*.js file,
// loaded before this one because the layout table refers to the builders when
// it is created.

"use strict";

// The core tabs. They do not depend on any plugin being installed.
const AGENT_TABS = [
  { id: "agent", label: "Agent", icon: "bot", lede: "Who your agent is and how it behaves in chats.", build: agentTab },
  { id: "models", label: "Models", icon: "chip", lede: "Choose the models used for chat, background work and message screening.", build: modelsTab, raw: "/api/models" },
  { id: "workers", label: "Workers", icon: "layers", lede: "Named model presets the agent picks for background tasks.", build: workersTab, detail: workerPage, raw: "/api/models" },
  { id: "memory", label: "Memory", icon: "bookmark", lede: "Control how memories are suggested during chats.", build: memorySettingsTab },
  { id: "skills", label: "Skills", icon: "book", lede: "Built-in instructions for common jobs, with your own preferences.", build: skillsTab, detail: skillPage, raw: "/api/skills" },
];
const SYSTEM_TABS = [
  { id: "plugins", label: "Plugins", icon: "plug", lede: "Install, manage or add plugins for providers and external services.", build: pluginsTab, detail: pluginPage, raw: "/api/plugins" },
  { id: "usage", label: "Usage", icon: "chart", lede: "Model calls, tokens, tool calls and estimated costs.", build: usageTab, raw: "/api/usage" },
  { id: "search", label: "Search index", icon: "search", lede: "Manage search by meaning across your chats, library, mail and notes.", build: searchTab, raw: "/api/embeddings" },
  { id: "backup", label: "Backup", icon: "download", lede: "Encrypted archives of this data directory: a snapshot of the database plus the key that decrypts your saved credentials.", build: backupTab, raw: "/api/backups" },
  { id: "advanced", label: "Advanced", icon: "gear", lede: "Runtime limits, saved card templates and cleanup tools.", build: advancedTab },
];

// The drawing routine for each page layout an adapter can ask for. "accounts"
// is generic: its forms come from the settings each plugin declares.
const PAGE_LAYOUTS = { providers: providersTab, tools: toolsTab, voice: voiceTab, storage: fileAccountsTab, reading: readingTab };

// PAGE_DETAILS is the details-page builder of each layout that has one: a row
// of the list opens #/settings/<tab>/<id> and the builder draws that record.
// The builder gets the box, the address part, the adapter's page description
// and, for the accounts layout, the list configuration.
const PAGE_DETAILS = { providers: providerPage, tools: toolServerPage, accounts: accountPage, storage: fileAccountPage, voice: voiceModelPage };

// adapterTab turns a page the server describes into a tab. Its notices show at
// the top (the accounts layout also keeps them current as accounts change).
function adapterTab(page) {
  // cfg is the configuration the accounts layout draws its list and its
  // details pages from; the other layouts do not use it.
  const cfg = page.layout === "accounts" ? { id: page.id, url: "/api/" + page.id, list: page.id, noun: page.noun, article: /^[aeiou]/.test(page.noun) ? "an" : "a",
    title: page.heading, hint: page.hint, empty: page.empty, removeNote: page.remove_note, group: page.grouped, testPrompt: page.check_by_message,
    checkUnavailable: page.check_unavailable, notices: page.notices, icon: page.icon } : null;
  const build = async (box) => {
    if (cfg) return accountsTab(box, cfg);
    const draw = PAGE_LAYOUTS[page.layout];
    if (!draw) { box.replaceChildren(errorNote("This page cannot be shown by this version of Falco.")); return; }
    const body = h("div", {});
    // The storage layout (fileAccountsTab) renders and refreshes its own
    // notices, so the shell must not draw a second, stale copy above it.
    const ownNotices = page.layout === "storage";
    box.replaceChildren(!ownNotices && page.notices.length ? h("div", { class: "stack-lg" }, noticeEls(page.notices), body) : body);
    return draw(body, page);
  };
  const detail = PAGE_DETAILS[page.layout] ? (body, sub) => PAGE_DETAILS[page.layout](body, sub, page, cfg) : null;
  return { id: page.id, label: page.title, icon: page.icon, lede: page.lede, build, detail, raw: page.raw };
}

// settingsTabs lists the tabs in order, with the group each belongs to.
function settingsTabs(pages) {
  const tag = (list, group) => list.map((t) => Object.assign({ group }, t));
  return [].concat(tag(AGENT_TABS, "Agent"), tag(pages.map(adapterTab), "Connections"), tag(SYSTEM_TABS, "System"));
}

// settingsRefreshTabs redraws the sidebar after plugins were installed or
// removed. The settings screen sets it while it is open.
let settingsRefreshTabs = async () => {};

// settingsView builds the tabbed settings screen into root. tabId picks the open
// tab. sub is an optional third address part (#/settings/<tab>/<sub>) for a tab
// that has a detail page, such as one plugin, tool server or account; the tab's
// own title stays on top. Settings opens as a full-screen two-pane workspace: a
// navigation rail with a back link on the left, the content stage on the right.
async function settingsView(root, tabId, sub) {
  // The update review is its own page (#/settings/updates/<instance id>),
  // opened from every tab that shows an update waiting; it renders outside
  // the tab shell with a back link to where it was opened from.
  if (tabId === "updates" && sub) return updateReviewPage(root, sub);
  const pagesReply = await api("GET", "/api/adapters");
  let tabs = settingsTabs(pagesReply.ok ? pagesReply.data.adapters || [] : []);
  const tab = tabs.find((t) => t.id === tabId) || tabs[0];
  // The top bar says just "Settings" (set by route); the tab's own title is in the
  // page head, and the window title carries both so history and tabs make sense.
  document.title = tab.label + " · Settings · Falco";
  const list = h("div", { class: "tabs", role: "tablist", "aria-orientation": "vertical", "aria-label": "Settings sections" });
  const panel = h("div", { class: "tabpanel panel", role: "tabpanel", id: "tabpanel", "aria-labelledby": "tab-" + tab.id, tabindex: "-1" });
  let buttons = [];
  // drawTabs fills the rail: a small heading for each group, then its tabs.
  const drawTabs = () => {
    buttons = tabs.map((t) => h("a", {
      role: "tab", id: "tab-" + t.id, class: "tab" + (t.id === tab.id ? " current" : ""), href: "#/settings/" + t.id,
      "aria-selected": String(t.id === tab.id), "aria-controls": "tabpanel", tabindex: t.id === tab.id ? "0" : "-1",
    }, icon(t.icon), h("span", { class: "tab-text" }, h("span", { class: "tab-name" }, t.label))));
    const items = [];
    tabs.forEach((t, i) => {
      if (i === 0 || t.group !== tabs[i - 1].group) items.push(h("div", { class: "tab-group", role: "presentation" }, t.group));
      items.push(buttons[i]);
    });
    list.replaceChildren(...items);
  };
  drawTabs();
  settingsRefreshTabs = async () => {
    const r = await api("GET", "/api/adapters");
    if (r.ok) { tabs = settingsTabs(r.data.adapters || []); drawTabs(); }
  };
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
  const back = h("a", { class: "back settings-back", href: (typeof lastAppHash === "string" && lastAppHash) || "#/chat" }, icon("back"), h("span", {}, "Back"));
  root.replaceChildren(h("div", { class: "settings-shell" },
    h("nav", { class: "settings-rail", "aria-label": "Settings" }, back, list),
    h("div", { class: "settings-stage-wrap" }, h("div", { class: "settings-stage" }, panel))));
  const headSlot = h("div", { class: "row" });
  settingsHeadSlot = headSlot;
  const body = h("div", { class: "panel-body" }, h("p", { class: "loading" }, "Loading…"));
  // The page's single load-error slot (docs/design-language.md): every failed
  // load on this page reports into it, so a dead server never stacks boxes.
  // While the box shows it replaces the content below it — the updates banner
  // and the tab body stay hidden, so no half-rendered tab appears under it.
  const errSlot = h("div", { class: "err-slot" });
  // Pages with raw data offer a quiet Technical toggle in the page head instead
  // of a second tab strip: it swaps the tab's content for the read-only JSON.
  let technical = false;
  let cleanup = null;
  const updates = h("div", { class: "update-slot" });
  // runBuild runs one build attempt: it registers the error slot, its reload
  // (the whole page) and the content the error box replaces (the updates
  // banner and the tab body), runs the build, reports a throw into the slot,
  // and then checks for updates — sequenced after the build so the tab's own
  // failure claims the slot first and the updates check cannot stack a box.
  const runBuild = async (build, reload) => {
    setSettingsErrorSlot(errSlot, reload, [updates, body]);
    try { cleanup = await build(); } catch (e) {
      body.replaceChildren();
      settingsLoadError("this page", (e && e.message) || "Unknown error.");
    }
    updatesNotice(updates);
  };
  const showMain = async () => runBuild(async () => {
    body.replaceChildren(h("p", { class: "loading" }, "Loading…"));
    return await tab.build(body);
  }, showMain);
  // showTechnical rebuilds the raw JSON view the Technical toggle opens, so
  // Retry in the error slot re-runs the raw load and not the normal tab.
  const showTechnical = async () => runBuild(async () => {
    body.replaceChildren(h("p", { class: "loading" }, "Loading…"));
    return await rawDataTab(body, tab);
  }, showTechnical);
  const techBtn = tab.raw && !sub ? button("Technical", async () => {
    technical = !technical;
    techBtn.setAttribute("aria-pressed", String(technical));
    if (technical) await showTechnical(); else await showMain();
  }, "ghost technical-toggle", { "aria-pressed": "false" }) : null;
  panel.append(pageHead(tab.label, tab.lede, h("div", { class: "row" }, headSlot, techBtn)));
  panel.append(errSlot, updates, body);
  if (sub && tab.detail) {
    const reloadDetail = () => runBuild(async () => {
      body.replaceChildren(h("p", { class: "loading" }, "Loading…"));
      return await tab.detail(body, sub);
    }, reloadDetail);
    await reloadDetail();
  } else if (!tab.raw) {
    const reloadTab = () => runBuild(async () => {
      body.replaceChildren(h("p", { class: "loading" }, "Loading…"));
      return await tab.build(body);
    }, reloadTab);
    await reloadTab();
  } else await showMain();
  return () => { clearSettingsErrorSlot(); settingsRefreshTabs = async () => {}; settingsHeadSlot = null; if (typeof cleanup === "function") cleanup(); };
}
