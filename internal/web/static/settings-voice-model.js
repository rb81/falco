// Falco web UI: one voice model's own page, #/settings/voice/<id>. A local
// model's page shows its facts and download state, the sources its files come
// from (the hosts to approve and optional mirror addresses) and the download,
// cancel and delete actions. A multi-engine plugin shows one such card per
// engine, each with its own state, mirrors and actions. An online voice's page
// is its privacy facts, key and agreement form (settings-voice-remote.js).
// Approval happens here, on the page, never in a modal: the hosts are listed
// before the request is sent, every file is checked against a pinned hash and
// the model then runs fully on this device. Downloads wait in a queue and run
// one at a time. Byte counts are formatted with fmtBytes (ui-format.js).
"use strict";

// VOICE_BUSY lists the download states that keep the page polling.
const VOICE_BUSY = ["queued", "downloading"];

// voiceOverrideKey names one source's mirror address the way the server keys
// overrides in the voice preferences: plugin[/engine]/source.
function voiceOverrideKey(pluginID, engineID, sourceID) {
  return engineID ? pluginID + "/" + engineID + "/" + sourceID : pluginID + "/" + sourceID;
}

// modelStates flattens the download states of an overview reply to one entry
// per model: a flat plugin contributes its own status, a multi-engine plugin
// one entry per engine, named with the engine's label. Each entry also carries
// its plugin (and engine, for one) so a table can render a row per model.
function modelStates(d) {
  const out = [];
  for (const p of d.plugins) {
    if (p.engines && p.engines.length) {
      for (const e of p.engines) out.push({ key: p.id + "/" + e.id, name: p.name + " · " + e.label, status: e.status, plugin: p, engine: e });
    } else {
      out.push({ key: p.id, name: p.name, status: p.status, plugin: p, engine: null });
    }
  }
  return out;
}

// modelsBusy says whether any model of the reply is queued or downloading.
function modelsBusy(d) {
  return modelStates(d).some((m) => VOICE_BUSY.includes(m.status.state));
}

// voiceHostOf returns the host[:port] of a URL as the server compares it, or "".
function voiceHostOf(url) {
  try { const u = new URL(url); return u.protocol === "https:" ? u.host.toLowerCase() : ""; } catch (e) { return ""; }
}

// voiceHosts lists the distinct hosts and redirect-host patterns a model's
// download contacts. values maps a source's full override key to the typed
// mirror address ("" means the default address); a typed mirror drops that
// source's redirect hosts, matching the server-side targets() behavior. The
// approved_hosts sent on download must match the server's Hosts() exactly.
function voiceHosts(pluginID, engineID, sources, values) {
  const out = [];
  for (const s of sources) {
    const typed = (values[voiceOverrideKey(pluginID, engineID, s.id)] || "").trim();
    const host = voiceHostOf(typed || s.base_url);
    if (host) out.push(host);
    // Redirect hosts apply only while no mirror replaces the source address.
    if (!typed && Array.isArray(s.redirect_hosts)) {
      for (const r of s.redirect_hosts) {
        const pattern = String(r).trim().toLowerCase();
        if (pattern) out.push(pattern);
      }
    }
  }
  return [...new Set(out)];
}

// voiceNeeds says in words what a model asks of the device.
function voiceNeeds(requirements) {
  const r = requirements || {};
  if (!r.min_memory_mb) return "";
  return "about " + (r.min_memory_mb >= 1024 ? (r.min_memory_mb / 1024).toFixed(1).replace(".0", "") + " GB" : r.min_memory_mb + " MB") + " of memory" + (r.webgpu === "required" ? " and WebGPU" : "");
}

