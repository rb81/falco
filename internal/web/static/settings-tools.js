// Falco web UI: the Tools tab of the settings screen (tool servers and
// per-tool approval). The tab lists the servers as one neat table; clicking a
// row opens the server's own page (#/settings/tools/<id>), which holds its
// connection settings in one card, the custom headers of a pasted
// configuration in a second and its tools with their approval switches in a
// third. #/settings/tools/new adds a server on its own page, with an Advanced
// paste that reads a configuration JSON and turns its ${input:…} placeholders
// into secret fields.
"use strict";

// ---- custom configuration (Advanced) ---------------------------------------

// CONFIG_PLACEHOLDER finds a ${input:id} placeholder in a header value.
const CONFIG_PLACEHOLDER = /\$\{input:([^}]+)\}/g;

// secretNameFor turns a placeholder id into the name its secret is stored
// under: lowercase and identifier-safe, prefixed so it never collides with a
// declared setting.
function secretNameFor(id) {
  const clean = String(id).toLowerCase().replace(/[^a-z0-9_]+/g, "_").replace(/^_+|_+$/g, "").slice(0, 48);
  return "input_" + (clean || "value");
}

// parseServerConfig parses a pasted server configuration (the servers or
// mcpServers shape with an inputs list) into {name, url, headers}, or {error}
// with a readable sentence. A header value with exactly one ${input:id}
// placeholder becomes a secret entry whose prefix and suffix keep the text
// around the placeholder, so "Bearer ${input:x}" keeps "Bearer ". The inputs
// list names each secret field in human words.
function parseServerConfig(text) {
  let cfg;
  try { cfg = JSON.parse(text); } catch (e) { return { error: "That is not valid JSON." }; }
  const servers = cfg && (cfg.servers || cfg.mcpServers);
  if (!servers || typeof servers !== "object" || Array.isArray(servers)) {
    return { error: "The configuration needs a “servers” object naming its servers." };
  }
  const keys = Object.keys(servers);
  if (!keys.length) return { error: "The configuration lists no server." };
  const key = keys[0];
  const srv = servers[key] || {};
  if (srv.type && srv.type !== "http" && srv.type !== "sse") {
    return { error: "Only http tool servers are supported, not “" + srv.type + "”." };
  }
  const url = typeof srv.url === "string" ? srv.url.trim() : "";
  if (!url) return { error: "The server “" + key + "” needs an “url” address." };
  const meta = {};
  for (const inp of (Array.isArray(cfg.inputs) ? cfg.inputs : [])) {
    if (inp && typeof inp.id === "string") {
      meta[inp.id] = typeof inp.description === "string" && inp.description.trim() ? inp.description.trim() : inp.id;
    }
  }
  const headers = [];
  const seen = new Set();
  const raw = srv.headers && typeof srv.headers === "object" && !Array.isArray(srv.headers) ? srv.headers : {};
  for (const [name, value] of Object.entries(raw)) {
    if (typeof value !== "string") return { error: "The header “" + name + "” needs a text value." };
    if (seen.has(name.toLowerCase())) return { error: "The header “" + name + "” appears twice." };
    seen.add(name.toLowerCase());
    const marks = [...value.matchAll(CONFIG_PLACEHOLDER)];
    if (!marks.length) { headers.push({ header: name, value }); continue; }
    if (marks.length > 1) return { error: "The header “" + name + "” has more than one placeholder; use one input per header." };
    const m = marks[0];
    headers.push({
      header: name,
      secret: secretNameFor(m[1]),
      prefix: value.slice(0, m.index),
      suffix: value.slice(m.index + m[0].length),
      label: meta[m[1]] || m[1],
    });
  }
  return { name: key, url, headers };
}

