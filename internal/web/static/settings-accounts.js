// Falco web UI: the account list page. Any adapter whose page layout is
// "accounts" (calendars and channels today) is drawn here, from the page the
// server describes in GET /api/adapters and the settings each plugin declares.
// No adapter or plugin is named in this file. The accounts are one neat table
// (one per plugin section when the adapter groups them); clicking a row opens
// the account's own page (#/settings/<tab>/<id>), which carries the account's
// cards: connection settings, sign-in, invitations, and tools & stored data.
// #/settings/<tab>/new adds an account on its own page.
"use strict";

// ENUM_WORDS gives the values a plugin declares for a choice setting in human
// words, so a stored value never shows raw next to its label (a fact reading
// "How strict to be with new mail: undetermined" is machine output, not
// copy). Plugin metadata cannot declare option labels yet, so the words live
// here; a value missing from the table is humanised rather than shown raw.
const ENUM_WORDS = {
  all: "Hold every new message for review",
  undetermined: "Hold messages the check is unsure about",
  malicious: "Hold only messages found to be harmful",
  benign: "Let the message through",
  tls: "TLS",
  starttls: "STARTTLS",
};

// enumWords turns a stored choice value into human words.
function enumWords(v) {
  const word = ENUM_WORDS[v];
  if (word) return word;
  const text = String(v == null ? "" : v).replace(/[_-]+/g, " ").trim();
  return text ? text.charAt(0).toUpperCase() + text.slice(1) : "Not set";
}

