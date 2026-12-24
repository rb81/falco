// Falco web UI: the Tools tab of the settings screen (tool servers and
// per-tool approval). The tab lists the servers as one neat table; clicking a
// row opens the server's own page (#/settings/tools/<id>), which holds its
// tools with their approval switches, its settings and its checks.
"use strict";

// TOOLS_SHOWN is how many tool rows a server's page shows before the rest wait
// behind a "Show all" fold, so one long list does not make one very long card.
const TOOLS_SHOWN = 5;

// toolsTab lists tool servers as a neat table (name, address, status, one
// menu); clicking a row opens the server's own page.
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

  // rowMenu is the one menu of a row: the link to the server's page and, for a
  // server that is not built in, the removal, last and confirmed.
  function rowMenu(s) {
    const items = [{ label: "Open details", icon: "edit", onclick: () => openServer(s) }];
    if (!s.builtin) items.push({ label: "Remove server", icon: "trash", danger: true, onclick: () => removeServer(s, out) });
    return menuButton("more", "Actions for " + s.name, items);
  }

  // serverTable draws the servers as one neat table; clicking a row opens the
  // server's page. The address cell shows the host; the full address is a fact
  // on the server's page.
  function serverTable() {
    return dataTable([
      { label: "Name", cls: "main", cell: (s) => [s.name, s.builtin ? h("span", { class: "sub" }, "Built-in") : null] },
      { label: "Address", cell: (s) => (s.settings && s.settings.server_url ? hostOf(s.settings.server_url) : "") || "Not set" },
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
      sectionHead("Tool servers", "Each server offers a set of tools. Allow the ones the agent may use.", button("Add a tool server", addServer)),
      data.servers.length ? serverTable()
        : emptyCard("tool", "No tool servers yet", "Add a tool server to give the agent more things to do.", button("Add a tool server", addServer))));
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

  // uniqueID keeps a new server id free of clashes with existing servers.
  const uniqueID = (base) => {
    const taken = new Set(data.servers.map((s) => s.id));
    let id = base;
    for (let n = 2; taken.has(id); n++) id = base + "-" + n;
    return id;
  };

  // addServer asks for a new tool server's details and adds it.
  async function addServer() {
    const done = await openDialog("Add a tool server", (close) => {
      const nm = input("text", "", { maxlength: 60 });
      const url = input("url", "", { placeholder: "https://example.com/mcp" });
      const key = input("password", "", { autocomplete: "new-password", placeholder: "Optional" });
      const trust = trustBox("");
      const upd = () => trust.set("I trust " + (hostOf(url.value) || "this address") + " with what the agent sends it.");
      upd(); url.addEventListener("input", upd);
      const out = slotEl();
      const save = h("button", { type: "submit", class: "btn primary" }, "Add server");
      const f = h("form", { class: "dialog-body" }, field("Name", nm), field("Address", url, "The web address of the tool server. After adding it, you choose which of its tools the agent may use."), field("API key", key), trust.el, out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
        const r = await busy(save, "Adding…", () => api("POST", "/api/mcp/servers", {
          id: uniqueID(slugify(nm.value) || "server"), name: nm.value.trim(), server_url: url.value.trim(), api_key: key.value, approve: true,
          allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: privateHost(hostOf(url.value)) }));
        if (r.ok) close(true); else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (done) { toast("Server added."); await refresh(); }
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

// toolServerPage is one tool server's own page, #/settings/tools/<id>: its
// status, switch, facts, tools with their approval switches, and its actions
// (check, change address or key, update, remove). Removing the server returns
// to the list.
async function toolServerPage(box, sub, page) {
  const tabId = (page && page.id) || "tools";
  const tabTitle = (page && page.title) || "Tools";
  const back = h("a", { class: "back", href: "#/settings/" + tabId }, icon("back"), h("span", {}, "All tool servers"));
  let data = await loadOr(box, "/api/mcp");
  if (!data) return;
  let gone = false;
  const openFolds = new Set(); // server ids whose "Show all" fold is open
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

  // render redraws the page: the server's card, or a notice when it is gone.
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
    fill(box, h("div", { class: "stack-lg" }, back, serverCard(s)));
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

  // serverCard is the server's card on its own page: status in the head,
  // switch, facts and tools in the body, actions in the foot.
  function serverCard(s) {
    setSlot(slot, healthDetail(s));
    const en = switchEl("Enabled", s.enabled, async (v) => {
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), { enabled: v });
      if (!r.ok) { failIn(note, errMsg(r)); return false; }
      refresh();
    }, ["Off", "On"]);
    const keySet = s.configured_secrets && s.configured_secrets.length;
    // The Address fact shows the full address, not just the host.
    const url = (s.settings && s.settings.server_url) || "";
    return card({
      title: s.name, status: [healthPill(s), s.builtin ? pill("Built-in", "info") : null, updatePill(s)],
      body: [note, slot,
        settingRow("Enabled", "Turn off to stop the agent using any tool from this server.", en.el),
        settingsFacts([["Address", url || "Not set"], ["API key", keySet ? "Saved" : "Not set"]]),
        h("div", { class: "stack" }, h("span", { class: "setting-label" }, "Tools" + (s.tools.length ? " (" + s.tools.length + ")" : "")), toolsList(s))],
      foot: [!s.builtin ? [button("Remove", () => removeServer(s), "ghost danger"), h("span", { class: "spacer" })] : null,
        s.update ? button("Update", () => updateInstance(s, refresh, note), "", { "aria-label": "Review the update for " + s.name }) : null,
        !s.builtin ? button("Change address", () => setUrl(s)) : null,
        button(keySet ? "Change key" : "Add key", () => setKey(s, keySet)),
        s.enabled ? button("Check now", () => check(s), "primary") : null],
    });
  }

  // toolsList shows a server's tools with their approval switches. Long lists
  // are capped: the first rows show and the rest wait behind a fold that stays
  // open across redraws.
  function toolsList(s) {
    if (!s.tools.length) {
      return h("p", { class: "hint" }, s.enabled ? "No tools found yet. Choose “Check now” to look again." : "Turn the server on to see its tools.");
    }
    const rows = (list) => h("div", { class: "stack" }, list.map((t) => toolRow(s, t)));
    if (s.tools.length <= TOOLS_SHOWN) return rows(s.tools);
    const fold = h("details", { class: "fold", open: openFolds.has(s.id) ? true : null },
      h("summary", {}, "Show all " + s.tools.length + " tools"), rows(s.tools.slice(TOOLS_SHOWN)));
    fold.addEventListener("toggle", () => { if (fold.open) openFolds.add(s.id); else openFolds.delete(s.id); });
    return h("div", { class: "stack" }, rows(s.tools.slice(0, TOOLS_SHOWN)), fold);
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

  // setKey sets, changes or removes a server's API key.
  async function setKey(s, has) {
    const done = await keyDialog(s.name, has, "Stored on this computer. It is never shown again.");
    if (!done) return;
    const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), done === "clear" ? { clear_api_key: true } : { api_key: done.slice(4) });
    if (!r.ok) failIn(note, errMsg(r)); else { toast("Key updated."); refresh(); }
  }

  // setUrl changes a server's address after the same trust confirmation that
  // adding asks for, because the agent's calls go to whatever address is saved.
  // Changing the address resets the tool approvals.
  async function setUrl(s) {
    const done = await openDialog("Change address for " + s.name, (close) => {
      const url = input("url", (s.settings && s.settings.server_url) || "", { placeholder: "https://example.com/mcp" });
      const trust = trustBox("");
      const upd = () => trust.set("I trust " + (hostOf(url.value) || "this address") + " with what the agent sends it.");
      upd(); url.addEventListener("input", upd);
      const out = slotEl();
      const save = h("button", { type: "submit", class: "btn primary" }, "Save address");
      const f = h("form", { class: "dialog-body" },
        field("Server address", url, "Changing the address resets the tool approvals."),
        trust.el, out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), save));
      f.addEventListener("submit", async (e) => {
        e.preventDefault();
        if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
        const r = await busy(save, "Saving…", () => api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), {
          server_url: url.value.trim(),
          allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: privateHost(hostOf(url.value)) }));
        if (r.ok) close(true); else setSlot(out, errorNote(errMsg(r)));
      });
      return f;
    }, true);
    if (!done) return;
    toast("Address updated. Tool approvals were reset.");
    refresh();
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
