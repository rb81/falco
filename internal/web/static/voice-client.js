// Falco web UI: the browser side of voice. This file has three small parts: a
// sandboxed frame for a voice plugin (voiceFrame), a Web Audio playback queue
// (audioPlayer) and a microphone recorder that returns 16 kHz mono samples
// (startRecording). Models run inside the frame, which has an opaque origin
// and talks to the page only through the checked messages of voice-protocol.js.
// Audio never goes to a server. See docs/voice.md.
"use strict";

const VOICE_TIMEOUT = { init: 600000, speak: 60000, transcribe: 120000, hello: 15000 };
const VOICE_MAX_RECORD_MS = 60000;
const voiceFrames = new Map(); // plugin id -> voiceFrame, kept while the page is open

// voiceFrame returns the (cached) sandboxed frame of a voice plugin. The frame
// is loaded from the host page of that plugin; sandbox "allow-scripts" without
// "allow-same-origin" gives it an opaque origin, so it has no cookies, storage
// or access to the page or the API.
function voiceFrame(pluginId, kind) {
  const have = voiceFrames.get(pluginId);
  if (have) return have;
  const el = document.createElement("iframe");
  el.setAttribute("sandbox", "allow-scripts");
  el.setAttribute("title", "Voice engine");
  el.setAttribute("aria-hidden", "true");
  el.tabIndex = -1;
  el.hidden = true;
  const pending = new Map(); // job id -> {ok, fail, progress, audio, timer}
  let nextId = 0;
  let helloOK, helloFail;
  const hello = new Promise((ok, fail) => { helloOK = ok; helloFail = fail; });
  hello.catch(() => {});

  // onMessage accepts only checked messages sent by this frame itself.
  function onMessage(ev) {
    if (ev.source !== el.contentWindow || ev.origin !== "null") return;
    const m = VoiceProtocol.fromFrame(ev.data);
    if (!m) return;
    if (m.type === "hello") { helloOK(); return; }
    const jobs = m.id === 0 ? [...pending.keys()] : [m.id];
    for (const id of jobs) {
      const j = pending.get(id);
      if (!j) continue;
      if (m.type === "progress") j.progress(m);
      else if (m.type === "audio") j.audio(m.pcm, m.rate);
      else if (m.type === "error") finish(id, null, new Error(m.message || m.code));
      else if (m.type === "ready" || m.type === "done") finish(id, true);
      else if (m.type === "text") finish(id, m.text);
    }
  }

  // finish settles one job and clears its timer.
  function finish(id, value, err) {
    const j = pending.get(id);
    if (!j) return;
    clearTimeout(j.timer);
    pending.delete(id);
    if (err) j.fail(err); else j.ok(value);
  }

  // call sends one request and resolves when the frame answers it.
  async function call(msg, ms, handlers, transfer) {
    await Promise.race([hello, new Promise((_, no) => setTimeout(() => no(new Error("the voice engine did not start")), VOICE_TIMEOUT.hello))]);
    const id = ++nextId;
    const checked = VoiceProtocol.toFrame({ ...msg, id });
    if (!checked) throw new Error("invalid voice request");
    return new Promise((ok, fail) => {
      const timer = setTimeout(() => { el.contentWindow.postMessage({ type: "cancel", id }, "*"); finish(id, null, new Error("the voice engine took too long")); }, ms);
      pending.set(id, { ok, fail, timer, progress: (handlers && handlers.progress) || (() => {}), audio: (handlers && handlers.audio) || (() => {}) });
      el.contentWindow.postMessage(checked, "*", transfer || []);
    });
  }

  window.addEventListener("message", onMessage);
  el.src = "/voice/host/" + encodeURIComponent(pluginId);
  document.body.append(el);
  setTimeout(() => helloFail(new Error("the voice engine did not start")), VOICE_TIMEOUT.hello);
  const api = {
    kind,
    // init loads the model; onProgress gets {stage, done, total}.
    init: (onProgress) => call({ type: "init", base: "/voice/model/" + pluginId + "/" }, VOICE_TIMEOUT.init, { progress: onProgress }),
    // speak synthesises one chunk; onAudio gets (Float32Array, rate).
    speak: (text, voice, speed, onAudio) => call({ type: "speak", text, voice, speed }, VOICE_TIMEOUT.speak, { audio: onAudio }),
    // transcribe returns the text of mono 16 kHz samples.
    transcribe: (samples) => call({ type: "transcribe", audio: samples, rate: 16000 }, VOICE_TIMEOUT.transcribe, null, [samples.buffer]),
    // cancel stops the job in progress and rejects every waiting call with "cancelled".
    cancel: () => {
      if (el.contentWindow) el.contentWindow.postMessage({ type: "cancel", id: 0 }, "*");
      for (const id of [...pending.keys()]) finish(id, null, new Error("cancelled"));
    },
    // destroy removes the frame.
    destroy: () => { window.removeEventListener("message", onMessage); el.remove(); voiceFrames.delete(pluginId); },
  };
  voiceFrames.set(pluginId, api);
  return api;
}

