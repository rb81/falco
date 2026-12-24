// Falco web UI: the Workers tab of the settings screen. It lists the worker
// presets the agent can pick from (the built-in general worker plus the user's
// own) as two alphabetical tables, and each preset opens its own page
// (#/settings/workers/<name>) where it is viewed, added, edited or removed.
// Providers and the model picker come from settings-models.js.
"use strict";

// WORKER_PAGE is where a preset's own page lives: #/settings/workers/<name>,
// or #/settings/workers/new for the add form.
const WORKER_PAGE = "#/settings/workers/";

// byName orders presets alphabetically, ignoring case first.
const byName = (a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()) || a.name.localeCompare(b.name);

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

// removePreset deletes a preset after asking, then runs done: the list redraws
// itself, or a details page returns to the list. A failed delete shows the
// error in the given slot as well as a toast, never as a toast alone.
async function removePreset(w, done, slot) {
  if (!await confirmDialog("Remove " + w.name + "?", "Tasks can no longer be given this worker.", "Remove", true)) return;
  const r = await api("DELETE", "/api/worker-models/" + encodeURIComponent(w.name));
  if (!r.ok) { failIn(slot, errMsg(r)); return; }
  toast("Preset removed.");
  done();
}

// workersTab shows the built-in presets and the user's own in two labelled
// tables, each alphabetical; clicking a row opens the preset's page.
// /api/models is fetched once per render, inside render itself, so opening the
// tab does not ask for it twice.
async function workersTab(box) {
  let models = null;
  // out carries the error of a failed row action, above the tables.
  const out = slotEl();
  const render = async () => {
    const m = await loadOr(box, "/api/models");
    if (!m) return;
    models = m;
    setSlot(out); // a redraw clears the notice of the action that failed before it
    fill(box, h("div", { class: "stack-lg" }, out, builtInSection(), ownSection()));
  };

  // isDefault says whether the agent gets this preset when it names no worker:
  // the first preset in the server's list.
  function isDefault(w) {
    const first = (models.worker_models || [])[0];
    return !!first && first.name === w.name;
  }

  // openPreset navigates to the preset's own page.
  function openPreset(w) {
    location.hash = WORKER_PAGE + encodeURIComponent(w.name);
  }

  // addPreset navigates to the add form.
  function addPreset() {
    location.hash = WORKER_PAGE + "new";
  }

  // statusPills is the status column of one row: what the preset is, whether it
  // is the default, and a warning when its model can make more than the preset
  // asks for (the preset's page explains it and offers the fix).
  function statusPills(w) {
    const missed = w.built_in ? [] : missedMedia(w);
    return [
      w.built_in ? pill("Built-in", "ok") : null,
      isDefault(w) ? pill("Default", "info") : null,
      missed.length ? pill("Can make " + missed.join(" and "), "warn") : null,
    ];
  }

  // rowMenu is the one menu of a row: the link to the preset's page and, for
  // the user's own presets, the removal, last and confirmed.
  function rowMenu(w) {
    const items = [{ label: w.built_in ? "View details" : "Edit preset", icon: "edit", onclick: () => openPreset(w) }];
    if (!w.built_in) items.push({ label: "Remove preset", icon: "trash", danger: true, onclick: () => removePreset(w, render, out) });
    return menuButton("more", "Actions for " + w.name, items);
  }

  // presetTable draws one group of presets as a neat table; clicking a row
  // opens the preset's page. The columns follow the collection standard:
  // name, the key facts (model, mode), status, actions.
  function presetTable(list, caption) {
    return dataTable([
      { label: "Name", cls: "main", cell: (w) => w.name },
      { label: "Model", cell: (w) => (w.built_in ? "The chat model" : w.model) },
      { label: "Mode", cell: (w) => (w.mode === "one-shot" ? "One-shot" : "Uses tools") },
      { label: "Status", cell: (w) => statusPills(w) },
      { label: "Actions", cls: "actions", cell: (w) => rowMenu(w) },
    ], list, { caption, onOpen: openPreset, pageSize: SETTINGS_PAGE });
  }

  // countBadge appends the group's size to its section head as a neutral badge.
  function countBadge(head, n) {
    head.querySelector("h2").append(h("span", { class: "count" }, String(n), h("span", { class: "sr-only" }, n === 1 ? " preset" : " presets")));
  }

  // builtInSection lists the presets that ship with Falco, or nothing when a
  // preset of the same name replaced them all.
  function builtInSection() {
    const list = (models.worker_models || []).filter((w) => w.built_in).sort(byName);
    if (!list.length) return null;
    const head = sectionHead("Built-in presets", "Presets that ship with Falco. They follow the chat model and cannot be edited.");
    countBadge(head, list.length);
    return h("section", { class: "section" }, head, presetTable(list, "Built-in worker presets"));
  }

  // ownSection lists the presets the user added, with the add action in the
  // section head and repeated in the empty state.
  function ownSection() {
    const list = (models.worker_models || []).filter((w) => !w.built_in).sort(byName);
    const head = sectionHead("Your presets", "Presets you added. The agent picks one by name when it hands over a task; the model and limits are yours to set.", button("Add preset", addPreset, "primary"));
    if (list.length) countBadge(head, list.length);
    return h("section", { class: "section" }, head,
      list.length ? presetTable(list, "Your worker presets") : emptyCard("sliders", "No presets of your own yet", "Add a preset for each kind of job, such as a fast one for lookups and a careful one for hard problems.", button("Add preset", addPreset, "primary")));
  }

  await render();
}

