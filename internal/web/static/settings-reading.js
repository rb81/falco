// Settings > Web reading: the scraper as one feature, not an account. The
// page shows the plugin's on/off switch and its approved addresses (with
// confirmed revoke); addresses the agent asks to read wait on the Review
// page. The plugin is a feature plugin (instances: false), so there is no
// account list here — the core keeps one hidden instance for it.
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

  const grants = (d.grants || []).map((g) => h("div", { class: "tool-row" },
    h("div", {},
      h("div", {}, g.scope === "host" ? "Whole site" : "This page"),
      h("div", { class: "hint" }, grantLabel(g))),
    button("Revoke", async () => {
      const noun = g.scope === "host" ? "this whole site" : "this page";
      if (!await confirmDialog("Revoke " + noun + "?", "The agent can no longer read " + noun + " without asking again. Stored pages stay searchable.", "Revoke", true)) return;
      const r = await api("DELETE", "/api/reading/grants", g);
      if (!r.ok) { failIn(note, errMsg(r)); return; }
      toast("Revoked.");
      redraw();
    }, "ghost danger")));

  return h("div", { class: "stack-lg" },
    note,
    card({ title: p.name,
      body: [
        h("dl", { class: "facts" },
          h("dt", {}, "Version"), h("dd", {}, p.version),
          h("dt", {}, "What it does"), h("dd", {}, "Reads web pages the agent asks for, once you approve each address.")),
        settingRow("Enabled", "Off stops every fetch at once; approved addresses and stored pages are kept.", sw.el),
     ] }),
    card({ title: "Approved addresses",
      body: [
        grants.length ? h("div", { class: "stack" }, grants) :
          h("p", { class: "hint" }, "Nothing approved yet. When the agent asks to read an address, the request waits on the ",
            h("a", { href: "#/review" }, "Review page"), " — approve this page or the whole site there."),
     ] }),
  );
}

// grantLabel renders one grant as a readable address.
function grantLabel(g) {
  const port = g.port && !((g.scheme === "https" && g.port === 443) || (g.scheme === "http" && g.port === 80)) ? ":" + g.port : "";
  const base = g.scheme + "://" + g.host + port;
  if (g.scope === "host") return base + " — any page";
  return base + (g.path || "/") + (g.query ? "?" + g.query : "");
}
