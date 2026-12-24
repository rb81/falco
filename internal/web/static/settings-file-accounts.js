// Falco web UI: the file accounts page. An account is made by choosing a type
// (any installed plugin that uses the file adapter), filling in the settings
// that plugin declares, testing the connection and saving — on the account's
// own page (#/settings/file-accounts/new to add, #/settings/file-accounts/<id>
// to edit), not in a modal. After that the account can be switched on or off,
// checked, reconfigured or removed from its card in the list. No plugin or
// vendor is named in this file.
"use strict";

// fileAccountsSession loads the file accounts and the helpers both the list
// (fileAccountsTab) and the add/edit page (fileAccountPage) draw with.
// S.onChange runs after every successful change, so the open page redraws.
// S.pageNote carries a failed reload and sits at the top of the list.
async function fileAccountsSession(box, page) {
  const url = "/api/file-accounts";
  const S = { page, url, data: null, notes: page.notices || [], gone: false, onChange: () => {}, pageNote: slotEl() };
  const d = await loadOr(box, url);
  if (!d) return null;
  S.data = d;

  // refresh reloads the accounts and the adapter's notices, which may change
  // with them. A failed reload keeps the current list on screen and reports
  // the problem in the page note, with Retry, instead of blanking the page.
  // It returns whether the reload succeeded.
  S.refresh = async () => {
    const [r, n] = await Promise.all([api("GET", url), adapterNotices(page.id)]);
    if (S.gone) return false;
    if (!r.ok) {
      setSlot(S.pageNote, h("div", { class: "notice bad", role: "alert" },
        h("div", {}, h("strong", {}, "Could not refresh the list"), h("p", {}, errMsg(r))),
        h("div", { class: "row" }, button("Retry", S.refresh, "small"))));
      return false;
    }
    S.data = r.data;
    S.notes = n;
    setSlot(S.pageNote);
    S.onChange();
    return true;
  };
  S.pluginOf = (id) => S.data.plugins.find((p) => p.id === id);
  S.levelOptions = () => S.data.access_levels.map((l) => ({ value: l.name, label: l.label }));
  S.levelText = (name) => (S.data.access_levels.find((l) => l.name === name) || {}).description || "";
  S.put = (c, body) => api("PUT", url + "/" + encodeURIComponent(c.id), body);

  // statusPill is the account's state in the card head.
  S.statusPill = (c) => {
    if (!c.enabled) return pill("Off");
    const state = (c.health || {}).state;
    if (state === "ok") return pill("Connected", "ok");
    if (state === "error") return pill("Cannot connect", "bad");
    return pill("Not checked", "warn");
  };

  // settingField builds one input for a declared plugin setting. Secrets start
  // empty; for a secret, current is not a value but the state of the stored
  // secret: true when one is saved, false when the account has none yet, and
  // null while a new account is being added.
  S.settingField = function (st, current) {
    const optional = st.required || /\(optional\)/i.test(st.label) ? "" : " (optional)";
    if ((st.type === "select" || st.type === "enum") && st.options && st.options.length) {
      const sel = select(st.options.map((o) => ({ value: o, label: o })), current || st.default || st.options[0], null, st.label);
      return { el: field(st.label, sel.el, st.help), read: () => sel.value, name: st.name, type: st.type };
    }
    if (st.type === "integer" || st.type === "number") {
      const num = input("text", current != null ? String(current) : st.default != null ? String(st.default) : "", { autocomplete: "off", inputmode: "numeric" });
      return { el: field(st.label + optional, num, st.help), read: () => (num.value.trim() === "" ? "" : Number(num.value.trim())), name: st.name, type: st.type };
    }
    const secret = st.type === "secret";
    const initial = secret ? "" : current == null ? (st.default == null ? "" : String(st.default)) : String(current);
    const inp = input(secret ? "password" : "text", initial, st.type === "url"
      // A text box, not type=url: the browser would refuse a bare host such as "files.example.com" before Falco could add https://.
      ? { autocomplete: "off", inputmode: "url", spellcheck: "false" } : { autocomplete: secret ? "new-password" : "off" });
    // The hint words the real state of a secret, so a user never believes a
    // key is stored when it is not.
    const hint = secret
      ? current === true ? "Saved. Leave empty to keep it." : current === false ? "No secret is stored yet." : st.help
      : st.help;
    return { el: field(st.label + optional, inp, hint), read: () => inp.value.trim(), name: st.name, type: st.type };
  };

  // uniqueID keeps a new account id free of clashes with existing accounts.
  S.uniqueID = (base) => {
    const taken = new Set(S.data["file-accounts"].map((c) => c.id));
    let id = base;
    for (let n = 2; taken.has(id); n++) id = base + "-" + n;
    return id;
  };

  // removeAccount deletes an account after asking.
  S.removeAccount = async (c, note) => {
    if (!await confirmDialog("Remove " + c.name + "?", "The account, its secrets and its tools are deleted from Falco. " + (page.remove_note || ""), "Remove", true)) return;
    const r = await api("DELETE", url + "/" + encodeURIComponent(c.id));
    if (!r.ok) failIn(note, errMsg(r)); else S.refresh();
  };

  // check runs the account's connection check and reloads the page, so the
  // pill and the health line show the result. A failure also shows as a toast.
  S.check = async (c, note) => {
    setSlot(note, statusLight("busy", "Checking…"));
    const r = await api("POST", url + "/" + encodeURIComponent(c.id) + "/test");
    // A failed reload keeps the list and says so in the page note; the busy
    // light must not stay up when there is no redraw to clear it.
    if (!await S.refresh()) setSlot(note);
    if (!r.ok) toast(c.name + ": " + errMsg(r), "bad");
  };

  return S;
}

