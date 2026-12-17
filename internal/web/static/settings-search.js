// Falco web UI: the Search index tab of the settings screen. Falco cuts all
// stored text into pieces, and can also turn each piece into numbers (an
// embedding) so a search finds passages by meaning. That happens on this
// computer with a model it downloads once; no text is sent to any service
// unless the user chooses the optional remote provider, which needs a passed
// test and explicit consent. This page shows and controls it: on or off, which
// model or provider, progress, and the actions to download, clear, rebuild and
// retry. See docs/embeddings.md.
"use strict";

// searchSize formats a byte count for people.
function searchSize(n) {
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + " GB";
  return Math.max(1, Math.round(n / (1 << 20))) + " MB";
}

// searchEta says in words how long indexing will take at the current speed.
function searchEta(seconds) {
  if (!seconds) return "";
  if (seconds < 90) return "about a minute left";
  if (seconds < 5400) return "about " + Math.round(seconds / 60) + " minutes left";
  return "about " + Math.round(seconds / 3600) + " hours left";
}

// searchTab draws the page. It refreshes itself while work is going on and
// stops when the tab is left.
async function searchTab(box) {
  const first = await loadOr(box, "/api/embeddings");
  if (!first) return;
  let d = first;
  let timer = 0;
  const holder = h("div", { class: "stack-lg" });

  // act sends one change or action and redraws with the reply.
  async function act(btn, label, method, path, body, done) {
    const r = await busy(btn, label, () => api(method, path, body));
    if (!r.ok) { toast(errMsg(r), "bad"); return false; }
    d = r.data;
    draw();
    if (done) toast(done);
    return true;
  }

  async function refresh() {
    clearTimeout(timer);
    const r = await api("GET", "/api/embeddings");
    if (!holder.isConnected) return;
    if (r.ok) { d = r.data; draw(); }
  }

  const model = () => d.models.find((m) => m.id === d.model) || d.models[0];
  const working = () => d.enabled && !d.paused && (d.pending > 0 || d.reindexing) && d.engine !== "error";
  const remote = () => d.provider === "remote";
  const hostOf = (u) => { try { return new URL(u).host; } catch { return u; } };
  const downloading = () => d.download && !d.download.finished;

  // switchCard holds the on/off switch, the model choice and the privacy line.
  function switchCard() {
    const m = model();
    const sw = switchEl("Search by meaning", d.enabled, (on) => act(h("span"), "…", "PUT", "/api/embeddings", { enabled: on }, on ? "Search by meaning is on." : "Search by meaning is off. Keyword search still works."));
    const pick = select(d.models.map((x) => ({ value: x.id, label: x.name })), d.model, async (id) => {
      if (id === d.model) return;
      const ok = await confirmDialog("Change the model?", "Changing the model clears every stored embedding and builds them again. Search falls back to keywords until that has finished.", "Clear and re-index", true);
      if (ok) await act(h("span"), "…", "PUT", "/api/embeddings", { model: id, dims: (d.models.find((x) => x.id === id).dims || [])[0] }, "Re-indexing started.");
      else pick.value = d.model;
    }, "Embedding model");
    const dimsPick = select(m.dims.map((n) => ({ value: String(n), label: n + " numbers" })), String(d.dims), async (v) => {
      if (Number(v) === d.dims) return;
      const ok = await confirmDialog("Change the vector size?", "A different size clears every stored embedding and builds them again. Smaller vectors use less space and search faster, with slightly less accurate matches.", "Clear and re-index", true);
      if (ok) await act(h("span"), "…", "PUT", "/api/embeddings", { dims: Number(v) }, "Re-indexing started.");
      else dimsPick.value = String(d.dims);
    }, "Vector size");
    if (remote()) {
      return card({ title: "Search by meaning", hint: "Find passages that mean the same thing, not only ones that share words.",
        body: [settingRow("Search by meaning", "When off, search uses keywords only and nothing is embedded.", sw.el),
          h("p", { class: "notice warn" }, "A remote provider is in use: the text listed below is sent to " + hostOf(d.remote_url) + " to be embedded. Switch back to this computer to stop that.")] });
    }
    return card({ title: "Search by meaning", hint: "Find passages that mean the same thing, not only ones that share words.",
      body: [
        settingRow("Search by meaning", "When off, search uses keywords only and nothing is embedded.", sw.el),
        h("div", { class: "form-grid" }, field("Model", pick.el, m.name + ", " + searchSize(m.bytes) + ", " + m.licence + "."), field("Vector size", dimsPick.el, "The default suits most people.")),
        h("p", { class: "notice info" }, "Embeddings are made on this computer. Your text is never sent to another service for this. Only content that agents and workers may search is embedded, including the sender, subject and text of mail you have accepted (never held or rejected mail); secrets and plugin settings are not.")] });
  }

  // modelCard shows whether the engine and the model file are on disk and
  // downloads what is missing. Both come from fixed public addresses and are
  // checked against pinned hashes; only file requests are made.
  function modelCard() {
    const m = model();
    const needEngine = d.engine_managed && !d.engine_ready;
    const size = (needEngine ? d.engine_bytes : 0) + (m.present ? 0 : m.bytes);
    const hosts = [...new Set([needEngine ? d.engine_host : "", m.present ? "" : m.host].filter(Boolean))];
    let status, foot;
    if (downloading()) {
      const dl = d.download, pct = dl.total ? Math.floor(100 * dl.done / dl.total) : 0;
      status = [h("div", { class: "status-line" }, pill("Downloading", "info"), h("span", { class: "hint" }, pct + "% · " + searchSize(dl.done) + " of " + searchSize(dl.total))),
        h("progress", { max: dl.total || 1, value: dl.done, "aria-label": "Download progress" })];
      foot = button("Cancel download", (e) => act(e.currentTarget, "Cancelling…", "DELETE", "/api/embeddings/download"), "");
    } else if (!d.engine_supported) {
      status = h("p", { class: "notice warn", role: "status" }, "This machine has no prebuilt engine. Start Falco with the -embed-server option pointing at a llama-server binary, or leave search by meaning off.");
    } else if (size === 0) {
      status = h("div", { class: "status-line" }, pill("Ready", "ok"), h("span", { class: "hint" }, "Engine and model are downloaded and checked."));
    } else {
      status = [h("div", { class: "status-line" }, pill("Not downloaded", "warn"), h("span", { class: "hint" }, "Until then, search uses keywords only.")),
        d.download && d.download.finished && d.download.error ? h("p", { class: "notice bad", role: "alert" }, "The last download failed: " + d.download.error) : null];
      foot = button("Download (" + searchSize(size) + ")", (e) => act(e.currentTarget, "Starting…", "POST", "/api/embeddings/download", null, "Download started."), "primary");
    }
    const rows = [["Engine", d.engine_ready ? "Installed" : d.engine_managed ? "Not downloaded (" + searchSize(d.engine_bytes) + ")" : "Not found"],
      ["Model", m.present ? "Downloaded" : "Not downloaded (" + searchSize(m.bytes) + ")"], ["Memory while running", "about " + m.memory_mb + " MB"], ["Model licence", m.licence]];
    return card({ title: "Engine and model", hint: hosts.length ? "Fetched once from " + hosts.join(" and ") + " and checked against fixed hashes. Nothing is fetched until you press Download." : "Both are on this computer. Nothing more is fetched.",
      body: [status, settingsFacts(rows)], foot });
  }

  // indexCard shows progress and the actions on the stored embeddings.
  function indexCard() {
    const done = d.done, total = Math.max(0, d.total - d.skipped);
    const bits = [];
    if (d.enabled && !d.paused && d.rate > 0) bits.push(d.rate.toFixed(1) + " pieces per second");
    if (working() && d.eta_seconds) bits.push(searchEta(d.eta_seconds));
    let pillEl;
    if (!d.enabled) pillEl = pill("Off");
    else if (d.paused) pillEl = pill("Paused", "warn");
    else if (d.engine === "error") pillEl = pill("Problem", "bad");
    else if (d.reindexing) pillEl = pill("Re-indexing", "info");
    else if (d.pending > 0) pillEl = pill("Indexing", "info");
    else pillEl = pill("Up to date", "ok");
    const body = [
      h("div", { class: "status-line" }, pillEl, h("span", { class: "hint" }, done + " of " + total + " pieces embedded" + (bits.length ? " · " + bits.join(" · ") : ""))),
      d.enabled && total ? h("progress", { max: total, value: done, "aria-label": "Indexing progress" }) : null,
      d.engine === "error" ? h("p", { class: "notice bad", role: "alert" }, "The embedding engine could not run: " + (d.detail || d.last_error || "unknown reason") + ". Search uses keywords until it works.") : null,
      d.enabled && d.engine !== "error" && d.last_error ? h("p", { class: "notice warn", role: "status" }, d.last_error) : null,
      d.failed ? h("p", { class: "notice warn", role: "status" }, d.failed + " pieces could not be embedded. They are still found by keyword. " + Object.entries(d.failures || {}).map(([k, n]) => n + "× " + k).join("; ")) : null,
      settingsFacts([["Pieces stored", String(d.total)], ["Embedded", String(d.done)], ["Waiting", String(d.pending)], ["Empty, skipped", String(d.skipped)], ["Failed", String(d.failed)],
        ["Received mail indexed", d.mail_indexed + " of " + d.mail_total]])];
    const clear = button("Clear embeddings", async (e) => {
      if (await confirmDialog("Clear all embeddings?", "This deletes every embedding and builds them again. Your content is not touched. Search uses keywords until the new index is done.", "Clear and rebuild", true)) {
        await act(e.currentTarget, "Clearing…", "POST", "/api/embeddings/clear", null, "Embeddings cleared. Rebuilding.");
      }
    }, "ghost danger");
    const pause = d.enabled && (d.pending > 0 || d.reindexing || d.paused)
      ? button(d.paused ? "Resume" : "Pause", (e) => act(e.currentTarget, "…", "PUT", "/api/embeddings", { paused: !d.paused }, d.paused ? "Indexing resumed." : "Indexing paused. Search keeps using what is already embedded."), "")
      : null;
    const foot = [clear, pause,
      d.failed ? button("Retry failed", (e) => act(e.currentTarget, "…", "POST", "/api/embeddings/retry", null, "Retrying."), "") : null];
    return card({ title: "Index", hint: "Progress of the background work. It runs quietly and never blocks the agent.", body, foot });
  }

  // hardwareCard says whether the engine runs on a GPU or the CPU and lets the
  // user keep it off the GPU. The device list comes from the engine itself.
  function hardwareCard() {
    if (!d.running_on) return null;
    const pick = select([{ value: "auto", label: "Automatic (use the GPU if there is one)" }, { value: "cpu", label: "CPU only" }], d.accelerator,
      (v) => act(h("span"), "…", "PUT", "/api/embeddings", { accelerator: v }, "Saved. The engine restarts on its next use."), "Hardware");
    const found = d.devices.length ? d.devices.join(", ") : "No GPU found.";
    return card({ title: "Hardware", hint: "A GPU, when the computer has one, can embed several times faster. It stays on this computer; nothing is sent anywhere.",
      body: [h("div", { class: "status-line" }, pill(d.running_on, d.running_on === "GPU" ? "ok" : "info"), h("span", { class: "hint" }, found)),
        field("Use", pick.el, "Choose CPU only if the GPU causes problems."),
        d.note ? h("p", { class: "notice warn", role: "status" }, d.note) : null,
        !d.devices.length && d.accelerator === "auto" && d.gpu_help ? h("p", { class: "notice info" }, d.gpu_help) : null] });
  }

  // speedCard sets how many processor threads indexing may use.
  function speedCard() {
    const normal = input("number", d.threads, { min: "1", max: "64", step: "1", inputmode: "numeric" });
    const rebuild = input("number", d.reindex_threads, { min: "1", max: "64", step: "1", inputmode: "numeric" });
    const save = h("button", { type: "submit", class: "btn primary" }, "Save");
    const form = h("form", {}, card({ title: "Speed", hint: "Threads are processor cores, used when the engine runs on the CPU. More is faster and uses more of the computer.",
      body: h("div", { class: "form-grid" }, field("Threads while working normally", normal, "Used for new content and for search questions."), field("Threads while re-indexing", rebuild, "Used after a model change or a rebuild.")),
      foot: save }));
    form.addEventListener("submit", (e) => {
      e.preventDefault();
      act(save, "Saving…", "PUT", "/api/embeddings", { threads: parseInt(normal.value, 10), reindex_threads: parseInt(rebuild.value, 10) }, "Saved.");
    });
    return form;
  }


  // providerCard is the optional remote provider. Text leaves this computer
  // only after the user has run the test, ticked the box and confirmed.
  function providerCard() {
    const stateLine = remote()
      ? h("div", { class: "status-line" }, pill("Remote provider", "warn"), h("span", { class: "hint" }, "Text is sent to " + hostOf(d.remote_url) + ". Agreed " + new Date(d.remote_consent_at * 1000).toLocaleDateString() + "."))
      : h("div", { class: "status-line" }, pill("This computer", "ok"), h("span", { class: "hint" }, "Nothing is sent anywhere. This is the default."));
    const out = slotEl();
    const url = input("url", remote() ? d.remote_url : "", { placeholder: "https://api.example.com/v1/embeddings", maxlength: "2048" });
    const mdl = input("text", remote() ? d.remote_model : "", { maxlength: "200" });
    const key = input("password", "", { autocomplete: "new-password", placeholder: d.remote_has_key ? "Saved. Leave empty to keep it." : "" });
    const price = input("number", "", { min: "0", step: "any", inputmode: "decimal", placeholder: "Optional, for the cost estimate" });
    const agree = checkbox(d.consent_text, false);
    const kinds = h("ul", {}, d.consent_kinds.map((k) => h("li", {}, k)));
    const save = h("button", { type: "submit", class: "btn primary", disabled: true }, remote() ? "Save changes" : "Use this provider");
    let tested = false;
    const sync = () => { save.disabled = !(tested && agree.box.checked); };
    const stale = () => { tested = false; sync(); setSlot(out); };
    for (const el of [url, mdl]) el.addEventListener("input", stale);
    agree.box.addEventListener("change", sync);
    const test = button("Test", async (e) => {
      const r = await busy(e.currentTarget, "Testing…", () => api("POST", "/api/embeddings/remote/test",
        { url: url.value.trim(), model: mdl.value.trim(), api_key: key.value, price_per_million: price.value === "" ? 0 : Number(price.value) }));
      if (!r.ok) { tested = false; sync(); failIn(out, errMsg(r)); return; }
      const t = r.data;
      const cost = t.cost == null ? "Cost: enter a price per million tokens to estimate it." : "Estimated cost: about " + t.cost.toFixed(4) + " in the price's currency.";
      tested = true; sync();
      setSlot(out, h("p", { class: "notice ok", role: "status" }, "Works. " + t.dims + " numbers per piece, " + t.latency_ms + " ms for one request. Indexing " + t.chunks + " pieces (about " + t.tokens + " tokens) would take roughly " + Math.max(1, Math.round(t.seconds / 60)) + " min. " + cost + " Only a fixed sample was sent, none of your content."));
    }, "");
    const form = h("form", { class: "stack", "aria-label": "Remote embedding provider" },
      h("div", { class: "form-grid" }, field("Address", url, "The provider's embeddings endpoint (https only)."), field("Model name", mdl, "As the provider names it."),
        field("API key", key, "Stored encrypted on this computer and never shown again."), field("Price per million tokens", price, "Used only for the estimate.")),
      out, h("div", { class: "notice warn" }, h("p", {}, "If you use this, text leaves this computer. It is sent to the address above:"), kinds), agree.el,
      h("div", { class: "record-actions" }, test, save));
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      const ok = await confirmDialog("Send your text to " + hostOf(url.value.trim()) + "?", "Text will leave this computer: " + d.consent_kinds.join("; ") + ". Everything already indexed is cleared and embedded again by the provider. Keyword search keeps working meanwhile.", "Send text and re-index", true);
      if (!ok) return;
      const body = { provider: "remote", remote: { url: url.value.trim(), model: mdl.value.trim(), consent: agree.box.checked } };
      if (key.value) body.remote.api_key = key.value;
      if (await act(save, "Saving…", "PUT", "/api/embeddings", body, "Provider saved. Re-indexing started.")) key.value = "";
    });
    const back = remote() ? button("Switch back to this computer", async (e) => {
      if (await confirmDialog("Stop sending text?", "Your agreement is withdrawn and the saved key is deleted. Embeddings from the provider are cleared and built again on this computer. Keyword search keeps working meanwhile.", "Switch back", true)) {
        await act(e.currentTarget, "Switching…", "PUT", "/api/embeddings", { provider: "local" }, "Switched back. Nothing is sent anywhere now.");
      }
    }, "") : null;
    return card({ title: "Embedding provider", hint: "Optional. Use an online service instead of the model on this computer.",
      body: [stateLine, form], foot: back });
  }

  // cachedProvider keeps the provider form across the two-second refreshes so
  // typing is not lost; it is rebuilt only when the saved provider changes.
  let providerKey = "", providerEl = null;
  function providerView() {
    const k = [d.provider, d.remote_url, d.remote_model, d.remote_has_key, d.remote_consent_at].join("|");
    if (k !== providerKey || !providerEl) { providerKey = k; providerEl = providerCard(); }
    return providerEl;
  }

  // draw rebuilds the page from the latest state and schedules the next poll.
  function draw() {
    clearTimeout(timer);
    holder.replaceChildren(switchCard(), providerView(), remote() ? null : modelCard(), indexCard(), remote() ? null : hardwareCard(), speedCard());
    if (downloading() || working()) timer = setTimeout(refresh, 2000);
  }
  box.replaceChildren(holder);
  draw();
}
