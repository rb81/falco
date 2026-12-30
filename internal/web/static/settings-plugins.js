// Falco web UI: the Plugins page of the settings screen, in two tabs.
// "Downloaded" lists the plugins on this computer with their source and
// state, plus the uninstall, delete and zip-upload actions; "Plugin store"
// shows the official registry with each entry's installed state. Also a page
// for each plugin (installed or only available) and the in-page review of a
// third-party zip or a store download before it is added.
"use strict";

// PLUGIN_PAGE is where a plugin's own page lives: #/settings/plugins/<id>,
// and #/settings/plugins/upload for the review of a zip just chosen.
const PLUGIN_PAGE = "#/settings/plugins/";

// ADAPTER_WORDS gives each adapter id a human word for the plugin's type.
const ADAPTER_WORDS = { inference: "Model provider", calendar: "Calendar", channel: "Messaging", voice: "Voice", files: "File storage", mcp: "Tool server" };

// adapterWord turns an adapter id into a human word, capitalising unknown ones.
function adapterWord(id) {
  return ADAPTER_WORDS[id] || String(id || "Unknown").charAt(0).toUpperCase() + String(id || "").slice(1);
}

// sourceLabel names where a plugin came from: the binary, the official
// store, or the user's own upload. Older servers without the origin field
// fall back to the official flag.
function sourceLabel(p) {
  if (p.origin === "registry") return "Plugin store";
  if (p.origin === "bundled") return "Ships with Falco";
  if (p.origin === "user") return "Added by you";
  return p.official ? "Ships with Falco" : "Added by you";
}