// fileAccountsTab draws the page body into box. page is the adapter's page description.
async function fileAccountsTab(box, page) {
  const S = await fileAccountsSession(box, page);
  if (!S) return;
  const tabId = (page && page.id) || "file-accounts";

  // openForm navigates to the account's form page: the add form (account is
  // null) or the edit form of one account.
  const openForm = (c) => { location.hash = "#/settings/" + tabId + "/" + (c ? encodeURIComponent(c.id) : "new"); };

  // accountCard is one account: status in the head, switch and access level in the body,
  // Remove far left, Check now and Edit last in the foot.
  function accountCard(c) {
    const note = slotEl();
    const p = S.pluginOf(c.plugin_id);
    // The card's facts: the plugin's name (a human word when it is unknown) and
    // the first filled-in non-secret setting, under its own declared label.
    const shown = (p ? p.settings : []).filter((st) => st.type !== "secret" && c.settings[st.name] != null && c.settings[st.name] !== "");
    const first = shown.map((st) => ({ label: st.label, value: st.type === "url" ? hostOf(c.settings[st.name]) : String(c.settings[st.name]) })).filter((x) => x.value)[0];
    const en = switchEl("Enabled", c.enabled, async (v) => {
      const r = await S.put(c, { enabled: v });
      if (!r.ok) { failIn(note, errMsg(r)); return false; }
      S.refresh();
    }, ["Off", "On"]);
    const hint = h("span", {}, S.levelText(c.access));
    const sel = select(S.levelOptions(), c.access, async (v) => {
      const r = await S.put(c, { access: v });
      if (!r.ok) { sel.value = c.access; failIn(note, errMsg(r)); return; }
      S.refresh();
    }, "Access level for " + c.name);
    const hl = c.health || {};
    return card({
      title: c.name, status: S.statusPill(c),
      body: [note,
        settingsFacts([["Type", p ? p.name : "Unknown plugin"]].concat(first ? [[first.label, first.value]] : [])),
        c.enabled && hl.state === "error" ? statusLight("bad", hl.detail || "The last check failed. Edit the account and test the connection.") : null,
        settingRow("Enabled", "Turn off to stop the agent using this account.", en.el),
        field("Access level", sel.el, hint)],
      foot: [button("Remove", () => S.removeAccount(c, note), "ghost danger"), h("span", { class: "spacer" }),
        c.enabled && !page.check_unavailable ? button("Check now", () => S.check(c, note), null, { "aria-label": "Check the connection of " + c.name }) : null,
        button("Edit", () => openForm(c), "primary", { "aria-label": "Edit " + c.name })],
    });
  }

  const noPlugin = () => emptyCard("tool", "No file plugin installed", "Install a file plugin in the Plugins tab first.", h("a", { class: "btn", href: "#/settings/plugins" }, "Open Plugins"));

  // render redraws the list of account cards.
  const render = () => {
    if (!S.data.plugins.length) { fill(box, h("div", { class: "stack-lg" }, S.pageNote, noPlugin())); return; }
    const accounts = S.data["file-accounts"];
    fill(box, h("div", { class: "stack-lg" }, S.pageNote, noticeEls(S.notes), h("section", { class: "section" },
      sectionHead(page.heading, page.hint, button("Add a file account", () => openForm(null))),
      accounts.length ? h("div", { class: "stack" }, accounts.map(accountCard))
        : emptyCard("fileAccounts", "No file accounts yet", page.empty, button("Add a file account", () => openForm(null))))));
  };
  S.onChange = render;
  render();
  return () => { S.gone = true; };
}

