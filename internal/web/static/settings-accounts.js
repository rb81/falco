// Falco web UI: the account list page. Any adapter whose page layout is
// "accounts" (calendars and channels today) is drawn here, from the page the
// server describes in GET /api/adapters and the settings each plugin declares.
// No adapter or plugin is named in this file.
"use strict";

// accountsTab lists accounts of one adapter. Each account has an access level (set by
// you) that decides what the agent may do with it; choosing the level is the
// approval, so there is no per-tool review here. The account form is built from
// the settings the chosen plugin declares, so no provider is hard-coded here.
async function accountsTab(box, cfg) {
  let data = await loadOr(box, cfg.url);
  if (!data) return;
  let gone = false;
  let notes = cfg.notices || [];
  const checkErrors = new Map();

  // refresh reloads the accounts and the adapter's notices, which may change with them.
  const refresh = async () => {
    const [d, n] = await Promise.all([loadOr(box, cfg.url), adapterNotices(cfg.id)]);
    if (d && !gone) { data = d; notes = n; render(); }
  };
  const levelOptions = () => data.access_levels.map((l) => ({ value: l.name, label: l.label }));
  const levelText = (name) => (data.access_levels.find((l) => l.name === name) || {}).description || "";
  const pluginOf = (id) => data.plugins.find((p) => p.id === id);
  const noPlugin = () => emptyCard("tool", "No " + cfg.noun + " plugin installed", "Install one in the Plugins tab first.", h("a", { class: "btn", href: "#/settings/plugins" }, "Open Plugins"));

  // healthPill is the status pill in an account's card head.
  const healthPill = (c) => {
    if (!c.enabled) return pill("Off");
    const hl = c.health || {};
    if (cfg.id === "file-accounts") {
      if (cfg.checkUnavailable) return pill("Not checked", "warn");
      if (hl.state === "ok") return pill("Last check passed", "ok");
      if (hl.state === "error") return pill("Last check failed", "bad");
      return pill("Not checked", "warn");
    }
    if (hl.state === "ok") return pill("Connected", "ok");
    if (hl.state === "error") return pill("Cannot connect", "bad");
    return pill("Not checked", "warn");
  };
  // healthLine is the body line with the last check: when it ran, or why it failed.
  const healthLine = (c) => {
    if (!c.enabled) return null;
    const hl = c.health || {};
    const when = hl.checked_at ? "Last checked " + relTime(hl.checked_at) : "";
    if (cfg.id === "file-accounts") {
      if (cfg.checkUnavailable) return h("p", { class: "hint" }, "Connection checks are unavailable.");
      if (hl.state === "ok" || hl.state === "error") {
        return h("p", { class: "hint" }, (when || "Previously checked") + ". Settings or access may have changed since.");
      }
      return h("p", { class: "hint" }, "Not checked for the current settings. Run a check.");
    }
    if (hl.state === "ok") return h("p", { class: "hint" }, when || "Connected");
    if (hl.state === "error") return statusLight("bad", (hl.detail || "Cannot connect") + (when ? " · " + when : ""));
    return h("p", { class: "hint" }, "Never checked. Run a check.");
  };

  const render = () => {
    if (cfg.group) { renderGroups(); return; }
    if (!data.plugins.length) { fill(box, noPlugin()); return; }
    const add = () => addAccount();
    const accounts = data[cfg.list];
    fill(box, h("div", { class: "stack-lg" }, noticeEls(notes), h("section", { class: "section" },
      sectionHead(cfg.title, cfg.hint, button("Add " + cfg.article + " " + cfg.noun, add)),
      accounts.length ? h("div", { class: "stack" }, accounts.map(accountCard))
        : emptyCard("tasks", "No " + cfg.noun + "s yet", cfg.empty, button("Add " + cfg.article + " " + cfg.noun, add)))));
  };
  // renderGroups shows one section per installed plugin: its own accounts and
  // its own "Add" button, so each service is set up on its own.
  const renderGroups = () => {
    if (!data.plugins.length) { fill(box, noPlugin()); return; }
    fill(box, h("div", { class: "stack-lg" }, noticeEls(notes.filter((n) => !n.plugin)), data.plugins.map((p) => {
      const mine = data[cfg.list].filter((c) => c.plugin_id === p.id);
      const add = () => addAccount({ plugin_id: p.id, name: p.name });
      return h("section", { class: "section", "aria-label": p.name },
        sectionHead(p.name, p.purpose, button("Add " + p.name + " account", add)),
        noticeEls(notes.filter((n) => n.plugin === p.id)),
        mine.length ? h("div", { class: "stack" }, mine.map(accountCard))
          : emptyCard("mail", "No " + p.name + " account yet", "Add one to let the agent use this service.", button("Add " + p.name + " account", add)));
    })));
  };
  const put = (c, body) => api("PUT", cfg.url + "/" + encodeURIComponent(c.id), body);

  // test checks the login and updates the account's status.
  async function test(c, slot) {
    setSlot(slot, statusLight("busy", "Checking…"));
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test");
    if (gone) return;
    if (cfg.id === "file-accounts") {
      if (r.ok) checkErrors.delete(c.id); else checkErrors.set(c.id, errMsg(r));
      await refresh();
      if (r.ok) { toast("File account check passed."); return; }
      if (r.status === 409 && r.data && r.data.review_required && await reviewFileEndpoint(c, null, true)) {
        checkErrors.delete(c.id);
        await refresh();
      }
      return;
    }
    await refresh();
    if (!r.ok) toast(c.name + ": " + errMsg(r), "bad");
  }

  // testByMessage asks for an address, sends one test message to it and updates the status.
  async function testByMessage(c, slot) {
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
    if (gone) return;
    await refresh();
    toast(r.ok ? "Test sent to " + to + "." : c.name + ": " + errMsg(r), r.ok ? undefined : "bad");
  }

  // settingField builds one input for a declared plugin setting.
  function settingField(st, current) {
    if ((st.type === "select" || st.type === "enum") && st.options && st.options.length) {
      const sel = select(st.options.map((o) => ({ value: o, label: o })), current || st.default || st.options[0], null, st.label);
      return { el: field(st.label, sel.el, st.help), read: () => sel.value, name: st.name };
    }
    if (st.type === "integer" || st.type === "number") {
      const num = input("text", current != null ? String(current) : st.default != null ? String(st.default) : "", { autocomplete: "off", inputmode: "numeric" });
      return { el: field(st.label + (st.required ? "" : " (optional)"), num, st.help), read: () => (num.value.trim() === "" ? "" : Number(num.value.trim())), name: st.name };
    }
    const secret = st.type === "secret";
    const type = secret ? "password" : st.type === "url" ? "url" : "text";
    const inp = input(type, secret ? String(current || "") : (current == null ? (st.default == null ? "" : String(st.default)) : String(current)), { autocomplete: secret ? "new-password" : "off" });
    return { el: field(st.label + (st.required ? "" : " (optional)"), inp, st.help), read: () => inp.value.trim(), secret, name: st.name };
  }

  // accountCard is one account: status in the head; switch, access level and
  // tools in the body; actions in the foot (Remove far left, main action last).
  function accountCard(c) {
    const slot = slotEl();
    setSlot(slot, healthLine(c), c.receive_error ? h("p", { class: "notice warn", role: "status" }, "Receiving failed: " + c.receive_error) : null);
    const note = slotEl();
    if (checkErrors.has(c.id)) failIn(note, checkErrors.get(c.id));
    const endpointRisk = slotEl();
    if (cfg.id === "file-accounts" && c.enabled) {
      api("GET", cfg.url + "/" + encodeURIComponent(c.id) + "/endpoint-review").then((result) => {
        if (result.ok) setSlot(endpointRisk, fileEndpointRiskNotice(result.data));
      });
    }
    const en = switchEl("Enabled", c.enabled, async (v) => {
      const r = await put(c, { enabled: v });
      if (!r.ok) { failIn(note, errMsg(r)); return false; }
      refresh();
    }, ["Off", "On"]);
    const sel = select(levelOptions(), c.access, async (v) => {
      const r = await put(c, { access: v });
      if (!r.ok) { sel.value = c.access; failIn(note, errMsg(r)); return; }
      refresh();
    }, "Access level for " + c.name);
    const p = pluginOf(c.plugin_id);
    const shown = (p ? p.settings : []).filter((st) => st.type !== "secret" && c.settings[st.name] != null && c.settings[st.name] !== "");
    const detail = [].concat(shown.map((st) => st.type === "url" ? hostOf(c.settings[st.name]) : String(c.settings[st.name]))).filter(Boolean).join(" · ");
    const byMessage = cfg.testPrompt && !c.receive_only;
    const revoke = cfg.id === "file-accounts" ? button("Revoke endpoint approval", async () => {
      if (await revokeFileEndpoint(c, note, revoke)) await refresh();
    }, "ghost danger", { "aria-label": "Revoke endpoint approval for " + c.name }) : null;
    return card({
      title: c.name, hint: detail, status: healthPill(c),
      body: [note, slot, endpointRisk, settingRow("Enabled", cfg.id === "file-accounts" ? "Turn off to stop both you and the agent using this account." : "Turn off to stop the agent using this account.", en.el),
        field(cfg.id === "file-accounts" ? "What you and the agent may do" : "What the agent may do", sel.el, levelText(c.access)),
        cfg.id === "file-accounts" && !cfg.checkUnavailable ? h("p", { class: "hint" }, "A check tests basic access without changing files; it may not cover every operation.") : null,
        revoke,
        settingsFacts([["Tools", !Array.isArray(c.tools) ? "Unavailable" : c.tools.length ? c.tools.join(", ") : "None"]]), dataPanel(c.id, c.name)],
      foot: [button("Remove", () => removeAccount(c, note), "ghost danger"), h("span", { class: "spacer" }),
        c.update ? button("Update", () => updateInstance(c, refresh, note), "", { "aria-label": "Review the update for " + c.name }) : null,
        button("Rename", () => renameAccount(c, note)),
        p && p.settings.length ? button("Edit settings", () => editSettings(c, p, note)) : null,
        cfg.id === "file-accounts" && c.enabled ? button("Review endpoint", () => reviewFileEndpoint(c, note), "", { "aria-label": "Review endpoint for " + c.name }) : null,
        c.enabled && !cfg.checkUnavailable ? button(byMessage ? "Send a test" : "Check now", () => (byMessage ? testByMessage(c, slot) : test(c, slot)), "primary") : null],
    });
  }

  // editSettings changes any saved setting of an account, such as the server,
  // port or connection security. Secret fields start empty and keep their
  // stored value unless something is typed. Changing a setting needs the same
  // trust confirmation as adding the account, because the login is sent to
  // whatever server is saved.
  async function editSettings(c, p, note) {
    const fields = p.settings.map((st) => { const x = settingField(st, st.type === "secret" ? "" : c.settings[st.name]); x.type = st.type; x.url = st.type === "url"; return x; });
    const first = fields.map((x) => (x.type === "secret" ? "" : String(x.read())));
    const done = await openDialog("Edit " + c.name, (close) => {
      const trust = trustBox("I trust this server with my " + cfg.noun + " login and data.");
      const out = slotEl();
      const f = h("form", { class: "dialog-body" }, fields.map((x) => x.el),
        h("p", { class: "hint" }, "Secrets are stored on this computer and never shown. Leave a secret empty to keep it."), trust.el, out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save")));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        const settings = {};
        let changed = false;
        fields.forEach((x, i) => {
          const v = x.read();
          if (x.type === "secret") { if (v !== "") { settings[x.name] = v; changed = true; } return; }
          if (String(v) !== first[i]) changed = true;
          settings[x.name] = v;
        });
        if (!changed) { close(null); return; }
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this server.")); return; }
        const urlField = fields.find((x) => x.url);
        const addr = urlField ? String(urlField.read()) : "";
        const body = { settings };
        if (urlField) { body.allow_insecure_http = addr.startsWith("http://"); body.allow_private_network = privateHost(hostOf(addr)); }
        const r = await put(c, body);
        if (r.ok) close(true); else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Saved. Run a check to confirm it works."); refresh(); }
  }

  // renameAccount changes only the label of an account.
  async function renameAccount(c, note) {
    const done = await openDialog("Rename " + c.name, (close) => {
      const nm = input("text", c.name, { maxlength: 100 });
      const f = h("form", { class: "dialog-body" }, field("Name", nm, "Only the label changes. The agent’s tool names stay the same."),
        dialogFoot(button("Cancel", () => close(null), "ghost"), h("button", { type: "submit", class: "btn primary" }, "Save")));
      f.addEventListener("submit", (e) => { e.preventDefault(); if (nm.value.trim()) close(nm.value.trim()); });
      return f;
    });
    if (!done || done === c.name) return;
    const r = await put(c, { name: done });
    if (!r.ok) failIn(note, errMsg(r)); else { toast("Renamed."); refresh(); }
  }

  // removeAccount deletes an account after asking.
  async function removeAccount(c, note) {
    if (!await confirmDialog("Remove " + c.name + "?", "The account, its secrets and its tools are deleted from Falco. " + cfg.removeNote, "Remove", true)) return;
    const r = await api("DELETE", cfg.url + "/" + encodeURIComponent(c.id));
    if (!r.ok) failIn(note, errMsg(r)); else refresh();
  }

  // uniqueID keeps an account id free of clashes with existing accounts.
  const uniqueID = (base) => {
    const taken = new Set(data[cfg.list].map((c) => c.id));
    let id = base;
    for (let n = 2; taken.has(id); n++) id = base + "-" + n;
    return id;
  };
  // pairOther returns the other half of a pair (for example the receiving account for a sending one)
  // when the plugin names a pair group and nothing of the other plugin exists yet.
  const pairOther = (p) => (p && p.pair_group ? data.plugins.find((o) => o.id !== p.id && o.pair_group === p.pair_group && !data[cfg.list].some((c) => c.plugin_id === o.id)) : null);

  // addAccount opens the add dialog. pre (optional) fills in a plugin, a name
  // and settings; pre.step marks the second step of a pair set-up.
  async function addAccount(pre) {
    pre = pre && pre.plugin_id ? pre : {};
    let added = null;
    const fixed = pre.plugin_id ? pluginOf(pre.plugin_id) : null;
    const twoStep = !pre.step && pairOther(fixed);
    const base = fixed ? "Add " + fixed.name + " account" : "Add " + cfg.article + " " + cfg.noun;
    const done = await openDialog((pre.step ? "Step 2 of 2: " : twoStep ? "Step 1 of 2: " : "") + base, (close) => {
      const nm = input("text", pre.name || "", { maxlength: 60 });
      const plug = select(data.plugins.map((p) => ({ value: p.id, label: p.name })), pre.plugin_id || data.plugins[0].id, () => buildFields(), "Plugin");
      const sel = select(levelOptions(), data.default_access, () => upd(), "Access level");
      const level = field("What the agent may do", sel.el, levelText(data.default_access) || " ");
      const fieldBox = h("div", { class: "stack" });
      const trust = trustBox("");
      let fields = [];
      const urlValue = () => { const f = fields.find((x) => x.url); return f ? f.read() : ""; };
      function upd() {
        trust.set("I trust " + (hostOf(urlValue()) || "this server") + " with my " + cfg.noun + " login and data.");
        level.querySelector(".hint").textContent = levelText(sel.value);
      }
      function buildFields() {
        const p = pluginOf(plug.value);
        fields = p.settings.map((st) => { const x = settingField(st, (pre.settings || {})[st.name] || ""); x.url = st.type === "url"; x.type = st.type; x.name = st.name; return x; });
        fieldBox.replaceChildren(...fields.map((x) => x.el));
        fields.filter((x) => x.url).forEach((x) => x.el.querySelector("input").addEventListener("input", upd));
        upd();
      }
      buildFields();
      const out = slotEl();
      const save = h("button", { type: "submit", class: "btn primary" }, pre.step ? "Add and finish" : twoStep ? "Add and continue" : "Add " + cfg.noun);
      const f = h("form", { class: "dialog-body" },
        pre.step ? h("p", { class: "hint" }, "Your login is filled in. Add the server details to finish.") : null,
        field("Name", nm),
        !fixed && data.plugins.length > 1 ? field("Type", plug.el) : null, fieldBox,
        level, trust.el, out,
        dialogFoot(button(pre.step ? "Skip for now" : "Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
        const settings = {};
        fields.forEach((x) => { const v = x.read(); if (v !== "" && v != null) settings[x.name] = v; });
        const addr = String(urlValue());
        const newId = uniqueID(slugify(nm.value) || cfg.noun);
        const r = await busy(save, "Adding…", () => api("POST", cfg.url, {
          id: newId, name: nm.value.trim(), plugin_id: plug.value, settings,
          access: sel.value, approve: true, allow_insecure_http: addr.startsWith("http://"), allow_private_network: privateHost(hostOf(addr)) }));
        if (r.ok) { added = { id: newId, plugin_id: plug.value, name: nm.value.trim(), settings }; close(true); } else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (!done) return;
    await refresh();
    await checkNew(added);
    // A remote file account may need its server's fingerprint confirmed before it can be used.
    if (cfg.id === "file-accounts") {
      await reviewFileEndpoint(added, null, true);
      await refresh();
    }
    if (!pre.step) await offerPair(added);
  }

  // checkNew checks a new account's login right away when that needs no input
  // (a receive-only account), so a typo shows up now, not at first use.
  async function checkNew(a) {
    const c = data[cfg.list].find((x) => x.id === a.id);
    if (!c || !c.enabled || !c.receive_only) { toast("Added."); return; }
    toast("Added. Checking the connection…");
    const r = await api("POST", cfg.url + "/" + encodeURIComponent(c.id) + "/test");
    if (gone) return;
    await refresh();
    toast(r.ok ? c.name + " is connected." : c.name + ": " + errMsg(r), r.ok ? undefined : "bad");
  }

  // offerPair continues straight into the other half of a pair (for example
  // receiving after sending email) when the plugin names a pair group and
  // nothing of the other plugin is set up yet. Only settings the plugin marks
  // shared (such as the login) are copied. "Skip for now" ends the set-up.
  async function offerPair(a) {
    const mine = pluginOf(a.plugin_id);
    const other = pairOther(mine);
    if (!other) return;
    const shared = {};
    other.settings.forEach((st) => {
      const mineSt = mine.settings.find((x) => x.name === st.name && x.type === st.type);
      if (st.shared && mineSt && mineSt.shared && a.settings[st.name] != null) shared[st.name] = a.settings[st.name];
    });
    await addAccount({ plugin_id: other.id, name: other.name, settings: shared, step: 2 });
  }

  render();
  return () => { gone = true; };
}
