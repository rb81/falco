// Falco voice frame runtime. This script runs inside a voice plugin's sandboxed
// frame (sandbox "allow-scripts", no same-origin, so no cookies and no API
// access). It is shared by every voice plugin: it speaks the page's message
// format (voice-protocol.js), checks each message, runs one job at a time and
// hands the real work to the plugin's browser module, which registers itself
// with FalcoVoice.register. See docs/voice-plugins.md for the module contract.
//
// A module is an object: { kind: "tts" | "stt",
//   init({ base, progress }) -> Promise, // load the model from base (same-origin files)
//   speak({ text, voice, speed, signal, emit }) -> Promise, // call emit(Float32Array, rate)
//   transcribe({ audio, rate, signal }) -> Promise<string> }.
"use strict";

const FalcoVoice = (() => {
  let mod = null;
  let ready = false;
  let active = null; // {id, ctl} of the job in progress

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

  // onInit loads the model and reports progress and readiness.
  async function onInit(m) {
    if (!mod) { fail(m.id, "no_module", "the plugin module did not register"); return; }
    const job = begin(m.id);
    if (!job) return;
    try {
      await mod.init({ base: m.base, progress: (stage, done, total) => {
        const p = VoiceProtocol.fromFrame({ type: "progress", id: m.id, stage: String(stage).slice(0, 40), done: Number(done) || 0, total: Number(total) || 0 });
        if (p) send(p);
      } });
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
      await mod.speak({ text: m.text, voice: m.voice, speed: m.speed, signal: job.ctl.signal, emit: (pcm, rate) => {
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
      const text = String(await mod.transcribe({ audio: m.audio, rate: m.rate, signal: job.ctl.signal }) || "").trim().slice(0, 8192);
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