// workerPage is one preset's own page, #/settings/workers/<name>: the built-in
// preset's facts, or the form that edits one of the user's presets.
// #/settings/workers/new adds a preset. Saving or removing returns to the list.
async function workerPage(box, sub) {
  const back = h("a", { class: "back", href: "#/settings/workers" }, icon("back"), h("span", {}, "All worker presets"));
  const models = await loadOr(box, "/api/models");
  if (!models) return;
  // A preset named "new" wins over the add form, so such a preset stays reachable.
  const cur = (models.worker_models || []).find((x) => x.name === sub) || null;
  if (!cur && sub !== "new") {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "This preset does not exist. It may have been removed.")));
    return;
  }
  document.title = (cur ? cur.name : "New preset") + " · Workers · Settings · Falco";
  if (cur && cur.built_in) builtInPage(box, back, models, cur);
  else editPage(box, back, models, cur);
}

// builtInPage shows a built-in preset's facts. It has no model of its own, so
// there is nothing to edit; a preset of the same name replaces it. The way to
// create one sits in the card foot.
function builtInPage(box, back, models, w) {
  const words = { image: "images", audio: "audio", text: "text" };
  const list = (kinds) => (kinds && kinds.length ? kinds : ["text"]).map((k) => words[k] || k).join(", ");
  const first = (models.worker_models || [])[0];
  fill(box, h("div", { class: "stack-lg" }, back,
    card({ title: w.name, status: [pill("Built-in", "ok"), first && first.name === w.name ? pill("Default", "info") : null],
      body: [w.notes ? h("p", {}, w.notes) : null, settingsFacts([
        ["Model", "The chat model"],
        ["Works as", w.mode === "one-shot" ? "One reply, no tools" : "Uses tools"],
        ["Takes in", list(w.inputs) + " (images if the chat model reads them)"],
        ["Makes", list(w.capabilities)],
      ]),
      h("p", { class: "notice info", role: "status" }, "This preset is built in: it follows the chat model and cannot be edited or removed. Add a preset named " + w.name + " to replace it.")],
      foot: [h("a", { class: "btn", href: WORKER_PAGE + "new" }, "Create custom preset")] })));
}

