// Falco web UI: the Workers tab of the settings screen. It lists the worker
// presets the agent can pick from (the built-in general worker plus the user's
// own) and adds, edits and removes the user's presets. Providers and the model
// picker come from settings-models.js.
"use strict";

// workersTab shows the built-in worker and the user's presets. /api/models is
// fetched once per render, inside render itself, so opening the tab does not
// ask for it twice.
async function workersTab(box) {
  let models = null;
  const render = async () => {
    const m = await loadOr(box, "/api/models");
    if (!m) return;
    models = m;
    box.replaceChildren(h("div", { class: "stack" }, presetsCard()));
  };

  // missedMedia lists the media types (images, audio) a preset's model is known
  // to make but the preset does not ask for.
  function missedMedia(w) {
    const caps = w.capabilities || [];
    const out = [];
    for (const [kind, word] of [["image", "images"], ["audio", "audio"]]) {
      if ((w.model_outputs || []).includes(kind) && !caps.includes(kind)) out.push(word);
    }
    return out;
  }

  // presetsCard lists the workers, one card each with its details in an
  // aligned block and its own advice for the agent as the card hint. The first
  // card is the default, the worker the agent gets when it does not name one.
  // The built-in worker has no Edit or Remove because it has no model of its own.
  function presetsCard() {
    const add = () => presetDialog(null);
    const words = { image: "images", audio: "audio", text: "text" };
    const list = (kinds) => (kinds && kinds.length ? kinds : ["text"]).map((k) => words[k] || k).join(", ");
    const one = (w) => {
      const missed = w.built_in ? [] : missedMedia(w);
      const rows = [
        ["Model", w.built_in ? "The chat model" : w.model],
        ["Works as", w.mode === "one-shot" ? "One reply, no tools" : "Uses tools"],
        ["Takes in", list(w.inputs) + (w.built_in ? " (images if the chat model reads them)" : "")],
        ["Makes", list(w.capabilities)],
      ];
      if (!w.built_in && (w.capabilities || []).includes("audio") && w.options && w.options.audio_voice) {
        rows.push(["Voice", String(w.options.audio_voice)]);
      }
      const status = [w.built_in ? pill("Built-in", "ok") : null, models.worker_models[0] === w ? pill("Default", "info") : null];
      return card({ title: w.name, hint: w.notes || "", status,
        body: [settingsFacts(rows), missed.length ? h("p", { class: "notice warn", role: "status" }, "This model can make " + missed.join(" and ") + " but the preset asks for " + list(w.capabilities) + ". Edit the preset to allow them.") : null],
        foot: w.built_in ? [] : [button("Remove", () => removePreset(w), "ghost danger", { "aria-label": "Remove " + w.name }), h("span", { class: "spacer" }),
          button("Edit", () => presetDialog(w), "", { "aria-label": "Edit " + w.name })] });
    };
    return h("section", { class: "section" },
      sectionHead("Worker presets", "Named workers the agent can pick for a task, for example “fast” for simple lookups and “deep” for hard problems; the agent chooses only the name, and the model and limits are yours to set.", button("Add preset", add, "small")),
      recordList(models.worker_models, one, SETTINGS_PAGE));
  }

  // removePreset deletes a preset after asking.
  async function removePreset(w) {
    if (!await confirmDialog("Remove " + w.name + "?", "Tasks can no longer be given this worker.", "Remove", true)) return;
    const r = await api("DELETE", "/api/worker-models/" + encodeURIComponent(w.name));
    if (!r.ok) toast(errMsg(r), "bad"); else render();
  }

  // presetDialog adds a preset, or edits one when cur is given (the name stays).
  async function presetDialog(cur) {
    if (!models.providers.some((p) => p.enabled)) { toast("Add a provider under Providers first.", "bad"); return; }
    const outdated = models.providers.filter((p) => p.update);
    const done = await openDialog(cur ? "Edit " + cur.name : "Add a worker model preset", (close) => {
      const nm = input("text", cur ? cur.name : "", { maxlength: 64, placeholder: "fast" });
      if (cur) nm.disabled = true;
      // The mode follows the reference list's tool support until the user picks one.
      let touched = false;
      const mode = select([{ value: "agent", label: "Uses tools (searches, reads pages)" }, { value: "one-shot", label: "One-shot (a single reply, no tools)" }], cur ? (cur.mode || "agent") : "agent", () => { touched = true; }, "How it works");
      if (cur) touched = true;
      const structured = select([{ value: "auto", label: "Automatic (use what the model list says)" }, { value: "on", label: "Always ask for structured replies" }, { value: "off", label: "Never ask for structured replies" }],
        cur ? (cur.structured || "auto") : "auto", null, "Structured replies");
      // The output types the model makes. Images and audio need the one-shot mode.
      const have = (cur && cur.capabilities && cur.capabilities.length) ? cur.capabilities : ["text"];
      const outText = checkbox("Text", have.includes("text"));
      const outImage = checkbox("Images", have.includes("image"));
      const outAudio = checkbox("Audio", have.includes("audio"));
      // What the model can take in. Text is always accepted.
      const haveIn = (cur && cur.inputs) || [];
      const inImage = checkbox("Images", haveIn.includes("image"));
      const inAudio = checkbox("Audio", haveIn.includes("audio"));
      const makesMedia = () => outImage.box.checked || outAudio.box.checked;
      // mediaLock is the note under the "What it makes" field that says why the
      // mode and test controls are disabled while a media kind is ticked.
      const mediaLock = slotEl();
      const syncMedia = () => {
        const media = makesMedia();
        // A media preset is always one-shot and skips the model check, so the
        // controls that would say otherwise are disabled and the note says why.
        mode.btn.disabled = media;
        test.el.disabled = media;
        if (media) { mode.value = "one-shot"; touched = true; test.set(false); }
        save.textContent = label();
        const kinds = [outImage.box.checked && "images", outAudio.box.checked && "audio"].filter(Boolean);
        setSlot(mediaLock, media ? h("p", { class: "notice info", role: "status" }, "This preset makes " + kinds.join(" and ") + ", so it is always one-shot and the model check is skipped: the check would create a file and may cost money.") : null);
      };
      for (const c of [outText, outImage, outAudio]) c.box.addEventListener("change", syncMedia);
      // The Images and Audio boxes follow the model list until the user touches them.
      let capsTouched = !!cur;
      for (const c of [outText, outImage, outAudio]) c.box.addEventListener("change", () => { capsTouched = true; });
      const mediaNote = slotEl();
      let made = [];
      const boxes = { text: outText, image: outImage, audio: outAudio };
      const words = { text: "text", image: "images", audio: "audio" };
      const labels = { text: "Text", image: "Images", audio: "Audio" };
      const list = (kinds, map) => kinds.map((k) => map[k]).join(" and ");
      // showMediaNote compares every output the model reports with the ticked
      // boxes. Providers can refuse a request that leaves one out (for example
      // image only, for a model that makes text and images).
      const showMediaNote = () => {
        if (!made.some((k) => k !== "text")) { setSlot(mediaNote, null); return; }
        const ticked = Object.keys(boxes).filter((k) => boxes[k].box.checked);
        const missing = made.filter((k) => !ticked.includes(k));
        const extra = ticked.filter((k) => !made.includes(k));
        if (!missing.length && !extra.length) setSlot(mediaNote, h("p", { class: "notice info", role: "status" }, "This model makes " + list(made, words) + ", so the matching boxes are ticked."));
        else if (!ticked.some((k) => k !== "text")) setSlot(mediaNote, h("p", { class: "notice warn", role: "status" }, "This model can make " + list(made.filter((k) => k !== "text"), words) + " but the preset only asks for text. Tick " + list(missing, labels) + " below, or it may fail."));
        else setSlot(mediaNote, h("p", { class: "notice warn", role: "status" }, "This model reports " + list(made, words) + ", but the preset asks for " + list(ticked, words) + ". " + (missing.length ? "Tick " + list(missing, labels) + " below" : "Untick " + list(extra, labels) + " below") + ", or the provider may refuse the request."));
      };
      for (const c of [outText, outImage, outAudio]) c.box.addEventListener("change", showMediaNote);
      const pk = modelPicker(models, cur, (info) => {
        made = ["text", "image", "audio"].filter((k) => (info.outputs || []).includes(k));
        if (made.some((k) => k !== "text") && !capsTouched) {
          for (const k of Object.keys(boxes)) boxes[k].box.checked = made.includes(k);
          syncMedia();
        }
        showMediaNote();
        if (touched || !info.features) return;
        mode.value = made.some((k) => k !== "text") ? "one-shot" : (info.features.tools ? "agent" : "one-shot");
      });
      // The voice an audio preset speaks with (the provider option audio_voice,
      // saved in the preset's options). Shown only while Audio is ticked.
      const voice = input("text", (cur && cur.options && cur.options.audio_voice) || "", { maxlength: 64, placeholder: "alloy" });
      const voiceRow = field("Voice", voice, "Voice name sent with audio requests, for example alloy. Leave empty for the provider's default. Only used when the preset makes audio.");
      const syncVoice = () => { voiceRow.hidden = !outAudio.box.checked; };
      outAudio.box.addEventListener("change", syncVoice);
      const notes = textarea(cur ? (cur.notes || "") : "", 3, { maxlength: 1000, placeholder: "Optional. Tell the agent when to use this worker. A one-shot worker is described as having no tools and one reply unless you say more." });
      const out = slotEl();
      const label = () => (test.value ? (cur ? "Test and save changes" : "Test and save") : (cur ? "Save changes" : "Save"));
      const test = switchEl("Test the model before saving", true, () => { save.textContent = label(); }, ["Off", "On"]);
      const save = h("button", { type: "submit", class: "btn primary" }, label());
      const anyway = button("Save without this check", () => submit(true));
      anyway.hidden = true;
      const staleNote = outdated.length ? h("p", { class: "notice warn", role: "status" }, "A provider is out of date (" + outdated.map((p) => p.name).join(", ") + "), which can stop images and audio working. Close this and press Update next to it under Providers first.") : null;
      const f = h("form", { class: "dialog-body" }, staleNote, field("Name", nm, cur ? "The name cannot change. Remove the preset to rename it." : "Letters, digits, dot, underscore and hyphen."), pk.el,
        field("What it makes", h("div", { class: "check-row" }, outText.el, outImage.el, outAudio.el), "Choose Images or Audio for a model that generates them; files are saved with the task result and shown in the chat and on the task page."),
        mediaLock, mediaNote, voiceRow,
        field("How it works", mode.el, "One-shot suits search models that cannot call tools: the agent gives it everything in the instructions and gets one reply back."),
        field("What it takes in", h("div", { class: "check-row" }, inImage.el, inAudio.el), "Text is always accepted. Tick Images or Audio if this model can read them. The agent only hands a worker the images or audio it can take."),
        field("Structured replies", structured.el, "Asks the provider to return answers in a fixed format, which makes them more reliable. Leave on Automatic unless a model fails because of it."),
        field("Advice for the agent", notes, "Shown to the agent when it chooses a worker."),
        settingRow("Test the model before saving", "The check sends two short requests. Turn it off for slow models, such as deep research, that cannot answer quickly.", test.el), out,
        dialogFoot(button("Cancel", () => close(null), "ghost"), anyway, save));
      // submit tests and saves; force skips a test the provider refused for billing reasons.
      async function submit(force) {
        const caps = [outText.box.checked && "text", outImage.box.checked && "image", outAudio.box.checked && "audio"].filter(Boolean);
        if (!caps.length) { setSlot(out, errorNote("Choose at least one thing the model makes.")); return; }
        const v = Object.assign(pk.get(), { mode: mode.value, notes: notes.value, structured: structured.value, capabilities: caps, inputs: [inImage.box.checked && "image", inAudio.box.checked && "audio"].filter(Boolean) });
        // The voice goes into the preset's options; with Audio unticked or the
        // box empty, no voice is sent and the provider default applies.
        const opts = Object.assign({}, cur && cur.options);
        if (outAudio.box.checked && voice.value.trim() !== "") opts.audio_voice = voice.value.trim();
        else delete opts.audio_voice;
        if (Object.keys(opts).length > 0) v.options = opts;
        // A media preset is always one-shot and never tested, whatever the
        // (disabled) controls show; the server refuses any other mode.
        if (makesMedia()) { v.mode = "one-shot"; v.skip_test = true; }
        if (cur) v.sort_order = cur.sort_order || 0;
        if (!nm.value.trim() || !v.model) { setSlot(out, errorNote("Enter a name and a model.")); return; }
        if (force) v.force = true;
        if (!test.value) v.skip_test = true;
        const r = await busy(save, test.value ? "Testing…" : "Saving…", () => api("PUT", "/api/worker-models/" + encodeURIComponent(nm.value.trim()), v));
        if (r.ok) { close(true); return; }
        anyway.hidden = !(r.data && r.data.can_save_anyway);
        setSlot(out, failReport(r));
      }
      f.addEventListener("submit", (e) => { e.preventDefault(); submit(false); });
      syncMedia();
      syncVoice();
      return f;
    }, true);
    if (done) { toast(cur ? "Preset updated." : "Preset saved."); render(); }
  }

  await render();
}
