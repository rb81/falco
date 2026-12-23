// Falco web UI: the Voice tab of the settings screen. The user picks the
// speech-to-text plugin, the text-to-speech plugin and voice and the speaking
// speed, tries the voice, and downloads the models. Models are fetched once,
// after the user approves the hosts, checked against pinned hashes and then run
// fully on this device. Downloads wait in a queue and run one at a time. The
// model cards, the read-only details view and the approval dialog are in
// settings-voice-model.js.
"use strict";

const VOICE_SAMPLE = "Hello, this is how I sound. I will read my short replies aloud.";
const VOICE_BUSY = ["queued", "downloading"];

// benchSummary condenses a speed test report into a few short facts for one
// quiet line: how fast speech and recognition ran against real time, and the
// recognition word error rate when it was measured.
function benchSummary(rep) {
  const bits = [];
  const sentences = rep.tts && rep.tts.sentences ? rep.tts.sentences.map((s) => s.times_real_time).filter((x) => x > 0) : [];
  if (sentences.length) bits.push("Speech " + Math.round(Math.min(...sentences) * 10) / 10 + "× real time (slowest sentence)");
  const run = rep.stt && rep.stt.run;
  if (run && run.times_real_time) bits.push("Recognition " + run.times_real_time + "× real time");
  if (run && run.word_error_rate != null) bits.push("Word error rate " + run.word_error_rate);
  return bits;
}

