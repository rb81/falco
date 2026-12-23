// Falco web UI: one voice model as a card, its download status, a read-only
// details view and the approval dialog. A model is downloaded once, after the
// user approves the hosts the files come from, checked against pinned hashes
// and then runs fully on this device. Downloads wait in a queue and run one at
// a time. A source can be replaced by the user's own mirror, in the dialog.
"use strict";

// voiceSize formats a byte count for people.
function voiceSize(n) {
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + " GB";
  if (n >= 1 << 20) return Math.round(n / (1 << 20)) + " MB";
  return Math.max(1, Math.round(n / 1024)) + " KB";
}

// voiceHostOf returns the host[:port] of a URL as the server compares it, or "".
function voiceHostOf(url) {
  try { const u = new URL(url); return u.protocol === "https:" ? u.host.toLowerCase() : ""; } catch (e) { return ""; }
}

// voiceHosts lists the distinct hosts a model's download contacts, given the
// source addresses in use (a map of source id to address; others use the default).
function voiceHosts(p, use) {
  return [...new Set(p.sources.map((s) => voiceHostOf((use && use[s.id]) || s.override || s.base_url)))];
}

// voiceNeeds says in words what a model asks of the device.
function voiceNeeds(p) {
  const r = p.requirements || {};
  if (!r.min_memory_mb) return "";
  return "about " + (r.min_memory_mb >= 1024 ? (r.min_memory_mb / 1024).toFixed(1).replace(".0", "") + " GB" : r.min_memory_mb + " MB") + " of memory" + (r.webgpu === "required" ? " and WebGPU" : "");
}

// voiceStatus is the status area of a model card: a pill and, where it helps,
// a progress bar with the numbers, or the reason a download failed.
function voiceStatus(p) {
  const s = p.status;
  const size = voiceSize(s.total);
  if (s.state === "ready") {
    return [h("div", { class: "status-line" }, pill("Ready", "ok"), h("span", { class: "hint" }, "Downloaded and checked. It runs on this device."))];
  }
  if (s.state === "queued") {
    return [h("div", { class: "status-line" }, pill("Queued, position " + s.position, "info"),
      h("span", { class: "hint" }, "Starts when the download ahead has finished. One download runs at a time."))];
  }
  if (s.state === "downloading" || s.state === "partial") {
    const pct = s.total ? Math.floor(100 * s.done / s.total) : 0;
    const bits = [pct + "%", voiceSize(s.done) + " of " + size];
    if (s.state === "downloading" && s.speed) bits.push(voiceSize(s.speed) + "/s");
    if (s.state === "downloading" && s.file) bits.push(s.file);
    return [
      h("div", { class: "status-line" }, s.state === "downloading" ? pill("Downloading", "info") : pill("Partly downloaded", "warn"),
        // The numbers are separate facts on one meta line, not a hand-joined string.
        s.state === "downloading" ? metaLine(bits) : h("span", { class: "hint" }, voiceSize(s.done) + " of " + size + " kept. A new download continues from there.")),
      h("progress", { max: s.total || 1, value: s.done, "aria-label": "Download progress of " + p.name })];
  }
  if (s.state === "error") {
    return [h("div", { class: "status-line" }, pill("Failed", "bad")),
      h("p", { class: "notice bad", role: "alert" }, s.error || "The download failed for an unknown reason."),
      s.done ? h("p", { class: "hint" }, voiceSize(s.done) + " were kept, so Retry continues from there.") : null];
  }
  return [h("div", { class: "status-line" }, pill("Not downloaded"), h("span", { class: "hint" }, "Download " + size + " to use it. Nothing is fetched until you approve."))];
}

// voiceCard shows one model. ctx gives the actions: approve(p), cancel(p),
// remove(p), where approve opens the dialog that sends the download request.
function voiceCard(p, ctx) {
  const st = p.status.state;
  const licences = [...new Set(p.sources.map((s) => s.licence).filter(Boolean))];
  // A model that is already downloaded has a size, not a download size.
  const rows = [[st === "ready" ? "Size" : "Download size", voiceSize(p.status.total)], ["Version", p.version]];
  if (p.kind === "tts" && p.voices.length) rows.push(["Voices", p.voices.map((v) => v.label).join(", ")]);
  if (voiceNeeds(p)) rows.push(["Needs", voiceNeeds(p)]);
  if (licences.length) rows.push(["Licence", licences.join(", ")]);
  const label = (t) => ({ "aria-label": t + " " + p.name });
  const details = button("Sources & details", () => voiceDetails(p), "small ghost", label("Sources and details of"));
  let actions;
  if (st === "queued" || st === "downloading") actions = [button(st === "queued" ? "Remove from queue" : "Cancel download", () => ctx.cancel(p), "small", label("Cancel the download of")), details];
  else if (st === "ready") actions = [button("Delete files", () => ctx.remove(p), "small ghost danger", label("Delete the files of")), details];
  else actions = [button(st === "error" ? "Retry" : "Download (" + voiceSize(p.status.total) + ")", () => ctx.approve(p, true), "small primary", label(st === "error" ? "Retry the download of" : "Download")),
    st === "partial" ? button("Delete files", () => ctx.remove(p), "small ghost danger", label("Delete the files of")) : null, details];
  return recordCard({ title: p.name, label: p.name, text: p.purpose, status: voiceStatus(p), actions, stacked: true, table: settingsFacts(rows) });
}

