// Falco web UI: the Search index tab of the settings screen. Falco cuts all
// stored text into pieces, and can also turn each piece into numbers (an
// embedding) so a search finds passages by meaning. That happens on this
// computer with a small model it downloads once; no text is sent to any
// service unless the user chooses an inference provider already set up in
// Falco, which needs a passed test and explicit consent. The page has three
// parts: one Search by meaning card (on or off, where embeddings run, and only
// the active mode's controls), the index status with its per-source breakdown,
// and performance. It refreshes itself while work is going on and stops when
// the tab is left. Byte counts are formatted with fmtBytes (ui-format.js). See
// docs/embeddings.md.
"use strict";

// searchEta says in words how long indexing will take at the current speed.
function searchEta(seconds) {
  if (!seconds) return "";
  if (seconds < 90) return "about a minute left";
  if (seconds < 5400) return "about " + Math.round(seconds / 60) + " minutes left";
  return "about " + Math.round(seconds / 3600) + " hours left";
}

// searchSourceLabels maps a content kind to the friendly name the index status
// shows for that embedding source; an unknown kind falls back to its raw name.
const searchSourceLabels = {
  help: "Built-in help files",
  library: "Library files",
  mail: "Received mail",
  chat: "Chat messages",
  result: "Worker results",
  memory: "Memory",
  record: "Plugin records",
};

