// Falco web UI: the Voice tab of the settings screen. The user picks the
// speech-to-text plugin, the text-to-speech plugin and voice and the speaking
// speed, tries the voice, and downloads the models. Models are fetched once,
// after the user approves the hosts, checked against pinned hashes and then run
// fully on this device. Downloads wait in a queue and run one at a time. The
// model cards and the approval dialog are in settings-voice-model.js.
"use strict";

const VOICE_SAMPLE = "Hello, this is how I sound. I will read my short replies aloud.";
const VOICE_BUSY = ["queued", "downloading"];

// voiceTab builds the Voice tab: the choices card, then one section per kind of model.
async function voiceTab(box) {
  const first = await loadOr(box, "/api/voice");
  if (!first) return;
  if (!first.available) { box.replaceChildren(emptyCard("wave", "Voice is not available", "This build of Falco has no voice support.")); return; }
  let latest = first;
  let timer = 0;
  let sync = () => {};
  const previous = new Map(first.plugins.map((p) => [p.id, p.status.state]));
  const modelsBox = h("div", { class: "stack-lg" });
  const ctx = {
    approve: (p, focus) => voiceDialog(latest, [p], focus, refresh),
    cancel: async (p) => {
      const queued = p.status.state === "queued";
      const r = await api("POST", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/cancel");
      if (!r.ok) toast(errMsg(r), "bad"); else toast(queued ? "Removed from the queue." : "Download cancelled. The part already downloaded is kept.");
      refresh();
    },
    remove: async (p) => {
      if (!await confirmDialog("Delete " + p.name + " files?", "The downloaded files are removed from this computer. You can download them again later.", "Delete", true)) return;
      const r = await api("DELETE", "/api/voice/plugins/" + encodeURIComponent(p.id) + "/files");
      if (!r.ok) toast(errMsg(r), "bad"); else toast("Files deleted.");
      refresh();
    },
  };

  // kindSection lists the models of one kind as cards, or says there are none.
  function kindSection(d, kind, title, hint) {
    const list = d.plugins.filter((p) => p.kind === kind);
    return h("section", { class: "section" }, sectionHead(title, hint),
      list.length ? recordList(list, (p) => voiceCard(p, ctx), SETTINGS_PAGE) :
        emptyCard("wave", "No " + title.toLowerCase() + " models", "None is registered in this build. It will appear here as soon as one is."));
  }

  // draw shows the model sections for one answer of the server.
  function draw(d) {
    latest = d;
    modelsBox.replaceChildren(...(d.plugins.length ? [
      kindSection(d, "stt", "Speech recognition", "Turns what you say into text. Used by the microphone button in a chat."),
      kindSection(d, "tts", "Text to speech", "Speaks the agent's short replies aloud."),
    ] : [emptyCard("wave", "No voice models yet", "Voice models are registered when Falco starts. Check again, or look under Plugins.", button("Check again", refresh))]));
    sync();
  }

  // refresh reloads the models and, while anything is queued or downloading,
  // schedules the next reload. It tells about downloads that just finished.
  async function refresh() {
    clearTimeout(timer);
    const r = await api("GET", "/api/voice");
    if (!modelsBox.isConnected) return;
    if (r.ok) {
      for (const p of r.data.plugins) {
        const was = previous.get(p.id);
        if (was && VOICE_BUSY.includes(was) && p.status.state === "ready") toast(p.name + " is ready.");
        if (was && VOICE_BUSY.includes(was) && p.status.state === "error") toast("Download of " + p.name + " failed.", "bad");
        previous.set(p.id, p.status.state);
      }
      draw(r.data);
    }
    if (latest.plugins.some((p) => VOICE_BUSY.includes(p.status.state))) timer = setTimeout(refresh, 1500);
  }

  // choicesCard edits the saved choices, tries the voice and queues the chosen models.
  function choicesCard(d) {
    const kinds = (k) => d.plugins.filter((p) => p.kind === k);
    const opts = (k) => [{ value: "", label: "None" }].concat(kinds(k).map((p) => ({ value: p.id, label: p.name })));
    const voicesOf = (id) => { const p = d.plugins.find((x) => x.id === id); return p ? p.voices.map((v) => ({ value: v.id, label: v.label + (v.language ? " (" + v.language + ")" : "") })) : []; };
    const stt = select(opts("stt"), d.prefs.stt_plugin, () => sync(), "Speech recognition");
    const voice = select(voicesOf(d.prefs.tts_plugin), d.prefs.tts_voice, null, "Voice");
    const tts = select(opts("tts"), d.prefs.tts_plugin, (id) => { voice.setOptions(voicesOf(id)); sync(); }, "Text to speech");
    const speed = input("number", d.prefs.speed, { min: "0.5", max: "2", step: "0.1", inputmode: "decimal" });
    const out = slotEl();
    const say = h("p", { class: "hint", "aria-live": "polite" });
    const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
    const tryBtn = button("Try this voice", () => tryVoice());
    const recBtn = button("Download recommended", () => voiceDialog(latest, recommended(), true, refresh));
    const speedNow = () => { const v = parseFloat(speed.value); return v >= 0.5 && v <= 2 ? v : 1; };
    let previewing = false;
    let pumping = false;
    let epoch = 0;

    // recommended is the chosen models that still need downloading; with
    // nothing chosen it falls back to the first model of each kind.
    function recommended() {
      const chosen = [stt.value, tts.value].filter(Boolean);
      const pool = chosen.length ? latest.plugins.filter((p) => chosen.includes(p.id)) : ["stt", "tts"].map((k) => latest.plugins.find((p) => p.kind === k)).filter(Boolean);
      return pool.filter((p) => p.status.state !== "ready" && !VOICE_BUSY.includes(p.status.state));
    }

    // sync enables the two helpers only when they can do something.
    sync = () => {
      const t = latest.plugins.find((p) => p.id === tts.value);
      const ready = !!t && t.status.state === "ready";
      tryBtn.disabled = !ready && !previewing;
      if (!previewing) say.textContent = ready || !tts.value ? "" : "Download the text to speech model below to try its voice.";
      const rec = recommended();
      recBtn.disabled = rec.length === 0;
      recBtn.textContent = rec.length ? "Download recommended (" + voiceSize(rec.reduce((n, p) => n + p.status.total, 0)) + ")" : "Download recommended";
    };

    // The preview speaks one sample through the same sandboxed frame a chat uses.
    const player = audioPlayer(() => { if (previewing && !pumping) stopPreview(); });
    function stopPreview() {
      epoch++;
      previewing = false;
      pumping = false;
      player.stop();
      if (voiceFrames.has(tts.value)) voiceFrames.get(tts.value).cancel();
      tryBtn.textContent = "Try this voice";
      say.textContent = "";
      sync();
    }
    async function tryVoice() {
      if (previewing) { stopPreview(); return; }
      const mine = ++epoch;
      previewing = true;
      pumping = true;
      tryBtn.textContent = "Stop";
      say.textContent = "Loading the voice…";
      setSlot(out);
      try {
        const f = voiceFrame(tts.value, "tts");
        await f.init((m) => { if (mine === epoch && m && m.total) say.textContent = "Loading the voice… " + Math.floor(100 * m.done / m.total) + "%"; });
        if (mine !== epoch) return;
        say.textContent = "Speaking…";
        await f.speak(VOICE_SAMPLE, voice.value, speedNow(), (pcm, rate) => { if (mine === epoch) player.push(pcm, rate); });
        if (mine === epoch) { pumping = false; if (!player.busy()) stopPreview(); }
      } catch (e) {
        if (mine !== epoch) return;
        stopPreview();
        failIn(out, "Could not play the sample: " + e.message);
      }
    }

    const form = h("form", { class: "voice-choices" }, card({ title: "Speech and voice", hint: "Everything runs on this device. Pick a model, download it below, then use the microphone button in a chat.",
      body: [out, h("div", { class: "form-grid" },
        field("Speech recognition", stt.el, "Turns what you say into text."),
        field("Text to speech", tts.el, "Speaks the agent's short replies aloud."),
        field("Voice", voice.el),
        field("Speed", speed, "From 0.5 (slow) to 2 (fast).")),
      h("div", { class: "voice-actions" }, tryBtn, recBtn), say],
      foot: save }));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const prefs = { tts_plugin: tts.value, tts_voice: tts.value ? voice.value : "", stt_plugin: stt.value, speed: parseFloat(speed.value), overrides: latest.prefs.overrides };
      const r = await busy(save, "Saving…", () => api("PUT", "/api/voice", prefs));
      if (!r.ok) { failIn(out, errMsg(r)); return; }
      setSlot(out);
      toast("Saved.");
      refresh();
    });
    return form;
  }

  box.replaceChildren(h("div", { class: "stack-lg" }, choicesCard(first), modelsBox));
  draw(first);
  if (first.plugins.some((p) => VOICE_BUSY.includes(p.status.state))) timer = setTimeout(refresh, 1500);
}