// voiceDetails opens a read-only dialog with a model's facts and the sources
// its files come from. It sends nothing: approving a download happens in the
// download dialog (voiceDialog), never here.
function voiceDetails(p) {
  const licences = [...new Set(p.sources.map((s) => s.licence).filter(Boolean))];
  const rows = [["Version", p.version], ["Size", voiceSize(p.status.total)]];
  if (p.kind === "tts" && p.voices.length) rows.push(["Voices", p.voices.map((v) => v.label).join(", ")]);
  if (voiceNeeds(p)) rows.push(["Needs", voiceNeeds(p)]);
  if (licences.length) rows.push(["Licence", licences.join(", ")]);
  return openDialog("Sources and details of " + p.name, (close) => h("div", { class: "dialog-body" },
    h("p", { class: "hint" }, p.purpose),
    settingsFacts(rows),
    p.sources.length ? h("fieldset", { class: "group" }, h("legend", {}, "Sources"),
      p.sources.map((s) => {
        const addr = s.override || s.base_url;
        return h("div", { class: "stack" },
          h("p", { class: "hint" }, "Source “" + s.id + "”: files from " + (voiceHostOf(addr) || addr)),
          settingsFacts([["Address", addr], ["Licence", s.licence || "Not stated"], ["Version", s.version]]));
      })) : null,
    dialogFoot(button("Close", () => close(null), "ghost"))), true);
}

// voiceDialog asks the user to approve downloading one or more models and
// sends the requests. With one model it also shows its facts and lets the user
// replace each source address with their own mirror. When every model is
// already downloaded there is nothing to approve and the main button only
// refreshes the statuses. onDone runs after the requests were accepted (or
// after that refresh).
function voiceDialog(d, ps, focusAction, onDone) {
  const one = ps.length === 1 ? ps[0] : null;
  const title = one ? one.name : "Download " + ps.length + " models";
  return openDialog(title, (close) => {
    const overrides = Object.assign({}, d.prefs.overrides);
    const inputs = one ? one.sources.map((s) => input("url", s.override, { placeholder: s.base_url, inputmode: "url" })) : [];
    const use = () => { const m = Object.assign({}, overrides); if (one) one.sources.forEach((s, i) => { const v = inputs[i].value.trim(); if (v) m[s.id] = v; else delete m[s.id]; }); return m; };
    const chips = h("div", { class: "host-chips", "aria-live": "polite" });
    const allHosts = () => [...new Set(ps.flatMap((p) => voiceHosts(p, use())))];
    const showHosts = () => chips.replaceChildren(...allHosts().map((x) => (x ? h("span", { class: "host-chip" }, x) : h("span", { class: "pill bad" }, "Not an https address"))));
    inputs.forEach((i) => i.addEventListener("input", showHosts));
    showHosts();
    const out = slotEl();
    const total = ps.reduce((n, p) => n + p.status.total, 0);
    const busyNow = ps.every((p) => p.status.state === "queued" || p.status.state === "downloading");
    const allReady = ps.every((p) => p.status.state === "ready");
    const go = h("button", { type: "button", class: "btn primary", autofocus: focusAction ? "" : null }, allReady ? "Check again" : "Approve and download " + voiceSize(total));
    go.addEventListener("click", async () => {
      // With every model already downloaded there is nothing to approve:
      // "Check again" reloads the statuses instead of posting another download.
      if (allReady) { close(null); onDone(); return; }
      if (allHosts().some((x) => !x)) { failIn(out, "Every source must be an https address."); return; }
      const r = await busy(go, "Queueing…", async () => {
        const m = use();
        const saved = await api("PUT", "/api/voice", Object.assign({}, d.prefs, { overrides: m }));
        if (!saved.ok) return saved;
        for (const p of ps) {
          if (p.status.state === "queued" || p.status.state === "downloading") continue;
          const res = await api("POST", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/download", { approved_hosts: voiceHosts(p, m) });
          if (!res.ok) return res;
        }
        return { ok: true };
      });
      if (!r.ok) { failIn(out, errMsg(r)); return; }
      close(null);
      toast(ps.length > 1 ? "Downloads queued." : "Download queued.");
      onDone();
    });
    const facts = one ? settingsFacts([["Version", one.version], ["Size", voiceSize(one.status.total)],
      ["Licence", [...new Set(one.sources.map((s) => s.licence))].join(", ")], ["Needs", voiceNeeds(one) || "Nothing special"]]) :
      h("ul", { class: "plain" }, ps.map((p) => h("li", {}, p.name + " (" + voiceSize(p.status.total) + ")")));
    return h("div", { class: "dialog-body" },
      one ? h("p", { class: "hint" }, one.purpose) : null,
      facts,
      one && one.status.state === "error" ? h("p", { class: "notice bad", role: "alert" }, "Last attempt failed: " + (one.status.error || "unknown reason")) : null,
      h("div", { class: "notice info" }, h("div", { class: "stack" },
        h("strong", {}, "Files will be fetched from"), chips,
        h("p", {}, "Each file is checked against a fixed hash and rejected if it differs. Only file requests go to these hosts."))),
      one ? h("fieldset", { class: "group" }, h("legend", {}, "Sources"),
        // The label stays the same for every source; the source's id, licence
        // and version move into the hint, out of the label.
        ...one.sources.map((s, i) => field("Mirror address (optional)", inputs[i],
          "Source “" + s.id + "”" + (s.licence ? ", " + s.licence : "") + (s.version ? ", version " + s.version : "") +
          ". Leave empty to use " + s.base_url + ". Your own mirror must serve the same files."))) : null,
      out,
      dialogFoot(button("Cancel", () => close(null), "ghost"), busyNow ? null : go));
  }, true);
}
