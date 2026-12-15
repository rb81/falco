// Browser module of the speech-to-text voice plugin. It runs only inside the
// plugin's sandboxed frame (see docs/voice-plugins.md). It loads a small English
// Whisper model with the Transformers.js runtime and ONNX Runtime WebAssembly
// files, all served by Falco from the hash-checked downloads, and turns 16 kHz
// audio into text. It uses one thread, so it needs no cross-origin isolation.
"use strict";

(() => {
  let asr = null;

  FalcoVoice.register({
    kind: "stt",

    // init loads the runtime and the model from base (same-origin files). The
    // model folder is the plugin's own download folder, so the model id is its name.
    async init({ base, progress }) {
      // The frame has no storage; making the Cache API absent makes the runtime skip it.
      try { Object.defineProperty(self, "caches", { value: undefined, configurable: true }); } catch (e) { /* keep going */ }
      const lib = await import(base + "transformers.min.js");
      const env = lib.env;
      env.allowRemoteModels = false;
      env.allowLocalModels = true;
      env.localModelPath = "/voice/model/";
      env.useBrowserCache = false;
      const wasm = env.backends.onnx.wasm;
      wasm.wasmPaths = { mjs: base + "ort-wasm-simd-threaded.jsep.mjs", wasm: base + "ort-wasm-simd-threaded.jsep.wasm" };
      wasm.numThreads = 1;
      wasm.proxy = false;
      asr = await lib.pipeline("automatic-speech-recognition", base.split("/")[3], {
        dtype: "q8", device: "wasm",
        progress_callback: (p) => progress(p.status || "loading", p.loaded || 0, p.total || 0),
      });
    },

    // transcribe returns the recognised text of mono 16 kHz samples.
    async transcribe({ audio }) {
      const out = await asr(audio, { chunk_length_s: 30 });
      return Array.isArray(out) ? out.map((o) => o.text).join(" ") : out.text;
    },
  });
})();
