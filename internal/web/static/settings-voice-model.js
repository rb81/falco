// Falco web UI: one voice model's own page, #/settings/voice/<id>. A local
// model's page shows its facts and download state, the sources its files come
// from (the hosts to approve and optional mirror addresses) and the download,
// cancel and delete actions. An online voice's page is its privacy facts, key
// and agreement form (settings-voice-remote.js). Approval happens here, on the
// page, never in a modal: the hosts are listed before the request is sent,
// every file is checked against a pinned hash and the model then runs fully on
// this device. Downloads wait in a queue and run one at a time. Byte counts are
// formatted with fmtBytes (ui-format.js).
"use strict";

// voiceHostOf returns the host[:port] of a URL as the server compares it, or "".
function voiceHostOf(url) {
  try { const u = new URL(url); return u.protocol === "https:" ? u.host.toLowerCase() : ""; } catch (e) { return ""; }
}

// voiceHosts lists the distinct hosts and redirect-host patterns a model's
// download contacts, given the source addresses in use (a map of source id to
// address; others use the default). An override drops that source's redirect
// hosts, matching the server-side targets() behavior. The approved_hosts sent
// on download must match the server's Hosts() exactly.
function voiceHosts(p, use) {
  const out = [];
  for (const s of p.sources) {
    const override = (use && use[s.id]) || s.override || "";
    const host = voiceHostOf(override || s.base_url);
    if (host) out.push(host);
    // Redirect hosts apply only when no override replaces the source address.
    if (!override && Array.isArray(s.redirect_hosts)) {
      for (const r of s.redirect_hosts) {
        const pattern = String(r).trim().toLowerCase();
        if (pattern) out.push(pattern);
      }
    }
  }
  return [...new Set(out)];
}

// voiceNeeds says in words what a model asks of the device.
function voiceNeeds(p) {
  const r = p.requirements || {};
  if (!r.min_memory_mb) return "";
  return "about " + (r.min_memory_mb >= 1024 ? (r.min_memory_mb / 1024).toFixed(1).replace(".0", "") + " GB" : r.min_memory_mb + " MB") + " of memory" + (r.webgpu === "required" ? " and WebGPU" : "");
}

// voiceStatus is the status area of a model page: a pill and, where it helps,
// a progress bar with the numbers, or the reason a download failed.
function voiceStatus(p) {
  const s = p.status;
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
      h("progress", { max: s.total || 1, value: s.done, "aria-label": "Download progress of " + p.name })];
  }
  if (s.state === "error") {
    return [h("div", { class: "status-line" }, pill("Failed", "bad")),
      h("p", { class: "notice bad", role: "alert" }, s.error || "The download failed for an unknown reason."),
      s.done ? h("p", { class: "hint" }, fmtBytes(s.done) + " were kept, so Retry continues from there.") : null];
  }
  return [h("div", { class: "status-line" }, pill("Not downloaded"), h("span", { class: "hint" }, "Download " + size + " to use it. Nothing is fetched until you approve."))];
}