// mcpConfigEditor builds the custom-header editor of a tool server form: the
// list of headers (plain values editable, secrets as password fields showing
// their saved state) and an Advanced fold whose paste box replaces the list
// from a configuration JSON. initial is the stored headers JSON ("" when
// none) and configured lists the secret names already stored. onChange, when
// given, runs after every change to the list, with the parsed configuration
// after a paste and null otherwise. read() answers what a save sends:
// {headers, secrets, clearSecrets}.
function mcpConfigEditor(initial, configured, onChange) {
  let entries = [];
  try {
    const parsed = JSON.parse(initial || "[]");
    if (Array.isArray(parsed)) entries = parsed.filter((e) => e && typeof e.header === "string");
  } catch (e) { entries = []; }
  const cleared = new Set();
  const listBox = h("div", { class: "stack" });
  const paste = textarea("", 6, { spellcheck: "false", placeholder: "{\"servers\": { \"github\": { \"type\": \"http\", \"url\": \"https://…\", \"headers\": { \"Authorization\": \"Bearer ${input:github_mcp_pat}\" } } }, \"inputs\": [ { \"type\": \"promptString\", \"id\": \"github_mcp_pat\", \"description\": \"GitHub Personal Access Token\", \"password\": true } ] }" });
  const pasteNote = slotEl();
  const fold = h("details", { class: "fold" }, h("summary", {}, "Advanced: paste a configuration"),
    h("div", { class: "stack" },
      h("p", { class: "hint" }, "Paste a server configuration JSON. A placeholder like ${input:github_mcp_pat} in a header becomes a secret field in the list; its value is stored encrypted on this computer and never shown again."),
      field("Configuration JSON", paste),
      pasteNote));

  // draw rebuilds the list from entries; each entry keeps its input on itself
  // so a save reads exactly what is on screen.
  const draw = () => {
    listBox.replaceChildren(...entries.map((e, i) => {
      const remove = iconButton("trash", "Remove the " + e.header + " header", () => {
        if (e.secret) cleared.add(e.secret);
        entries.splice(i, 1);
        draw();
        if (onChange) onChange(null);
      }, "danger");
      if (e.secret) {
        const inp = input("password", "", { autocomplete: "new-password", placeholder: configured.includes(e.secret) ? "Saved. Leave empty to keep it." : "No secret saved yet." });
        e.input = inp;
        return h("div", { class: "field-row" },
          field(e.label || e.secret, inp, "Stored encrypted and sent as the " + e.header + " header" + (e.prefix || e.suffix ? ", keeping the text around the placeholder" : "") + "."),
          remove);
      }
      const inp = input("text", e.value || "", { autocomplete: "off" });
      e.input = inp;
      return h("div", { class: "field-row" }, field(e.header, inp, "Sent as a plain header value."), remove);
    }));
    if (!entries.length) {
      listBox.append(h("p", { class: "hint" }, "No custom headers. Paste a configuration under Advanced to add some."));
    }
  };

  // applyPaste parses the paste box and replaces the list when it reads.
  let pasteTimer = 0;
  const applyPaste = () => {
    const text = paste.value.trim();
    if (!text) { setSlot(pasteNote); return; }
    const parsed = parseServerConfig(text);
    if (parsed.error) { setSlot(pasteNote, errorNote(parsed.error)); return; }
    for (const e of entries) {
      if (e.secret && !parsed.headers.some((n) => n.secret === e.secret)) cleared.add(e.secret);
    }
    entries = parsed.headers;
    setSlot(pasteNote, h("p", { class: "notice ok", role: "status" },
      "Configuration read: " + entries.length + (entries.length === 1 ? " header" : " headers") + " for " + (hostOf(parsed.url) || parsed.url) + ". Fill the secret fields below, then save."));
    draw();
    if (onChange) onChange(parsed);
  };
  paste.addEventListener("input", () => { clearTimeout(pasteTimer); pasteTimer = setTimeout(applyPaste, 400); });

  draw();
  return {
    el: h("div", { class: "stack" }, listBox, fold),
    read() {
      const secrets = {};
      const headers = entries.map((e) => {
        if (e.secret) {
          if (e.input && e.input.value) secrets[e.secret] = e.input.value;
          return { header: e.header, secret: e.secret, prefix: e.prefix || "", suffix: e.suffix || "", label: e.label || "" };
        }
        return { header: e.header, value: e.input ? e.input.value : (e.value || "") };
      });
      return { headers, secrets, clearSecrets: [...cleared] };
    },
    clearAll() {
      for (const e of entries) if (e.secret) cleared.add(e.secret);
      entries = [];
      draw();
      if (onChange) onChange(null);
    },
    isEmpty: () => entries.length === 0,
  };
}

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
  // The Advanced editor reads a pasted configuration: its address and name
  // fill the fields above (the fields stay the source of truth on save), and
  // its headers and inputs join the request when the form is sent.
  const adv = mcpConfigEditor("", [], (parsed) => {
    if (!parsed) return;
    if (parsed.url) { url.value = parsed.url; upd(); }
    if (!nm.value.trim() && parsed.name) nm.value = parsed.name;
  });
  const save = h("button", { type: "submit", class: "btn primary" }, "Add server");
  const form = h("form", { class: "stack-lg" },
    card({ title: "New tool server",
      body: [field("Name", nm),
        field("Address", url, { help: "The web address of the tool server. After adding it, you choose which of its tools the agent may use." }),
        field("API key", key, { help: "Stored on this computer and never shown again. Leave empty when the server needs no key." }),
        adv.el,
        trust.el, out],
      foot: [save] }));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!trust.box.checked) { setSlot(out, errorNote("Please confirm you trust this address.")); return; }
    const taken = new Set(m.servers.map((s) => s.id));
    let id = slugify(nm.value) || "server";
    for (let n = 2; taken.has(id); n++) id = (slugify(nm.value) || "server") + "-" + n;
    const cfg = adv.read();
    const body = {
      id, name: nm.value.trim(), server_url: url.value.trim(), api_key: key.value, approve: true,
      allow_insecure_http: url.value.trim().startsWith("http://"), allow_private_network: privateHost(hostOf(url.value)),
    };
    if (cfg.headers.length) { body.headers = cfg.headers; body.secrets = cfg.secrets; }
    const r = await busy(save, "Adding…", () => api("POST", "/api/mcp/servers", body));
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    toast("Server added.");
    location.hash = "#/settings/" + tabId;
  });
  fill(box, h("div", { class: "stack-lg" }, back, form));
}

