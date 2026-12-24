// Falco web UI: the Plugins tab of the settings screen: the plugin table, a
// page for each installed plugin, and the review shown before a plugin is added.
"use strict";

// PLUGIN_PAGE is where a plugin's own page lives: #/settings/plugins/<id>.
const PLUGIN_PAGE = "#/settings/plugins/";

// ADAPTER_WORDS gives each adapter id a human word for the plugin's type.
const ADAPTER_WORDS = { inference: "Model provider", calendar: "Calendar", channel: "Messaging", voice: "Voice", files: "File storage", mcp: "Tool server" };

// adapterWord turns an adapter id into a human word, capitalising unknown ones.
function adapterWord(id) {
  return ADAPTER_WORDS[id] || String(id || "Unknown").charAt(0).toUpperCase() + String(id || "").slice(1);
}

// pluginSub is the small line under a plugin's name: its type, its version and,
// for a plugin the user added, where it came from.
function pluginSub(p) {
  return [adapterWord(p.adapter), "version " + p.version].concat(p.official || p.protected ? [] : ["third party"]).join(" · ");
}

// pluginInstalledPill says whether a plugin is installed, in words.
function pluginInstalledPill(p) {
  return p.protected ? pill("Required", "info") : p.installed ? pill("Installed", "ok") : pill("Not installed");
}

// pluginStatusPill says whether an installed plugin is switched on. A plugin
// that is not installed has no state, so the cell stays empty.
function pluginStatusPill(p) {
  return p.installed ? pill(p.enabled === false ? "Disabled" : "Enabled", p.enabled === false ? "" : "ok") : null;
}

// pluginUpdatePill flags a plugin whose accounts wait for an update.
function pluginUpdatePill(p) {
  return p.outdated ? pill(p.outdated + (p.outdated === 1 ? " account needs an update" : " accounts need updates"), "warn") : null;
}

// pluginInstall installs an official plugin that is not installed yet and
// reports whether it worked.
async function pluginInstall(p) {
  const r = await api("POST", "/api/plugins/" + encodeURIComponent(p.id) + "/install");
  if (!r.ok) { toast(errMsg(r), "bad"); return false; }
  toast(p.name + " installed.");
  settingsRefreshTabs();
  return true;
}

// pluginRemove asks first, then removes a plugin. Official plugins are
// uninstalled (they can be installed again); third-party ones are deleted. It
// reports whether the plugin is gone.
async function pluginRemove(p) {
  let ok;
  if (p.official) {
    const what = p.instances ? " Its " + p.instances + (p.instances === 1 ? " account, its secrets, tool approvals and skill are" : " accounts, their secrets, tool approvals and skill are") + " deleted." : " Its skill is deleted.";
    ok = await confirmDialog("Uninstall " + p.name + "?", "The plugin is removed from Falco." + what + " Past conversations keep their history.", "Uninstall", true);
  } else {
    ok = await confirmDialog("Delete " + p.name + "?", "This removes the plugin and its settings and accounts from Falco. Logs and audit history are kept.", "Delete", true);
  }
  if (!ok) return false;
  const r = await api("DELETE", "/api/plugins/" + encodeURIComponent(p.id));
  if (!r.ok) { toast(errMsg(r), "bad"); return false; }
  toast(p.name + (p.official ? " uninstalled." : " deleted."));
  settingsRefreshTabs();
  return true;
}

