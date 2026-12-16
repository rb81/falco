// Falco voice worker runtime. A voice plugin's model code runs in a Web Worker
// inside the plugin's sandboxed frame, so heavy synthesis and recognition never
// block the chat page. The frame (voice-frame.js) starts the worker with a tiny
// blob that loads this file and then the plugin's own module, which registers
// itself with FalcoVoice.register exactly as it does in the frame. This file
// answers the frame's messages: init, speak, transcribe and cancel. It adds no
// powers: the worker has the same opaque origin and the same CSP as the frame.
"use strict";

const FalcoVoice = (() => {
  let mod = null;
  let ctl = null; // AbortController of the job in progress

  // register is called once by the plugin's module script.
  function register(m) {
    if (!mod && m && (m.kind === "tts" || m.kind === "stt") && typeof m.init === "function") mod = m;
  }

  // reply sends a message to the frame; audio buffers are moved, not copied.
  function reply(msg, transfer) { self.postMessage(msg, transfer || []); }

  // run starts a job with a fresh abort signal and reports its outcome. The
  // job number lets the frame ignore late messages from a cancelled job.
  async function run(job, work) {
    ctl = new AbortController();
    const mine = ctl;
    try {
      const text = await work(mine.signal);
      if (!mine.signal.aborted) reply({ t: "done", job, text: text === undefined ? "" : String(text) });
    } catch (e) {
      if (!mine.signal.aborted) reply({ t: "error", job, message: String((e && e.message) || e || "failed").slice(0, 300) });
    }
  }

  // onMessage handles one request from the frame.
  function onMessage(ev) {
    const m = ev.data || {};
    if (m.op === "cancel") { if (ctl) ctl.abort(); return; }
    if (!mod) { reply({ t: "error", job: m.job, message: "the plugin module did not register" }); return; }
    if (m.op === "init") {
      run(m.job, async () => {
        await mod.init({ base: m.base, progress: (stage, done, total) => reply({ t: "progress", job: m.job, stage, done, total }) });
      });
    } else if (m.op === "speak") {
      run(m.job, (signal) => mod.speak({
        text: m.text, voice: m.voice, speed: m.speed, signal,
        // Engines may hand out a view of their own memory, so copy before moving.
        emit: (pcm, rate) => { if (!signal.aborted) { const c = new Float32Array(pcm); reply({ t: "audio", job: m.job, pcm: c, rate }, [c.buffer]); } },
      }));
    } else if (m.op === "transcribe") {
      run(m.job, (signal) => mod.transcribe({ audio: m.audio, rate: m.rate, signal }));
    }
  }

  self.addEventListener("message", onMessage);
  // The module script runs right after this file; tell the frame once it has.
  setTimeout(() => reply({ t: "boot", kind: mod ? mod.kind : "" }), 0);
  return { register, onMessage };
})();