// toolServerPage is one tool server's own page, #/settings/tools/<id>: its
// connection settings in one card, the custom headers of a pasted
// configuration in a second (each secret with its own field, the Advanced
// paste that replaces them, and Remove custom headers far left) and its tools
// with their approval switches in a third. Removing the server returns to the
// list. #/settings/tools/new opens the add form.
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

  // render redraws the page: the server's cards, or a notice when it is gone.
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
    fill(box, h("div", { class: "stack-lg" }, back, serverCard(s), customCard(s), toolsCard(s)));
  };

  // customCard is the custom-configuration card of a server: the headers a
  // pasted configuration added, each secret with its own field, the Advanced
  // paste that replaces them, and one save that stores headers and secrets
  // together. Remove custom headers sits far left and is confirmed; it shows
  // only while the list has entries.
  function customCard(s) {
    const configured = s.configured_secrets || [];
    const settings = s.settings || {};
    const ed = mcpConfigEditor(typeof settings.mcp_headers === "string" ? settings.mcp_headers : "", configured, () => {
      removeBtn.hidden = ed.isEmpty();
    });
    const out2 = slotEl();
    const save2 = h("button", { type: "submit", class: "btn primary" }, "Save changes");
    const removeBtn = button("Remove custom headers", async () => {
      if (!await confirmDialog("Remove the custom headers?", "The extra headers and their stored secrets are removed. The server and its tools stay.", "Remove", true)) return;
      ed.clearAll();
      const cfg = ed.read();
      const r = await api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id), { headers: cfg.headers, clear_secrets: cfg.clearSecrets });
      if (!r.ok) { failIn(out2, errMsg(r)); return; }
      setSlot(out2);
      toast("Custom headers removed.");
      refresh();
    }, "ghost danger");
    removeBtn.hidden = ed.isEmpty();
    const form = h("form", {}, card({ title: "Custom headers",
      hint: "Extra headers from a pasted configuration, sent with every request to this server. Secret values are stored encrypted and never shown.",
      body: [ed.el, out2],
      foot: [removeBtn, h("span", { class: "spacer" }), save2] }));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const cfg = ed.read();
      const r = await busy(save2, "Saving…", () => api("PUT", "/api/mcp/servers/" + encodeURIComponent(s.id),
        { headers: cfg.headers, secrets: cfg.secrets, clear_secrets: cfg.clearSecrets }));
      if (!r.ok) { failIn(out2, errMsg(r)); return; }
      setSlot(out2);
      toast("Custom headers saved.");
      refresh();
    });
    return form;
  }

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

  // toolRow shows one tool with its approval switch. The switch sits in a
  // fixed left column with its state word underneath, so the words never
  // push the row around as they change length; the tool's name, badges and
  // description sit to the right.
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
    return h("div", { class: "tool-row" },
      h("div", { class: "tool-toggle" }, sw.el),
      h("div", { class: "tool-text" },
        h("span", { class: "row" }, t.name, t.billable ? badge("May cost money", "warn") : null, t.recommended ? badge("Recommended") : null),
        t.description ? h("span", { class: "hint" }, t.description) : null));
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