// pluginsTab lists the plugins in a table. Optional ones can be installed and
// removed, required ones cannot be removed or switched off, and third-party
// ones are added from a zip file after a review and deleted from their row.
// Clicking a row opens the plugin's own page (pluginPage), like every other
// settings table; the row's one menu holds Open details first for an installed
// plugin, then Install, or Uninstall / Delete last and confirmed.
async function pluginsTab(box) {
  let gone = false;
  const draw = async () => {
    const d = await loadOr(box, "/api/plugins");
    if (!d || gone) return;
    // openPlugin navigates to the plugin's own page; every row opens it by
    // click or Enter, like every other settings table. A plugin that is not
    // installed has no page of its own yet, and its page says so.
    const openPlugin = (p) => { location.hash = PLUGIN_PAGE + encodeURIComponent(p.id); };
    // rowMenu is the one menu of a row, the same shape for native and
    // third-party plugins: Open details first for an installed plugin (the row
    // opens the same page), then Install, or Uninstall / Delete last and
    // confirmed. A plugin that is not installed has no page yet, so its menu
    // holds Install only.
    function rowMenu(p) {
      const items = p.installed ? [{ label: "Open details", icon: "edit", onclick: () => openPlugin(p) }]
        : [{ label: "Install", icon: "plus", onclick: async () => { if (await pluginInstall(p)) draw(); } }];
      if (p.installed && !p.protected) items.push({ label: p.official ? "Uninstall" : "Delete", icon: "trash", danger: true, onclick: async () => { if (await pluginRemove(p)) draw(); } });
      return menuButton("more", "Actions for " + p.name, items);
    }
    const table = dataTable([
      { label: "Plugin", cls: "main", cell: (p) => [p.name, h("span", { class: "sub" }, pluginSub(p))] },
      { label: "Installed", cell: (p) => [pluginInstalledPill(p), pluginUpdatePill(p)] },
      { label: "Status", cell: (p) => pluginStatusPill(p) },
      { label: "Actions", cls: "actions", cell: rowMenu },
    ], d.plugins, { caption: "Plugins", onOpen: openPlugin, pageSize: SETTINGS_PAGE });
    const file = h("input", { type: "file", accept: ".zip,application/zip", hidden: true, "aria-label": "Plugin zip file" });
    file.addEventListener("change", async () => {
      const f = file.files[0];
      file.value = "";
      if (f && await reviewUpload(f)) { draw(); settingsRefreshTabs(); }
    });
    fill(box, h("section", { class: "section" },
      sectionHead("Available plugins", "Required plugins are always installed and on. The others are added or removed here; open a plugin to switch it off.",
        h("div", {}, button("Add a plugin", () => file.click()), file)),
      d.plugins.length ? table : emptyCard("tool", "No plugins available", "Plugins that Falco ships with appear here, or add a third-party plugin from a zip file.", button("Add a plugin", () => file.click(), "primary"))));
  };
  await draw();
  return () => { gone = true; };
}

// pluginHelp lists what each of the plugin's settings means, from the help the
// plugin gives for it. It is empty when the plugin documents none.
function pluginHelp(p) {
  const rows = (p.settings || []).filter((st) => st.help).map((st) => [st.label || st.name, st.help]);
  return rows.length ? settingsFacts(rows) : null;
}