// searchTab draws the page. It refreshes itself while work is going on and
// stops when the tab is left.
async function searchTab(box) {
  const first = await loadOr(box, "/api/embeddings");
  if (!first) return;
  let d = first;
  let timer = 0;
  const holder = h("div", { class: "stack-lg" });
  // errSlot carries a failed action's inline notice; pollNote a failed status
  // check. Both sit above the cards so a failure is never only a toast.
  const errSlot = slotEl();
  const pollNote = slotEl();

  // act sends one change or action and redraws with the reply. btn may be null
  // when the caller manages its own busy state (for example a switch or select).
  async function act(btn, label, method, path, body, done) {
    const r = await (btn ? busy(btn, label, () => api(method, path, body)) : api(method, path, body));
    if (!r.ok) { failIn(errSlot, errMsg(r)); return false; }
    setSlot(errSlot);
    d = r.data;
    draw();
    if (done) toast(done);
    return true;
  }

  // withSelect disables a select trigger while an async change runs.
  async function withSelect(sel, run) {
    sel.btn.disabled = true;
    try { return await run(); } finally { sel.btn.disabled = false; }
  }

  async function refresh() {
    clearTimeout(timer);
    const r = await api("GET", "/api/embeddings");
    if (!holder.isConnected) return;
    if (r.ok) { setSlot(pollNote); d = r.data; draw(); return; }
    // A failed check is shown, not swallowed: the last good data stays and
    // Retry tries again.
    const retry = button("Retry", () => { setSlot(pollNote); refresh(); }, "small");
    setSlot(pollNote, h("div", { class: "notice bad", role: "alert" },
      h("div", {}, h("strong", {}, "Could not check the indexing status"), h("p", {}, errMsg(r) + " The status below may be out of date.")),
      h("div", { class: "row" }, retry)));
    if (downloading() || working()) timer = setTimeout(refresh, 4000);
  }

  const model = () => d.models.find((m) => m.id === d.model) || d.models[0];
  const working = () => d.enabled && !d.paused && (d.pending > 0 || d.chat_pending > 0 || d.source_pending > 0 || d.reindexing) && d.engine !== "error";
  const remote = () => d.provider === "inference";
  const downloading = () => d.download && !d.download.finished;
  // pendingSetup means the user picked "Inference provider" while the saved
  // mode is this computer: the setup form shows, but nothing is sent until it
  // is submitted.
  let pendingSetup = false;
  const mode = () => (remote() || pendingSetup ? "inference" : "local");
  // dlSlot carries the local download status inside the card; draw() updates
  // it in place, so a poll never rebuilds the card under typed input.
  let dlSlot = null;

  // downloadStatus draws the local engine and model download state with its
  // action. Both come from fixed public addresses and are checked against
  // pinned hashes; only file requests are made.
  function downloadStatus() {
    const m = model();
    const needEngine = d.engine_managed && !d.engine_ready;
    const size = (needEngine ? d.engine_bytes : 0) + (m.present ? 0 : m.bytes);
    const hosts = [...new Set([needEngine ? d.engine_host : "", m.present ? "" : m.host].filter(Boolean))];
    if (downloading()) {
      const dl = d.download, pct = dl.total ? Math.floor(100 * dl.done / dl.total) : 0;
      return [h("div", { class: "status-line" }, pill("Downloading", "info"), metaLine([pct + "%", fmtBytes(dl.done) + " of " + fmtBytes(dl.total)])),
        h("progress", { max: dl.total || 1, value: dl.done, "aria-label": "Download progress" }),
        h("div", { class: "row" }, button("Cancel download", (e) => act(e.currentTarget, "Cancelling…", "DELETE", "/api/embeddings/download"), ""))];
    }
    if (!d.engine_supported) {
      return [h("p", { class: "notice warn", role: "status" }, "This computer has no prebuilt engine for search by meaning, so it cannot run here. Keyword search still works.")];
    }
    if (size === 0) {
      return [h("div", { class: "status-line" }, pill("Ready", "ok"), h("span", { class: "hint" }, "Engine and model are downloaded and checked."))];
    }
    return [h("div", { class: "status-line" }, pill("Not downloaded", "warn"), h("span", { class: "hint" }, "Search uses keywords only until the download finishes.")),
      d.download && d.download.finished && d.download.error ? h("p", { class: "notice bad", role: "alert" }, "The last download failed: " + d.download.error) : null,
      h("div", { class: "row" }, button("Download (" + fmtBytes(size) + ")", (e) => act(e.currentTarget, "Starting…", "POST", "/api/embeddings/download", null, "Download started."), "primary")),
      hosts.length ? h("p", { class: "hint" }, "Fetched once from " + hosts.join(" and ") + " and checked against fixed hashes. Nothing is fetched until you press Download.") : null];
  }

  // meaningCard builds the one Search by meaning card: the on/off switch, where
  // embeddings run, and only the chosen mode's controls. The whole card is one
  // form, so the submit button in its foot belongs to the form (the provider
  // save used to sit outside it and did nothing).
  function meaningCard() {
    dlSlot = null;
    const m = model();
    const sw = switchEl("Search by meaning", d.enabled, (on) => act(null, "", "PUT", "/api/embeddings", { enabled: on }, on ? "Search by meaning is on." : "Search by meaning is off. Keyword search still works."), ["Off", "On"]);

    // The mode select shows where embeddings run. Picking the provider while
    // this computer is active reveals the setup form (nothing is sent until it
    // is submitted); picking this computer while a provider is active asks
    // before switching back.
    const modeSel = select([{ value: "local", label: "This computer" }, { value: "inference", label: "Inference provider" }], mode(), (v) => {
      if (v === mode()) return;
      if (v === "inference") { pendingSetup = true; draw(); return; }
      if (pendingSetup) { pendingSetup = false; draw(); return; }
      (async () => {
        const ok = await confirmDialog("Stop sending text?", "Your agreement is withdrawn. Embeddings from the provider are cleared and built again on this computer. Keyword search keeps working meanwhile.", "Switch back", true);
        if (ok) { pendingSetup = false; await act(null, "", "PUT", "/api/embeddings", { provider: "local" }, "Switched back. Nothing is sent anywhere now."); }
        else modeSel.value = mode();
      })();
    }, "Where embeddings run");

    // The local mode's controls: the model, the vector size and the download.
    const pick = select(d.models.map((x) => ({ value: x.id, label: x.name })), d.model, async (id) => {
      if (id === d.model) return;
      const ok = await confirmDialog("Change the model?", "Changing the model clears every stored embedding and builds them again. Search falls back to keywords until that has finished.", "Clear and re-index", true);
      if (ok) await withSelect(pick, () => act(null, "", "PUT", "/api/embeddings", { model: id, dims: (d.models.find((x) => x.id === id).dims || [])[0] }, "Re-indexing started."));
      else pick.value = d.model;
    }, "Embedding model");
    const dimsPick = select(m.dims.map((n) => ({ value: String(n), label: n + " numbers" })), String(d.dims), async (v) => {
      if (Number(v) === d.dims) return;
      const ok = await confirmDialog("Change the vector size?", "A different size clears every stored embedding and builds them again. Smaller vectors use less space and search faster, with slightly less accurate matches.", "Clear and re-index", true);
      if (ok) await withSelect(dimsPick, () => act(null, "", "PUT", "/api/embeddings", { dims: Number(v) }, "Re-indexing started."));
      else dimsPick.value = String(d.dims);
    }, "Vector size");
    const localArea = h("div", { class: "stack" },
      h("div", { class: "form-grid" },
        field("Model", pick.el, m.name + (m.note ? ". " + m.note : ".")),
        field("Vector size", dimsPick.el, { help: "Numbers per piece. The default suits most people; smaller vectors use less space and search faster, with slightly less accurate matches." })),
      dlSlot = h("div", { class: "stack" }, ...downloadStatus().filter(Boolean)),
      settingsFacts([["Memory while running", "about " + m.memory_mb + " MB"], ["Model licence", m.licence]]),
      h("p", { class: "notice info" }, "Embeddings are made on this computer and your text is not sent to any service. Accepted mail is searchable; held or rejected mail and plugin settings are not. Content is not automatically redacted."));

    // The provider mode's controls: the picker, the model, the test and the
    // agreement. Text leaves this computer only after the test passed and the
    // box is ticked.
    const out = slotEl();
    const agree = checkbox(d.consent_text, remote() && d.provider_consent_valid);
    const kinds = h("ul", {}, d.consent_kinds.map((k) => h("li", {}, k)));
    const save = h("button", { type: "submit", class: "btn primary", disabled: true }, remote() ? "Save changes" : "Use this provider");
    const test = button("Test", async (e) => {
      const r = await busy(e.currentTarget, "Testing…", () => api("POST", "/api/embeddings/provider/test", { instance, model: modelName }));
      if (!r.ok) { tested = false; sync(); failIn(out, errMsg(r)); return; }
      const t = r.data;
      tested = true; sync();
      setSlot(out, h("p", { class: "notice ok", role: "status" }, "Works. " + t.dims + " numbers per piece, " + t.latency_ms + " ms for one request. Indexing " + t.chunks + " pieces would take roughly " + Math.max(1, Math.round(t.seconds / 60)) + " min. Only a fixed sample was sent, none of your content."));
    }, "");
    const provSlot = h("div", {}), modelSlot = h("div", {});
    // A valid consent for the unchanged provider and model counts as tested, so
    // opening the page does not demand a re-test of an agreement already given.
    let tested = remote() && d.provider_consent_valid, instance = remote() ? d.provider_instance : "", modelName = remote() ? d.provider_model : "";
    const sync = () => { save.disabled = !(tested && agree.box.checked && instance && modelName); };
    const stale = () => { tested = false; sync(); setSlot(out); };
    agree.box.addEventListener("change", sync);
    sync();

    // showModels lists what the chosen provider offers; if it offers nothing
    // that can be listed, the model name is typed instead.
    async function showModels() {
      modelSlot.replaceChildren();
      if (!instance) return;
      const r = await api("GET", "/api/embeddings/providers/" + encodeURIComponent(instance) + "/models");
      const names = r.ok ? r.data : [];
      if (names.length) {
        if (!names.includes(modelName)) modelName = names[0];
        const pick2 = select(names.map((n) => ({ value: n, label: n })), modelName, (v) => { modelName = v; stale(); }, "Embedding model");
        modelSlot.replaceChildren(field("Model", pick2.el, "The embedding models this provider offers."));
      } else {
        const typed = input("text", modelName, { maxlength: "200" });
        typed.addEventListener("input", () => { modelName = typed.value.trim(); stale(); });
        modelSlot.replaceChildren(field("Model name", typed, "The provider did not list models. Type the name as it names it."));
      }
      stale();
    }

    // showProviders lists the inference providers that can embed text.
    async function showProviders() {
      const r = await api("GET", "/api/embeddings/providers");
      const list = r.ok ? r.data : [];
      if (!list.length) {
        provSlot.replaceChildren(h("p", { class: "notice info" }, "No inference provider can embed text yet. Add one on the ", h("a", { href: "#/settings/providers" }, "Providers"), " page, then come back."));
        return;
      }
      if (!list.some((p) => p.id === instance)) instance = list[0].id;
      const pick2 = select(list.map((p) => ({ value: p.id, label: p.name })), instance, (v) => { instance = v; modelName = ""; showModels(); }, "Provider");
      provSlot.replaceChildren(field("Provider", pick2.el, h("span", {}, "Providers are set up once on the ", h("a", { href: "#/settings/providers" }, "Providers"), " page.")));
      showModels();
    }
    if (mode() === "inference") showProviders();

    const remoteArea = h("div", { class: "stack" },
      h("div", { class: "form-grid" }, provSlot, modelSlot),
      out,
      h("div", { class: "notice warn" }, h("p", {}, "Text leaves this computer and goes to the provider without automatic redaction. Check that you trust it, even if it runs on your own network:"), kinds),
      agree.el);
    const stateLine = remote()
      ? h("div", { class: "status-line" }, pill("Inference provider", "warn"), h("span", { class: "hint" }, "Text is sent to " + d.provider_instance + " (" + d.provider_model + "). Agreed " + new Date(d.provider_consent_at * 1000).toLocaleDateString() + "."))
      : null;
    const consentWarn = remote() && !d.provider_consent_valid
      ? h("p", { class: "notice warn", role: "status" }, "Consent must be renewed before chat text or search questions can be sent. Test the provider and agree below, or switch back to this computer.")
      : null;

    // The foot's actions follow the mode: switching back when a provider is
    // active, cancelling a pending setup, then Test and the submit button.
    const foot = h("div", { class: "row" });
    if (mode() === "inference") {
      const kids = [];
      if (remote()) {
        kids.push(button("Switch back to this computer", async (e) => {
          if (await confirmDialog("Stop sending text?", "Your agreement is withdrawn. Embeddings from the provider are cleared and built again on this computer. Keyword search keeps working meanwhile.", "Switch back", true)) {
            await act(e.currentTarget, "Switching…", "PUT", "/api/embeddings", { provider: "local" }, "Switched back. Nothing is sent anywhere now.");
          }
        }, "ghost danger"));
      } else {
        kids.push(button("Cancel", () => { pendingSetup = false; draw(); }, "ghost"));
      }
      kids.push(h("span", { class: "spacer" }), test, save);
      foot.replaceChildren(...kids);
    } else {
      foot.hidden = true;
    }

    const form = h("form", { "aria-label": "Search by meaning" }, card({ title: "Search by meaning",
      hint: "Find passages that mean the same thing, not only ones that share words.",
      body: [
        settingRow("Enabled", "When off, search uses keywords only and nothing is embedded.", sw.el),
        field("Where embeddings run", modeSel.el, { help: "This computer makes embeddings itself and sends nothing anywhere. An inference provider does it for you; text leaves this computer only after a passed test and your agreement." }),
        mode() === "local" ? localArea : [stateLine, consentWarn, remoteArea]],
      foot }));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (mode() !== "inference") return;
      const ok = await confirmDialog("Send your text to this provider?", "Text will leave this computer: " + d.consent_kinds.join("; ") + ". Changing provider or model clears existing embeddings. Keyword search keeps working.", "Send text", true);
      if (!ok) return;
      pendingSetup = false;
      await act(save, "Saving…", "PUT", "/api/embeddings", { provider: "inference", choice: { instance, model: modelName, consent: agree.box.checked } }, "Provider settings saved.");
    });
    return form;
  }

  // indexCard shows progress and the actions on the stored embeddings. The
  // counts appear once: the status line and the problem notices. The per-source
  // breakdown is its own section below (piecesSection). The full counter list
  // stays in the Technical tab's raw data.
  function indexCard() {
    const done = d.done, total = Math.max(0, d.total - d.skipped);
    const bits = [];
    if (d.enabled && !d.paused && d.rate > 0) bits.push(d.rate.toFixed(1) + " pieces per second");
    if (working() && d.eta_seconds) bits.push(searchEta(d.eta_seconds));
    let pillEl;
    if (!d.enabled) pillEl = pill("Off");
    else if (d.paused) pillEl = pill("Paused", "warn");
    else if ((remote() && !d.provider_consent_valid) || (!remote() && (!d.engine_ready || !model().present))) pillEl = pill("Unavailable", "warn");
    else if (d.engine === "error") pillEl = pill("Problem", "bad");
    else if (d.reindexing) pillEl = pill("Re-indexing", "info");
    else if (d.failed || d.chat_failed || d.source_failed || d.source_truncated) pillEl = pill("Incomplete", "warn");
    else if (d.pending > 0 || d.chat_pending > 0 || d.source_pending > 0) pillEl = pill("Indexing", "info");
    else pillEl = pill("Up to date", "ok");
    const body = [
      h("div", { class: "status-line" }, pillEl, metaLine([done + " of " + total + " pieces embedded"].concat(bits))),
      d.enabled && total ? h("progress", { max: total, value: done, "aria-label": "Indexing progress" }) : null,
      d.engine === "error" ? h("p", { class: "notice bad", role: "alert" }, "The embedding engine could not run: " + (d.detail || d.last_error || "unknown reason") + ". Search uses keywords until it works.") : null,
      d.enabled && d.engine !== "error" && d.last_error ? h("p", { class: "notice warn", role: "status" }, d.last_error) : null,
      d.failed ? h("p", { class: "notice warn", role: "status" }, d.failed + (d.failed === 1 ? " piece could not be embedded. It is still found by keyword." : " pieces could not be embedded. They are still found by keyword.")) : null,
      d.chat_failed ? h("p", { class: "notice warn", role: "status" }, d.chat_failed + (d.chat_failed === 1 ? " chat turn could not be indexed for meaning search." : " chat turns could not be indexed for meaning search.")) : null,
      d.mail_failed ? h("p", { class: "notice warn", role: "status" }, d.mail_failed + " accepted messages could not be indexed. Falco will retry them.") : null,
      d.source_failed > d.mail_failed ? h("p", { class: "notice warn", role: "status" }, "Some Library files could not be extracted. Retry them in Library.") : null,
      piecesGroup()];
    const clear = button("Clear embeddings", async (e) => {
      if (await confirmDialog("Clear all embeddings?", "This deletes every embedding and builds them again. Your content is not touched. Search uses keywords until the new index is done.", "Clear and rebuild", true)) {
        await act(e.currentTarget, "Clearing…", "POST", "/api/embeddings/clear", null, "Embeddings cleared. Rebuilding.");
      }
    }, "ghost danger");
    const pause = d.enabled && (d.pending > 0 || d.reindexing || d.paused)
      ? button(d.paused ? "Resume" : "Pause", (e) => act(e.currentTarget, d.paused ? "Resuming…" : "Pausing…", "PUT", "/api/embeddings", { paused: !d.paused }, d.paused ? "Indexing resumed." : "Indexing paused. Search keeps using what is already embedded."), "")
      : null;
    const retry = d.failed || d.chat_failed || d.mail_failed ? button("Retry failed", (e) => act(e.currentTarget, "Retrying…", "POST", "/api/embeddings/retry", null, "Retrying."), "") : null;
    const foot = [clear, h("span", { class: "spacer" }), pause, retry];
    return card({ title: "Index status", hint: "Progress of the background work. It runs quietly and never blocks the agent.", body, foot });
  }

  // piecesGroup breaks the embedded pieces down by source as a read-only
  // table inside a light-bordered subgroup of the Index status card, so the
  // status, the breakdown and the actions read as one thing: what the index
  // is doing, what it holds, and what can be done about it. Each count gets
  // its own column: pieces in total, embedded, and — only when a row needs
  // them — waiting and failed, so a "10 of 10" never hides inside one cell.
  // It is null when there is nothing to break down.
  function piecesGroup() {
    const rows = d.pieces_by_kind || [];
    if (!rows.length) return null;
    const cols = [
      { label: "Source", cls: "main", cell: (k) => searchSourceLabels[k.kind] || k.kind },
      { label: "Pieces", cls: "num", cell: (k) => String(k.total) },
      { label: "Embedded", cls: "num", cell: (k) => String(k.done) },
    ];
    if (rows.some((k) => k.pending)) cols.push({ label: "Waiting", cls: "num", cell: (k) => String(k.pending || 0) });
    if (rows.some((k) => k.failed)) cols.push({ label: "Failed", cls: "num", cell: (k) => String(k.failed || 0) });
    return h("fieldset", { class: "group" }, h("legend", {}, "Pieces by source"),
      h("p", { class: "hint" }, "How much of each kind of content is embedded for search by meaning."),
      dataTable(cols, rows, { caption: "Pieces by source", pageSize: SETTINGS_PAGE }));
  }

  // speedCard sets how many processor threads indexing may use.
  function speedCard() {
    const normal = input("number", d.threads, { min: "1", max: "64", step: "1", inputmode: "numeric" });
    const rebuild = input("number", d.reindex_threads, { min: "1", max: "64", step: "1", inputmode: "numeric" });
    const save = h("button", { type: "submit", class: "btn primary" }, "Save changes");
    const form = h("form", {}, card({ title: "Performance", hint: "How many processor cores indexing may use. It runs at low priority: fewer threads are gentler on the computer, more are faster.",
      body: h("div", { class: "form-grid" },
        field("Threads while working normally", normal, { help: "Used for new content and for search questions." }),
        field("Threads while re-indexing", rebuild, { help: "Used after a model change or a rebuild." })),
      foot: save }));
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      const t = Number(normal.value), r = Number(rebuild.value);
      if (!Number.isInteger(t) || t < 1 || t > 64 || !Number.isInteger(r) || r < 1 || r > 64) {
        failIn(errSlot, "Threads must be a whole number between 1 and 64.");
        return;
      }
      act(save, "Saving…", "PUT", "/api/embeddings", { threads: t, reindex_threads: r }, "Saved.");
    });
    return form;
  }

  // The card is rebuilt only when what it shows changes, so open dropdowns,
  // keyboard focus and typed input survive the two-second status refreshes.
  let cardKey = "", cardEl = null;
  function meaningView() {
    const k = JSON.stringify([d.enabled, d.provider, pendingSetup, d.model, d.dims, d.provider_consent_valid, d.provider_instance, d.provider_model, d.provider_consent_at,
      d.engine_supported, d.engine_ready, d.engine_managed, model().id, model().present]);
    if (k !== cardKey || !cardEl) { cardKey = k; cardEl = meaningCard(); }
    return cardEl;
  }
  const indexSlot = h("div", { class: "stack-lg" });
  let indexSig = "";
  const speedEl = speedCard();
  holder.replaceChildren(errSlot, pollNote, h("div", { class: "stack-lg" }));
  const sections = holder.lastChild;

  // draw updates only what changed and schedules the next poll. The order reads
  // top to bottom: Search by meaning, the index status with its per-source
  // breakdown, and performance.
  function draw() {
    clearTimeout(timer);
    const mc = meaningView();
    // The download status updates in place, so a poll never rebuilds the card.
    if (dlSlot) dlSlot.replaceChildren(...downloadStatus().filter(Boolean));
    const is = JSON.stringify([d.enabled, d.paused, d.provider, d.provider_consent_valid, d.engine_ready, model().present, d.engine, d.reindexing, d.done, d.total, d.skipped, d.pending, d.failed, d.chat_pending, d.chat_skipped, d.chat_failed, d.source_pending, d.source_failed, d.source_truncated, d.mail_indexed, d.mail_total, d.mail_failed, d.rate, d.eta_seconds, d.detail, d.last_error, d.pieces_by_kind]);
    if (is !== indexSig) { indexSig = is; fill(indexSlot, indexCard()); }
    const want = [mc, indexSlot, speedEl];
    if (want.length !== sections.children.length || want.some((el, i) => sections.children[i] !== el)) {
      sections.replaceChildren(...want);
    }
    if (downloading() || working()) timer = setTimeout(refresh, 2000);
  }
  box.replaceChildren(holder);
  draw();
  return () => clearTimeout(timer);
}