// accountsSession loads one adapter's accounts and the helpers both the list
// (accountsTab) and a details page (accountPage) draw with. S.onChange runs
// after every successful change, so the open page redraws itself. A failed
// reload goes to the page's single error slot (settingsLoadError), so a dead
// server never stacks a second box at the top of the page.
async function accountsSession(box, cfg) {
  const S = { cfg, data: null, notes: cfg.notices || [], gone: false, onChange: () => {} };
  const d = await loadOr(box, cfg.url);
  if (!d) return null;
  S.data = d;

  // refresh reloads the accounts and the adapter's notices, which may change
  // with them. A failed reload keeps the current list on screen and reports
  // the problem in the page's error slot instead of blanking the page.
  async function refresh() {
    const [r, n] = await Promise.all([api("GET", cfg.url), adapterNotices(cfg.id)]);
    if (S.gone) return;
    if (!r.ok) {
      settingsLoadError("the list", errMsg(r));
      return;
    }
    S.data = r.data;
    S.notes = n;
    settingsLoadClear("the list");
    S.onChange();
  }

  const put = (c, body) => api("PUT", cfg.url + "/" + encodeURIComponent(c.id), body);
  const levelOptions = () => S.data.access_levels.map((l) => ({ value: l.name, label: l.label }));
  const levelText = (name) => (S.data.access_levels.find((l) => l.name === name) || {}).description || "";
  const pluginOf = (id) => S.data.plugins.find((p) => p.id === id);

  // healthPill is the status pill in an account's card head or table row.
  function healthPill(c) {
    if (!c.enabled) return pill("Off");
    const hl = c.health || {};
    if (hl.state === "ok") return pill("Connected", "ok");
    if (hl.state === "error") return pill("Cannot connect", "bad");
    return pill("Not checked", "warn");
  }
  // healthLine is the body line with the last check: when it ran, or why it failed.
  function healthLine(c) {
    if (!c.enabled) return null;
    const hl = c.health || {};
    const when = hl.checked_at ? "Last checked " + relTime(hl.checked_at) : "";
    if (hl.state === "ok") return h("p", { class: "hint" }, when || "Connected");
    if (hl.state === "error") return statusLight("bad", (hl.detail || "Cannot connect") + (when ? " · " + when : ""));
    return h("p", { class: "hint" }, cfg.checkUnavailable ? "Never checked. Checking is not available for this kind of account." : "Never checked. Run a check.");
  }
  // statusLine is what an account's status slot shows: the last check and any
  // receiving error.
  function statusLine(c) {
    return [healthLine(c), c.receive_error ? h("p", { class: "notice warn", role: "status" }, "Receiving failed: " + c.receive_error) : null];
  }

  // test checks the login and updates the account's status. A failure keeps
  // the current card on screen and is reported in the card's note, never as a
  // toast alone.
  async function test(c, slot, note) {
    setSlot(slot, statusLight("busy", "Checking…"));
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test");
    if (S.gone) return;
    if (!r.ok) { setSlot(slot, statusLine(c)); failIn(note, c.name + ": " + errMsg(r)); return; }
    await refresh();
  }

  // testByMessage asks for an address, sends one test message to it and updates
  // the status. A failure shows inline in the note as well as a toast.
  async function testByMessage(c, slot, note) {
    const to = await openDialog("Send a test from " + c.name, (close) => {
      const addr = input("text", "", { autocomplete: "off" });
      const f = h("form", { class: "dialog-body" }, field("Send the test to", addr, "Use an address you can read. One short message is sent."),
        dialogFoot(button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Send test")));
      f.addEventListener("submit", (e) => { e.preventDefault(); if (addr.value.trim()) close(addr.value.trim()); });
      return f;
    });
    if (!to) return;
    setSlot(slot, statusLight("busy", "Sending…"));
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test", { recipient: to });
    if (S.gone) return;
    await refresh();
    if (r.ok) { setSlot(slot, statusLine(c)); toast("Test sent to " + to + "."); }
    else { setSlot(slot, statusLine(c)); failIn(note, c.name + ": " + errMsg(r)); }
  }

  // settingField builds one input for a declared plugin setting. A choice
  // setting's options are labelled in human words (enumWords), never raw, and
  // the plugin's help for the setting sits in a help tooltip beside the label.
  // For a secret, current is not a value but the state of the stored secret:
  // true when one is saved, false when the account has none yet, and null
  // while a new account is being added; the input itself always starts empty.
  function settingField(st, current) {
    // A label that already says "(optional)" must not get a second one.
    const optional = st.required || /\(optional\)/i.test(st.label) ? "" : " (optional)";
    if ((st.type === "select" || st.type === "enum") && st.options && st.options.length) {
      const sel = select(st.options.map((o) => ({ value: o, label: enumWords(o) })), current || st.default || st.options[0], null, st.label);
      return { el: field(st.label, sel.el, st.help ? { help: st.help } : null), read: () => sel.value, name: st.name, type: st.type };
    }
    if (st.type === "integer" || st.type === "number") {
      const num = input("text", current != null ? String(current) : st.default != null ? String(st.default) : "", { autocomplete: "off", inputmode: "numeric" });
      return { el: field(st.label + optional, num, st.help ? { help: st.help } : null), read: () => (num.value.trim() === "" ? "" : Number(num.value.trim())), name: st.name, type: st.type };
    }
    const secret = st.type === "secret";
    const type = secret ? "password" : st.type === "url" ? "url" : "text";
    const initial = secret ? "" : current == null ? (st.default == null ? "" : String(st.default)) : String(current);
    const inp = input(type, initial, { autocomplete: secret ? "new-password" : "off" });
    // The hint words the real state of a secret, so a user never believes a
    // key is stored when it is not.
    const hint = secret
      ? current === true ? "Saved. Leave empty to keep it." : current === false ? "No secret is stored yet." : null
      : null;
    return { el: field(st.label + optional, inp, { hint, help: st.help }), read: () => inp.value.trim(), secret, name: st.name, type: st.type };
  }

  const refreshChoices = [[60, "Every minute"], [300, "Every 5 minutes"], [900, "Every 15 minutes"], [1800, "Every 30 minutes"], [3600, "Every hour"]];

  // invitationRows builds the invitation controls of an account that has them:
  // the on/off switch, the mail account used when the server does not send,
  // how often it refreshes, and actions held until a contact is approved.
  // Each control saves as soon as it moves.
  function invitationRows(c, note) {
    const inv = c.invitations;
    if (!inv) return [];
    const save = async (body, undo) => {
      const r = await put(c, body);
      if (!r.ok) { if (undo) undo(); failIn(note, errMsg(r)); return false; }
      refresh();
    };
    const on = switchEl("Invite attendees", inv.invite_enabled, (v) => save({ invite_enabled: v }), ["Off", "On"]);
    const accounts = [{ value: "", label: "None" }].concat((S.data.mail_accounts || []).map((a) => ({ value: a.id, label: a.name + " (" + a.address + ")" })));
    const mail = select(accounts, inv.mail_instance_id || "", (v) => save({ mail_instance_id: v }, () => { mail.value = inv.mail_instance_id || ""; }), "Mail account for invitations");
    const modes = [{ value: "auto", label: "Detect automatically" }, { value: "yes", label: "Yes, the server sends them" }, { value: "no", label: "No, it does not" }];
    const mode = select(modes, inv.server_mode || "auto", (v) => save({ server_mode: v }, () => { mode.value = inv.server_mode || "auto"; }), "Does the calendar server send invitations");
    const secs = refreshChoices.some((x) => x[0] === inv.refresh_seconds) ? refreshChoices : refreshChoices.concat([[inv.refresh_seconds, "Every " + inv.refresh_seconds + " seconds"]]);
    const every = select(secs.map((x) => ({ value: String(x[0]), label: x[1] })), String(inv.refresh_seconds), (v) => save({ refresh_seconds: Number(v) }, () => { every.value = String(inv.refresh_seconds); }), "How often to refresh");
    const found = inv.detected === 1 ? "Detected: it sends them." : inv.detected === 0 ? "Detected: it does not." : "Not checked yet; run a check.";
    const sends = inv.server_sends === 1 ? "The calendar server sends invitations." : inv.server_sends === 0 ? "The calendar server does not send invitations." : found;
    const held = (inv.actions || []).filter((a) => a.state === "held");
    const rows = [
      settingRow("Invite attendees", "Let the agent add people to events. New contacts wait for your approval first.", on.el),
      // Offered only when an email account able to send exists.
      (S.data.mail_accounts || []).length || inv.mail_instance_id ? field("Send invitations by email through", mail.el, sends + " Used only when the server does not send them.") : h("p", { class: "hint" }, sends),
      field("Calendar server sends invitations", mode.el, found + " Change this if the detection is wrong."),
      field("Refresh", every.el, inv.refresh_error ? "Last refresh failed: " + inv.refresh_error : inv.refreshed_at ? "Last refreshed " + relTime(inv.refreshed_at) : "Not refreshed yet."),
    ];
    if (inv.warning) rows.unshift(h("p", { class: "notice warn", role: "status" }, inv.warning));
    if (held.length) {
      rows.push(h("div", { class: "stack" }, h("p", { class: "hint" }, "Waiting for you to approve a contact:"),
        held.map((a) => h("div", { class: "row" }, h("span", {}, a.summary + " (" + a.attendees.join(", ") + ")"),
          button("Discard", async () => {
            if (!await confirmDialog("Discard this action?", a.summary + " is deleted. Nothing is created or sent.", "Discard", true)) return;
            const r = await api("DELETE", cfg.url + "/" + encodeURIComponent(c.id) + "/actions/" + a.id);
            if (!r.ok) { failIn(note, errMsg(r)); return; }
            toast("Discarded."); refresh();
          }, "ghost danger", { "aria-label": "Discard: " + a.summary })))));
    }
    return rows;
  }

  // oauthRows builds the connection controls of an account whose plugin uses
  // the core OAuth broker: a Connect button that opens the provider's sign-in
  // page, and the redirect address to register with the provider when
  // creating the client. The browser returns to Falco by itself after
  // sign-in, so there is nothing to paste. It returns the body rows and the
  // foot button (Connect or Reconnect). The broker stores the refresh token
  // encrypted; the page never sees it.
  function oauthRows(c, note) {
    if (!c.oauth || !c.oauth.available) return null;
    if (c.oauth.connected) {
      return { body: [statusLight("ok", "Connected"),
          h("p", { class: "hint" }, "Signed in through the provider. Reconnect if the provider ever refuses the token.")],
        foot: [button("Reconnect", () => connectOAuth(c, note))] };
    }
    return { body: [h("p", { class: "hint" }, "Sign in with the provider; the browser comes back to Falco by itself and this card updates when you return. The refresh token is stored encrypted on this computer."),
        field("Redirect URL",
          input("text", c.oauth.redirect_uri || "", { readonly: true }),
          "When you create the client at the provider, register this exact address as its redirect URI. The login code returns only to this Falco server, never to an address the plugin chooses.")],
      foot: [button("Connect", () => connectOAuth(c, note))] };
  }

  // oauthWatch holds the account ids whose sign-in round trip is being
  // watched, so a second Connect click never starts a second poller.
  const oauthWatch = new Set();

  // connectOAuth opens the provider consent page for the account, then
  // refreshes the list until the browser round trip lands the connection.
  async function connectOAuth(c, note) {
    const r = await api("GET", "/api/instances/" + encodeURIComponent(c.id) + "/oauth/url");
    if (!r.ok) { failIn(note, errMsg(r)); return; }
    const url = r.data && r.data.url;
    if (!url) { failIn(note, "The server returned no sign-in address."); return; }
    window.open(url, "_blank", "noopener");
    toast("Sign in with the provider; this card updates when you come back.");
    watchOAuth(c.id);
  }

  // watchOAuth refreshes the account list until the connection lands or the
  // wait runs out, so the card shows the result of the browser round trip
  // without a manual reload.
  function watchOAuth(id) {
    if (oauthWatch.has(id)) return;
    oauthWatch.add(id);
    const started = Date.now();
    const timer = setInterval(async () => {
      if (S.gone || Date.now() - started > 5 * 60 * 1000) {
        clearInterval(timer);
        oauthWatch.delete(id);
        return;
      }
      await refresh();
      const c = S.data[cfg.list].find((x) => x.id === id);
      if (c && c.oauth && c.oauth.connected) {
        clearInterval(timer);
        oauthWatch.delete(id);
        toast(c.name + " is connected.");
      }
    }, 2000);
  }

  // toolsFacts shows how many tools an account has. The names themselves wait
  // behind a fold, so one long list does not stretch the card.
  function toolsFacts(c) {
    if (!Array.isArray(c.tools)) return settingsFacts([["Tools", "Unavailable"]]);
    if (!c.tools.length) return settingsFacts([["Tools", "None"]]);
    return h("div", { class: "stack" },
      settingsFacts([["Tools", c.tools.length === 1 ? "1 tool" : c.tools.length + " tools"]]),
      h("details", { class: "fold" }, h("summary", {}, "Show the tool names"), h("p", { class: "hint" }, c.tools.join(", "))));
  }

  // removeAccount deletes an account after asking. done runs after a
  // successful removal: the list redraws, or a details page returns to it.
  async function removeAccount(c, note, done) {
    if (!await confirmDialog("Remove " + c.name + "?", "The account, its secrets and its tools are deleted from Falco. " + (cfg.removeNote || ""), "Remove", true)) return;
    const r = await api("DELETE", cfg.url + "/" + encodeURIComponent(c.id));
    if (!r.ok) failIn(note, errMsg(r)); else (done || refresh)();
  }

  // uniqueID keeps an account id free of clashes with existing accounts.
  const uniqueID = (base) => {
    const taken = new Set(S.data[cfg.list].map((c) => c.id));
    let id = base;
    for (let n = 2; taken.has(id); n++) id = base + "-" + n;
    return id;
  };
  // pairOther returns the other half of a pair (for example the receiving account for a sending one)
  // when the plugin names a pair group and nothing of the other plugin exists yet.
  const pairOther = (p) => (p && p.pair_group ? S.data.plugins.find((o) => o.id !== p.id && o.pair_group === p.pair_group && !S.data[cfg.list].some((c) => c.plugin_id === o.id)) : null);

  // checkNew checks a new account's login right away when that needs no input
  // (a receive-only account), so a typo shows up now, not at first use.
  async function checkNew(a) {
    const c = S.data[cfg.list].find((x) => x.id === a.id);
    if (!c || !c.enabled || !c.receive_only) return;
    toast("Added. Checking the connection…");
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test");
    if (S.gone) return;
    await refresh();
    toast(r.ok ? c.name + " is connected." : c.name + ": " + errMsg(r), r.ok ? undefined : "bad");
  }

  Object.assign(S, { refresh, put, levelOptions, levelText, pluginOf, healthPill, healthLine, statusLine,
    test, testByMessage, settingField, invitationRows, oauthRows, connectOAuth, toolsFacts,
    removeAccount, uniqueID, pairOther, checkNew });
  return S;
}

// accountsTab lists the accounts of one adapter as a neat table (one per
// plugin section when the adapter groups them); clicking a row opens the
// account's own page. Each account has an access level (set by you) that
// decides what the agent may do with it; choosing the level is the approval,
// so there is no per-tool review here. The account form is built from the
// settings the chosen plugin declares, so no provider is hard-coded here.
async function accountsTab(box, cfg) {
  const S = await accountsSession(box, cfg);
  if (!S) return;
  // out carries the error of a failed row action, above the tables.
  const out = slotEl();
  // emptyIcon is the icon the page config gives this adapter's empty states.
  const emptyIcon = cfg.icon || "userplus";
  const noPlugin = () => emptyCard("tool", "No " + cfg.noun + " plugin installed", "Install one in the Plugins tab first.", h("a", { class: "btn", href: "#/settings/plugins" }, "Open Plugins"));

  // openAccount navigates to the account's own page.
  const openAccount = (c) => { location.hash = "#/settings/" + cfg.id + "/" + encodeURIComponent(c.id); };
  // addAccount navigates to the add page, optionally with a plugin chosen.
  const addAccount = (pluginId) => { location.hash = "#/settings/" + cfg.id + "/new" + (pluginId ? "?plugin=" + encodeURIComponent(pluginId) : ""); };

  // rowMenu is the one menu of a row: the link to the account's page and the
  // removal, last and confirmed.
  function rowMenu(c) {
    return menuButton("more", "Actions for " + c.name, [
      { label: "Open details", icon: "edit", onclick: () => openAccount(c) },
      { label: "Remove " + cfg.noun, icon: "trash", danger: true, onclick: () => S.removeAccount(c, out) },
    ]);
  }

  // accountTable draws one group of accounts as a neat table; clicking a row
  // opens the account's page. withType adds the Type column, for a list that
  // mixes plugins (a grouped section already names its plugin in its head).
  function accountTable(list, caption, withType) {
    const columns = [{ label: "Name", cls: "main", cell: (c) => c.name }];
    if (withType) columns.push({ label: "Type", cell: (c) => (S.pluginOf(c.plugin_id) || {}).name || "Unknown plugin" });
    columns.push({ label: "Access", cell: (c) => (S.data.access_levels.find((l) => l.name === c.access) || {}).label || c.access });
    columns.push({ label: "Status", cell: (c) => [S.healthPill(c), updatePill(c)] });
    columns.push({ label: "Actions", cls: "actions", cell: (c) => rowMenu(c) });
    return dataTable(columns, list, { caption, onOpen: openAccount, pageSize: SETTINGS_PAGE });
  }

  // render redraws the list: one table, or one table per plugin section.
  const render = () => {
    setSlot(out); // a redraw clears the notice of the action that failed before it
    if (cfg.group) { renderGroups(); return; }
    if (!S.data.plugins.length) { fill(box, h("div", { class: "stack-lg" }, out, noPlugin())); return; }
    const accounts = S.data[cfg.list];
    fill(box, h("div", { class: "stack-lg" }, out, noticeEls(S.notes), h("section", { class: "section" },
      sectionHead(cfg.title, cfg.hint, button("Add " + cfg.article + " " + cfg.noun, () => addAccount(), "primary")),
      accounts.length ? accountTable(accounts, cfg.title || cfg.noun + "s", true)
        : emptyCard(emptyIcon, "No " + cfg.noun + "s yet", cfg.empty, button("Add " + cfg.article + " " + cfg.noun, () => addAccount(), "primary")))));
  };
  // renderGroups shows one section per installed plugin: its own accounts
  // table and its own "Add" button, so each service is set up on its own.
  const renderGroups = () => {
    if (!S.data.plugins.length) { fill(box, h("div", { class: "stack-lg" }, out, noPlugin())); return; }
    fill(box, h("div", { class: "stack-lg" }, out, noticeEls(S.notes.filter((n) => !n.plugin)), S.data.plugins.map((p) => {
      const mine = S.data[cfg.list].filter((c) => c.plugin_id === p.id);
      return h("section", { class: "section", "aria-label": p.name },
        sectionHead(p.name, p.purpose, button("Add " + p.name + " " + cfg.noun, () => addAccount(p.id), "primary")),
        noticeEls(S.notes.filter((n) => n.plugin === p.id)),
        mine.length ? accountTable(mine, p.name, false)
          : emptyCard(emptyIcon, "No " + p.name + " " + cfg.noun + " yet", "Add one to let the agent use this service.", button("Add " + p.name + " " + cfg.noun, () => addAccount(p.id), "primary")));
    })));
  };
  S.onChange = render;
  render();
  return () => { S.gone = true; };
}

// accountPage is one account's own page, #/settings/<tab>/<id>: the account's
// cards — connection settings, sign-in, invitations, tools & stored data.
// #/settings/<tab>/new (optionally ?plugin=<id>) opens the add form instead.
// Removing the account returns to the list.
async function accountPage(box, sub, page, cfg) {
  const S = await accountsSession(box, cfg);
  if (!S) return;
  const back = h("a", { class: "back", href: "#/settings/" + cfg.id }, icon("back"), h("span", {}, "All " + cfg.noun + "s"));
  const [subId, qs] = String(sub == null ? "" : sub).split("?");
  const params = new URLSearchParams(qs || "");
  // The add form wins over the list, unless an account whose id is "new"
  // exists, which stays reachable like any other account.
  if (subId === "new" && !S.data[cfg.list].some((x) => x.id === "new")) {
    S.onChange = () => {}; // the add page redraws itself
    await accountNewPage(box, S, back, { plugin_id: params.get("plugin") || "" });
    return () => { S.gone = true; };
  }
  // render redraws the page: the account's cards, or a notice when it is gone.
  const render = async () => {
    const c = S.data[cfg.list].find((x) => x.id === subId);
    if (!c) {
      fill(box, h("div", { class: "stack-lg" }, back,
        h("p", { class: "notice warn", role: "status" }, "This " + cfg.noun + " does not exist. It may have been removed.")));
      return;
    }
    document.title = c.name + " · " + ((page && page.title) || cfg.noun) + " · Settings · Falco";
    fill(box, h("div", { class: "stack-lg" }, back, noticeEls(S.notes),
      connectionCard(S, c), oauthCard(S, c), invitationsCard(S, c), grantsCard(S, c), await toolsDataCard(S, c)));
  };
  S.onChange = render;
  await render();
  return () => { S.gone = true; };
}

// accountNewPage draws the add form as a page: the type, the name, the
// settings the chosen plugin declares (each with its help tooltip), the access
// level and the trust confirmation. When the chosen plugin names a pair group
// and the other half is not set up yet, saving step 1 continues in page with
// step 2, the shared login filled in and a "Skip for now" way out.
async function accountNewPage(box, S, back, pre) {
  const cfg = S.cfg;
  pre = pre && pre.plugin_id ? pre : {};
  const fixed = pre.plugin_id ? S.pluginOf(pre.plugin_id) : null;
  if (pre.plugin_id && !fixed) { location.hash = "#/settings/" + cfg.id + "/new"; return; }
  document.title = (pre.step ? "Step 2 of 2 · " : "New ") + cfg.noun + " · " + cfg.title + " · Settings · Falco";
  const nm = input("text", pre.name || "", { maxlength: 60 });
  const levelHint = h("span", {}, S.levelText(S.data.default_access));
  const sel = select(S.levelOptions(), S.data.default_access, (v) => { levelHint.textContent = S.levelText(v); }, "Access level");
  const plug = select(S.data.plugins.map((p) => ({ value: p.id, label: p.name })), pre.plugin_id || S.data.plugins[0].id, () => buildFields(), "Type");
  const fieldBox = h("div", { class: "stack" });
  const trust = trustBox("");
  let fields = [];
  const urlValue = () => { const f = fields.find((x) => x.type === "url"); return f ? String(f.read()) : ""; };
  function upd() {
    trust.set("I trust " + (hostOf(urlValue()) || "this server") + " with my " + cfg.noun + " login and data.");
  }
  const out = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, "");
  // saveText names the button for the chosen plugin: saving continues into the
  // other half of a pair when the plugin names one and it is not set up yet.
  function saveText() {
    const two = !pre.step && !!S.pairOther(S.pluginOf(plug.value));
    return pre.step ? "Add and finish" : two ? "Add and continue" : "Add " + cfg.noun;
  }
  function buildFields() {
    const p = S.pluginOf(plug.value);
    fields = p.settings.map((st) => S.settingField(st, st.type === "secret" ? null : (pre.settings || {})[st.name]));
    fieldBox.replaceChildren(...fields.map((x) => x.el));
    fields.filter((x) => x.type === "url").forEach((x) => x.el.querySelector("input").addEventListener("input", upd));
    save.textContent = saveText();
    upd();
  }
  buildFields();
  const form = h("form", { class: "stack-lg" },
    card({ title: pre.step ? "Step 2 of 2: " + (fixed ? fixed.name : cfg.noun) : "New " + cfg.noun,
      body: [
        pre.step ? h("p", { class: "notice info", role: "status" }, "Your login is filled in. Add the server details to finish, or skip for now and set the other half up later.") : null,
        field("Name", nm),
        fixed ? settingsFacts([["Type", fixed.name]]) : S.data.plugins.length > 1 ? field("Type", plug.el) : null,
        fieldBox,
        field("Access level", sel.el, { hint: levelHint, help: "What the agent may do with this account. Choosing the level is the approval." }),
        trust.el, out],
      foot: [pre.step ? button("Skip for now", () => { location.hash = "#/settings/" + cfg.id; }, "ghost") : null,
        h("span", { class: "spacer" }), save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
    const settings = {};
    fields.forEach((x) => { const v = x.read(); if (v !== "" && v != null) settings[x.name] = v; });
    const addr = urlValue();
    const newId = S.uniqueID(slugify(nm.value) || cfg.noun);
    const r = await busy(save, "Adding…", () => api("POST", cfg.url, {
      id: newId, name: nm.value.trim(), plugin_id: plug.value, settings,
      access: sel.value, approve: true, allow_insecure_http: addr.startsWith("http://"), allow_private_network: privateHost(hostOf(addr)) }));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    const added = { id: newId, plugin_id: plug.value, name: nm.value.trim(), settings };
    toast("Added.");
    await S.refresh();
    await S.checkNew(added);
    // Continue into the other half of a pair when the plugin names one and
    // nothing of the other plugin is set up yet. Only settings the plugin
    // marks shared (such as the login) are copied.
    const mine = S.pluginOf(added.plugin_id);
    const other = pre.step ? null : S.pairOther(mine);
    if (other) {
      const shared = {};
      other.settings.forEach((st) => {
        const mineSt = mine.settings.find((x) => x.name === st.name && x.type === st.type);
        if (st.shared && mineSt && mineSt.shared && added.settings[st.name] != null) shared[st.name] = added.settings[st.name];
      });
      await accountNewPage(box, S, back, { plugin_id: other.id, name: other.name, settings: shared, step: 2 });
      return;
    }
    location.hash = "#/settings/" + cfg.id;
  });
  fill(box, h("div", { class: "stack-lg" }, back, form));
}

// connectionCard is the account's connection card: status in the head, the
// health line, the Enabled switch (which saves as soon as it moves), and the
// inline editable name, access level and plugin-declared settings in one form
// with Save changes in the foot. The trust confirmation appears only when a
// connection setting changed, because the login goes to whatever server is
// saved. Remove sits far left; Check now (or Send a test) runs beside Save.
function connectionCard(S, c) {
  const cfg = S.cfg;
  const p = S.pluginOf(c.plugin_id);
  const note = slotEl();
  const out = slotEl();
  const statusSlot = slotEl();
  setSlot(statusSlot, S.statusLine(c));
  const en = switchEl("Enabled", c.enabled, async (v) => {
    const r = await S.put(c, { enabled: v });
    if (!r.ok) { failIn(note, errMsg(r)); return false; }
    S.refresh();
  }, ["Off", "On"]);
  const nm = input("text", c.name, { maxlength: 100 });
  const levelHint = h("span", {}, S.levelText(c.access));
  const sel = select(S.levelOptions(), c.access, (v) => { levelHint.textContent = S.levelText(v); }, "Access level for " + c.name);
  // The plugin's declared settings as inline fields. Secrets start empty and
  // keep their stored value unless something is typed.
  const fields = (p ? p.settings : []).map((st) => S.settingField(st, st.type === "secret" ? (c.configured_secrets || []).includes(st.name) : c.settings[st.name]));
  const first = fields.map((x) => (x.secret ? "" : String(x.read())));
  // The trust confirmation appears only when a connection setting changed.
  const trust = trustBox("I trust this server with my " + cfg.noun + " login and data.");
  const changed = () => fields.some((x, i) => (x.secret ? x.read() !== "" : String(x.read()) !== first[i]));
  const syncTrust = () => { trust.el.hidden = !changed(); };
  // Any interaction inside a field re-checks whether the settings changed: a
  // select picks on mousedown, so its click is seen after the value moved.
  fields.forEach((x) => {
    x.el.addEventListener("input", syncTrust);
    x.el.addEventListener("change", syncTrust);
    x.el.addEventListener("click", () => setTimeout(syncTrust, 0));
  });
  syncTrust();
  const byMessage = cfg.testPrompt && !c.receive_only;
  const checkBtn = c.enabled && !cfg.checkUnavailable
    ? button(byMessage ? "Send a test" : "Check now", () => (byMessage ? S.testByMessage(c, statusSlot, note) : S.test(c, statusSlot, note)))
    : null;
  const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
  const form = h("form", {},
    card({ title: c.name, status: S.healthPill(c),
      body: [note, statusSlot, out,
        settingRow("Enabled", null, en.el, "Turn off to stop the agent using this account."),
        field("Name", nm, { help: "Only the label changes. The agent's tool names stay the same." }),
        field("Access level", sel.el, { hint: levelHint, help: "What the agent may do with this account. Choosing the level is the approval." }),
        ...fields.map((x) => x.el),
        fields.length ? h("p", { class: "hint" }, "Secrets are stored on this computer and never shown. Leave a secret empty to keep it.") : null,
        trust.el],
      foot: [button("Remove", () => S.removeAccount(c, note, () => { location.hash = "#/settings/" + cfg.id; }), "ghost danger"), h("span", { class: "spacer" }),
        c.update ? button("Update", () => openUpdateReview(c.id), "", { "aria-label": "Review the update for " + c.name }) : null,
        checkBtn,
        save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    setSlot(out);
    const body = {};
    if (nm.value.trim() && nm.value.trim() !== c.name) body.name = nm.value.trim();
    if (sel.value !== c.access) body.access = sel.value;
    if (changed()) {
      if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this server.")); return; }
      const settings = {};
      fields.forEach((x) => {
        const v = x.read();
        if (x.secret) { if (v !== "") settings[x.name] = v; return; }
        settings[x.name] = v;
      });
      body.settings = settings;
      const urlField = fields.find((x) => x.type === "url");
      if (urlField) {
        const addr = String(urlField.read());
        body.allow_insecure_http = addr.startsWith("http://");
        body.allow_private_network = privateHost(hostOf(addr));
      }
    }
    if (!Object.keys(body).length) { toast("Nothing changed."); return; }
    const r = await busy(save, "Saving…", () => S.put(c, body));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    toast("Saved. Run a check to confirm it works.");
    S.refresh();
  });
  return form;
}

// oauthCard is the sign-in card of an account whose plugin uses the core OAuth
// broker, with its own foot: Connect or Reconnect, and Finish connection as
// the primary while a sign-in is unfinished. Null when the account has no
// OAuth sign-in.
function oauthCard(S, c) {
  if (!c.oauth || !c.oauth.available) return null;
  const note = slotEl();
  const built = S.oauthRows(c, note);
  if (!built) return null;
  return card({ title: "Sign-in", body: [note, ...built.body], foot: built.foot });
}

// invitationsCard is the invitations card of an account that has them: the
// invite switch, the mail account, the server mode and the refresh interval,
// each saving as soon as it moves, plus the held actions with their confirmed
// Discard. Null when the account has no invitations.
function invitationsCard(S, c) {
  if (!c.invitations) return null;
  const note = slotEl();
  const rows = S.invitationRows(c, note);
  if (!rows.length) return null;
  return card({ title: "Invitations", body: [note, ...rows] });
}

// grantsCard is the approved-addresses card of a reading account: every
// address or site the owner approved, with a confirmed Revoke per row. Null
// when the account view carries no grants (only reading accounts do).
function grantsCard(S, c) {
  if (!Array.isArray(c.grants)) return null;
  const note = slotEl();
  const rows = c.grants.map((g) => h("div", { class: "tool-row" },
    h("div", {},
      h("div", {}, g.scope === "host" ? "Whole site" : "This page"),
      h("div", { class: "hint" }, g.scope === "host" ? g.scheme + "://" + g.host + (g.port && !((g.scheme === "https" && g.port === 443) || (g.scheme === "http" && g.port === 80)) ? ":" + g.port : "") + " — any page" : (g.scheme + "://" + g.host + (g.path || "/") + (g.query ? "?" + g.query : "")))),
    button("Revoke", async () => {
      const noun = g.scope === "host" ? "this whole site" : "this page";
      if (!await confirmDialog("Revoke " + noun + "?", "The agent can no longer read " + noun + " without asking again. Stored pages stay searchable.", "Revoke", true)) return;
      const r = await api("DELETE", "/api/reading/" + encodeURIComponent(c.id) + "/grants", g);
      if (!r.ok) { failIn(note, errMsg(r)); return; }
      toast("Revoked.");
      if (S.onChange) S.onChange();
    }, "ghost danger")));
  return card({ title: "Approved addresses",
    body: [
      note,
      c.grants.length ? h("div", { class: "stack" }, rows) :
        h("p", { class: "hint" }, "Nothing approved yet. Addresses the agent asks to read wait on the Review page; approving one adds it here."),
    ] });
}

// toolsDataCard is the tools & stored data card: the account's tools behind a
// fold and, when the plugin declares records, the data facts with Clear data
// far left in the card's own foot. Null when the account has neither.
async function toolsDataCard(S, c) {
  const hasTools = Array.isArray(c.tools);
  const data = await dataPanel(c.id, c.name);
  if (!hasTools && !data) return null;
  return card({ title: "Tools & stored data",
    body: [hasTools ? S.toolsFacts(c) : null, data ? data.body : null],
    foot: data ? data.foot : null });
}