// pluginSub is the small line under a plugin's name: its version and, for a
// plugin the user added, where it came from. The type has its own column.
function pluginSub(p) {
  return ["version " + p.version].concat(p.official || p.protected ? [] : ["third party"]).join(" · ");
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

// stagedUpload holds the review of a package waiting for the user's decision,
// until the review page installs or discards it. It lives in memory only.
// origin is "upload" for a zip the user chose (the default) or "store" for a
// package downloaded from the plugin store; the origin picks the confirm and
// cancel endpoints.
let stagedUpload = null;

// pluginInstall installs an official plugin that is not installed yet and
// reports whether it worked. Failures go to the inline slot, never only a toast.
async function pluginInstall(p, out) {
  const r = await api("POST", "/api/plugins/" + encodeURIComponent(p.id) + "/install");
  if (!r.ok) { failIn(out, errMsg(r)); return false; }
  setSlot(out);
  toast(p.name + " installed.");
  settingsRefreshTabs();
  return true;
}

// pluginRemove asks first, then removes a plugin. Official plugins are
// uninstalled (they can be installed again); third-party ones are deleted.
// When purge is set on an official plugin with a cached store package, the
// downloaded package is deleted too, so reinstalling needs the plugin store.
// It reports whether the plugin is gone.
async function pluginRemove(p, out, purge) {
  let ok;
  if (p.official) {
    const what = p.instances ? " Its " + p.instances + (p.instances === 1 ? " account, its secrets, tool approvals and skill are" : " accounts, their secrets, tool approvals and skill are") + " deleted." : " Its skill is deleted.";
    const pack = purge ? " The downloaded package is deleted too, so reinstalling needs the plugin store."
      : p.store_package ? " The downloaded package is kept, so reinstalling works offline." : "";
    ok = await confirmDialog((purge ? "Delete " : "Uninstall ") + p.name + "?",
      "The plugin is removed from Falco." + what + pack + " Past conversations keep their history.",
      purge ? "Delete" : "Uninstall", true);
  } else {
    ok = await confirmDialog("Delete " + p.name + "?", "This removes the plugin and its settings and accounts from Falco. Logs and audit history are kept.", "Delete", true);
  }
  if (!ok) return false;
  const r = await api("DELETE", "/api/plugins/" + encodeURIComponent(p.id) + (purge ? "?purge=1" : ""));
  if (!r.ok) { failIn(out, errMsg(r)); return false; }
  setSlot(out);
  toast(p.name + (p.official && !purge ? " uninstalled." : " deleted."));
  settingsRefreshTabs();
  return true;
}

// pluginsLastTab remembers which Plugins tab the reader had open, so coming
// back from a review page or another settings page lands on the same tab.
let pluginsLastTab = "downloaded";

// pluginsTab is the Plugins page: two tabs. "Downloaded" lists the plugins on
// this computer — installed ones and the bundled ones not installed yet —
// with their source and state, plus the uninstall and delete actions and the
// zip upload. "Plugin store" is the official registry: the turn-on card while
// the store is off, and while active the listing with each entry's installed
// state, so a plugin that ships with Falco or came from the store is
// recognized instead of offered as new, and a newer listing offers an update.
async function pluginsTab(box) {
  let gone = false;
  const out = slotEl();
  const storeOut = slotEl();

  // The zip picker stays outside the tabs so the head action works from either.
  const file = h("input", { type: "file", accept: ".zip,application/zip", hidden: true, "aria-label": "Plugin zip file" });
  file.addEventListener("change", async () => {
    const f = file.files[0];
    file.value = "";
    if (!f) return;
    const up = await api("POST", "/api/plugins/upload", f, "application/zip");
    if (!up.ok) { failIn(out, errMsg(up)); return; }
    setSlot(out);
    stagedUpload = { origin: "upload", file: f.name, review: up.data.review || {}, token: up.data.token || "" };
    location.hash = PLUGIN_PAGE + "upload";
  });
  setSettingsHeadAction(button("Add plugin", () => file.click(), "primary"));

  // ---- Downloaded tab: the plugins on this computer ----
  const q = input("search", "", { placeholder: "Name or purpose", "aria-label": "Search plugins" });
  const stateF = select([{ value: "all", label: "All states" }, { value: "installed", label: "Installed" }, { value: "available", label: "Not installed" }], "all", () => drawList(), "State");
  const typeF = select([{ value: "all", label: "All types" }], "all", () => drawList(), "Type");
  let plugins = [];
  const listSlot = h("div", {});

  // openPlugin navigates to the plugin's own page; every row opens it by
  // click or Enter, like the other settings tables.
  const openPlugin = (p) => { location.hash = PLUGIN_PAGE + encodeURIComponent(p.id); };

  // rowMenu is the one menu of a row, the same shape for native and
  // third-party plugins: Open details first for an installed plugin, then
  // Install, or Uninstall / Delete last and confirmed.
  function rowMenu(p) {
    const items = p.installed ? [{ label: "Open details", icon: "edit", onclick: () => openPlugin(p) }]
      : [{ label: "Install", icon: "plus", onclick: async () => { if (await pluginInstall(p, out)) refreshAll(); } }];
    if (p.installed && !p.protected) {
      items.push({ label: p.official ? "Uninstall" : "Delete", icon: "trash", danger: true, onclick: async () => { if (await pluginRemove(p, out, false)) refreshAll(); } });
      // A cached store package can also be purged, so reinstalling needs the store.
      if (p.official && p.store_package) items.push({ label: "Delete", icon: "trash", danger: true, onclick: async () => { if (await pluginRemove(p, out, true)) refreshAll(); } });
    }
    return menuButton("more", "Actions for " + p.name, items);
  }

  // drawList fills the table with the plugins that match the toolbar.
  function drawList() {
    if (!plugins.length) {
      listSlot.replaceChildren(emptyCard("tool", "No plugins available", "Plugins that Falco ships with appear here, or add a third-party plugin from a zip file.", button("Add plugin", () => file.click(), "primary")));
      return;
    }
    const word = q.value.trim().toLowerCase();
    const shown = plugins.filter((p) =>
      (stateF.value === "all" || (stateF.value === "installed") === !!p.installed) &&
      (typeF.value === "all" || p.adapter === typeF.value) &&
      (!word || (p.name + " " + (p.purpose || "")).toLowerCase().includes(word)));
    listSlot.replaceChildren(shown.length ? dataTable([
      { label: "Plugin", cls: "main", cell: (p) => [p.name, h("span", { class: "sub" }, pluginSub(p))] },
      { label: "Type", cell: (p) => adapterWord(p.adapter) },
      { label: "State", cell: (p) => [pluginInstalledPill(p), pluginUpdatePill(p)] },
      { label: "Status", cell: (p) => pluginStatusPill(p) },
      { label: "Actions", cls: "actions", cell: rowMenu },
    ], shown, { caption: "Plugins", onOpen: openPlugin, pageSize: SETTINGS_PAGE })
      : emptyCard("tool", "No plugins match", "Clear the search or the filters to see every plugin.", button("Clear filters", () => { q.value = ""; stateF.value = "all"; typeF.value = "all"; drawList(); })));
  }

  // drawDownloaded reloads the list and keeps the type filter's options in
  // step with the adapters actually present.
  const drawDownloaded = async () => {
    const d = await loadOr(box, "/api/plugins");
    if (!d || gone) return;
    plugins = d.plugins;
    const types = [...new Set(plugins.map((p) => p.adapter))].sort();
    typeF.setOptions([{ value: "all", label: "All types" }].concat(types.map((t) => ({ value: t, label: adapterWord(t) }))));
    drawList();
  };

  // ---- Plugin store tab: the official registry ----
  let storeBox = null;
  let storeSeq = 0;

  // installFromStore downloads a listed version, reviews it and opens the
  // review page. It serves both Install and Update: the review and the
  // install endpoint decide what the new version means for the accounts. A
  // blocked review opens too, without a token, so the user sees why it
  // cannot be installed.
  const installFromStore = async (p) => {
    const res = await api("POST", "/api/store/download", { id: p.id, version: p.latest });
    if (!res.ok) { failIn(storeOut, errMsg(res)); return; }
    setSlot(storeOut);
    stagedUpload = { origin: "store", review: res.data.review || {}, token: res.data.token || "" };
    location.hash = PLUGIN_PAGE + "store-review";
  };

  // storeSub names the listed version and, when it differs, the installed one.
  const storeSub = (p) => "version " + p.latest +
    (p.installed && p.installed_version && p.installed_version !== p.latest ? " · installed " + p.installed_version : "");
  // storeStatusPill shows the entry's installed state: not installed, an
  // update waiting, or installed and current.
  const storeStatusPill = (p) => !p.installed ? pill("Not installed")
    : p.update ? pill("Update available", "warn") : pill("Installed", "ok");
  // storeRowMenu offers Install for a new plugin, Update when the listing is
  // newer than the installed version, and Open details for an installed one.
  const storeRowMenu = (p) => menuButton("more", "Actions for " + p.name,
    !p.installed ? [{ label: "Install", icon: "plus", onclick: () => installFromStore(p) }]
      : p.update ? [{ label: "Update", icon: "plus", onclick: () => installFromStore(p) },
        { label: "Open details", icon: "edit", onclick: () => openPlugin(p) }]
      : [{ label: "Open details", icon: "edit", onclick: () => openPlugin(p) }]);

  // renderStore redraws the store tab from the API. The sequence guard
  // discards a stale answer when a newer render started meanwhile.
  const renderStore = async () => {
    const seq = ++storeSeq;
    if (!storeBox || gone) return;
    const target = storeBox;
    const r = await api("GET", "/api/store");
    if (gone || seq !== storeSeq || target !== storeBox) return;
    if (r.status === 501) {
      fill(target, storeOut, emptyState("tool", "Plugin store unavailable", "This build has no plugin store."));
      return;
    }
    if (!r.ok) { failIn(storeOut, errMsg(r)); return; }
    const st = r.data || {};

    // openTerms shows the terms and, on acceptance, turns the store on. The
    // dialog carries the exact text the server versions, so the user accepts
    // what they read.
    const openTerms = async () => {
      const ok = await confirmDialog("Turn on the plugin store?",
        (st.terms_text || "") + " By turning the store on you accept these terms.",
        "Accept and turn on", false);
      if (!ok) return;
      const res = await api("POST", "/api/store/enable", { terms_version: st.current_terms_version });
      if (!res.ok) { failIn(storeOut, errMsg(res)); return; }
      setSlot(storeOut);
      toast("Plugin store turned on.");
      renderStore();
    };

    if (!st.active) {
      // Enabled but the accepted terms are no longer current: the store counts
      // as off until they are accepted again.
      const stale = st.enabled && !st.terms_accepted;
      fill(target, storeOut, card({
        title: "Official registry",
        status: pill(stale ? "Terms changed" : "Off", stale ? "warn" : ""),
        hint: "The official registry of extra plugins, run by the Falco project. Off by default; Falco works fully without it.",
        body: stale ? h("p", { class: "notice warn", role: "status" }, "The store terms have changed. Review and accept them to use the store again.") : null,
        foot: [h("span", { class: "spacer" }), button(stale ? "Review terms" : "Turn on store", openTerms, "primary")],
      }));
      return;
    }

    // Active: the listing with each entry's installed state, plus Refresh and
    // Turn off. A listing error stays inline with its own Retry, never only a
    // toast.
    const refresh = async () => {
      const res = await api("POST", "/api/store/refresh", {});
      if (!res.ok) { failIn(storeOut, errMsg(res)); return; }
      setSlot(storeOut);
      renderStore();
    };
    const turnOff = async () => {
      const ok = await confirmDialog("Turn off the plugin store?",
        "Falco stops loading the registry listing. Installed plugins keep working, and the accepted terms and cached listing are kept.",
        "Turn off", false);
      if (!ok) return;
      const res = await api("POST", "/api/store/disable", {});
      if (!res.ok) { failIn(storeOut, errMsg(res)); return; }
      setSlot(storeOut);
      toast("Plugin store turned off.");
      renderStore();
    };
    const listed = st.plugins || [];
    let body, flush = false;
    if (st.listing_error) {
      body = [h("p", { class: "notice warn", role: "status" }, st.listing_error), button("Retry", refresh, "ghost")];
    } else if (!listed.length) {
      body = [h("p", { class: "hint" }, "The registry lists no plugins right now.")];
    } else {
      flush = true;
      body = [dataTable([
        { label: "Plugin", cls: "main", cell: (p) => [p.name, h("span", { class: "sub" }, storeSub(p))] },
        { label: "Type", cell: (p) => adapterWord(p.adapter) },
        { label: "Maker", cell: (p) => p.author || "" },
        { label: "Status", cell: (p) => storeStatusPill(p) },
        { label: "Actions", cls: "actions", cell: storeRowMenu },
      ], listed, { caption: "Registry plugins" })];
    }
    fill(target, storeOut, card({
      title: "Official registry",
      status: pill("On", "ok"),
      hint: "The official registry of extra plugins, run by the Falco project.",
      flush,
      body,
      foot: [h("span", { class: "spacer" }), button("Refresh", refresh, "ghost"), button("Turn off", turnOff, "ghost")],
    }));
  };

  // refreshAll reloads both tabs after a change to what is installed.
  const refreshAll = async () => { await drawDownloaded(); await renderStore(); };

  // justBuilt marks a tab whose build just rendered its panel during this
  // pick, so onPick does not render it a second time. initialDone holds the
  // initial tab's build promise: subTabs picks the initial tab synchronously,
  // so pluginsTab can await it and resolve once the first panel is ready.
  let justBuilt = false;
  let initialDone = null;
  const downloadedBuild = (b) => {
    fill(b, h("div", { class: "stack-lg" }, out,
      h("div", { class: "toolbar", role: "search" },
        h("div", { class: "grow" }, field("Search plugins", q)),
        field("State", stateF.el), field("Type", typeF.el)),
      listSlot));
    justBuilt = true;
    return (initialDone = drawDownloaded());
  };
  const storeBuild = (b) => { storeBox = b; justBuilt = true; return (initialDone = renderStore()); };

  fill(box, h("div", { class: "stack-lg" },
    subTabs([
      { id: "downloaded", label: "Downloaded", build: downloadedBuild },
      { id: "store", label: "Plugin store", build: storeBuild },
    ], "Plugins", {
      initial: pluginsLastTab,
      onPick: (id) => {
        pluginsLastTab = id;
        // A fresh build already rendered the panel; re-render only when the
        // reader returns to a store tab built on an earlier pick.
        if (id === "store" && !justBuilt) renderStore();
        justBuilt = false;
      },
    }),
    file));
  if (initialDone) await initialDone;
  q.addEventListener("input", drawList);
  return () => { gone = true; };
}

// pluginHelp lists what each of the plugin's settings means, from the help the
// plugin gives for it. It is empty when the plugin documents none.
function pluginHelp(p) {
  const rows = (p.settings || []).filter((st) => st.help).map((st) => [st.label || st.name, st.help]);
  return rows.length ? settingsFacts(rows) : null;
}

// pluginPage is a plugin's own page, #/settings/plugins/<id>, for installed
// and available plugins alike: what it is, what it may use, its accounts with
// a link to the adapter page where they are set up, a switch to turn the whole
// plugin on or off, and removal or installation. Per-account settings stay on
// the adapter's page. The adapter page comes from /api/adapters by the
// plugin's adapter, never by plugin. #/settings/plugins/upload reviews a zip.
async function pluginPage(box, id) {
  const back = h("a", { class: "back", href: "#/settings/plugins" }, icon("back"), h("span", {}, "All plugins"));
  if (id === "upload" || id === "store-review") return uploadPage(box, back);
  const [list, pages] = await Promise.all([loadOr(box, "/api/plugins"), api("GET", "/api/adapters")]);
  if (!list) return;
  const p = list.plugins.find((x) => x.id === id);
  if (!p) {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "This plugin does not exist. It may have been removed.")));
    return;
  }
  document.title = p.name + " · Plugins · Settings · Falco";
  const page = (pages.ok ? pages.data.adapters || [] : []).find((a) => a.adapter === p.adapter);
  const out = slotEl();
  const repo = p.repo ? safeRepo(p.repo) : null;
  const facts = [["Type", adapterWord(p.adapter)], ["Version", p.version], ["Source", sourceLabel(p)]];
  if (p.author) facts.push(["Maker", byline(p)]);
  if (p.licence) facts.push(["Licence", p.licence]);
  if (repo) facts.push(["Code", h("a", { href: repo, target: "_blank", rel: "noopener noreferrer" }, repo)]);
  if (p.published) facts.push(["Published", p.published]);
  // The status pills sit in the card head as one spaced group.
  const status = [pluginInstalledPill(p), pluginStatusPill(p), pluginUpdatePill(p)].filter(Boolean);

  // setEnabled turns the whole plugin on or off after asking; failures go to
  // the inline slot.
  const setEnabled = async (want) => {
    const n = (p.accounts || []).length;
    const ok = want
      ? await confirmDialog("Turn on " + p.name + "?", "Its accounts work again, each as switched on or off before. The agent gets its tools back.", "Turn on", false)
      : await confirmDialog("Turn off " + p.name + "?", "Its " + (n === 1 ? "account stops" : n ? n + " accounts stop" : "accounts stop") + " working and the agent loses the tools it gives. Nothing is deleted, and turning it on again restores everything.", "Turn off", true);
    if (!ok) return false;
    const r = await api("PUT", "/api/plugins/" + encodeURIComponent(p.id) + "/enabled", { enabled: want });
    if (!r.ok) { failIn(out, errMsg(r)); return false; }
    setSlot(out);
    p.enabled = want;
    toast(p.name + (want ? " turned on." : " turned off."));
    return true;
  };

  // The overview card carries the purpose, the facts and — for an installed
  // plugin that may be switched off — the Enabled row. Its foot holds Install
  // for an available plugin, or Uninstall / Delete far left for a removable
  // one; a required plugin gets a notice instead of both.
  let enabledRow = null, foot = null, requiredNote = null;
  if (!p.installed) {
    foot = [h("span", { class: "spacer" }), button("Install", async () => {
      if (await pluginInstall(p, out)) pluginPage(box, id);
    }, "primary", { "aria-label": "Install " + p.name })];
  } else if (p.protected) {
    requiredNote = h("p", { class: "notice info", role: "status" }, "This plugin is required, so it is always on and cannot be removed.");
  } else {
    const sw = switchEl("Enabled", p.enabled !== false, setEnabled, ["Off", "On"]);
    enabledRow = settingRow("Enabled", "Off stops every account of this plugin and hides its tools from the agent. Accounts and settings are kept.", sw.el);
    foot = [button(p.official ? "Uninstall" : "Delete", async () => {
      if (await pluginRemove(p, out, false)) location.hash = "#/settings/plugins";
    }, "ghost danger", { "aria-label": (p.official ? "Uninstall " : "Delete ") + p.name })];
    if (p.official && p.store_package) foot.push(button("Delete", async () => {
      if (await pluginRemove(p, out, true)) location.hash = "#/settings/plugins";
    }, "ghost danger", { "aria-label": "Delete " + p.name + " and its downloaded package" }));
    foot.push(h("span", { class: "spacer" }));
  }

  // The accounts table sits flush in its card and every row opens the account
  // on the adapter's page, where it is set up and switched on.
  const accounts = p.installed && page ? card({ title: "Accounts",
      hint: pluginUpdatePill(p) ? "Some accounts need an update. Open the accounts page to apply it." : "Each account is set up and switched on its own page.",
      flush: (p.accounts || []).length > 0,
      body: (p.accounts || []).length ? [dataTable([
        { label: "Account", cls: "main", cell: (a) => [a.name, a.outdated ? h("span", { class: "sub" }, "Needs an update") : null] },
      ], p.accounts, { caption: "Accounts of " + p.name, pageSize: SETTINGS_PAGE, onOpen: (a) => { location.hash = "#/settings/" + page.id + "/" + encodeURIComponent(a.id); } })]
        : [h("p", { class: "hint" }, "No accounts yet. Add one on the " + page.title + " page.")],
      foot: [h("a", { class: "btn", href: "#/settings/" + page.id }, "Open " + page.title)] }) : null;

  // The settings reference appears only when the plugin documents its settings.
  const help = pluginHelp(p);

  fill(box, h("div", { class: "stack-lg" }, back,
    card({ title: p.name, status, body: [out, h("p", {}, p.purpose), settingsFacts(facts), enabledRow, requiredNote], foot }),
    card({ title: "Permissions", hint: "What this plugin may reach or keep. It can do nothing else.", flush: (p.permissions || []).length > 0,
      body: (p.permissions || []).length ? [reviewTable(p.permissions)] : [h("p", { class: "hint" }, "This plugin asks for no special access.")] }),
    accounts,
    help ? card({ title: "Settings reference", body: [h("div", { class: "stack" }, h("p", { class: "hint" }, "What its settings mean:"), help)] }) : null));
}

