// Falco web UI: the browser side of voice. This file holds the parts every
// voice surface shares: a sandboxed frame for a voice plugin (voiceFrame), a
// microphone recorder that returns 16 kHz mono samples (startRecording), and
// small helpers that read the /api/voice overview reply (enginePicked).
// Models run inside the frame, which has an opaque origin and talks to the
// page only through the checked messages of voice-protocol.js. Audio never
// goes to a server. See docs/voice.md.
"use strict";

const VOICE_TIMEOUT = { init: 600000, speak: 60000, transcribe: 120000, hello: 15000 };
const VOICE_MAX_RECORD_MS = 60000;
const VOICE_HANGOVER_MS = 1500; // quiet this long after speech ends the recording
const VOICE_NO_SPEECH_MS = 10000; // nothing heard this long ends the recording
const voiceFrames = new Map(); // plugin id -> voiceFrame, kept while the page is open

// enginePicked says whether a plugin of the /api/voice overview has an engine
// chosen. A multi-engine plugin without a saved engine has no top-level
// download state of its own — the overview leaves it empty — and voice work
// refuses until one is picked in Settings, Voice, so no surface may render
// that empty state as "Not downloaded". Flat plugins and remote voices count
// as picked.
function enginePicked(p) {
  return !(p.engines && p.engines.length) || !!p.engine;
}

// voiceFrame returns the (cached) sandboxed frame of a voice plugin. The frame
// is loaded from the host page of that plugin; sandbox "allow-scripts" without
// "allow-same-origin" gives it an opaque origin, so it has no cookies, storage
// or access to the page or the API. Any load after the first means the frame
// navigated to another document, so it is destroyed: the new document would
// otherwise inherit the frame's trusted identity and keep receiving pushed
// microphone audio.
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
  let loads = 0; // load events seen; the first is the host page itself
  let dead = false;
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

  // onLoad treats any load after the first as the frame navigating to another
  // document. The host page is gone, so the frame is destroyed and every
  // waiting call fails rather than talking to the new document.
  function onLoad() {
    if (++loads === 1) return;
    helloFail(new Error("the voice engine navigated away"));
    for (const id of [...pending.keys()]) finish(id, null, new Error("the voice engine navigated away"));
    api.destroy();
  }

  // call sends one request and resolves when the frame answers it.
  async function call(msg, ms, handlers, transfer) {
    if (dead) throw new Error("the voice engine is gone");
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
  el.addEventListener("load", onLoad);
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
    destroy: () => { dead = true; window.removeEventListener("message", onMessage); el.removeEventListener("load", onLoad); el.remove(); voiceFrames.delete(pluginId); },
  };
  voiceFrames.set(pluginId, api);
  return api;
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

// silenceGate decides when the speaker has finished. It is fed the loudness
// (0 to 1) every so often with the time in milliseconds, learns the room noise
// from the first 300 ms, and counts anything clearly above it as speech.
// push() returns true once speech was heard and then stayed quiet for the
// hangover time, or when no speech came at all for the no-speech time. It is
// deliberately simple: a fixed margin over the noise, no model.
function silenceGate(hangoverMs = VOICE_HANGOVER_MS, noSpeechMs = VOICE_NO_SPEECH_MS) {
  let start = -1;
  let calSum = 0;
  let calN = 0;
  let threshold = 0.02;
  let speechMs = 0;
  let lastLoud = 0;
  let last = 0;
  return {
    push(level, now) {
      if (start < 0) { start = now; last = now; }
      if (now - start < 300) { calSum += level; calN++; return false; }
      if (calN) { threshold = Math.max(0.02, 3 * calSum / calN); calN = 0; }
      if (level > threshold) { speechMs += now - last; lastLoud = now; }
      last = now;
      if (speechMs >= 250) return now - lastLoud >= hangoverMs;
      return now - start >= noSpeechMs;
    },
  };
}

// startRecording opens the microphone and records until stop() is called, the
// silence gate fires (onSilence runs, so the caller can stop and send) or one
// minute passes. stop() resolves to 16 kHz mono samples; cancel() drops the
// recording. The microphone is released in both cases.
async function startRecording(onSilence) {
  if (!navigator.mediaDevices || !window.MediaRecorder) throw new Error("this browser cannot record audio");
  const stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true } });
  const rec = new MediaRecorder(stream);
  const parts = [];
  rec.ondataavailable = (e) => { if (e.data && e.data.size) parts.push(e.data); };
  const stopped = new Promise((r) => { rec.onstop = r; });
  rec.start();
  const limit = setTimeout(() => { if (rec.state === "recording") rec.stop(); }, VOICE_MAX_RECORD_MS);
  let meter = 0;
  let listenCtx = null;
  const AC0 = window.AudioContext || window.webkitAudioContext;
  if (onSilence && AC0) {
    listenCtx = new AC0();
    const analyser = listenCtx.createAnalyser();
    analyser.fftSize = 1024;
    listenCtx.createMediaStreamSource(stream).connect(analyser);
    const buf = new Float32Array(analyser.fftSize);
    const gate = silenceGate();
    meter = setInterval(() => {
      analyser.getFloatTimeDomainData(buf);
      let sum = 0;
      for (let i = 0; i < buf.length; i++) sum += buf[i] * buf[i];
      if (gate.push(Math.sqrt(sum / buf.length), Date.now())) { clearInterval(meter); meter = 0; onSilence(); }
    }, 100);
  }
  const release = () => {
    clearTimeout(limit);
    clearInterval(meter);
    if (listenCtx) listenCtx.close();
    stream.getTracks().forEach((t) => t.stop());
  };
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