// editPage adds a preset (cur is null) or edits one, on the preset's own page
// rather than in a modal. The form is the one the old dialog held; saving or
// removing returns to the list.
function editPage(box, back, models, cur) {
  if (!models.providers.some((p) => p.enabled)) {
    fill(box, h("div", { class: "stack-lg" }, back,
      h("p", { class: "notice warn", role: "status" }, "Add a provider under Providers first: a preset needs a model to use."),
      h("div", {}, h("a", { class: "btn", href: "#/settings/providers" }, "Open Providers"))));
    return;
  }
  // backToList returns to the presets list after a save or a removal.
  const backToList = () => { location.hash = "#/settings/workers"; };
  const outdated = models.providers.filter((p) => p.update);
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
  // mediaNote is the one media-warning slot of the form: it compares what the
  // model reports it can make (live, or the saved preset's own report before
  // the lookup answers) with the ticked boxes, so the list row's short warning
  // and the form's live warning never render as two competing notices.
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
    const ticked = Object.keys(boxes).filter((k) => boxes[k].box.checked);
    const reported = made.length ? made : ((cur && cur.model_outputs) || []);
    const nonText = reported.filter((k) => k !== "text");
    if (!nonText.length) { setSlot(mediaNote, null); return; }
    const missing = nonText.filter((k) => !ticked.includes(k));
    const extra = ticked.filter((k) => k !== "text" && !reported.includes(k));
    if (!missing.length && !extra.length) setSlot(mediaNote, h("p", { class: "notice info", role: "status" }, "This model makes " + list(reported, words) + ", so the matching boxes are ticked."));
    else if (!ticked.some((k) => k !== "text")) setSlot(mediaNote, h("p", { class: "notice warn", role: "status" }, "This model can make " + list(nonText, words) + " but the preset only asks for text. Tick " + list(missing, labels) + " under What it makes, or it may fail."));
    else setSlot(mediaNote, h("p", { class: "notice warn", role: "status" }, "This model reports " + list(reported, words) + ", but the preset asks for " + list(ticked, words) + ". " + (missing.length ? "Tick " + list(missing, labels) + " below" : "Untick " + list(extra, labels) + " below") + ", or the provider may refuse the request."));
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
  const voiceRow = field("Voice", voice, { help: "Voice name sent with audio requests, for example alloy. Leave empty for the provider's default. Only used when the preset makes audio." });
  const syncVoice = () => { voiceRow.hidden = !outAudio.box.checked; };
  outAudio.box.addEventListener("change", syncVoice);
  const notes = textarea(cur ? (cur.notes || "") : "", 3, { maxlength: 1000, placeholder: "Optional. Tell the agent when to use this worker. A one-shot worker is described as having no tools and one reply unless you say more." });
  const out = slotEl();
  const label = () => (test.value ? (cur ? "Test and save changes" : "Test and save") : (cur ? "Save changes" : "Save"));
  const test = switchEl("Test the model before saving", true, () => { save.textContent = label(); }, ["Off", "On"]);
  const save = h("button", { type: "submit", class: "btn primary" }, label());
  const anyway = button("Save without this check", () => submit(true));
  anyway.hidden = true;
  const staleNote = outdated.length ? h("p", { class: "notice warn", role: "status" }, "A provider is out of date (" + outdated.map((p) => p.name).join(", ") + "), which can stop images and audio working. Update it under Providers first.") : null;
  const f = h("form", { class: "stack-lg" },
    card({ title: cur ? cur.name : "New worker preset",
      hint: cur ? "Edit this preset. Changes apply to the next task that uses it." : "A named worker the agent can pick for a task; the agent chooses only the name, and the model and limits are yours to set.",
      body: [staleNote,
        field("Name", nm, { help: cur ? "The name cannot change. Remove the preset to rename it." : "Letters, digits, dot, underscore and hyphen." }),
        pk.el,
        field("What it makes", h("div", { class: "check-row" }, outText.el, outImage.el, outAudio.el), { help: "Choose Images or Audio for a model that generates them; files are saved with the task result and shown in the chat and on the task page." }),
        mediaLock, mediaNote, voiceRow,
        field("How it works", mode.el, { help: "One-shot suits search models that cannot call tools: the agent gives it everything in the instructions and gets one reply back." }),
        field("What it takes in", h("div", { class: "check-row" }, inImage.el, inAudio.el), { help: "Text is always accepted. Tick Images or Audio if this model can read them. The agent only hands a worker the images or audio it can take." }),
        field("Structured replies", structured.el, { help: "Asks the provider to return answers in a fixed format, which makes them more reliable. Leave on Automatic unless a model fails because of it." }),
        field("Advice for the agent", notes, { help: "Shown to the agent when it chooses a worker." }),
        settingRow("Test the model before saving", null, test.el, "The check sends two short requests. Turn it off for slow models, such as deep research, that cannot answer quickly."),
        out],
      foot: [cur ? button("Remove", () => removePreset(cur, backToList, out), "ghost danger", { "aria-label": "Remove " + cur.name }) : null, h("span", { class: "spacer" }), anyway, save] }));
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
    if (r.ok) { toast(cur ? "Preset updated." : "Preset saved."); backToList(); return; }
    anyway.hidden = !(r.data && r.data.can_save_anyway);
    setSlot(out, failReport(r));
  }
  f.addEventListener("submit", (e) => { e.preventDefault(); submit(false); });
  fill(box, h("div", { class: "stack-lg" }, back, f));
  syncMedia();
  syncVoice();
  showMediaNote();
}
