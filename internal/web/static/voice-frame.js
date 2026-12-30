// Falco voice frame runtime. This script runs inside a voice plugin's sandboxed
// frame (sandbox "allow-scripts", no same-origin, so no cookies and no API
// access). It is shared by every voice plugin: it speaks the page's message
// format (voice-protocol.js), checks each message, runs one job at a time and
// hands the real work to the plugin's browser module, which registers itself
// with FalcoVoice.register. See docs/voice-plugins.md for the module contract.
//
// Where the model runs: the frame first tries to start a Web Worker (see
// voice-worker.js) so heavy work never blocks the chat page, and falls back to
// running the module in the frame itself if a worker cannot start or its model
// fails to load there.
//
// A module is an object: { kind: "tts" | "stt",
//   init({ base, progress }) -> Promise, // load the model from base (same-origin files)
//   speak({ text, voice, speed, signal, emit }) -> Promise, // call emit(Float32Array, rate)
//   transcribe({ audio, rate, signal }) -> Promise<string> }.
// A multi-engine plugin's host page sets the global FALCO_VOICE_ENGINE to the
// selected engine; this runtime then appends the engine's folder to base and
// loads the engine-explicit module address, so a module never reads the global
// itself and works unchanged in a worker.
"use strict";

const FalcoVoice = (() => {
  let mod = null;
  let impl = null; // what really runs jobs: the module itself or a worker proxy
  let ready = false;
  let active = null; // {id, ctl} of the job in progress
  let jobs = 0;

  // register is called once by the plugin's module script.
  function register(m) {
    if (mod || !m || (m.kind !== "tts" && m.kind !== "stt") || typeof m.init !== "function") return;
    mod = m;
  }

  // send posts a message to the page. Only the page can be the parent.
  function send(msg, transfer) { window.parent.postMessage(msg, "*", transfer || []); }

  // fail reports a problem for job id in a short, safe sentence.
  function fail(id, code, e) {
    const text = e && e.message ? String(e.message) : String(e || "failed");
    send({ type: "error", id, code, message: text.slice(0, 300) });
  }

  // begin runs one job at a time; a second request while busy is refused.
  function begin(id) {
    if (active) { fail(id, "busy", "another job is running"); return null; }
    active = { id, ctl: new AbortController() };
    return active;
  }

  // spawn starts the plugin's module in a worker and resolves to a proxy with
  // the module's own interface, or to null if no worker can be started (no
  // Worker support, blocked blob workers, or no boot signal in time). The worker
  // is a blob that only loads the shared worker runtime and the plugin module.
  function spawn(kind) {
    return new Promise((resolve) => {
      let w = null;
      try {
        const id = location.pathname.split("/").pop();
        // A multi-engine plugin's host page sets FALCO_VOICE_ENGINE; its module
        // lives at the engine-explicit address, so the worker loads the same
        // engine's bytes the page named instead of re-resolving the setting.
        const engine = globalThis.FALCO_VOICE_ENGINE;
        const modPath = "/voice/module/" + encodeURIComponent(id) +
          (typeof engine === "string" && engine ? "/" + encodeURIComponent(engine) : "") + ".js";
        const lib = new URL("/voice/lib/worker.js", location.href).href;
        const modUrl = new URL(modPath, location.href).href;
        const boot = "importScripts(" + JSON.stringify(lib) + "," + JSON.stringify(modUrl) + ");";
        w = new Worker(URL.createObjectURL(new Blob([boot], { type: "text/javascript" })));
      } catch (e) { resolve(null); return; }
      const give = (v) => { clearTimeout(timer); w.onerror = null; resolve(v); };
      const timer = setTimeout(() => { w.terminate(); give(null); }, 5000);
      w.onerror = () => { w.terminate(); give(null); };
      w.onmessage = (ev) => { if (ev.data && ev.data.t === "boot") give(ev.data.kind === kind ? proxy(w, kind) : (w.terminate(), null)); };
    });
  }

  // proxy makes a worker look like a module. One job runs at a time, and the
  // job number drops late messages of a job that was cancelled.
  function proxy(w, kind) {
    function call(msg, signal, on, transfer) {
      const job = ++jobs;
      return new Promise((resolve, reject) => {
        w.onerror = (e) => reject(new Error((e && e.message) || "the voice worker failed"));
        w.onmessage = (ev) => {
          const d = ev.data || {};
          if (d.job !== job) return;
          if (d.t === "progress" && on.progress) on.progress(d.stage, d.done, d.total);
          else if (d.t === "audio" && on.emit) on.emit(d.pcm, d.rate);
          else if (d.t === "done") resolve(d.text);
          else if (d.t === "error") reject(new Error(d.message));
        };
        if (signal) signal.addEventListener("abort", () => { w.postMessage({ op: "cancel" }); resolve(""); }, { once: true });
        w.postMessage(Object.assign({ job }, msg), transfer || []);
      });
    }
    return {
      kind,
      worker: w,
      init: ({ base, progress }) => call({ op: "init", base }, null, { progress }),
      speak: ({ text, voice, speed, signal, emit }) => call({ op: "speak", text, voice, speed }, signal, { emit }),
      transcribe: ({ audio, rate, signal }) => call({ op: "transcribe", audio, rate }, signal, {}, [audio.buffer]),
      stop: () => w.terminate(),
    };
  }

  // loadModel loads the model in a worker if it can and in the frame if not;
  // progress says which one runs.
  async function loadModel(base, progress) {
    if (typeof Worker === "function") {
      const p = await spawn(mod.kind);
      if (p) {
        try {
          progress("in a worker", 0, 0);
          await p.init({ base, progress });
          impl = p;
          return;
        } catch (e) { p.stop(); }
      }
    }
    progress("in the page frame", 0, 0);
    await mod.init({ base, progress });
    impl = mod;
  }

  // onInit loads the model and reports progress and readiness.
  async function onInit(m) {
    if (!mod) { fail(m.id, "no_module", "the plugin module did not register"); return; }
    const job = begin(m.id);
    if (!job) return;
    try {
      // The model gets absolute addresses: a worker started from a blob cannot
      // resolve paths against the page. A multi-engine plugin's host page sets
      // FALCO_VOICE_ENGINE and keeps that engine's model files one folder below
      // the plugin's, so the engine's segment is appended here, once; it reaches
      // a worker through the init message like any other base, and the frame's
      // own copy of the module sees the same address.
      let base = new URL(m.base, location.href).href;
      const engine = globalThis.FALCO_VOICE_ENGINE;
      if (typeof engine === "string" && engine) base += encodeURIComponent(engine) + "/";
      await loadModel(base, (stage, done, total) => {
        const p = VoiceProtocol.fromFrame({ type: "progress", id: m.id, stage: String(stage).slice(0, 40), done: Number(done) || 0, total: Number(total) || 0 });
        if (p) send(p);
      });
      ready = true;
      send({ type: "ready", id: m.id, kind: mod.kind });
    } catch (e) { fail(m.id, "init_failed", e); } finally { if (active === job) active = null; }
  }

  // onSpeak synthesises text and streams audio chunks to the page.
  async function onSpeak(m) {
    if (!ready || mod.kind !== "tts") { fail(m.id, "not_ready", "the voice is not ready"); return; }
    const job = begin(m.id);
    if (!job) return;
    try {
      await impl.speak({ text: m.text, voice: m.voice, speed: m.speed, signal: job.ctl.signal, emit: (pcm, rate) => {
        if (job.ctl.signal.aborted) return;
        const a = VoiceProtocol.fromFrame({ type: "audio", id: m.id, pcm, rate });
        if (a) send(a, [a.pcm.buffer]);
      } });
      if (!job.ctl.signal.aborted) send({ type: "done", id: m.id });
    } catch (e) { if (!job.ctl.signal.aborted) fail(m.id, "speak_failed", e); } finally { if (active === job) active = null; }
  }

  // onTranscribe turns recorded audio into text.
  async function onTranscribe(m) {
    if (!ready || mod.kind !== "stt") { fail(m.id, "not_ready", "speech recognition is not ready"); return; }
    const job = begin(m.id);
    if (!job) return;
    try {
      const text = String(await impl.transcribe({ audio: m.audio, rate: m.rate, signal: job.ctl.signal }) || "").trim().slice(0, 8192);
      if (!job.ctl.signal.aborted) send({ type: "text", id: m.id, text });
    } catch (e) { if (!job.ctl.signal.aborted) fail(m.id, "transcribe_failed", e); } finally { if (active === job) active = null; }
  }

  // onMessage accepts only valid messages from the page that embeds the frame.
  function onMessage(ev) {
    if (ev.source !== window.parent) return;
    const m = VoiceProtocol.toFrame(ev.data);
    if (!m) return;
    if (m.type === "cancel") { if (active) { active.ctl.abort(); active = null; } return; }
    if (m.type === "init") onInit(m);
    else if (m.type === "speak") onSpeak(m);
    else if (m.type === "transcribe") onTranscribe(m);
  }

  window.addEventListener("message", onMessage);
  window.addEventListener("load", () => send({ type: "hello" }));
  return { register, onMessage };
})();
