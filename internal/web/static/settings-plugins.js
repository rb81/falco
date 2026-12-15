// Falco web UI: the Plugins tab of the settings screen.
"use strict";

// pluginsTab lists the bundled plugins, one card each. Optional ones can be
// installed and removed; built-in ones are marked and cannot be removed.
async function pluginsTab(box) {
  let gone = false;
  const draw = async () => {
    const d = await loadOr(box, "/api/plugins");
    if (!d || gone) return;
    const one = (p) => recordCard({ title: p.name,
      pills: [p.protected ? pill("Built in", "info") : p.installed ? pill("Installed", "ok") : pill("Not installed"),
        p.outdated ? pill(p.outdated + (p.outdated === 1 ? " account needs an update" : " accounts need updates"), "warn") : null],
      text: p.purpose, facts: ["Type: " + p.adapter, "version " + p.version],
      actions: [p.protected ? null : p.installed ? button("Uninstall", () => uninstall(p), "small ghost danger", { "aria-label": "Uninstall " + p.name })
        : button("Install", () => install(p), "small primary", { "aria-label": "Install " + p.name })] });
    fill(box, h("section", { class: "section" },
      sectionHead("Available plugins", "Built-in plugins are always installed. Optional ones are added or removed here."),
      d.plugins.length ? recordList(d.plugins, one, SETTINGS_PAGE) : emptyCard("tool", "No plugins available", "Plugins that Falco ships with will appear here.")));
  };

  async function install(p) {
    const r = await api("POST", "/api/plugins/" + encodeURIComponent(p.id) + "/install");
    if (!r.ok) toast(errMsg(r), "bad"); else toast(p.name + " installed.");
    draw();
  }
  async function uninstall(p) {
    const what = p.instances ? " Its " + p.instances + " account(s), their secrets, tool approvals and skill are deleted." : " Its skill is deleted.";
    if (!await confirmDialog("Uninstall " + p.name + "?", "The plugin is removed from Falco." + what + " Past conversations keep their history.", "Uninstall", true)) return;
    const r = await api("DELETE", "/api/plugins/" + encodeURIComponent(p.id));
    if (!r.ok) toast(errMsg(r), "bad"); else toast(p.name + " uninstalled.");
    draw();
  }
  await draw();
  return () => { gone = true; };
}
