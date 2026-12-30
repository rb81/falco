// Falco web UI: the Voice tab of the settings screen. One Voice settings card
// holds the voice mode switch, the listening and speaking model choices, the
// voice, the speed and the reply depth, with Try voice, Speed test and Save
// changes in its foot. A multi-engine plugin also offers its engine choice
// right under the model select — human labels with a tradeoff line — and saves
// it at once, because the engine lives in the plugin's instance, not in the
// voice preferences. Under the card, the Models & services table lists every
// voice plugin with its download state; a row opens the model's own page
// (#/settings/voice/<id>, built in settings-voice-model.js), where its files
// are downloaded, mirrored or deleted and an online voice takes its key and
// agreement (settings-voice-remote.js). Models are fetched once, after the user
// approves the hosts, checked against pinned hashes and then run fully on this
// device. Downloads wait in a queue and run one at a time.
"use strict";

const VOICE_SAMPLE = "Hello, this is how I sound. I will read my short replies aloud.";
// VOICE_PAGE is where a voice model's own page lives: #/settings/voice/<id>.
// VOICE_BUSY, modelStates and modelsBusy are defined in settings-voice-model.js,
// which every voice page loads first.
const VOICE_PAGE = "#/settings/voice/";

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

// voiceStatusPill is the one-word state of a model for the table and the
// status lines: the word carries the meaning, not the colour.
function voiceStatusPill(p) {
  const s = p.status;
  if (p.remote) return s.state === "ready" ? pill("Ready", "ok") : pill("Needs setup", "warn");
  switch (s.state) {
    case "ready": return pill("Ready", "ok");
    case "queued": return pill("Queued" + (s.position ? ", position " + s.position : ""), "info");
    case "downloading": return pill("Downloading" + (s.total ? " " + Math.floor(100 * s.done / s.total) + "%" : ""), "info");
    case "partial": return pill("Partly downloaded", "warn");
    case "error": return pill("Failed", "bad");
    default: return pill("Not downloaded", "");
  }
}