// voiceStatus is the status area of a model view: a pill and, where it helps,
// a progress bar with the numbers, or the reason a download failed. view is
// { name, status }.
function voiceStatus(view) {
  const s = view.status;
  const size = fmtBytes(s.total);
  if (s.state === "ready") {
    return [h("div", { class: "status-line" }, pill("Ready", "ok"), h("span", { class: "hint" }, "Downloaded and checked. It runs on this device."))];
  }
  if (s.state === "queued") {
    return [h("div", { class: "status-line" }, pill("Queued, position " + s.position, "info"),
      h("span", { class: "hint" }, "Starts when the download ahead has finished. One download runs at a time."))];
  }
  if (s.state === "downloading" || s.state === "partial") {
    const pct = s.total ? Math.floor(100 * s.done / s.total) : 0;
    const bits = [pct + "%", fmtBytes(s.done) + " of " + size];
    if (s.state === "downloading" && s.speed) bits.push(fmtBytes(s.speed) + "/s");
    if (s.state === "downloading" && s.file) bits.push(s.file);
    return [
      h("div", { class: "status-line" }, s.state === "downloading" ? pill("Downloading", "info") : pill("Partly downloaded", "warn"),
        // The numbers are separate facts on one meta line, not a hand-joined string.
        s.state === "downloading" ? metaLine(bits) : h("span", { class: "hint" }, fmtBytes(s.done) + " of " + size + " kept. A new download continues from there.")),
      h("progress", { max: s.total || 1, value: s.done, "aria-label": "Download progress of " + view.name })];
  }
  if (s.state === "error") {
    return [h("div", { class: "status-line" }, pill("Failed", "bad")),
      h("p", { class: "notice bad", role: "alert" }, s.error || "The download failed for an unknown reason."),
      s.done ? h("p", { class: "hint" }, fmtBytes(s.done) + " were kept, so Retry continues from there.") : null];
  }
  return [h("div", { class: "status-line" }, pill("Not downloaded"), h("span", { class: "hint" }, "Download " + size + " to use it. Nothing is fetched until you approve."))];
}

// voiceFactRows builds the fact rows of one model view: its download size,
// version, voices, device needs and licences.
function voiceFactRows(view) {
  const rows = [[view.status.state === "ready" ? "Size" : "Download size", fmtBytes(view.status.total)], ["Version", view.version]];
  if (view.voices && view.voices.length) rows.push(["Voices", view.voices.map((v) => v.label).join(", ")]);
  if (voiceNeeds(view.requirements)) rows.push(["Needs", voiceNeeds(view.requirements)]);
  const licences = [...new Set(view.sources.map((s) => s.licence).filter(Boolean))];
  if (licences.length) rows.push(["Licence", licences.join(", ")]);
  return rows;
}