// voiceTab builds the Voice tab: the choices card, then one section per kind of model.
async function voiceTab(box) {
  const first = await loadOr(box, "/api/voice");
  if (!first) return;
  if (!first.available) { box.replaceChildren(emptyCard("wave", "Voice is not available", "This build of Falco has no voice support.")); return; }
  let latest = first;
  let timer = 0;
  let pollBad = false;
  let sync = () => {};
  const previous = new Map(first.plugins.map((p) => [p.id, p.status.state]));
  const modelsBox = h("div", { class: "stack-lg" });
  const pollNote = slotEl();
  const ctx = {
    refresh: () => refresh(),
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

  // Keep per-plugin cards keyed so polling a local download updates only that
  // card and never wipes a remote voice form or resets pagination.
  const cardCache = new Map();
  let listSig = "";
  const buildCard = (p) => (p.remote ? voiceRemoteCard(p, ctx) : voiceCard(p, ctx));
  const cardSig = (p) => JSON.stringify([p.version, p.status, p.module_ok, p.voices, p.remote ? { consent: p.remote.consent, fields: p.remote.fields.map((f) => [f.name, f.configured, f.secret ? "" : f.value]) } : null]);

  // kindSection lists the models of one kind as cards, or says there are none.
  function kindSection(d, kind, title, hint) {
    const list = d.plugins.filter((p) => p.kind === kind);
    return h("section", { class: "section" }, sectionHead(title, hint),
      list.length ? recordList(list, (p) => {
        const sig = cardSig(p);
        const el = buildCard(p);
        cardCache.set(p.id, { el, sig });
        return el;
      }, SETTINGS_PAGE) :
        emptyCard("wave", "No " + title.toLowerCase() + " models", "None is registered in this build. It will appear here as soon as one is."));
  }

  // draw shows the model sections on first load or when the list structure
  // changes; otherwise it replaces only the cards whose own state changed.
  function draw(d) {
    latest = d;
    const struct = JSON.stringify(d.plugins.map((p) => [p.id, p.kind, !!p.remote]));
    if (struct !== listSig) {
      listSig = struct;
      cardCache.clear();
      modelsBox.replaceChildren(...(d.plugins.length ? [
        kindSection(d, "stt", "Speech recognition", "Turns what you say into text. Used by the microphone button in a chat."),
        kindSection(d, "tts", "Text to speech", "Speaks the agent's short replies aloud."),
      ] : [emptyCard("wave", "No voice models yet", "Install a voice plugin under Settings → Plugins to speak and listen. Then check again.", button("Check again", refresh))]));
    } else {
      for (const p of d.plugins) {
        const sig = cardSig(p);
        const prev = cardCache.get(p.id);
        if (!prev || prev.sig === sig) continue;
        const next = buildCard(p);
        if (prev.el.isConnected) prev.el.replaceWith(next);
        cardCache.set(p.id, { el: next, sig });
      }
    }
    sync();
  }

  // refresh reloads the models and, while anything is queued or downloading,
  // schedules the next reload. It tells about downloads that just finished.
  // A failed reload is shown, not swallowed: an inline notice with Retry, and
  // the last good data stays visible.
  async function refresh() {
    clearTimeout(timer);
    const r = await api("GET", "/api/voice");
    if (!modelsBox.isConnected) return;
    if (r.ok) {
      if (pollBad) { pollBad = false; setSlot(pollNote); }
      for (const p of r.data.plugins) {
        const was = previous.get(p.id);
        if (was && VOICE_BUSY.includes(was) && p.status.state === "ready") toast(p.name + " is ready.");
        if (was && VOICE_BUSY.includes(was) && p.status.state === "error") toast("Download of " + p.name + " failed.", "bad");
        previous.set(p.id, p.status.state);
      }
      draw(r.data);
    } else if (!pollBad) {
      pollBad = true;
      setSlot(pollNote, h("div", { class: "notice bad", role: "alert" },
        h("div", {}, h("strong", {}, "Could not refresh the voice models."), h("p", {}, errMsg(r))),
        h("div", { class: "row" }, button("Retry", refresh))));
    }
    if (latest.plugins.some((p) => VOICE_BUSY.includes(p.status.state))) timer = setTimeout(refresh, 1500);
  }

  // choicesCard edits the saved choices, tries the voice and queues the chosen models.
  function choicesCard(d) {
    const kinds = (k) => d.plugins.filter((p) => p.kind === k);
    const opts = (k) => [{ value: "", label: "None" }].concat(kinds(k).map((p) => ({ value: p.id, label: p.name })));
    const voicesOf = (id) => { const p = d.plugins.find((x) => x.id === id); return p ? p.voices.map((v) => ({ value: v.id, label: v.label + (v.language ? " (" + v.language + ")" : "") })) : []; };
    const stt = select(opts("stt"), d.prefs.stt_plugin, () => sync(), "Speech recognition");
    const depth = select([{ value: "deep", label: "Deeper answers (the model thinks as usual)" }, { value: "fast", label: "Faster answers (less thinking)" }], d.prefs.reply_depth || "deep", null, "Reply depth");
    const voice = select(voicesOf(d.prefs.tts_plugin), d.prefs.tts_voice, null, "Voice");
    const tts = select(opts("tts"), d.prefs.tts_plugin, (id) => { voice.setOptions(voicesOf(id)); findVoices(); sync(); }, "Text to speech");
    const search = input("search", "", { placeholder: "Type a name, accent or style" });
    const searchField = field("Search voices", search, "Filters your account's voices by name, accent or style, not the models, which are chosen above. Only the key and your search word are sent.");
    const voiceNote = slotEl();
    // accountVoices is the chosen online plugin when it can list the account's voices and is ready.
    const accountVoices = () => { const t = latest.plugins.find((x) => x.id === tts.value); return t && t.remote && t.remote.account_voices && t.status.state === "ready" ? t : null; };
    // findVoices loads the account's voices (matching the search word) into the voice list,
    // keeping the voice that is chosen now so a search never drops it. Results go in the
    // note slot under the Voice field; a failure shows as an error notice there.
    let searchSeq = 0;
    async function findVoices() {
      const t = accountVoices();
      searchField.hidden = !t;
      setSlot(voiceNote);
      if (!t) return;
      const keep = voice.value, mine = ++searchSeq;
      setSlot(voiceNote, h("p", { class: "hint" }, "Loading voices…"));
      const r = await api("GET", "/api/voice/plugins/" + encodeURIComponent(t.id) + "/voices?search=" + encodeURIComponent(search.value.trim()));
      if (mine !== searchSeq) return;
      if (!accountVoices() || accountVoices().id !== t.id) { setSlot(voiceNote); return; }
      if (!r.ok) { voice.setOptions(keep ? [{ value: keep, label: "Current voice" }] : []); setSlot(voiceNote, errorNote("Could not load your voices: " + errMsg(r))); return; }
      const list = (r.data.voices || []).map((v) => ({ value: v.id, label: v.label + (v.language ? " (" + v.language + ")" : "") }));
      const found = list.length;
      if (keep && !list.some((o) => o.value === keep)) list.unshift({ value: keep, label: ((voicesOf(t.id).find((o) => o.value === keep) || { label: "Current voice" }).label) + " (saved choice)" });
      voice.setOptions(list);
      if (keep && list.some((o) => o.value === keep)) voice.value = keep;
      const q = search.value.trim();
      setSlot(voiceNote, h("p", { class: "hint" }, found ? found + " voice" + (found === 1 ? "" : "s") + (q ? " match “" + q + "”." : " in your account.")
        : (q ? "No voice in your account matches “" + q + "”. Clear the box to see them all." : "Your account has no voices yet.")));
    }
    // The search runs as you type, after a short pause, and at once on Enter.
    let searchTimer = 0;
    search.addEventListener("input", () => { clearTimeout(searchTimer); searchTimer = setTimeout(findVoices, 400); });
    search.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); clearTimeout(searchTimer); findVoices(); } });
    const speed = input("number", d.prefs.speed, { min: "0.5", max: "2", step: "0.1", inputmode: "decimal" });
    const out = slotEl();
    const say = h("p", { class: "hint", "aria-live": "polite" });
    const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
    const tryBtn = button("Try this voice", () => tryVoice());
    const benchBtn = button("Run speed test", () => runBench());
    const benchOut = h("div", { class: "stack" });
    const recBtn = button("Download recommended", () => voiceDialog(latest, recommended(), true, refresh));
    const speedNow = () => { const v = parseFloat(speed.value); return v >= 0.5 && v <= 2 ? v : 1; };
    let previewing = false;

    // recommended is the chosen models that still need downloading; with
    // nothing chosen it falls back to the first model of each kind.
    function recommended() {
      const chosen = [stt.value, tts.value].filter(Boolean);
      const pool = chosen.length ? latest.plugins.filter((p) => chosen.includes(p.id)) : ["stt", "tts"].map((k) => latest.plugins.find((p) => p.kind === k && !p.remote)).filter(Boolean);
      return pool.filter((p) => !p.remote && p.status.state !== "ready" && !VOICE_BUSY.includes(p.status.state));
    }

    // sync enables the two helpers only when they can do something.
    sync = () => {
      const t = latest.plugins.find((p) => p.id === tts.value);
      const ready = !!t && t.status.state === "ready";
      tryBtn.disabled = !ready && !previewing;
      const readyId = (id) => { const x = latest.plugins.find((p) => p.id === id); return !!x && x.status.state === "ready" && x.module_ok; };
      benchBtn.disabled = !(readyId(tts.value) || readyId(stt.value));
      if (!previewing) say.textContent = ready || !tts.value ? "" : t && t.remote ? "Add the key and agree below to try this online voice." : "Download the text to speech model below to try its voice.";
      const rec = recommended();
      recBtn.disabled = rec.length === 0;
      recBtn.textContent = rec.length ? "Download recommended (" + voiceSize(rec.reduce((n, p) => n + p.status.total, 0)) + ")" : "Download recommended";
    };

    // The preview speaks one sample with the shared speaker, using the choices on screen (saved or not).
    const unfollow = Speaker.subscribe((s, k) => {
      if (!tryBtn.isConnected) { unfollow(); return; }
      previewing = k === "preview" && s !== "idle";
      tryBtn.textContent = previewing ? "Stop" : "Try this voice";
      if (!previewing && say.textContent === "Speaking…") say.textContent = "";
      sync();
    });
    // runBench times the chosen (downloaded) models on this device and shows a
    // one-line summary; the full JSON result sits behind a fold and can be
    // copied into a comparison or bug report.
    async function runBench() {
      Speaker.stop();
      benchBtn.disabled = true;
      benchOut.replaceChildren(h("p", { class: "hint", role: "status" }, "Starting the speed test…"));
      const status = benchOut.firstChild;
      const usable = (id) => { const x = latest.plugins.find((p) => p.id === id); return x && x.status.state === "ready" && x.module_ok ? id : ""; };
      try {
        const rep = await voiceBench({ tts: usable(tts.value), stt: usable(stt.value) }, { voice: voice.value, speed: speedNow(), ttsRemote: !!(latest.plugins.find((x) => x.id === tts.value) || {}).remote }, (t) => { status.textContent = t; });
        const text = JSON.stringify(rep, null, 2);
        const bits = benchSummary(rep);
        fill(benchOut,
          h("p", { class: "hint" }, "Done. Copy the full result when comparing models or reporting a slowdown. It holds no audio or personal data."),
          bits.length ? metaLine(bits) : null,
          h("details", { class: "fold" }, h("summary", {}, "Full result"), h("pre", { tabindex: "0", "aria-label": "Speed test result" }, text)),
          button("Copy result", async () => { try { await navigator.clipboard.writeText(text); toast("Copied."); } catch (e) { toast("Copying is not available in this browser.", "bad"); } }));
      } catch (e) {
        benchOut.replaceChildren(h("p", { class: "notice bad", role: "alert" }, "The speed test failed: " + e.message));
      }
      sync();
    }
    async function tryVoice() {
      if (previewing) { Speaker.stop(); return; }
      previewing = true;
      tryBtn.textContent = "Stop";
      say.textContent = "Loading the voice…";
      setSlot(out);
      try {
        await Speaker.use({ id: tts.value, remote: !!(latest.plugins.find((x) => x.id === tts.value) || {}).remote }, { tts_voice: voice.value, speed: speedNow() }, (m) => { if (m && m.total) say.textContent = "Loading the voice… " + Math.floor(100 * m.done / m.total) + "%"; });
        say.textContent = "Speaking…";
        await Speaker.say([VOICE_SAMPLE], "preview", (e) => { failIn(out, "Could not play the sample: " + e.message); });
      } catch (e) {
        previewing = false;
        tryBtn.textContent = "Try this voice";
        say.textContent = "";
        sync();
        failIn(out, "Could not play the sample: " + e.message);
      }
    }

    // The form holds two cards: the speech and voice choices, and reply depth
    // (a model-thinking setting) in its own card with its own head. The one
    // save button, in the first card's foot, saves both.
    const form = h("form", { class: "voice-choices" }, h("div", { class: "stack-lg" },
      card({ title: "Speech and voice", hint: "Downloaded models run on this device; online voices send text to the service their card names. Pick a model, download it below, then use the microphone button in a chat.",
        body: [out, h("div", { class: "form-grid" },
          field("Speech recognition", stt.el),
          field("Text to speech", tts.el),
          searchField,
          field("Speed", speed, "From 0.5 (slow) to 2 (fast).")),
        // The Voice field and its status line sit under the grid, not in it.
        field("Voice", voice.el), voiceNote, say, benchOut],
        foot: [tryBtn, recBtn, benchBtn, save] }),
      card({ title: "Reply depth", hint: "In voice mode, how much the model thinks before it answers; it is saved with the speech and voice choices above.",
        body: [field("Reply depth", depth.el, "\"Faster\" asks the model to think less before it answers. Replies start sooner but may be less thorough. Models that cannot adjust their thinking ignore it.")] })));
    findVoices();
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const prefs = { tts_plugin: tts.value, tts_voice: tts.value ? voice.value : "", stt_plugin: stt.value, speed: parseFloat(speed.value), reply_depth: depth.value, overrides: latest.prefs.overrides };
      const r = await busy(save, "Saving…", () => api("PUT", "/api/voice", prefs));
      if (!r.ok) { failIn(out, errMsg(r)); return; }
      setSlot(out);
      toast("Saved.");
      refresh();
    });
    return form;
  }

  box.replaceChildren(h("div", { class: "stack-lg" }, choicesCard(first), pollNote, modelsBox));
  draw(first);
  if (first.plugins.some((p) => VOICE_BUSY.includes(p.status.state))) timer = setTimeout(refresh, 1500);
  return () => clearTimeout(timer);
}
