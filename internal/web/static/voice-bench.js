// Falco web UI: the voice speed test. It runs the chosen speech model and the
// chosen recognition model on this device and reports how fast they are and
// how much they slow the page down while they work. It needs no microphone:
// the speech model reads a few sentences, and the recognition model listens to
// the first of them again, which also gives a rough accuracy figure. Nothing
// leaves the browser; the result is plain text to copy into a bug report or a
// comparison. See docs/voice.md.
"use strict";

const BENCH_SENTENCES = [
  "Hello there. How can I help you today?",
  "The meeting moved to three thirty on Friday, so we have about forty five minutes left.",
  "She had never seen the sea before, and for a long while she stood at the edge of the water without saying a word. Then she laughed, and the wind took the sound away over the waves.",
];

// benchWords lowercases text and splits it into plain words for comparing.
function benchWords(text) {
  return String(text).toLowerCase().replace(/[^a-z0-9' ]+/g, " ").split(/\s+/).filter(Boolean);
}

// benchWER is the share of words that differ between what was said and what was
// heard (edit distance over words, divided by the words said). 0 is perfect.
function benchWER(said, heard) {
  const a = benchWords(said), b = benchWords(heard);
  if (!a.length) return b.length ? 1 : 0;
  let prev = Array.from({ length: b.length + 1 }, (_, j) => j);
  for (let i = 1; i <= a.length; i++) {
    const row = [i];
    for (let j = 1; j <= b.length; j++) row[j] = Math.min(prev[j] + 1, row[j - 1] + 1, prev[j - 1] + (a[i - 1] === b[j - 1] ? 0 : 1));
    prev = row;
  }
  return prev[b.length] / a.length;
}

// benchPercentile returns the p-th percentile (0 to 1) of a list of numbers.
function benchPercentile(list, p) {
  if (!list.length) return 0;
  const s = [...list].sort((x, y) => x - y);
  return s[Math.min(s.length - 1, Math.floor(p * s.length))];
}

// benchProbe watches how smoothly the page runs while a step works. It records
// the gap between animation frames (a smooth page has about 16 ms) and, where
// the browser reports them, tasks that blocked the page for more than 50 ms.
// stop() returns the summary.
function benchProbe() {
  const gaps = [];
  const tasks = [];
  let last = 0, raf = 0, on = true, obs = null;
  const tick = (t) => { if (!on) return; if (last) gaps.push(t - last); last = t; raf = requestAnimationFrame(tick); };
  raf = requestAnimationFrame(tick);
  try {
    obs = new PerformanceObserver((l) => { for (const e of l.getEntries()) tasks.push(e.duration); });
    obs.observe({ entryTypes: ["longtask"] });
  } catch (e) { obs = null; }
  return {
    stop() {
      on = false;
      cancelAnimationFrame(raf);
      if (obs) obs.disconnect();
      const r1 = (n) => Math.round(n * 10) / 10;
      return {
        frames: gaps.length,
        frame_ms_p50: r1(benchPercentile(gaps, 0.5)),
        frame_ms_p95: r1(benchPercentile(gaps, 0.95)),
        frame_ms_max: r1(Math.max(0, ...gaps)),
        frames_over_50ms: gaps.filter((g) => g > 50).length,
        long_tasks: obs ? tasks.length : "not reported by this browser",
        long_task_ms_total: obs ? Math.round(tasks.reduce((a, b) => a + b, 0)) : null,
      };
    },
  };
}

// benchResample16k turns mono samples at any rate into 16 kHz mono samples.
async function benchResample16k(pcm, rate) {
  const off = new OfflineAudioContext(1, Math.max(1, Math.ceil(pcm.length * 16000 / rate)), 16000);
  const buf = off.createBuffer(1, pcm.length, rate);
  buf.copyToChannel(pcm, 0);
  const src = off.createBufferSource();
  src.buffer = buf;
  src.connect(off.destination);
  src.start();
  return (await off.startRendering()).getChannelData(0).slice();
}

// benchEnv describes the machine and browser, to make results comparable.
function benchEnv() {
  const n = navigator;
  return {
    browser: n.userAgent,
    cpu_threads: n.hardwareConcurrency || null,
    memory_gb: n.deviceMemory || null,
    cross_origin_isolated: !!window.crossOriginIsolated,
    webgpu: !!n.gpu,
    when: new Date().toISOString(),
  };
}

// benchStep runs fn while the page probe watches, and returns its result with
// the elapsed time and the page smoothness during the step.
async function benchStep(fn) {
  const probe = benchProbe();
  const t0 = performance.now();
  let value, error = "";
  try { value = await fn(); } catch (e) { error = e && e.message ? e.message : String(e); }
  const ms = Math.round(performance.now() - t0);
  return { value, error, ms, page: probe.stop() };
}

// voiceBench runs the whole test. ids is {tts, stt}, opts is {voice, speed};
// say(text) reports progress. Plugins are optional: a missing kind is skipped.
// The result is a plain object.
async function voiceBench(ids, opts, say) {
  const report = { env: benchEnv(), voice: opts.voice, speed: opts.speed };
  const idle = await benchStep(() => new Promise((r) => setTimeout(r, 1500)));
  report.idle_page = idle.page;
  let audio = null; // the first sentence as heard by the recogniser
  if (ids.tts) {
    // An online voice has nothing to load; it is timed through the server.
    const frame = opts.ttsRemote
      ? { init: async (cb) => { cb({ stage: "in the page frame" }); }, speak: (text, voice, speed, onAudio) => speakRemote({ id: ids.tts }, text, voice, speed, onAudio) }
      : (() => { if (voiceFrames.has(ids.tts)) voiceFrames.get(ids.tts).destroy(); return voiceFrame(ids.tts, "tts"); })();
    say("Loading the speech model…");
    let tWhere = opts.ttsRemote ? "online" : "";
    const init = await benchStep(() => frame.init((p) => { if (!opts.ttsRemote && /^in (a worker|the page frame)$/.test(p && p.stage)) tWhere = p.stage; }));
    report.tts = { plugin: ids.tts, runs: tWhere, load_ms: init.ms, load_error: init.error, load_page: init.page, sentences: [] };
    if (!init.error) {
      for (const [i, text] of BENCH_SENTENCES.entries()) {
        say("Speaking sentence " + (i + 1) + " of " + BENCH_SENTENCES.length + "…");
        let first = 0, samples = 0, rate = 0;
        const parts = [];
        const t0 = performance.now();
        const s = await benchStep(() => frame.speak(text, opts.voice, opts.speed, (pcm, r) => {
          if (!first) first = Math.round(performance.now() - t0);
          samples += pcm.length; rate = r; if (i === 0) parts.push(pcm.slice());
        }));
        const secs = rate ? samples / rate : 0;
        report.tts.sentences.push({ chars: text.length, first_audio_ms: first, total_ms: s.ms, audio_s: Math.round(secs * 100) / 100,
          times_real_time: secs ? Math.round((secs / (s.ms / 1000)) * 10) / 10 : 0, error: s.error, page: s.page });
        if (i === 0 && !s.error) {
          const all = new Float32Array(samples);
          let at = 0; for (const p of parts) { all.set(p, at); at += p.length; }
          audio = { pcm: all, rate };
        }
      }
    }
  }
  if (ids.stt) {
    const frame = (() => { if (voiceFrames.has(ids.stt)) voiceFrames.get(ids.stt).destroy(); return voiceFrame(ids.stt, "stt"); })();
    say("Loading the recognition model…");
    let sWhere = "";
    const init = await benchStep(() => frame.init((p) => { if (/^in (a worker|the page frame)$/.test(p && p.stage)) sWhere = p.stage; }));
    report.stt = { plugin: ids.stt, runs: sWhere, load_ms: init.ms, load_error: init.error, load_page: init.page };
    if (!init.error && audio) {
      say("Listening to the first sentence again…");
      const samples = await benchResample16k(audio.pcm, audio.rate);
      const secs = samples.length / 16000;
      const t = await benchStep(() => frame.transcribe(samples));
      report.stt.run = { audio_s: Math.round(secs * 100) / 100, total_ms: t.ms, times_real_time: Math.round((secs / (t.ms / 1000)) * 10) / 10,
        word_error_rate: t.error ? null : Math.round(benchWER(BENCH_SENTENCES[0], t.value) * 1000) / 1000, heard: t.value || "", error: t.error, page: t.page };
    } else if (!audio && !init.error) report.stt.note = "Needs the speech model too: the test listens to its voice.";
  }
  return report;
}
