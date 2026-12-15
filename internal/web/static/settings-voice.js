// Falco web UI: the Voice tab of the settings screen. The user picks the
// speech-to-text plugin, the text-to-speech plugin and voice and the speaking
// speed, and manages the model downloads. Models are fetched once, after the
// user approves the hosts shown here, checked against pinned hashes and then
// run fully on this device. A source can be replaced by the user's own mirror.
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

// voiceStatusPill shows a plugin's download state in words.
function voiceStatusPill(s) {
  if (s.state === "ready") return pill("Ready", "ok");
  if (s.state === "downloading") return pill(s.total ? "Downloading " + Math.floor(100 * s.done / s.total) + "%" : "Downloading", "info");
  if (s.state === "partial") return pill("Partly downloaded", "warn");
  if (s.state === "error") return pill("Failed", "bad");
  return pill("Not downloaded");
}

// voiceTab builds the Voice tab: choices, then the model table.
async function voiceTab(box) {
  let timer = 0;
  const draw = async (first) => {
    const d = await loadOr(box, "/api/voice");
    if (!d || !box.isConnected) return;
    clearTimeout(timer);
    if (!d.available) { box.replaceChildren(emptyCard("wave", "Voice is not available", "This build of Falco has no voice support.")); return; }
    const parts = [choicesCard(d), modelsCard(d)];
    if (first || !box.querySelector(".voice-choices:focus-within")) box.replaceChildren(h("div", { class: "stack" }, ...parts));
    if (d.plugins.some((p) => p.status.state === "downloading")) timer = setTimeout(() => draw(false), 1500);
  };

  // choicesCard edits the saved choices.
  function choicesCard(d) {
    const kinds = (k) => d.plugins.filter((p) => p.kind === k);
    const opts = (k) => [{ value: "", label: "None" }].concat(kinds(k).map((p) => ({ value: p.id, label: p.name })));
    const voicesOf = (id) => { const p = d.plugins.find((x) => x.id === id); return p ? p.voices.map((v) => ({ value: v.id, label: v.label + (v.language ? " (" + v.language + ")" : "") })) : []; };
    const stt = select(opts("stt"), d.prefs.stt_plugin, null, "Speech recognition");
    const voice = select(voicesOf(d.prefs.tts_plugin), d.prefs.tts_voice, null, "Voice");
    const tts = select(opts("tts"), d.prefs.tts_plugin, (id) => { voice.setOptions(voicesOf(id)); }, "Text to speech");
    const speed = input("number", d.prefs.speed, { min: "0.5", max: "2", step: "0.1", inputmode: "decimal" });
    const out = slotEl();
    const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
    const form = h("form", { class: "voice-choices" }, card({ title: "Speech and voice", hint: "Everything runs on this device. Pick a model, download it below, then use the microphone button in a chat.",
      body: [out, h("div", { class: "form-grid" },
        field("Speech recognition", stt.el, "Turns what you say into text."),
        field("Text to speech", tts.el, "Speaks the agent's short replies aloud."),
        field("Voice", voice.el),
        field("Speed", speed, "From 0.5 (slow) to 2 (fast).")), ], foot: save }));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const prefs = { tts_plugin: tts.value, tts_voice: tts.value ? voice.value : "", stt_plugin: stt.value, speed: parseFloat(speed.value), overrides: d.prefs.overrides };
      const r = await busy(save, "Saving…", () => api("PUT", "/api/voice", prefs));
      if (!r.ok) { failIn(out, errMsg(r)); return; }
      setSlot(out);
      toast("Saved.");
    });
    return form;
  }

  // modelsCard lists the voice plugins with their download state.
  function modelsCard(d) {
    const table = dataTable([
      { label: "Name", cls: "main", cell: (p) => p.name },
      { label: "Type", cls: "muted", cell: (p) => (p.kind === "tts" ? "Text to speech" : "Speech recognition") },
      { label: "Status", cell: (p) => [voiceStatusPill(p.status), p.status.state === "error" && p.status.error ? h("p", { class: "hint" }, "Reason: " + p.status.error) : null,
        p.status.state === "downloading" ? h("progress", { max: p.status.total || 1, value: p.status.done, "aria-label": "Download progress of " + p.name }) : null] },
      { label: "Licence and source", cls: "muted", cell: (p) => [...new Set(p.sources.map((s) => s.licence))].join(", ") + " · " + [...new Set(p.sources.map((s) => s.host))].join(", ") },
      { label: "Size", cls: "muted", cell: (p) => voiceSize(p.status.total) },
      { label: "Actions", cls: "actions", cell: (p) => [
        button(p.status.state === "ready" ? "Details" : p.status.state === "downloading" ? "Progress" : "Download model (" + voiceSize(p.status.total) + ")", () => details(d, p), p.status.state === "ready" || p.status.state === "downloading" ? "small ghost" : "small", { "aria-label": (p.status.state === "ready" ? "Details of " : "Download model for ") + p.name }),
        p.status.state === "none" || p.status.state === "downloading" ? null : button("Delete", () => remove(p), "small ghost danger", { "aria-label": "Delete files of " + p.name })] },
    ], d.plugins, { caption: "Voice models", onOpen: (p) => details(d, p), pageSize: SETTINGS_PAGE });
    return card({ title: "Voice models", hint: "Install a voice plugin in Plugins first if none is listed. Downloaded files are checked against fixed hashes and kept on this computer.", flush: true,
      body: d.plugins.length ? table : emptyIn("wave", "No voice plugins installed", "Install a voice plugin from the Plugins tab, then it appears here.") });
  }

  // details shows a plugin's sources and starts or removes its download.
  function details(d, p) {
    return openDialog(p.name, (close) => {
      const overrides = Object.assign({}, d.prefs.overrides);
      const inputs = p.sources.map((s) => input("url", s.override, { placeholder: s.base_url, inputmode: "url" }));
      const need = p.requirements.min_memory_mb ? "About " + p.requirements.min_memory_mb + " MB of memory" + (p.requirements.webgpu === "required" ? " and WebGPU." : ".") : "";
      const out = slotEl();
      const hosts = () => [...new Set(p.sources.map((s, i) => voiceHostOf(inputs[i].value.trim() || s.base_url)))];
      const go = h("button", { type: "button", class: "btn primary" }, p.status.state === "ready" ? "Check again" : "Approve and download " + voiceSize(p.status.total));
      go.addEventListener("click", async () => {
        const bad = hosts().some((x) => !x);
        if (bad) { failIn(out, "Every source must be an https address."); return; }
        p.sources.forEach((s, i) => { const v = inputs[i].value.trim(); if (v) overrides[s.id] = v; else delete overrides[s.id]; });
        const r = await busy(go, "Starting…", async () => {
          const saved = await api("PUT", "/api/voice", Object.assign({}, d.prefs, { overrides }));
          return saved.ok ? api("POST", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/download", { approved_hosts: hosts() }) : saved;
        });
        if (!r.ok) { failIn(out, errMsg(r)); return; }
        close(null);
        toast("Download started.");
        draw(true);
      });
      return h("div", { class: "dialog-body" },
        h("p", {}, p.purpose),
        settingsFacts([["Version", p.version], ["Size", voiceSize(p.status.total)], ["Status", p.status.state === "ready" ? "Ready" : p.status.state === "error" ? "Failed: " + (p.status.error || "unknown reason") : p.status.state], ["Needs", need || "Nothing special"]]),
        h("p", { class: "notice info" }, "Files come only from the addresses below. Each file is checked against a fixed hash and rejected if it differs. Approving downloads from the hosts listed under Sources."),
        ...p.sources.map((s, i) => field("Source " + s.id + " (" + s.licence + ", version " + s.version + ")", inputs[i],
          "Downloads from " + (voiceHostOf(inputs[i].value.trim() || s.base_url) || s.host) + ". Leave empty to use " + s.base_url + ". Your own mirror must serve the same files.")),
        out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), go));
    }, true);
  }

  // remove deletes a plugin's downloaded files after confirmation.
  async function remove(p) {
    if (!await confirmDialog("Delete " + p.name + " files?", "The downloaded files are removed from this computer. You can download them again later.", "Delete", true)) return;
    const r = await api("DELETE", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/files");
    if (!r.ok) toast(errMsg(r), "bad"); else toast("Files deleted.");
    draw(true);
  }

  await draw(true);
}