// voiceModelCard builds the download card of one model view — a flat plugin's
// model or one engine of a multi-engine plugin. view carries { engineID, name,
// title, detail, status, sources, facts, help }. The mirror inputs are built
// once and never rebuilt, so a typed address survives polling; draw(data)
// updates the status area and the actions in place. latest() returns the
// freshest overview reply, refresh() reloads it.
function voiceModelCard(p, view, latest, refresh) {
  const engineID = view.engineID || "";
  // route builds this view's API path: the engine-explicit routes for an
  // engine, the plugin-level routes for a flat model.
  const route = (suffix) => "/api/voice/plugins/" + encodeURIComponent(p.id) + (engineID ? "/engines/" + encodeURIComponent(engineID) : "") + suffix;
  const statusSlot = h("div", { class: "stack" });
  // footSlot lives inside the card's own foot (display: contents, so its
  // buttons take part in the foot's layout); its buttons are rebuilt as the
  // download state changes, while the mirror inputs above stay untouched.
  const footSlot = h("div", { class: "foot-slot" });
  const out = slotEl();

  // values reads the typed mirror addresses, keyed the way the server keys
  // overrides: plugin[/engine]/source.
  const inputs = view.sources.map((s) => input("url", s.override, { placeholder: s.base_url, inputmode: "url" }));
  const values = () => {
    const m = {};
    view.sources.forEach((s, i) => { m[voiceOverrideKey(p.id, engineID, s.id)] = inputs[i].value; });
    return m;
  };
  const chips = h("div", { class: "host-chips", "aria-live": "polite" });
  const allHosts = () => voiceHosts(p.id, engineID, view.sources, values());
  const showHosts = () => chips.replaceChildren(...allHosts().map((x) => (x ? h("span", { class: "host-chip" }, x) : h("span", { class: "pill bad" }, "Not an https address"))));
  inputs.forEach((i) => i.addEventListener("input", showHosts));
  showHosts();

  // cur returns this view's fresh data from an overview reply.
  const cur = (data) => {
    const pl = (data.plugins || []).find((x) => x.id === p.id);
    if (!pl) return null;
    return engineID ? (pl.engines || []).find((e) => e.id === engineID) || null : pl;
  };

  // approve saves the mirror addresses and queues the download, sending the
  // hosts as the approval of where the files come from.
  const approveBtn = h("button", { type: "button", class: "btn primary" });
  approveBtn.addEventListener("click", async () => {
    if (allHosts().some((x) => !x)) { failIn(out, "Every source must be an https address."); return; }
    const r = await busy(approveBtn, "Queueing…", async () => {
      const vals = values();
      const m = Object.assign({}, latest().prefs.overrides);
      for (const k of Object.keys(vals)) { if (vals[k].trim()) m[k] = vals[k].trim(); else delete m[k]; }
      const saved = await api("PUT", "/api/voice", Object.assign({}, latest().prefs, { overrides: m }));
      if (!saved.ok) return saved;
      return api("POST", route("/download"), { approved_hosts: allHosts() });
    });
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    toast("Download queued.");
    refresh();
  });

  // cancel takes the model out of the queue or stops its running download;
  // the part already downloaded is kept.
  async function cancel() {
    const queued = view.status.state === "queued";
    const r = await api("POST", route("/cancel"));
    if (!r.ok) toast(errMsg(r), "bad"); else toast(queued ? "Removed from the queue." : "Download cancelled. The part already downloaded is kept.");
    refresh();
  }

  // remove deletes the downloaded files after asking.
  async function remove() {
    if (!await confirmDialog("Delete " + view.name + " files?", "The downloaded files are removed from this computer. You can download them again later.", "Delete", true)) return;
    const r = await api("DELETE", route("/files"));
    if (!r.ok) toast(errMsg(r), "bad"); else toast("Files deleted.");
    refresh();
  }

  // drawFoot rebuilds the actions for the current state inside the card's own
  // foot. Delete files sits far left; the one primary action is last. An empty
  // foot would show as a bare grey band, so the whole foot hides without kids.
  function drawFoot() {
    const st = view.status.state;
    const kids = [];
    if (st === "ready" || view.status.done > 0) kids.push(button("Delete files", remove, "ghost danger"), h("span", { class: "spacer" }));
    if (st === "queued" || st === "downloading") kids.push(button(st === "queued" ? "Remove from queue" : "Cancel download", cancel));
    else if (st !== "ready") {
      approveBtn.textContent = st === "error" ? "Retry download" : "Approve and download " + fmtBytes(view.status.total);
      kids.push(approveBtn);
    }
    footSlot.replaceChildren(...kids);
    if (footSlot.parentElement) footSlot.parentElement.hidden = kids.length === 0;
  }

  // draw takes a fresh reply and updates the status area and the actions in
  // place; the facts and the mirror inputs never move.
  function draw(data) {
    const c = cur(data);
    if (!c) return;
    view.status = c.status;
    statusSlot.replaceChildren(...voiceStatus(view).filter(Boolean));
    drawFoot();
  }

  const body = [
    view.detail ? h("p", { class: "hint" }, view.detail) : null,
    view.facts ? settingsFacts(view.facts) : null,
    statusSlot,
    h("div", { class: "notice info" }, h("div", { class: "stack" },
      h("strong", {}, "Files will be fetched from"), chips,
      h("p", {}, "Only file requests go to these hosts."))),
    view.sources.length ? h("fieldset", { class: "group" }, h("legend", {}, "Sources"),
      // The label stays the same for every source; the source's id, licence
      // and version move into the hint, out of the label.
      view.sources.map((s, i) => field("Mirror address (optional)", inputs[i],
        "Source “" + s.id + "”" + (s.licence ? ", " + s.licence : "") + (s.version ? ", version " + s.version : "") +
        ". Leave empty to use " + s.base_url + ". Your own mirror must serve the same files."))) : null,
    out];
  const el = card({ title: view.title, help: view.help, body: body.filter(Boolean), foot: footSlot });
  drawFoot();
  return { el, draw };
}

