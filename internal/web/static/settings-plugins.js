// Falco web UI: the Plugins tab of the settings screen.
"use strict";

// pluginsTab lists the plugins, one card each. Optional ones can be installed
// and removed, required ones cannot be removed, and third-party ones are added
// from a zip file after a review and deleted from their card.
async function pluginsTab(box) {
  let gone = false;
  const draw = async () => {
    const d = await loadOr(box, "/api/plugins");
    if (!d || gone) return;
    const one = (p) => recordCard({ title: p.name,
      pills: [p.protected ? pill("Required", "info") : p.installed ? pill("Installed", "ok") : pill("Not installed"),
        p.official ? pill("Official", "ok") : p.protected ? null : pill("Third party", "warn"),
        p.outdated ? pill(p.outdated + (p.outdated === 1 ? " account needs an update" : " accounts need updates"), "warn") : null],
      text: p.purpose, facts: ["Type: " + p.adapter, "version " + p.version].concat(p.author ? [byline(p)] : []),
      actions: [p.protected ? null : p.installed ? (p.official ? button("Uninstall", () => uninstall(p), "small ghost danger", { "aria-label": "Uninstall " + p.name })
          : button("Delete", () => remove(p), "small ghost danger", { "aria-label": "Delete " + p.name }))
        : button("Install", () => install(p), "small primary", { "aria-label": "Install " + p.name })] });
    const file = h("input", { type: "file", accept: ".zip,application/zip", hidden: true, "aria-label": "Plugin zip file" });
    file.addEventListener("change", async () => {
      const f = file.files[0];
      file.value = "";
      if (f && await reviewUpload(f)) { draw(); settingsRefreshTabs(); }
    });
    fill(box, h("section", { class: "section" },
      sectionHead("Available plugins", "Required plugins are always installed. The others are added or removed here.",
        h("div", {}, button("Add a plugin", () => file.click(), "secondary"), file)),
      d.plugins.length ? recordList(d.plugins, one, SETTINGS_PAGE) : emptyCard("tool", "No plugins available", "Plugins that Falco ships with will appear here.")));
  };

  async function install(p) {
    const r = await api("POST", "/api/plugins/" + encodeURIComponent(p.id) + "/install");
    if (!r.ok) toast(errMsg(r), "bad"); else toast(p.name + " installed.");
    draw(); settingsRefreshTabs();
  }
  async function uninstall(p) {
    const what = p.instances ? " Its " + p.instances + " account(s), their secrets, tool approvals and skill are deleted." : " Its skill is deleted.";
    if (!await confirmDialog("Uninstall " + p.name + "?", "The plugin is removed from Falco." + what + " Past conversations keep their history.", "Uninstall", true)) return;
    const r = await api("DELETE", "/api/plugins/" + encodeURIComponent(p.id));
    if (!r.ok) toast(errMsg(r), "bad"); else toast(p.name + " uninstalled.");
    draw(); settingsRefreshTabs();
  }
  async function remove(p) {
    if (!await confirmDialog("Delete " + p.name + "?", "This removes the plugin and its settings and accounts from Falco. Logs and audit history are kept.", "Delete", true)) return;
    const r = await api("DELETE", "/api/plugins/" + encodeURIComponent(p.id));
    if (!r.ok) toast(errMsg(r), "bad"); else toast(p.name + " deleted.");
    draw(); settingsRefreshTabs();
  }
  await draw();
  return () => { gone = true; };
}