// voiceTab builds the Voice tab: the Voice settings card, then the Models &
// services table. The table updates in place while a download runs; the card's
// controls are never rebuilt by polling, so unsaved choices survive it.
async function voiceTab(box) {
  const first = await loadOr(box, "/api/voice");
  if (!first) return;
  if (!first.available) { box.replaceChildren(emptyCard("wave", "Voice is not available", "This build of Falco has no voice support.")); return; }
  let latest = first;
  let timer = 0;
  let pollBad = false;
  let sync = () => {};
  const previous = new Map(modelStates(first).map((m) => [m.key, m.status.state]));
  const pollNote = slotEl();
  const tableSlot = h("div", {});
  const sttStatus = h("div", { class: "status-line" });
  const ttsStatus = h("div", { class: "status-line" });

  // openModel navigates to the model's own page.
  const openModel = (p) => { location.hash = VOICE_PAGE + encodeURIComponent(p.id); };

  // statusLine draws the state of the chosen model under its select: a pill,
  // one quiet fact and a link to the model's own page.
  function statusLine(slot, id, kind) {
    const p = latest.plugins.find((x) => x.id === id);
    if (!p) {
      slot.replaceChildren(pill("None", ""),
        h("span", { class: "hint" }, kind === "stt" ? "No listening model: the microphone cannot start." : "No speaking model: replies are not read aloud."));
      return;
    }
    const bits = [voiceStatusPill(p)];
    const engine = (p.engines || []).find((x) => x.id === p.engine);
    if (engine) bits.push(h("span", { class: "hint" }, engine.label));
    if (p.status.state === "error") bits.push(h("span", { class: "hint" }, p.status.error || "The download failed."));
    else if (p.status.state === "ready") bits.push(h("span", { class: "hint" }, p.remote ? "Ready to use." : "Downloaded and checked."));
    else bits.push(h("span", { class: "hint" }, p.remote ? "Add the key and agree on its page." : "Open its page to download it."));
    bits.push(h("a", { href: VOICE_PAGE + encodeURIComponent(p.id) }, "Open model page"));
    slot.replaceChildren(...bits);
  }

  // drawTable rebuilds the models table when anything visible changed. Rows
  // hold no inputs, so a rebuild wipes nothing; keyboard focus on a row is
  // handed to the same row of the new table.
  let tableSig = "";
  function drawTable(d) {
    const sig = JSON.stringify(modelStates(d).map((m) => [m.key, m.status.state, m.status.done, m.status.total, m.status.position, m.status.error])
      .concat(d.plugins.map((p) => [p.id, p.kind, !!p.remote, p.engine || ""])));
    if (sig === tableSig) return;
    const focused = tableSlot.contains(document.activeElement) ? [...tableSlot.querySelectorAll("tbody tr")].indexOf(document.activeElement.closest("tr")) : -1;
    tableSig = sig;
    if (!d.plugins.length) {
      tableSlot.replaceChildren(emptyCard("wave", "No voice models yet", "Install a voice plugin under Settings → Plugins to speak and listen.", h("a", { class: "btn", href: "#/settings/plugins" }, "Open Plugins")));
      return;
    }
    tableSlot.replaceChildren(dataTable([
      { label: "Name", cls: "main", cell: (p) => {
        const e = (p.engines || []).find((x) => x.id === p.engine);
        return e ? h("div", {}, p.name, h("span", { class: "hint" }, e.label)) : p.name;
      } },
      { label: "Type", cell: (p) => (p.kind === "stt" ? "Listening" : "Speaking") },
      { label: "Status", cell: (p) => voiceStatusPill(p) },
      { label: "Size", cls: "num", cell: (p) => (p.remote ? "—" : fmtBytes(p.status.total)) },
      { label: "Source", cell: (p) => (p.remote ? "Online" : "This device") },
    ], d.plugins, { caption: "Voice models and services", onOpen: openModel, pageSize: SETTINGS_PAGE }));
    if (focused >= 0) {
      const rows = tableSlot.querySelectorAll("tbody tr");
      if (rows[focused]) rows[focused].focus();
    }
  }

  // draw takes a fresh reply: it remembers it, redraws the table and re-syncs
  // the card's status lines and buttons.
  function draw(d) {
    latest = d;
    drawTable(d);
    sync();
  }

  // refresh reloads the models and, while anything is queued or downloading,
  // schedules the next reload. It tells about downloads that just finished.
  // A failed reload is shown, not swallowed: an inline notice with Retry, and
  // the last good data stays visible.
  async function refresh() {
    clearTimeout(timer);
    const r = await api("GET", "/api/voice");
    if (!tableSlot.isConnected) return;
    if (r.ok) {
      if (pollBad) { pollBad = false; setSlot(pollNote); }
      for (const m of modelStates(r.data)) {
        const was = previous.get(m.key);
        if (was && VOICE_BUSY.includes(was) && m.status.state === "ready") toast(m.name + " is ready.");
        if (was && VOICE_BUSY.includes(was) && m.status.state === "error") toast("Download of " + m.name + " failed.", "bad");
        previous.set(m.key, m.status.state);
      }
      draw(r.data);
    } else if (!pollBad) {
      pollBad = true;
      setSlot(pollNote, h("div", { class: "notice bad", role: "alert" },
        h("div", {}, h("strong", {}, "Could not refresh the voice models."), h("p", {}, errMsg(r))),
        h("div", { class: "row" }, button("Retry", refresh))));
    }
    if (modelsBusy(latest)) timer = setTimeout(refresh, 1500);
  }

  // settingsCard builds the one Voice settings card. The voice mode switch
  // saves as soon as it moves; every other choice saves with Save changes,
  // which shows only while something differs from the saved preferences.
  function settingsCard(d) {
    const kinds = (k) => d.plugins.filter((p) => p.kind === k);
    const opts = (k) => [{ value: "", label: "None" }].concat(kinds(k).map((p) => ({ value: p.id, label: p.name })));
    const voicesOf = (id) => { const p = latest.plugins.find((x) => x.id === id); return p ? p.voices.map((v) => ({ value: v.id, label: v.label + (v.language ? " (" + v.language + ")" : "") })) : []; };
    // enginesOf returns the engine choices of one plugin: the human label with
    // the tradeoff line the listbox shows under it.
    const enginesOf = (id) => {
      const p = latest.plugins.find((x) => x.id === id);
      return p && p.engines ? p.engines.map((e) => ({ value: e.id, label: e.label, detail: e.detail })) : [];
    };
    const stt = select(opts("stt"), d.prefs.stt_plugin, () => { sttEngine.sync(); sync(); }, "Listening model");
    const depth = select([{ value: "deep", label: "Deeper answers (the model thinks as usual)" }, { value: "fast", label: "Faster answers (less thinking)" }], d.prefs.reply_depth || "deep", () => sync(), "Reply depth");
    const voice = select(voicesOf(d.prefs.tts_plugin), d.prefs.tts_voice, () => sync(), "Voice");
    const tts = select(opts("tts"), d.prefs.tts_plugin, (id) => { voice.setOptions(voicesOf(id)); ttsEngine.sync(); findVoices(); sync(); }, "Speaking model");

    // engineChoice builds the engine picker that belongs to one model select.
    // It stays hidden while the chosen plugin has a single engine and saves at
    // once when picked, like the mode switch: the choice lives in the plugin's
    // instance setting, not in the voice preferences, so Save changes does not
    // carry it.
    function engineChoice(modelSel, kind) {
      const note = slotEl();
      const sel = select([], "", (id) => saveEngine(modelSel.value, id, note), kind === "stt" ? "Listening engine" : "Speaking engine");
      const f = field("Engine", sel.el, { help: "One plugin can hold several speech models; the engine chooses which one runs. Each engine downloads separately on the model's page." });
      f.hidden = true;
      return { field: f, note, sync: () => {
        const list = enginesOf(modelSel.value);
        f.hidden = list.length === 0;
        if (!list.length) return;
        sel.setOptions(list);
        const p = latest.plugins.find((x) => x.id === modelSel.value);
        sel.value = p && p.engine ? p.engine : list[0].value;
      } };
    }
    const sttEngine = engineChoice(stt, "stt");
    const ttsEngine = engineChoice(tts, "tts");

    // saveEngine stores the engine choice on the plugin's instance and applies
    // the fresh overview: the voice list follows the new engine, and a voice
    // it does not offer was already cleared server-side.
    async function saveEngine(pluginId, engineId, note) {
      const r = await api("PUT", "/api/voice/plugins/" + encodeURIComponent(pluginId) + "/engine", { engine: engineId });
      if (!r.ok) { failIn(note, errMsg(r)); return; }
      setSlot(note);
      draw(r.data);
      sttEngine.sync();
      ttsEngine.sync();
      voice.setOptions(voicesOf(tts.value));
      findVoices();
      sync();
      toast("Engine saved.");
    }
    const speed = input("number", d.prefs.speed, { min: "0.5", max: "2", step: "0.1", inputmode: "decimal" });
    speed.addEventListener("input", () => sync());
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
      if (!r.ok) { voice.setOptions(keep ? [{ value: keep, label: "Current voice" }] : []); setSlot(voiceNote, loadErrorNotice("your voices", errMsg(r), findVoices)); return; }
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

    // out carries a failed try-voice next to its button, saveOut a failed save
    // next to the save button, modeNote a failed switch save under the switch.
    const out = slotEl();
    const saveOut = slotEl();
    const modeNote = slotEl();
    const say = h("p", { class: "hint", "aria-live": "polite" });
    const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
    const tryBtn = button("Try voice", () => tryVoice());
    const benchBtn = button("Speed test", () => runBench());
    const benchOut = h("div", { class: "stack" });
    const speedNow = () => { const v = parseFloat(speed.value); return v >= 0.5 && v <= 2 ? v : 1; };
    let previewing = false;

    // The switch saves on its own, like every on/off setting: it sends the
    // saved preferences with only the switch changed, so unsaved form choices
    // are not saved behind the user's back.
    const modeSwitch = switchEl("Voice mode", !!d.prefs.enabled, async (v) => {
      const r = await api("PUT", "/api/voice", Object.assign({}, latest.prefs, { enabled: v }));
      if (!r.ok) { failIn(modeNote, errMsg(r)); return false; }
      setSlot(modeNote);
      toast(v ? "Voice mode on. The microphone button shows in chats." : "Voice mode off. The microphone button is hidden; read-aloud still works.");
      refresh();
      return true;
    }, ["Off", "On"]);

    // formSig and savedSig compare the form with the saved preferences, so
    // Save changes shows only while there is something to save.
    const formSig = () => JSON.stringify([modeSwitch.value, stt.value, tts.value, tts.value ? voice.value : "", speed.value, depth.value]);
    const savedSig = () => JSON.stringify([!!latest.prefs.enabled, latest.prefs.stt_plugin || "", latest.prefs.tts_plugin || "",
      latest.prefs.tts_plugin ? latest.prefs.tts_voice || "" : "", String(latest.prefs.speed), latest.prefs.reply_depth || "deep"]);

    // sync re-syncs the status lines and the buttons with the current choices.
    sync = () => {
      sttEngine.sync();
      ttsEngine.sync();
      const t = latest.plugins.find((p) => p.id === tts.value);
      const ready = !!t && t.status.state === "ready";
      tryBtn.disabled = !ready && !previewing;
      const readyId = (id) => { const x = latest.plugins.find((p) => p.id === id); return !!x && x.status.state === "ready" && x.module_ok; };
      benchBtn.disabled = !(readyId(tts.value) || readyId(stt.value));
      if (!previewing) say.textContent = ready || !tts.value ? "" : t && t.remote ? "Add the key and agree on its page to try this online voice." : "Download the model on its page to try its voice.";
      statusLine(sttStatus, stt.value, "stt");
      statusLine(ttsStatus, tts.value, "tts");
      save.hidden = formSig() === savedSig();
    };

    // The preview speaks one sample with the shared speaker, using the choices on screen (saved or not).
    const unfollow = Speaker.subscribe((s, k) => {
      if (!tryBtn.isConnected) { unfollow(); return; }
      previewing = k === "preview" && s !== "idle";
      tryBtn.textContent = previewing ? "Stop" : "Try voice";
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
        tryBtn.textContent = "Try voice";
        say.textContent = "";
        sync();
        failIn(out, "Could not play the sample: " + e.message);
      }
    }

    const form = h("form", { "aria-label": "Voice settings" }, card({ title: "Voice settings",
      help: "Voice mode talks and listens in a chat; read-aloud speaks single replies. Everything here stays on this computer unless a model's page names an online service.",
      body: [
        h("fieldset", { class: "group" }, h("legend", {}, "Voice mode"),
          modeNote,
          settingRow("Enabled", "Off hides the microphone button in chats.", modeSwitch.el,
            "Voice mode replaces the text box with speech controls in a chat. Read-aloud on each reply keeps working while it is off, as long as a speaking voice is set.")),
        h("fieldset", { class: "group" }, h("legend", {}, "Listening"),
          field("Listening model", stt.el, { help: "Turns what you say into text, used by the microphone button in a chat. A downloaded model runs on this device; audio never leaves it." }),
          sttEngine.field, sttEngine.note,
          sttStatus),
        h("fieldset", { class: "group" }, h("legend", {}, "Speaking"),
          h("div", { class: "form-grid" },
            field("Speaking model", tts.el, { help: "Speaks the agent's short replies aloud. Downloaded models run on this device; an online voice sends the spoken text to the service named on the model's page." }),
            ttsEngine.field,
            field("Voice", voice.el),
            field("Speed", speed, "From 0.5 (slow) to 2 (fast).")),
          ttsEngine.note,
          ttsStatus,
          searchField, voiceNote),
        h("fieldset", { class: "group" }, h("legend", {}, "Replies"),
          field("Reply depth", depth.el, { help: "In voice mode, how much the model thinks before it answers. “Faster” asks it to think less, so replies start sooner but may be less thorough. Models that cannot adjust their thinking ignore it." })),
        out, say, benchOut, saveOut],
      foot: [tryBtn, benchBtn, save] }));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (formSig() === savedSig()) { toast("Nothing changed."); return; }
      const prefs = { enabled: modeSwitch.value, tts_plugin: tts.value, tts_voice: tts.value ? voice.value : "", stt_plugin: stt.value, speed: parseFloat(speed.value), reply_depth: depth.value, overrides: latest.prefs.overrides };
      const r = await busy(save, "Saving…", () => api("PUT", "/api/voice", prefs));
      if (!r.ok) { failIn(saveOut, errMsg(r)); return; }
      setSlot(saveOut);
      toast("Saved.");
      refresh();
    });
    sync();
    findVoices();
    return form;
  }

  box.replaceChildren(h("div", { class: "stack-lg" }, pollNote, settingsCard(first),
    h("section", { class: "section" },
      sectionHead("Models & services", "Every voice model registered in this build. Open one to download it, choose a mirror or delete its files."),
      tableSlot)));
  draw(first);
  if (modelsBusy(first)) timer = setTimeout(refresh, 1500);
  return () => clearTimeout(timer);
}