// fileAccountPage is the add/edit form of a file account as its own page,
// #/settings/file-accounts/new (add) or #/settings/file-accounts/<id> (edit),
// instead of a modal. Saving or leaving returns to the list.
async function fileAccountPage(box, sub, page) {
  const S = await fileAccountsSession(box, page);
  if (!S) return;
  const tabId = (page && page.id) || "file-accounts";
  const back = h("a", { class: "back", href: "#/settings/" + tabId }, icon("back"), h("span", {}, "All file accounts"));
  // An account whose id is "new" wins over the add form, so it stays reachable.
  const account = S.data["file-accounts"].find((x) => x.id === sub) || null;
  if (!account && sub !== "new") {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "This file account does not exist. It may have been removed.")));
    return;
  }
  document.title = (account ? account.name : "New file account") + " · " + ((page && page.title) || "File accounts") + " · Settings · Falco";
  accountFormPage(box, S, back, account);
}

// accountFormPage draws the add (account is null) or edit form as a page: the
// same fields the old dialog held, with the back link as Cancel. It tests the
// connection on request, asks the owner to confirm a new server fingerprint,
// and saves; saving returns to the list.
function accountFormPage(box, S, back, account) {
  const page = S.page;
  const editing = !!account;
  // backToList returns to the account list after a save.
  const backToList = () => { location.hash = "#/settings/" + ((page && page.id) || "file-accounts"); };
  const out = slotEl();
  const result = slotEl();
  const ident = slotEl();
  const confirm = checkbox("This fingerprint matches my server.", false);
  let needed = "";
  const nm = input("text", editing ? account.name : "", { maxlength: 60 });
  const plug = select(S.data.plugins.map((p) => ({ value: p.id, label: p.name })), editing ? account.plugin_id : S.data.plugins[0].id, () => build(), "Type");
  const level = select(S.levelOptions(), editing ? account.access : S.data.default_access, () => { levelHint.textContent = S.levelText(level.value); }, "Access level");
  const levelHint = h("span", {}, S.levelText(editing ? account.access : S.data.default_access));
  const fieldBox = h("div", { class: "stack" });
  let fields = [];
  let first = [];
  // build draws the settings the chosen plugin declares.
  function build() {
    const p = S.pluginOf(plug.value);
    const current = editing ? account.settings : {};
    // A secret field gets the real state of the stored secret (from
    // configured_secrets), never just "editing", so its hint is true.
    fields = p.settings.map((st) => S.settingField(st, st.type === "secret"
      ? editing ? (account.configured_secrets || []).includes(st.name) : null
      : current[st.name]));
    first = fields.map((x) => (x.type === "secret" ? "" : String(x.read())));
    fieldBox.replaceChildren(...fields.map((x) => x.el));
    needed = "";
    setSlot(result);
    setSlot(ident);
  }
  build();
  // typed gathers the settings; empty optional values are left out.
  const typed = () => {
    const settings = {};
    fields.forEach((x) => { const v = x.read(); if (v !== "" && v != null) settings[x.name] = v; });
    return settings;
  };
  // changed reports whether an edit alters anything that needs a new connection.
  const changed = () => fields.some((x, i) => (x.type === "secret" ? x.read() !== "" : String(x.read()) !== first[i]));
  // identity returns the confirmed fingerprint, or null when it is still waiting for the checkbox.
  const identity = () => {
    if (!needed) return "";
    if (!confirm.box.checked) { setSlot(out, errorNote("Check the fingerprint and tick the box to continue.")); return null; }
    return needed;
  };
  // askIdentity shows the fingerprint the server presented for the owner to confirm.
  const askIdentity = (d) => {
    needed = d.identity;
    confirm.box.checked = false;
    const facts = settingsFacts([["Server", d.host + ":" + d.port], ["Fingerprint", d.identity]]);
    // The fingerprint sits in mono so similar characters stay distinguishable.
    facts.lastElementChild.classList.add("mono");
    setSlot(ident, h("p", { class: "notice warn", role: "status" },
      "This is the first connection to " + d.host + ":" + d.port + ". Make sure the fingerprint below is your server's before you continue." +
      (d.non_atomic_mutations ? " This kind of server cannot protect a file from another device changing it while Falco edits it." : "")),
    facts, confirm.el);
  };
  const test = button("Test connection", async () => {
    setSlot(out);
    const id = identity();
    if (id === null) return;
    setSlot(result, statusLight("busy", "Testing…"));
    const r = await api("POST", S.url + "/test-connection", { plugin_id: plug.value, id: editing ? account.id : "", settings: typed(), confirm_identity: id });
    if (r.ok) { setSlot(result, statusLight("ok", "Connected. You can save now.")); return; }
    setSlot(result);
    if (r.status === 409 && r.data && r.data.identity_required) { askIdentity(r.data); return; }
    setSlot(out, errorNote(errMsg(r)));
  });
  const save = h("button", { type: "submit", class: "btn primary" }, editing ? "Save" : "Add account");
  const form = h("form", {},
    card({ title: editing ? "Edit " + account.name : "Add a file account",
      hint: editing ? "Change what you need and save. Test the connection first if the server details changed." : "Choose the type, fill in the settings it declares and test the connection before saving.",
      body: [
        field("Name", nm),
        editing ? settingsFacts([["Type", (S.pluginOf(account.plugin_id) || {}).name || "Unknown plugin"]]) : field("Type", plug.el, "Provided by an installed file plugin."),
        fieldBox,
        field("Access level", level.el, levelHint),
        h("p", { class: "hint" }, "Secrets are stored on this computer and never shown."),
        ident, result, out],
      foot: [test, save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    setSlot(out);
    const name = nm.value.trim();
    if (!name) { setSlot(out, errorNote("Give the account a name.")); return; }
    const id = identity();
    if (id === null) return;
    let r;
    if (editing) {
      const patch = {};
      if (name !== account.name) patch.name = name;
      if (level.value !== account.access) patch.access = level.value;
      if (changed()) { patch.settings = typed(); patch.confirm_identity = id; }
      if (!Object.keys(patch).length) { backToList(); return; }
      r = await busy(save, "Saving…", () => S.put(account, patch));
    } else {
      const newId = S.uniqueID(slugify(name));
      r = await busy(save, "Connecting…", () => api("POST", S.url, { id: newId, name, plugin_id: plug.value, settings: typed(), access: level.value, confirm_identity: id }));
    }
    if (r.ok) { toast(editing ? "Saved." : "File account added."); backToList(); return; }
    if (r.status === 409 && r.data && r.data.identity_required) { askIdentity(r.data); return; }
    setSlot(out, errorNote(errMsg(r)));
  });
  fill(box, h("div", { class: "stack-lg" }, back, form));
}
