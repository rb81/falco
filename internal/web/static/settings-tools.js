// Falco web UI: the Tools tab of the settings screen (tool servers and
// per-tool approval).
"use strict";

// TOOLS_SHOWN is how many tool rows a server card shows before the rest wait
// behind a "Show all" fold, so one long list does not make one very long card.
const TOOLS_SHOWN = 5;

// toolsTab lists tool servers as cards with a live status and per-tool approval.
async function toolsTab(box) {
  let data = await loadOr(box, "/api/mcp");
  if (!data) return;
  let gone = false;
  const lights = {};
  const pendingErrors = new Map(); // server id -> inline error that survives a refresh
  const openFolds = new Set(); // server ids whose "Show all" fold is open
  // pageNote sits at the top of the section and carries a failed reload, so a
  // refresh problem never blanks the list that is already on screen.
  const pageNote = slotEl();

  // healthPill turns a server's health into the status pill in its card head.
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
  const render = () => {
    const add = () => addServer();
    fill(box, h("section", { class: "section" }, pageNote,
      sectionHead("Tool servers", "Each server offers a set of tools. Allow the ones the agent may use.", button("Add a tool server", add)),
      data.servers.length ? h("div", { class: "stack" }, data.servers.map(serverCard))
        : emptyCard("tool", "No tool servers yet", "Add a tool server to give the agent more things to do.", button("Add a tool server", add))));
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

  // check runs discovery for one server and then reloads so its status and
  // tools are current. A failure keeps the current card on screen and is
  // reported in the card's note, never as a toast alone.
  async function check(s, slot, note) {
    setSlot(slot, statusLight("busy", "Checking…"));
    const r = await api("POST", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/discover");
    if (gone) return;
    if (!r.ok) { setSlot(slot, healthDetail(s)); failIn(note, s.name + ": " + errMsg(r)); return; }
    await refresh();
  }

  // serverCard is one tool server: status in the head, switch, facts and tools
  // in the body, actions in the foot.
  function serverCard(s) {
    const slot = slotEl();
    setSlot(slot, healthDetail(s));
    lights[s.id] = slot;
    const note = slotEl();
    if (pendingErrors.has(s.id)) { setSlot(note, errorNote(pendingErrors.get(s.id))); pendingErrors.delete(s.id); }
    const en = switchEl("Enabled", s.enabled, async (v) => {
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), { enabled: v });
      if (!r.ok) { failIn(note, errMsg(r)); return false; }
      refresh();
    }, ["Off", "On"]);
    const keySet = s.configured_secrets && s.configured_secrets.length;
    const url = s.settings && s.settings.server_url ? hostOf(s.settings.server_url) : "";
    return card({
      title: [s.name, s.builtin ? badge("Built-in") : null], status: healthPill(s),
      body: [note, slot,
        settingRow("Enabled", "Turn off to stop the agent using any tool from this server.", en.el),
        settingsFacts([["Address", url || "Not set"], ["API key", keySet ? "Saved" : "Not set"]]),
        h("div", { class: "stack" }, h("span", { class: "setting-label" }, "Tools" + (s.tools.length ? " (" + s.tools.length + ")" : "")), toolsList(s, note))],
      foot: [!s.builtin ? [button("Remove", () => removeServer(s, note), "ghost danger"), h("span", { class: "spacer" })] : null,
        s.update ? button("Update", () => updateInstance(s, refresh, note), "", { "aria-label": "Review the update for " + s.name }) : null,
        !s.builtin ? button("Change address", () => setUrl(s)) : null,
        button(keySet ? "Change key" : "Add key", () => setKey(s, keySet, note)),
        s.enabled ? button("Check now", () => check(s, slot, note), "primary") : null],
    });
  }

  // toolsList shows a server's tools with their approval switches. Long lists
  // are capped: the first rows show and the rest wait behind a fold that stays
  // open across redraws.
  function toolsList(s, note) {
    if (!s.tools.length) {
      return h("p", { class: "hint" }, s.enabled ? "No tools found yet. Choose “Check now” to look again." : "Turn the server on to see its tools.");
    }
    const rows = (list) => h("div", { class: "stack" }, list.map((t) => toolRow(s, t, note)));
    if (s.tools.length <= TOOLS_SHOWN) return rows(s.tools);
    const fold = h("details", { class: "fold", open: openFolds.has(s.id) ? true : null },
      h("summary", {}, "Show all " + s.tools.length + " tools"), rows(s.tools.slice(TOOLS_SHOWN)));
    fold.addEventListener("toggle", () => { if (fold.open) openFolds.add(s.id); else openFolds.delete(s.id); });
    return h("div", { class: "stack" }, rows(s.tools.slice(0, TOOLS_SHOWN)), fold);
  }

  // toolRow shows one tool with its approval switch.
  function toolRow(s, t, note) {
    const sw = switchEl("Approve " + t.name, t.approved, async (v) => {
      if (v && t.billable && !await confirmDialog("This tool may cost money", t.name + " is marked as billable. Allow the agent to use it?", "Allow", true)) return false;
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/tools/" + encodeURIComponent(t.name), { approved: v, version: t.version });
      if (!r.ok) {
        if (r.status === 409) { pendingErrors.set(s.id, errMsg(r)); toast(errMsg(r), "bad"); refresh(); }
        else failIn(note, errMsg(r));
        return false;
      }
      refresh();
    }, ["Not allowed", "Allowed"]);
    return settingRow([t.name, t.billable ? badge("May cost money", "warn") : null, t.recommended ? badge("Recommended") : null], t.description || "", sw.el);
  }

  // setKey sets, changes or removes a server's API key.
  async function setKey(s, has, note) {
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
  // checks run side by side and the page redraws once when they finish,
  // instead of rebuilding the whole page after every server.
  const opening = data.servers.filter((x) => x.enabled);
  if (opening.length) {
    opening.forEach((s) => { const slot = lights[s.id]; if (slot) setSlot(slot, statusLight("busy", "Checking…")); });
    const results = await Promise.all(opening.map((s) => api("POST", "/api/mcp/servers/" + encodeURIComponent(s.id) + "/discover")));
    if (!gone) {
      results.forEach((r, i) => { if (!r.ok) pendingErrors.set(opening[i].id, errMsg(r)); });
      await refresh();
    }
  }
  return () => { gone = true; };
}
