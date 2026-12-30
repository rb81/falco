// Falco web UI: the speaker. One shared object (Speaker) turns sentence chunks
// into sound with the chosen voice plugin's sandboxed frame and plays them. It
// serves two callers: live replies in voice mode (voice-chat.js) and the "read
// aloud" button on a message (chat.js). It also (1) holds playback back until
// enough audio is ready so a slow voice model does not stutter, and (2) reports
// a few loudness levels so the page can animate along with the speech.
// Audio stays in the browser. See docs/voice.md.
"use strict";

const SPEAKER_MAX_LEAD = 15; // seconds of audio to buffer at most before starting
const SPEAKER_BANDS = 5; // number of loudness bars

// speakerPlayer plays PCM pieces one after another with Web Audio and exposes
// loudness bands through an analyser. onIdle runs when the last piece ends.
function speakerPlayer(onIdle) {
  let ctx = null;
  let analyser = null;
  let bins = null;
  let next = 0;
  const live = new Set();
  return {
    // push schedules mono samples right after the ones already queued.
    push(pcm, rate) {
      const AC = window.AudioContext || window.webkitAudioContext;
      if (!AC) throw new Error("this browser cannot play audio");
      if (!ctx) {
        ctx = new AC();
        analyser = ctx.createAnalyser();
        analyser.fftSize = 128;
        analyser.smoothingTimeConstant = 0.6;
        analyser.connect(ctx.destination);
        bins = new Uint8Array(analyser.frequencyBinCount);
      }
      if (ctx.state === "suspended") ctx.resume();
      const buf = ctx.createBuffer(1, pcm.length, rate);
      buf.copyToChannel(pcm, 0);
      const src = ctx.createBufferSource();
      src.buffer = buf;
      src.connect(analyser);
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
    // close frees the audio context (and its buffers); the next push opens a new one.
    close() { this.stop(); if (ctx) { ctx.close(); ctx = null; analyser = null; } },
    // levels returns SPEAKER_BANDS integers from 0 (quiet) to 4 (loud).
    levels() {
      const out = new Array(SPEAKER_BANDS).fill(0);
      if (!analyser || !live.size) return out;
      analyser.getByteFrequencyData(bins);
      const usable = Math.floor(bins.length * 0.6); // speech sits in the lower part
      const per = Math.max(1, Math.floor(usable / SPEAKER_BANDS));
      for (let b = 0; b < SPEAKER_BANDS; b++) {
        let sum = 0;
        for (let i = b * per; i < (b + 1) * per; i++) sum += bins[i] || 0;
        out[b] = Math.min(4, Math.round((sum / per / 255) * 5));
      }
      return out;
    },
  };
}

// Speaker is the one shared speaker. state is "idle", "loading" or "speaking";
// key says what is being spoken (a message id or "live").
// speakRemote asks the server to speak one chunk through the chosen online
// voice and hands the audio on as it arrives. Only the text to speak, the voice
// and the speed are sent; the server adds the key. The audio is 16-bit
// little-endian mono; a byte left over at the end of a read is kept for the next.
async function speakRemote(plugin, chunk, voice, speed, onAudio, signal) {
  const headers = { "X-Falco-Request": "1", "Content-Type": "application/json" };
  if (csrf) headers["X-Falco-CSRF"] = csrf;
  const res = await fetch("/api/voice/speak", { method: "POST", headers, credentials: "same-origin", signal,
    body: JSON.stringify({ text: chunk, plugin: plugin.id, voice, speed }) });
  if (!res.ok) {
    let msg = "The online voice failed.";
    try { const d = await res.json(); if (d && d.error) msg = d.error; } catch (e) { /* keep the generic message */ }
    throw new Error(msg);
  }
  const rate = parseInt(res.headers.get("X-Sample-Rate"), 10) || 24000;
  const reader = res.body.getReader();
  let rest = new Uint8Array(0);
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    const all = new Uint8Array(rest.length + value.length);
    all.set(rest); all.set(value, rest.length);
    const n = all.length - (all.length % 2);
    rest = all.slice(n);
    if (!n) continue;
    const view = new DataView(all.buffer, 0, n);
    const pcm = new Float32Array(n / 2);
    for (let i = 0; i < pcm.length; i++) pcm[i] = view.getInt16(i * 2, true) / 32768;
    onAudio(pcm, rate);
  }
}