// pluginPage is a plugin's own page, #/settings/plugins/<id>: what it is, what
// it may use, its accounts with a link to the adapter page where they are set
// up, a switch to turn the whole plugin on or off, and removal. Per-account
// settings stay on the adapter's page. The adapter page comes from
// /api/adapters by the plugin's adapter, never by plugin.
async function pluginPage(box, id) {
  const back = h("a", { class: "back", href: "#/settings/plugins" }, icon("back"), h("span", {}, "All plugins"));
  const [list, pages] = await Promise.all([loadOr(box, "/api/plugins"), api("GET", "/api/adapters")]);
  if (!list) return;
  const found = list.plugins.find((x) => x.id === id);
  const p = found && found.installed ? found : null;
  if (!p) {
    // A row click reaches this page for a plugin that is not installed too;
    // name it, so the notice is never a dead end without a name.
    box.replaceChildren(h("div", { class: "stack-lg" }, back, h("p", { class: "notice warn", role: "status" }, (found ? found.name : "This plugin") + " is not installed.")));
    return;
  }
  document.title = p.name + " · Plugins · Settings · Falco";
  const page = (pages.ok ? pages.data.adapters || [] : []).find((a) => a.adapter === p.adapter);
  const pageLink = page ? h("a", { class: "btn", href: "#/settings/" + page.id }, "Open " + page.title) : null;
  const repo = p.repo ? safeRepo(p.repo) : null;
  const facts = [["Type", adapterWord(p.adapter)], ["Version", p.version], ["Source", p.official ? "Ships with Falco" : "Added by you"]];
  if (p.author) facts.push(["Maker", byline(p)]);
  if (p.licence) facts.push(["Licence", p.licence]);
  if (repo) facts.push(["Code", h("a", { href: repo, target: "_blank", rel: "noopener noreferrer" }, repo)]);
  if (p.published) facts.push(["Published", p.published]);
  const status = h("span", {});
  const showStatus = () => status.replaceChildren(pluginInstalledPill(p), pluginStatusPill(p));
  showStatus();

  const setEnabled = async (want) => {
    const n = p.accounts.length;
    const ok = want
      ? await confirmDialog("Turn on " + p.name + "?", "Its accounts work again, each as switched on or off before. The agent gets its tools back.", "Turn on", false)
      : await confirmDialog("Turn off " + p.name + "?", "Its " + (n === 1 ? "account stops" : n ? n + " accounts stop" : "accounts stop") + " working and the agent loses the tools it gives. Nothing is deleted, and turning it on again restores everything.", "Turn off", true);
    if (!ok) return false;
    const r = await api("PUT", "/api/plugins/" + encodeURIComponent(p.id) + "/enabled", { enabled: want });
    if (!r.ok) { toast(errMsg(r), "bad"); return false; }
    p.enabled = want;
    showStatus();
    toast(p.name + (want ? " turned on." : " turned off."));
    return true;
  };
  const sw = switchEl("Enabled", p.enabled !== false, setEnabled, ["Off", "On"]);

  const accounts = p.accounts.length
    ? dataTable([
      { label: "Account", cls: "main", cell: (a) => [a.name, a.outdated ? h("span", { class: "sub" }, "Needs an update") : null] },
    ], p.accounts, { caption: "Accounts of " + p.name, pageSize: SETTINGS_PAGE })
    : h("p", { class: "hint" }, page ? "No accounts yet. Add one on the " + page.title + " page." : "No accounts yet.");
  const removeText = p.official ? "Uninstalling removes the plugin and its accounts, secrets, tool approvals and skill from Falco. You can install it again later."
    : "Deleting removes the plugin, its settings and its accounts from Falco. Logs and audit history are kept.";

  fill(box, h("div", { class: "stack-lg" }, back,
    card({ title: p.name, status, body: [h("p", {}, p.purpose), settingsFacts(facts)] }),
    p.protected ? null : card({ title: "Availability", body: settingRow("Enabled",
      "Off stops every account of this plugin and hides its tools from the agent. Accounts and settings are kept.", sw.el) }),
    p.protected ? h("p", { class: "notice info", role: "status" }, "This plugin is required, so it is always on and cannot be removed.") : null,
    card({ title: "Allowed to use", hint: "What this plugin may reach or keep. It can do nothing else.",
      body: (p.permissions || []).length ? reviewTable(p.permissions) : h("p", { class: "hint" }, "This plugin asks for no special access.") }),
    card({ title: "Accounts", hint: pluginUpdatePill(p) ? "Some accounts need an update. Open the accounts page to apply it." : "Each account is set up and switched on its own page.",
      body: [accounts, pageLink ? h("div", {}, pageLink) : null] }),
    card({ title: "How to use it", body: [
      pluginHelp(p) ? h("div", {}, h("p", { class: "hint" }, "What its settings mean:"), pluginHelp(p)) : null,
      !page && !pluginHelp(p) ? h("p", { class: "hint" }, "This plugin gives no extra instructions.") : null] }),
    p.protected ? null : card({ title: p.official ? "Uninstall" : "Delete", hint: removeText,
      foot: [button(p.official ? "Uninstall" : "Delete", async () => { if (await pluginRemove(p)) location.hash = "#/settings/plugins"; }, "ghost danger", { "aria-label": (p.official ? "Uninstall " : "Delete ") + p.name }),
        h("span", { class: "spacer" })] })));
}