// voiceModelPage is the details-page builder for the voice layout: it draws
// one model's page into box. sub is the model's id from the address. While a
// download runs the page polls its status; the returned function stops that.
async function voiceModelPage(box, sub) {
  const back = h("a", { class: "back", href: "#/settings/voice" }, icon("back"), h("span", {}, "All models"));
  const d = await loadOr(box, "/api/voice", () => voiceModelPage(box, sub));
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
  const statusSlot = h("div", { class: "stack" });
  // footSlot lives inside the card's own foot (display: contents, so its
  // buttons take part in the foot's layout); its buttons are rebuilt as the
  // download state changes, while the mirror inputs above stay untouched.
  const footSlot = h("div", { class: "foot-slot" });
  const out = slotEl();

  // The mirror inputs and the host chips stay untouched by polling, so an
  // address being typed is never wiped while a download runs.
  const inputs = p.sources.map((s) => input("url", s.override, { placeholder: s.base_url, inputmode: "url" }));
  const use = () => {
    const m = Object.assign({}, latest.prefs.overrides);
    p.sources.forEach((s, i) => { const v = inputs[i].value.trim(); if (v) m[s.id] = v; else delete m[s.id]; });
    return m;
  };
  const chips = h("div", { class: "host-chips", "aria-live": "polite" });
  const allHosts = () => [...new Set(voiceHosts(p, use()))];
  const showHosts = () => chips.replaceChildren(...allHosts().map((x) => (x ? h("span", { class: "host-chip" }, x) : h("span", { class: "pill bad" }, "Not an https address"))));
  inputs.forEach((i) => i.addEventListener("input", showHosts));
  showHosts();

  // approve saves the mirror addresses and queues the download, sending the
  // hosts as the approval of where the files come from.
  const approveBtn = h("button", { type: "button", class: "btn primary" });
  approveBtn.addEventListener("click", async () => {
    if (allHosts().some((x) => !x)) { failIn(out, "Every source must be an https address."); return; }
    const r = await busy(approveBtn, "Queueing…", async () => {
      const m = use();
      const saved = await api("PUT", "/api/voice", Object.assign({}, latest.prefs, { overrides: m }));
      if (!saved.ok) return saved;
      return api("POST", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/download", { approved_hosts: voiceHosts(p, m) });
    });
    if (!r.ok) { failIn(out, errMsg(r)); return; }
    setSlot(out);
    toast("Download queued.");
    refresh();
  });

  // cancel takes the model out of the queue or stops its running download;
  // the part already downloaded is kept.
  async function cancel() {
    const queued = p.status.state === "queued";
    const r = await api("POST", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/cancel");
    if (!r.ok) toast(errMsg(r), "bad"); else toast(queued ? "Removed from the queue." : "Download cancelled. The part already downloaded is kept.");
    refresh();
  }

  // remove deletes the downloaded files after asking.
  async function remove() {
    if (!await confirmDialog("Delete " + p.name + " files?", "The downloaded files are removed from this computer. You can download them again later.", "Delete", true)) return;
    const r = await api("DELETE", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/files");
    if (!r.ok) toast(errMsg(r), "bad"); else toast("Files deleted.");
    refresh();
  }

  // drawFoot rebuilds the actions for the current state inside the card's own
  // foot. Delete files sits far left; the one primary action is last. An empty
  // foot would show as a bare grey band, so the whole foot hides without kids.
  function drawFoot() {
    const st = p.status.state;
    const kids = [];
    if (st === "ready" || p.status.done > 0) kids.push(button("Delete files", remove, "ghost danger"), h("span", { class: "spacer" }));
    if (st === "queued" || st === "downloading") kids.push(button(st === "queued" ? "Remove from queue" : "Cancel download", cancel));
    else if (st !== "ready") {
      approveBtn.textContent = st === "error" ? "Retry download" : "Approve and download " + fmtBytes(p.status.total);
      kids.push(approveBtn);
    }
    footSlot.replaceChildren(...kids);
    if (footSlot.parentElement) footSlot.parentElement.hidden = kids.length === 0;
  }

  // draw takes a fresh reply and updates the status area and the actions in
  // place; the facts and the mirror inputs never move.
  function draw(data) {
    latest = data;
    const cur = data.plugins.find((x) => x.id === p.id);
    if (!cur) return;
    Object.assign(p, cur);
    statusSlot.replaceChildren(...voiceStatus(p).filter(Boolean));
    drawFoot();
  }

  // refresh reloads the model and, while it is queued or downloading,
  // schedules the next reload.
  async function refresh() {
    clearTimeout(timer);
    const r = await api("GET", "/api/voice");
    if (!statusSlot.isConnected) return;
    if (r.ok) draw(r.data);
    if (p.status.state === "queued" || p.status.state === "downloading") timer = setTimeout(refresh, 1500);
  }

  const licences = [...new Set(p.sources.map((s) => s.licence).filter(Boolean))];
  const rows = [["Type", p.kind === "stt" ? "Listening (speech to text)" : "Speaking (text to speech)"],
    [p.status.state === "ready" ? "Size" : "Download size", fmtBytes(p.status.total)], ["Version", p.version]];
  if (p.kind === "tts" && p.voices.length) rows.push(["Voices", p.voices.map((v) => v.label).join(", ")]);
  if (voiceNeeds(p)) rows.push(["Needs", voiceNeeds(p)]);
  if (licences.length) rows.push(["Licence", licences.join(", ")]);

  fill(box, h("div", { class: "stack-lg" }, back,
    card({ title: p.name, status: voiceStatusPill(p), body: [h("p", { class: "hint" }, p.purpose), settingsFacts(rows)] }),
    card({ title: "Sources & download",
      help: "Each file is fetched from one of these sources, checked against a fixed hash and rejected if it differs. A mirror must serve the same files.",
      body: [statusSlot,
        h("div", { class: "notice info" }, h("div", { class: "stack" },
          h("strong", {}, "Files will be fetched from"), chips,
          h("p", {}, "Only file requests go to these hosts."))),
        p.sources.length ? h("fieldset", { class: "group" }, h("legend", {}, "Sources"),
          // The label stays the same for every source; the source's id, licence
          // and version move into the hint, out of the label.
          p.sources.map((s, i) => field("Mirror address (optional)", inputs[i],
            "Source “" + s.id + "”" + (s.licence ? ", " + s.licence : "") + (s.version ? ", version " + s.version : "") +
            ". Leave empty to use " + s.base_url + ". Your own mirror must serve the same files."))) : null,
        out],
      foot: footSlot })));
  draw(d);
  if (p.status.state === "queued" || p.status.state === "downloading") timer = setTimeout(refresh, 1500);
  return () => clearTimeout(timer);
}