const Speaker = (() => {
  let tts = null;
  let aborter = null; // cancels the running online request // the ready voice plugin: {id}
  let prefs = null;
  const inited = new Set();
  const listeners = new Set();
  let state = "idle";
  let key = "";
  let epoch = 0;
  let queue = [];
  let pumping = false;
  let held = null; // pieces waiting for enough lead, or null once playing
  const player = speakerPlayer(() => settle());

  // set changes the state and tells the listeners; a listener whose element left the page drops itself.
  function set(s, k) {
    state = s; key = k;
    for (const fn of [...listeners]) { if (fn.el && !fn.el.isConnected && fn.seen) listeners.delete(fn); else { fn.seen = true; fn(s, k); } }
  }

  // use remembers which voice to speak with and loads its model once.
  async function use(plugin, p, onProgress) {
    tts = plugin; prefs = p;
    if (!plugin || plugin.remote || inited.has(plugin.id)) return;
    await voiceFrame(plugin.id, "tts").init(onProgress || (() => {}));
    inited.add(plugin.id);
  }

  // load picks the chosen voice from the server and prepares it. k says what the
  // caller will speak, so its button can show the loading state. It resolves to
  // "" when ready, or a short reason the voice is not usable.
  async function load(k) {
    set("loading", k || "");
    const fail = (why) => { set("idle", ""); return why; };
    const r = await api("GET", "/api/voice");
    if (!r.ok || !r.data.available) return fail("Voice is not available in this build.");
    const p = r.data.plugins.find((x) => x.id === r.data.prefs.tts_plugin);
    if (!p) return fail("Choose a speaking voice in Settings, Voice first.");
    if (!enginePicked(p)) return fail("Pick a speaking engine in Settings, Voice first.");
    if (p.status.state !== "ready" || !p.module_ok) return fail(p.remote ? "Finish setting up the online voice first: Settings, Voice." : "Download the voice on its page in Settings, Voice first.");
    try { await use(p, r.data.prefs); } catch (e) { return fail("Could not load the voice: " + e.message); }
    return "";
  }

  // cancel drops queued chunks, stops synthesis and silences playback.
  function cancel() {
    epoch++;
    queue = [];
    held = null;
    pumping = false;
    if (aborter) { aborter.abort(); aborter = null; }
    if (tts && voiceFrames.has(tts.id)) voiceFrames.get(tts.id).cancel();
    player.stop();
  }

  // say replaces whatever is playing with these chunks. It resolves when synthesis ends or fails.
  async function say(chunks, k, onError) {
    cancel();
    if (!tts) return;
    queue = chunks.slice(0, 40).filter((c) => typeof c === "string" && c);
    if (!queue.length) { set("idle", ""); return; }
    key = k;
    pump(onError);
  }

  // add appends chunks to what is already queued or playing, so a reply that
  // arrives in several parts (for example around tool calls) is spoken in
  // order without cutting the earlier part off. If something else is being
  // spoken (another key) it is replaced, as say does.
  async function add(chunks, k, onError) {
    if (!tts) return;
    if (state !== "idle" && key !== k) { await say(chunks, k, onError); return; }
    const more = chunks.slice(0, 40).filter((c) => typeof c === "string" && c);
    if (!more.length) return;
    queue = queue.concat(more).slice(0, 40);
    key = k;
    if (state === "idle") set("speaking", k);
    pump(onError);
  }

  // pump synthesises the queued chunks one at a time. Audio is held back until
  // the lead is long enough that, at the speed this device makes speech, the
  // rest will be ready before the held part has played.
  async function pump(onError) {
    if (pumping) return;
    pumping = true;
    const mine = epoch;
    held = [];
    set("speaking", key);
    let done = 0, audioSec = 0, synthSec = 0, heldSec = 0;
    try {
      while (queue.length && mine === epoch) {
        const chunk = queue.shift();
        const t0 = performance.now();
        let got = 0;
        const onAudio = (pcm, rate) => {
          if (mine !== epoch) return;
          got += pcm.length / rate;
          if (held) { held.push([pcm, rate]); heldSec += pcm.length / rate; } else player.push(pcm, rate);
        };
        if (tts.remote) {
          aborter = new AbortController();
          await speakRemote(tts, chunk, prefs.tts_voice, prefs.speed, onAudio, aborter.signal);
        } else {
          await voiceFrame(tts.id, "tts").speak(chunk, prefs.tts_voice, prefs.speed, onAudio);
        }
        if (mine !== epoch) return;
        done += chunk.length; audioSec += got; synthSec += (performance.now() - t0) / 1000;
        if (held && !queue.length) flush();
        else if (held && audioSec > 0) {
          const speedRatio = synthSec / audioSec; // above 1: slower than real time
          const remainingAudio = (queue.reduce((n, c) => n + c.length, 0) * audioSec) / Math.max(1, done);
          const lead = speedRatio > 1 ? Math.min(SPEAKER_MAX_LEAD, remainingAudio * (speedRatio - 1) + 0.3) : 0.3;
          if (heldSec >= lead) flush();
        }
      }
    } catch (e) {
      if (mine === epoch) { queue = []; held = null; if (onError) onError(e); }
    }
    if (mine === epoch) { flush(); pumping = false; settle(); }
  }

  // flush starts playback of everything held so far.
  function flush() {
    if (!held) return;
    const pieces = held;
    held = null;
    for (const [pcm, rate] of pieces) player.push(pcm, rate);
  }

  // settle goes idle once nothing is left to say or play.
  function settle() {
    if (pumping || queue.length || held || player.busy()) return;
    set("idle", "");
  }

  return {
    use, load, say, add,
    // stop silences everything and goes idle.
    stop() { cancel(); set("idle", ""); },
    // release also frees the audio output; used when voice mode is turned off.
    release() { cancel(); set("idle", ""); player.close(); },
    get state() { return state; },
    get key() { return key; },
    busy: () => state !== "idle",
    levels: () => player.levels(),
    // subscribe calls fn(state, key) on every change; el (optional) lets it drop itself once off the page.
    subscribe(fn, el) { fn.el = el; listeners.add(fn); return () => listeners.delete(fn); },
  };
})();

// speakerWave builds the small animated bars shown while speech plays. The
// bars follow the loudness; tick() moves them and is driven by the caller's
// animation frame. Heights come from CSS classes, never inline styles.
function speakerWave() {
  const bars = Array.from({ length: SPEAKER_BANDS }, () => h("span", { class: "wave-bar", "data-l": "0" }));
  const el = h("span", { class: "wave", "aria-hidden": "true" }, bars);
  let raf = 0;
  const loop = () => {
    const l = Speaker.levels();
    bars.forEach((b, i) => b.setAttribute("data-l", String(l[i])));
    raf = requestAnimationFrame(loop);
  };
  return {
    el,
    start() { if (!raf) loop(); },
    stop() { cancelAnimationFrame(raf); raf = 0; bars.forEach((b) => b.setAttribute("data-l", "0")); },
  };
}