// uploadPage is the in-page review of a package waiting for a decision,
// #/settings/plugins/upload for a chosen zip and #/settings/plugins/store-review
// for a store download: the same facts, permissions and findings at full
// width. Installing confirms the staged package; leaving the page without
// deciding discards it (the returned cleanup runs on navigation). The origin
// picks the confirm and cancel endpoints.
function uploadPage(box, back) {
  const up = stagedUpload;
  if (!up) {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "No plugin review is waiting. Choose a zip file or a store plugin from the Plugins page first.")));
    return;
  }
  const rv = up.review || {};
  const token = up.token || "";
  const blocked = !!rv.blocked;
  if (!token && !blocked) {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "This review has expired. Start it again from the Plugins page.")));
    return;
  }
  const store = up.origin === "store";
  const confirmURL = store ? "/api/store/install/" + encodeURIComponent(token)
    : "/api/plugins/upload/" + encodeURIComponent(token) + "/confirm";
  const cancelURL = store ? "/api/store/download/" + encodeURIComponent(token)
    : "/api/plugins/upload/" + encodeURIComponent(token);
  const repo = rv.repo ? safeRepo(rv.repo) : null;
  const maker = rv.author_url ? safeRepo(rv.author_url) : null;
  const rows = [["Maker", maker ? h("a", { href: maker, target: "_blank", rel: "noopener noreferrer" }, rv.author || maker) : rv.author || "Unknown"], ["Published", rv.published || "Unknown"], ["Licence", rv.licence || "Not stated"],
    store ? ["Source", "Official plugin registry"]
      : ["Source", repo ? h("a", { href: repo, target: "_blank", rel: "noopener noreferrer" }, repo) : rv.repo ? "Not a valid https link" : "Not stated"],
    ["Fingerprint", h("code", {}, String(rv.digest || "unknown").replace(/^sha256:/, ""))]];
  document.title = "Review " + (rv.name || "plugin") + " · Plugins · Settings · Falco";
  const out = slotEl();
  const install = button("Install", async () => {
    install.disabled = true;
    const r = await api("POST", confirmURL);
    if (r.ok) {
      stagedUpload = null;
      toast((rv.name || "Plugin") + " installed.");
      settingsRefreshTabs();
      location.hash = "#/settings/plugins";
      return;
    }
    install.disabled = false;
    failIn(out, r.status === 404 ? "This review has expired. Start it again from the Plugins page." : errMsg(r));
  }, "primary");
  const cancel = button("Cancel", async () => {
    stagedUpload = null;
    if (token) await api("DELETE", cancelURL);
    location.hash = "#/settings/plugins";
  }, "ghost");
  fill(box, h("div", { class: "stack-lg" }, back,
    card({ title: "Review " + (rv.name || "a plugin") + (rv.version ? " " + rv.version : ""),
      body: [rv.purpose ? h("p", {}, rv.purpose) : null,
        rv.replaces ? h("p", { class: "notice info" }, "This replaces the installed version " + rv.replaces + ".") : null,
        settingsFacts(rows), out],
      foot: blocked ? null : [cancel, h("span", { class: "spacer" }), install] }),
    blocked ? h("p", { class: "notice bad", role: "alert" }, "The review blocked this plugin, so it cannot be installed.")
      : h("p", { class: "notice warn" }, "Plugin code runs inside Falco. Only install it if you trust its maker. You are responsible for that choice."),
    (rv.permissions || []).length ? card({ title: "Permissions", hint: "What this plugin asks to use.", flush: true, body: [reviewTable(rv.permissions)] }) : null,
    reviewFindings(rv.findings || [])));
  // Leaving the page without deciding discards the staged package.
  return () => {
    if (stagedUpload && stagedUpload.token === token && token) {
      stagedUpload = null;
      api("DELETE", cancelURL);
    }
  };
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
// tinted and every risk is also written in words. The detail wraps instead of
// running off the screen: a long destination or header list must stay readable
// in full, so this read-only table cuts nothing.
function reviewTable(rows) {
  const kinds = { high: "bad", medium: "warn" };
  const words = { high: "High risk", medium: "Medium risk", low: "Low risk" };
  const t = dataTable([
    { label: "Kind", cell: (r) => r.kind },
    { label: "Detail", cls: "wrap", cell: (r) => r.detail },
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
