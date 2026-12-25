// Settings > Web reading: the scraper as one feature, not an account. The
// page shows the plugin's on/off switch and its approved addresses as a
// collection table whose row menu holds the confirmed Revoke; addresses the
// agent asks to read wait on the Review page. The plugin is a feature plugin
// (instances: false), so there is no account list here — the core keeps one
// hidden instance for it.
"use strict";

// readingTab draws the Web reading page. It reloads itself after every
// change, so the switch and the grants always show live state.
async function readingTab(box, page) {
  const out = slotEl();
  const body = h("div", { class: "stack-lg" }, out);
  box.replaceChildren(body);

  const draw = async () => {
    const r = await api("GET", "/api/reading");
    if (!r.ok) {
      if (r.status === 404) {
        setSlot(out, h("p", { class: "notice" }, "The web scraper is not installed. Install it in ",
          h("a", { href: "#/settings/plugins" }, "Settings, Plugins"), "."));
        return;
      }
      setSlot(out, loadErrorNotice("web reading", errMsg(r), draw));
      return;
    }
    const d = r.data;
    setSlot(out, readingCards(d, draw));
  };

  await draw();
  return () => {};
}

// readingCards builds the page content from one loaded state.
function readingCards(d, redraw) {
  const note = slotEl();
  const p = d.plugin;
  const sw = switchEl("Enabled", p.enabled, async (on) => {
    const r = await api("PUT", "/api/reading", { enabled: on });
    if (!r.ok) { failIn(note, errMsg(r)); return false; }
    toast(on ? "Web reading is on." : "Web reading is off. The agent cannot read pages until you turn it on.");
    redraw();
    return true;
  }, ["Off", "On"]);

  // revoke asks once, then removes the grant; a failure stays inline next to
  // the page content instead of vanishing in a toast.
  const revoke = async (g) => {
    const noun = g.scope === "host" ? "this whole site" : "this page";
    if (!await confirmDialog("Revoke " + noun + "?", "The agent can no longer read " + noun + " without asking again. Stored pages stay searchable.", "Revoke", true)) return;
    const r = await api("DELETE", "/api/reading/grants", g);
    if (!r.ok) { failIn(note, errMsg(r)); return; }
    toast("Revoked.");
    redraw();
  };

  // The row menu is the only home of Revoke: destructive actions never sit as
  // bare row buttons, and the menu keeps it last and confirmed.
  const rowMenu = (g) => menuButton("more", "Actions for " + grantURL(g), [
    { label: "Revoke", icon: "trash", danger: true, onclick: () => revoke(g) },
  ]);

  const grants = d.grants || [];
  const head = sectionHead("Approved addresses", "Addresses the agent may read without asking again. Revoking one stops the next fetch at once.");
  const count = h("span", { class: "count" });
  head.querySelector("h2").append(count);
  count.hidden = grants.length === 0;
  fill(count, String(grants.length), h("span", { class: "sr-only" }, grants.length === 1 ? " address" : " addresses"));

  const list = grants.length ? dataTable([
    { label: "Address", cls: "main", cell: (g) => [grantURL(g), h("span", { class: "sub" }, g.scope === "host" ? "Whole site" : "This page")] },
    { label: "Added", cls: "muted", cell: (g) => [relTime(g.created_at), h("span", { class: "sub" }, new Date(g.created_at).toLocaleString())] },
    { label: "Actions", cls: "actions", cell: rowMenu },
  ], grants, { caption: "Approved addresses", pageSize: SETTINGS_PAGE }) :
    emptyIn("globe", "No approved addresses", "When the agent asks to read an address, approve it on the Review page — this page or the whole site — and it will appear here.",
      h("a", { class: "btn", href: "#/review" }, "Open Review"));

  return h("div", { class: "stack-lg" },
    note,
    card({ title: p.name,
      help: "Reads web pages the agent asks for, once you approve each address.",
      body: [
        settingsFacts([["Version", p.version]]),
        settingRow("Enabled", "Off stops every fetch at once; approved addresses and stored pages are kept.", sw.el),
     ] }),
    head,
    list,
  );
}

// grantURL renders one grant as a readable address: a host grant shows its
// root, a page grant its exact address, query string included.
function grantURL(g) {
  const port = g.port && !((g.scheme === "https" && g.port === 443) || (g.scheme === "http" && g.port === 80)) ? ":" + g.port : "";
  const base = g.scheme + "://" + g.host + port;
  if (g.scope === "host") return base;
  return base + (g.path || "/") + (g.query ? "?" + g.query : "");
}
