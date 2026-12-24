// Falco web UI: the Tools tab of the settings screen (tool servers and
// per-tool approval). The tab lists the servers as one neat table; clicking a
// row opens the server's own page (#/settings/tools/<id>), which holds its
// connection settings in one card and its tools with their approval switches
// in a second. #/settings/tools/new adds a server on its own page.
"use strict";

// toolsTab lists tool servers as a neat table (name, address, tools allowed,
// status, one menu); clicking a row opens the server's own page. The add
// action sits in the page head and opens the add page.
async function toolsTab(box, page) {
  const tabId = (page && page.id) || "tools";
  let data = await loadOr(box, "/api/mcp");
  if (!data) return;
  let gone = false;
  const pendingErrors = new Map(); // server id -> inline error that survives a refresh
  // pageNote sits at the top of the section and carries a failed reload, so a
  // refresh problem never blanks the list that is already on screen.
  const pageNote = slotEl();
  // out carries the error of a failed row action or check, above the table.
  const out = slotEl();

  // healthPill turns a server's health into the status pill of its row.
  const healthPill = (s) => {
    if (!s.enabled) return pill("Off");
    const hl = s.health || {};
    if (hl.state === "ok") return pill("Connected", "ok");
    if (hl.state === "error") return pill("Cannot connect", "bad");
    return pill("Not checked", "warn");
  };

  // openServer navigates to the server's own page.
  const openServer = (s) => { location.hash = "#/settings/" + tabId + "/" + encodeURIComponent(s.id); };
  const addServer = () => { location.hash = "#/settings/" + tabId + "/new"; };
  setSettingsHeadAction(button("Add tool server", addServer, "primary"));

  // rowMenu is the one menu of a row: the link to the server's page and, for a
  // server that is not built in, the removal, last and confirmed.
  function rowMenu(s) {
    const items = [{ label: "Open details", icon: "edit", onclick: () => openServer(s) }];
    if (!s.builtin) items.push({ label: "Remove server", icon: "trash", danger: true, onclick: () => removeServer(s, out) });
    return menuButton("more", "Actions for " + s.name, items);
  }

  // toolsCell says how many of the server's tools the agent may use.
  const toolsCell = (s) => {
    if (!s.tools || !s.tools.length) return h("span", { class: "hint" }, s.enabled ? "None found yet" : "—");
    const allowed = s.tools.filter((t) => t.approved).length;
    return allowed + " of " + s.tools.length + " allowed";
  };

  // serverTable draws the servers as one neat table; clicking a row opens the
  // server's page. The address cell shows the host; the full address is
  // editable on the server's page.
  function serverTable() {
    return dataTable([
      { label: "Name", cls: "main", cell: (s) => [s.name, s.builtin ? h("span", { class: "sub" }, "Built-in") : null] },
      { label: "Address", cell: (s) => (s.settings && s.settings.server_url ? hostOf(s.settings.server_url) : "") || "Not set" },
      { label: "Tools", cell: toolsCell },
      { label: "Status", cell: (s) => [healthPill(s), updatePill(s)] },
      { label: "Actions", cls: "actions", cell: (s) => rowMenu(s) },
    ], data.servers, { caption: "Tool servers", onOpen: openServer, pageSize: SETTINGS_PAGE });
  }

  // render redraws the list: the kept check errors once, then the table.
  const render = () => {
    // Errors kept from a check that failed are shown once, above the table; a
    // redraw also clears the notice of the row action that failed before it.
    const failed = [...pendingErrors.entries()].map(([id, msg]) => {
      const s = data.servers.find((x) => x.id === id);
      return errorNote((s ? s.name + ": " : "") + msg);
    });
    pendingErrors.clear();
    setSlot(out, ...failed);
    fill(box, h("section", { class: "section" }, pageNote, out,
      sectionHead("Tool servers", "Each server offers a set of tools. Allow the ones the agent may use."),
      data.servers.length ? serverTable()
        : emptyCard("tool", "No tool servers yet", "Add a tool server to give the agent more things to do.", button("Add tool server", addServer, "primary"))));
  };
  // refresh reloads the servers and redraws. A failed reload keeps the current
  // list on screen and reports the problem in the page note, with Retry.
  const refresh = async () => {
    const r = await api("GET", "/api/mcp");
    if (gone) return;
    if (!r.ok) {
      setSlot(pageNote, h("div", { class: "notice bad", role: "alert" },
        h("div", {}, h("strong", {}, "Could not refresh the list"), h("p", {}, errMsg(r))),
        h("div", { class: "row" }, button("Retry", refresh, "small"))));
      return;
    }
    data = r.data;
    setSlot(pageNote);
    render();
  };

  // removeServer deletes a server after asking.
  async function removeServer(s, note) {
    if (!await confirmDialog("Remove " + s.name + "?", "The server, its key and its tool approvals are deleted.", "Remove", true)) return;
    const r = await api("DELETE", "/api/mcp/servers/" + encodeURIComponent(s.id));
    if (!r.ok) failIn(note, errMsg(r)); else refresh();
  }

  render();
  // Check each enabled server once on opening so the status is current. The
  // checks run side by side and the table redraws once when they finish,
  // instead of rebuilding the whole page after every server.
  const opening = data.servers.filter((x) => x.enabled);
  if (opening.length) {
    const results = await Promise.all(opening.map((s) => api("POST", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/discover")));
    if (!gone) {
      results.forEach((r, i) => { if (!r.ok) pendingErrors.set(opening[i].id, errMsg(r)); });
      await refresh();
    }
  }
  return () => { gone = true; };
}

// toolServerNewPage is the add form on its own page, #/settings/tools/new.
// Saving returns to the list.
async function toolServerNewPage(box, page) {
  const tabId = (page && page.id) || "tools";
  const back = h("a", { class: "back", href: "#/settings/" + tabId }, icon("back"), h("span", {}, "All tool servers"));
  const m = await loadOr(box, "/api/mcp");
  if (!m) return;
  document.title = "New tool server · " + ((page && page.title) || "Tools") + " · Settings · Falco";
  const nm = input("text", "", { maxlength: 60 });
  const url = input("url", "", { placeholder: "https://example.com/mcp" });
  const key = input("password", "", { autocomplete: "new-password", placeholder: "Optional" });
  const trust = trustBox("");
  const upd = () => trust.set("I trust " + (hostOf(url.value) || "this address") + " with what the agent sends it.");
  upd(); url.addEventListener("input", upd);
  const out = slotEl();
  const save = h("button", { type: "submit", class: "btn primary" }, "Add server");
  const form = h("form", { class: "stack-lg" },
    card({ title: "New tool server",
      body: [field("Name", nm),
        field("Address", url, { help: "The web address of the tool server. After adding it, you choose which of its tools the agent may use." }),
        field("API key", key, { help: "Stored on this computer and never shown again. Leave empty when the server needs no key." }),
        trust.el, out],
      foot: [save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
    const taken = new Set(m.servers.map((s) => s.id));
    let id = slugify(nm.value) || "server";
    for (let n = 2; taken.has(id); n++) id = (slugify(nm.value) || "server") + "-" + n;
    const r = await busy(save, "Adding…", () => api("POST", "/api/mcp/servers", {
      id, name: nm.value.trim(), server_url: url.value.trim(), api_key: key.value, approve: true,
      allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: privateHost(hostOf(url.value)) }));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    toast("Server added.");
    location.hash = "#/settings/" + tabId;
  });
  fill(box, h("div", { class: "stack-lg" }, back, form));
}

// toolServerPage is one tool server's own page, #/settings/tools/<id>: its
// connection settings in one card (status, switch, inline address and key,
// actions) and its tools with their approval switches in a second. Removing
// the server returns to the list. #/settings/tools/new opens the add form.
async function toolServerPage(box, sub, page) {
  const tabId = (page && page.id) || "tools";
  const tabTitle = (page && page.title) || "Tools";
  const back = h("a", { class: "back", href: "#/settings/" + tabId }, icon("back"), h("span", {}, "All tool servers"));
  let data = await loadOr(box, "/api/mcp");
  if (!data) return;
  if (sub === "new" && !data.servers.some((x) => x.id === "new")) { toolServerNewPage(box, page); return; }
  let gone = false;
  const note = slotEl();
  const slot = slotEl();
  let carriedError = ""; // an error that survives exactly one redraw

  // refresh reloads the servers and redraws this page. A failed reload keeps
  // the current page on screen and reports the problem in the note.
  const refresh = async () => {
    const r = await api("GET", "/api/mcp");
    if (gone) return;
    if (!r.ok) { failIn(note, errMsg(r)); return; }
    data = r.data;
    render();
  };

  // backToList returns to the server list after a removal.
  const backToList = () => { location.hash = "#/settings/" + tabId; };

  // healthPill turns a server's health into the status pill in the card head.
  const healthPill = (s) => {
    if (!s.enabled) return pill("Off");
    const hl = s.health || {};
    if (hl.state === "ok") return pill("Connected", "ok");
    if (hl.state === "error") return pill("Cannot connect", "bad");
    return pill("Not checked", "warn");
  };
  // healthDetail is the body line that explains an error; nothing otherwise.
  const healthDetail = (s) => {
    const hl = s.health || {};
    return s.enabled && hl.state === "error" ? statusLight("bad", hl.detail || "Cannot connect") : null;
  };

  // render redraws the page: the server's two cards, or a notice when it is gone.
  const render = () => {
    const s = data.servers.find((x) => x.id === sub);
    if (!s) {
      fill(box, h("div", { class: "stack-lg" }, back,
        h("p", { class: "notice warn", role: "status" }, "This tool server does not exist. It may have been removed.")));
      return;
    }
    document.title = s.name + " · " + tabTitle + " · Settings · Falco";
    setSlot(note, carriedError ? errorNote(carriedError) : null);
    carriedError = "";
    fill(box, h("div", { class: "stack-lg" }, back, serverCard(s), toolsCard(s)));
  };

  // check runs discovery for the server and then reloads so its status and
  // tools are current. A failure keeps the current card on screen and is
  // reported in the card's note, never as a toast alone.
  async function check(s) {
    setSlot(slot, statusLight("busy", "Checking…"));
    const r = await api("POST", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/discover");
    if (gone) return;
    if (!r.ok) { setSlot(slot, healthDetail(s)); failIn(note, s.name + ": " + errMsg(r)); return; }
    await refresh();
  }

  // serverCard is the connection card: status in the head, the switch, the
  // inline editable address and key in the body, actions in the foot.
  function serverCard(s) {
    setSlot(slot, healthDetail(s));
    const out = slotEl();
    const en = switchEl("Enabled", s.enabled, async (v) => {
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), { enabled: v });
      if (!r.ok) { failIn(note, errMsg(r)); return false; }
      refresh();
    }, ["Off", "On"]);
    const keySet = !!(s.configured_secrets && s.configured_secrets.length);
    const url = input("url", (s.settings && s.settings.server_url) || "", { placeholder: "https://example.com/mcp" });
    const key = input("password", "", { autocomplete: "new-password", placeholder: keySet ? "Saved. Leave empty to keep it." : "No key saved yet." });
    const clearKey = checkbox("Remove the saved key", false);
    clearKey.el.hidden = !keySet;
    // The trust confirmation appears only when the address changes, because
    // the agent's calls go to whatever address is saved.
    const firstUrl = url.value;
    const trust = trustBox("");
    const upd = () => {
      const changed = url.value.trim() !== firstUrl;
      trust.el.hidden = !changed;
      if (changed) trust.set("I trust " + (hostOf(url.value) || "this address") + " with what the agent sends it.");
    };
    upd(); url.addEventListener("input", upd);
    const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
    const form = h("form", {},
      card({ title: s.name, status: [healthPill(s), s.builtin ? pill("Built-in", "info") : null, updatePill(s)],
        body: [note, slot, out,
          settingRow("Enabled", null, en.el, "Turn off to stop the agent using any tool from this server."),
          field("Address", url, { help: "Changing the address resets the tool approvals." }),
          trust.el,
          field("API key", key, { hint: keySet ? "Saved. Leave empty to keep it." : "No key is saved yet.", help: "Stored on this computer and never shown again." }),
          clearKey.el],
        foot: [!s.builtin ? [button("Remove", () => removeServer(s), "ghost danger"), h("span", { class: "spacer" })] : null,
          s.update ? button("Update", () => updateInstance(s, refresh, note), "", { "aria-label": "Review the update for " + s.name }) : null,
          s.enabled ? button("Check now", () => check(s)) : null,
          save] }));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      setSlot(out);
      const body = {};
      const addr = url.value.trim();
      if (addr !== firstUrl) {
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
        body.server_url = addr;
        body.allow_insecure_http = addr.startsWith("http://");
        body.allow_private_network = privateHost(hostOf(addr));
      }
      if (key.value) body.api_key = key.value;
      if (keySet && clearKey.box.checked) body.clear_api_key = true;
      if (!Object.keys(body).length) { toast("Nothing changed."); return; }
      const r = await busy(save, "Saving…", () => api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), body));
      if (!r.ok) { failIn(out, errMsg(r)); return; }
      toast(addr !== firstUrl ? "Address updated. Tool approvals were reset." : "Saved.");
      refresh();
    });
    return form;
  }

  // toolsCard is the tools card: a count badge in the head, a search input
  // once the list is long, and one setting row per tool with its approval
  // switch. Approvals save as soon as a switch moves.
  function toolsCard(s) {
    const approved = s.tools.filter((t) => t.approved).length;
    const q = input("search", "", { maxlength: 100, placeholder: "Search tools", "aria-label": "Search tools" });
    const listBox = h("div", { class: "stack" });
    const draw = () => {
      const words = q.value.trim().toLowerCase();
      const shown = s.tools.filter((t) => !words || t.name.toLowerCase().includes(words) || (t.description || "").toLowerCase().includes(words));
      listBox.replaceChildren(...(shown.length ? shown.map((t) => toolRow(s, t)) : [h("p", { class: "hint" }, words ? "No tools match." : s.enabled ? "No tools found yet. Choose “Check now” to look again." : "Turn the server on to see its tools.")]));
    };
    q.addEventListener("input", draw);
    draw();
    return card({ title: "Tools",
      actions: h("span", { class: "count" }, s.tools.length ? approved + " of " + s.tools.length : "0", h("span", { class: "sr-only" }, " tools allowed")),
      body: [s.tools.length > 6 ? field("Search tools", q) : null, listBox] });
  }

  // toolRow shows one tool with its approval switch. The badges sit in their
  // own row inside the label, so they keep a proper gap from the tool's name.
  function toolRow(s, t) {
    const sw = switchEl("Approve " + t.name, t.approved, async (v) => {
      if (v && t.billable && !await confirmDialog("This tool may cost money", t.name + " is marked as billable. Allow the agent to use it?", "Allow", true)) return false;
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/tools/" + encodeURIComponent(t.name), { approved: v, version: t.version });
      if (!r.ok) {
        // A 409 means another screen changed the approval first: show the
        // current state after a reload and say what happened.
        if (r.status === 409) { carriedError = errMsg(r); toast(errMsg(r), "bad"); refresh(); }
        else failIn(note, errMsg(r));
        return false;
      }
      refresh();
    }, ["Not allowed", "Allowed"]);
    return settingRow(h("span", { class: "row" }, t.name, t.billable ? badge("May cost money", "warn") : null, t.recommended ? badge("Recommended") : null), t.description || "", sw.el);
  }

  // removeServer deletes the server after asking, then returns to the list.
  async function removeServer(s) {
    if (!await confirmDialog("Remove " + s.name + "?", "The server, its key and its tool approvals are deleted.", "Remove", true)) return;
    const r = await api("DELETE", "/api/mcp/servers/" + encodeURIComponent(s.id));
    if (!r.ok) failIn(note, errMsg(r)); else { toast("Server removed."); backToList(); }
  }

  render();
  return () => { gone = true; };
}