// byline shows "by Author" on a plugin card; the name links to the author's
// page when the plugin gives a safe https address for it.
function byline(p) {
  const url = p.author_url ? safeRepo(p.author_url) : null;
  return url ? h("span", {}, "by ", h("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, p.author)) : "by " + p.author;
}

// safeRepo returns a repository address only when it is a valid https link, so
// a plugin cannot put another kind of link on the page.
function safeRepo(url) {
  try { const u = new URL(url); return u.protocol === "https:" ? u.href : null; } catch (e) { return null; }
}

// reviewTable shows what the plugin asks to use as a table. High risk rows are
// tinted and every risk is also written in words.
function reviewTable(rows) {
  const kinds = { high: "bad", medium: "warn" };
  const t = dataTable([
    { label: "Kind", cls: "main", cell: (r) => r.kind },
    { label: "Detail", cell: (r) => r.detail },
    { label: "Risk", cell: (r) => pill(r.risk, kinds[r.risk] || "") },
  ], rows, { caption: "What the plugin asks to use" });
  t.querySelectorAll("tbody tr").forEach((tr, i) => { if (rows[i].risk === "high") tr.classList.add("risk-high"); });
  return t;
}

// reviewFindings groups findings by severity, blocking ones first.
function reviewFindings(list) {
  const groups = [["block", "bad", "Blocked"], ["warn", "warn", "Warnings"], ["info", "info", "Notes"]];
  return groups.map(([sev, kind, title]) => {
    const items = list.filter((f) => f.severity === sev);
    return items.length ? h("div", { class: "notice " + kind, role: sev === "block" ? "alert" : null },
      h("div", {}, h("strong", {}, title), h("ul", {}, items.map((f) => h("li", {}, f.text))))) : null;
  });
}

// reviewUpload sends a zip to the server, shows the review and installs the
// plugin if the user agrees. It resolves true when a plugin was installed. A
// staged upload that is not installed (cancel, close, Escape) is discarded.
async function reviewUpload(file) {
  const up = await api("POST", "/api/plugins/upload", file, "application/zip");
  if (!up.ok) { toast(errMsg(up), "bad"); return false; }
  const rv = up.data.review || {};
  const token = up.data.token || "";
  const blocked = !!rv.blocked || !token;
  const repo = rv.repo ? safeRepo(rv.repo) : null;
  const maker = rv.author_url ? safeRepo(rv.author_url) : null;
  const rows = [["Maker", maker ? h("a", { href: maker, target: "_blank", rel: "noopener noreferrer" }, rv.author || maker) : rv.author || "Unknown"], ["Published", rv.published || "Unknown"], ["Licence", rv.licence || "Not stated"],
    ["Source", repo ? h("a", { href: repo, target: "_blank", rel: "noopener noreferrer" }, repo) : rv.repo ? "Not a valid https link" : "Not stated"],
    ["Fingerprint", h("code", {}, String(rv.digest || "").replace(/^sha256:/, "").slice(0, 12))]];
  const result = await openDialog("Add " + (rv.name || "a plugin") + (rv.version ? " " + rv.version : ""), (done) => {
    const slot = slotEl();
    const install = button("Install", async () => {
      install.disabled = true;
      const r = await api("POST", "/api/plugins/upload/" + encodeURIComponent(token) + "/confirm");
      if (r.ok) { done("ok"); return; }
      install.disabled = false;
      failIn(slot, r.status === 404 ? "This review has expired. Choose the file again." : errMsg(r));
    }, "primary");
    return h("div", { class: "dialog-body" },
      rv.purpose ? h("p", {}, rv.purpose) : null,
      rv.replaces ? h("p", { class: "notice info" }, "This replaces the installed version " + rv.replaces + ".") : null,
      settingsFacts(rows),
      (rv.permissions || []).length ? reviewTable(rv.permissions) : h("p", { class: "hint" }, "This plugin asks for no special access."),
      reviewFindings(rv.findings || []),
      blocked ? null : h("p", { class: "notice warn" }, "Plugin code runs inside Falco. Only install it if you trust its maker. You are responsible for that choice."),
      slot,
      dialogFoot(button(blocked ? "Close" : "Cancel", () => done(null), "ghost"), blocked ? null : install));
  }, true);
  if (result === "ok") {
    toast((rv.name || "Plugin") + " installed.");
    return true;
  }
  if (token) await api("DELETE", "/api/plugins/upload/" + encodeURIComponent(token));
  return false;
}