// audioPlayer plays audio pieces one after another with Web Audio. push queues
// a piece; stop drops everything at once; busy tells whether sound is queued.
function audioPlayer(onIdle) {
  let ctx = null;
  let next = 0;
  const live = new Set();
  return {
    // push schedules mono samples right after the ones already queued.
    push(pcm, rate) {
      const AC = window.AudioContext || window.webkitAudioContext;
      if (!AC) throw new Error("this browser cannot play audio");
      if (!ctx) ctx = new AC();
      if (ctx.state === "suspended") ctx.resume();
      const buf = ctx.createBuffer(1, pcm.length, rate);
      buf.copyToChannel(pcm, 0);
      const src = ctx.createBufferSource();
      src.buffer = buf;
      src.connect(ctx.destination);
      const at = Math.max(ctx.currentTime + 0.03, next);
      src.start(at);
      next = at + buf.duration;
      live.add(src);
      src.onended = () => { live.delete(src); if (!live.size) onIdle(); };
    },
    // stop silences and forgets everything queued.
    stop() {
      for (const s of live) { s.onended = null; try { s.stop(); } catch (e) { /* already ended */ } }
      live.clear();
      next = 0;
    },
    busy: () => live.size > 0,
  };
}

// resample16k turns decoded audio into mono samples at 16 kHz.
async function resample16k(audio) {
  const frames = Math.max(1, Math.ceil(audio.duration * 16000));
  const off = new OfflineAudioContext(1, frames, 16000);
  const src = off.createBufferSource();
  src.buffer = audio;
  src.connect(off.destination);
  src.start();
  return (await off.startRendering()).getChannelData(0).slice();
}

// startRecording opens the microphone and records until stop() is called (or
// one minute passes). stop() resolves to 16 kHz mono samples; cancel() drops
// the recording. The microphone is released in both cases.
async function startRecording() {
  if (!navigator.mediaDevices || !window.MediaRecorder) throw new Error("this browser cannot record audio");
  const stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true } });
  const rec = new MediaRecorder(stream);
  const parts = [];
  rec.ondataavailable = (e) => { if (e.data && e.data.size) parts.push(e.data); };
  const stopped = new Promise((r) => { rec.onstop = r; });
  rec.start();
  const limit = setTimeout(() => { if (rec.state === "recording") rec.stop(); }, VOICE_MAX_RECORD_MS);
  const release = () => { clearTimeout(limit); stream.getTracks().forEach((t) => t.stop()); };
  return {
    async stop() {
      if (rec.state === "recording") rec.stop();
      await stopped;
      release();
      const AC = window.AudioContext || window.webkitAudioContext;
      const ctx = new AC();
      try {
        const decoded = await ctx.decodeAudioData(await new Blob(parts).arrayBuffer());
        const samples = await resample16k(decoded);
        return samples.length > VoiceProtocol.MAX_AUDIO_SAMPLES ? samples.slice(0, VoiceProtocol.MAX_AUDIO_SAMPLES) : samples;
      } finally { ctx.close(); }
    },
    cancel() { rec.onstop = null; if (rec.state === "recording") rec.stop(); release(); },
  };
}