// voiceModelPage is the details-page builder for the voice layout: it draws
// one model's page into box. sub is the model's id from the address. While a
// download runs the page polls its status; the returned function stops that.
async function voiceModelPage(box, sub) {
  const back = h("a", { class: "back", href: "#/settings/voice" }, icon("back"), h("span", {}, "All models"));
  const d = await loadOr(box, "/api/voice");
  if (!d) return;
  const p = (d.plugins || []).find((x) => x.id === sub);
  if (!p) {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "This voice model does not exist. It may have been removed.")));
    return;
  }
  document.title = p.name + " · Voice · Settings · Falco";
  // An online voice has no files to download: its page is the privacy facts,
  // the key and the agreement, which voiceRemoteCard draws as one form.
  if (p.remote) {
    fill(box, h("div", { class: "stack-lg" }, back, voiceRemoteCard(p, { refresh: () => voiceModelPage(box, sub) })));
    return;
  }
  let latest = d;
  let timer = 0;
  const cards = [];

  // draw applies a fresh reply to every card in place.
  const draw = (data) => {
    latest = data;
    const cur = (data.plugins || []).find((x) => x.id === p.id);
    if (!cur) return;
    Object.assign(p, cur);
    for (const c of cards) c.draw(data);
  };
  // refresh reloads the overview and, while anything is queued or
  // downloading, schedules the next reload.
  const refresh = async () => {
    clearTimeout(timer);
    const r = await api("GET", "/api/voice");
    if (!box.isConnected) return;
    if (r.ok) draw(r.data);
    if (modelsBusy(latest)) timer = setTimeout(refresh, 1500);
  };

  if (p.engines && p.engines.length) {
    // A multi-engine plugin: one facts card for the plugin, then one download
    // card per engine, each with its own state, mirrors and actions.
    const licences = [...new Set(p.engines.flatMap((e) => e.sources.map((s) => s.licence)).filter(Boolean))];
    const rows = [["Type", p.kind === "stt" ? "Listening (speech to text)" : "Speaking (text to speech)"],
      ["Engines", p.engines.map((e) => e.label).join(", ")]];
    if (licences.length) rows.push(["Licence", licences.join(", ")]);
    const head = card({ title: p.name, body: [h("p", { class: "hint" }, p.purpose), settingsFacts(rows)] });
    for (const e of p.engines) {
      cards.push(voiceModelCard(p, {
        engineID: e.id, name: p.name + " · " + e.label, title: e.label, detail: e.detail,
        status: e.status, sources: e.sources,
        facts: voiceFactRows({ status: e.status, version: e.version, voices: e.voices, requirements: e.requirements, sources: e.sources }),
        help: "Each file is fetched from one of these sources, checked against a fixed hash and rejected if it differs. A mirror must serve the same files.",
      }, () => latest, refresh));
    }
    fill(box, h("div", { class: "stack-lg" }, back, head, ...cards.map((c) => c.el)));
  } else {
    // A flat plugin: the facts card, then the one download card.
    const rows = [["Type", p.kind === "stt" ? "Listening (speech to text)" : "Speaking (text to speech)"],
      [p.status.state === "ready" ? "Size" : "Download size", fmtBytes(p.status.total)], ["Version", p.version]];
    if (p.kind === "tts" && p.voices.length) rows.push(["Voices", p.voices.map((v) => v.label).join(", ")]);
    if (voiceNeeds(p.requirements)) rows.push(["Needs", voiceNeeds(p.requirements)]);
    const licences = [...new Set(p.sources.map((s) => s.licence).filter(Boolean))];
    if (licences.length) rows.push(["Licence", licences.join(", ")]);
    const head = card({ title: p.name, status: voiceStatusPill(p), body: [h("p", { class: "hint" }, p.purpose), settingsFacts(rows)] });
    cards.push(voiceModelCard(p, {
      engineID: "", name: p.name, title: "Sources & download", status: p.status, sources: p.sources,
      help: "Each file is fetched from one of these sources, checked against a fixed hash and rejected if it differs. A mirror must serve the same files.",
    }, () => latest, refresh));
    fill(box, h("div", { class: "stack-lg" }, back, head, cards[0].el));
  }
  draw(d);
  if (modelsBusy(d)) timer = setTimeout(refresh, 1500);
  return () => clearTimeout(timer);
}
