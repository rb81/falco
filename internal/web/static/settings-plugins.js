// Falco web UI: the Plugins tab of the settings screen.
"use strict";

// pluginsTab lists the bundled plugins in a table. Optional ones can be
// installed and removed; built-in ones are marked and cannot be removed.
async function pluginsTab(box) {
  let gone = false;
  const draw = async () => {
    const d = await loadOr(box, "/api/plugins");
    if (!d || gone) return;
    const table = dataTable([
      { label: "Name", cls: "main", cell: (p) => p.name },
      { label: "Type", cls: "muted", cell: (p) => p.adapter },
      { label: "Version", cls: "muted", cell: (p) => p.version },
      { label: "Status", cell: (p) => [p.protected ? pill("Built in", "info") : p.installed ? pill("Installed", "ok") : pill("Not installed"), p.outdated ? pill(p.outdated + (p.outdated === 1 ? " account needs an update" : " accounts need updates"), "warn") : null] },
      { label: "Purpose", cls: "text", cell: (p) => p.purpose },
      { label: "Actions", cls: "actions", cell: (p) => [
        button("Details", () => details(p), "small ghost", { "aria-label": "Details of " + p.name }),
        p.protected ? null : p.installed ? button("Uninstall", () => uninstall(p), "small ghost danger", { "aria-label": "Uninstall " + p.name })
          : button("Install", () => install(p), "small", { "aria-label": "Install " + p.name })] },
    ], d.plugins, { caption: "Plugins", onOpen: details, pageSize: SETTINGS_PAGE });
    fill(box, card({ title: "Available plugins", hint: "Built-in plugins are always installed. Optional ones are added or removed here.", flush: true,
      body: d.plugins.length ? table : emptyIn("tool", "No plugins available", "Plugins that Falco ships with will appear here.") }));
  };

  // details shows one plugin's full description in a dialog.
  function details(p) {
    return openDialog(p.name, (close) => h("div", { class: "dialog-body" },
      settingsFacts([["Type", p.adapter], ["Version", p.version], ["Status", p.protected ? "Built in" : p.installed ? "Installed" : "Not installed"]]),
      h("p", {}, p.purpose),
      dialogFoot(button("Close", () => close(null), "primary"))));
  }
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