// byline shows "by Author" on a plugin card; the name links to the author's
// page when the plugin gives a safe https address for it.
function byline(p) {
  const url = p.author_url ? safeRepo(p.author_url) : null;
  return url ? h("span", {}, "by ", h("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, p.author)) : "by " + p.author;
}

// safeRepo returns a repository address only when it is a valid https link, so
// a plugin cannot put another kind of link on the page.
function safeRepo(url) {
  try { const u = new URL(url); return u.protocol === "https:" ? u.href : null; } catch (e) { return null; }
}

// reviewTable shows what the plugin asks to use as a table. High risk rows are
// tinted and every risk is also written in words.
function reviewTable(rows) {
  const kinds = { high: "bad", medium: "warn" };
  const words = { high: "High risk", medium: "Medium risk", low: "Low risk" };
  const t = dataTable([
    { label: "Kind", cls: "main", cell: (r) => r.kind },
    { label: "Detail", cell: (r) => r.detail },
    { label: "Risk", cell: (r) => pill(words[r.risk] || "Unknown risk", kinds[r.risk] || "") },
  ], rows, { caption: "What the plugin asks to use" });
  t.querySelectorAll("tbody tr").forEach((tr, i) => { if (rows[i].risk === "high") tr.classList.add("risk-high"); });
  return t;
}

// reviewFindings groups findings by severity, blocking ones first.
function reviewFindings(list) {
  const groups = [["block", "bad", "Blocked"], ["warn", "warn", "Warnings"], ["info", "info", "Notes"]];
  return groups.map(([sev, kind, title]) => {
    const items = list.filter((f) => f.severity === sev);
    return items.length ? h("div", { class: "notice " + kind, role: sev === "block" ? "alert" : null },
      h("div", {}, h("strong", {}, title), h("ul", {}, items.map((f) => h("li", {}, f.text))))) : null;
  });
}

// reviewUpload sends a zip to the server, shows the review and installs the
// plugin if the user agrees. It resolves true when a plugin was installed. A
// staged upload that is not installed (cancel, close, Escape) is discarded.
async function reviewUpload(file) {
  const up = await api("POST", "/api/plugins/upload", file, "application/zip");
  if (!up.ok) { toast(errMsg(up), "bad"); return false; }
  const rv = up.data.review || {};
  const token = up.data.token || "";
  const blocked = !!rv.blocked || !token;
  const repo = rv.repo ? safeRepo(rv.repo) : null;
  const maker = rv.author_url ? safeRepo(rv.author_url) : null;
  const rows = [["Maker", maker ? h("a", { href: maker, target: "_blank", rel: "noopener noreferrer" }, rv.author || maker) : rv.author || "Unknown"], ["Published", rv.published || "Unknown"], ["Licence", rv.licence || "Not stated"],
    ["Source", repo ? h("a", { href: repo, target: "_blank", rel: "noopener noreferrer" }, repo) : rv.repo ? "Not a valid https link" : "Not stated"],
    ["Fingerprint", h("code", {}, String(rv.digest || "unknown").replace(/^sha256:/, ""))]];
  const result = await openDialog("Add " + (rv.name || "a plugin") + (rv.version ? " " + rv.version : ""), (done) => {
    const slot = slotEl();
    const install = button("Install", async () => {
      install.disabled = true;
      const r = await api("POST", "/api/plugins/upload/" + encodeURIComponent(token) + "/confirm");
      if (r.ok) { done("ok"); return; }
      install.disabled = false;
      failIn(slot, r.status === 404 ? "This review has expired. Choose the file again." : errMsg(r));
    }, "primary");
    return h("div", { class: "dialog-body" },
      rv.purpose ? h("p", {}, rv.purpose) : null,
      rv.replaces ? h("p", { class: "notice info" }, "This replaces the installed version " + rv.replaces + ".") : null,
      settingsFacts(rows),
      (rv.permissions || []).length ? reviewTable(rv.permissions) : h("p", { class: "hint" }, "This plugin asks for no special access."),
      reviewFindings(rv.findings || []),
      blocked ? h("p", { class: "notice bad", role: "alert" }, rv.blocked
        ? "The review blocked this plugin, so it cannot be installed."
        : "The review could not be completed, so this plugin cannot be installed. Choose the file again.") : h("p", { class: "notice warn" }, "Plugin code runs inside Falco. Only install it if you trust its maker. You are responsible for that choice."),
      slot,
      dialogFoot(button(blocked ? "Close" : "Cancel", () => done(null), "ghost"), blocked ? null : install));
  }, true);
  if (result === "ok") {
    toast((rv.name || "Plugin") + " installed.");
    return true;
  }
  if (token) await api("DELETE", "/api/plugins/upload/" + encodeURIComponent(token));
  return false;
}
