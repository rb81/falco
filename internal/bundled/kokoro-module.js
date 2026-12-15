// Browser module of the text-to-speech voice plugin. It runs only inside the
// plugin's sandboxed frame (see docs/voice-plugins.md). It loads a small open
// speech model with its runtime and ONNX Runtime WebAssembly files, all served
// by Falco from the hash-checked downloads. The runtime asks for its model
// files at a fixed public address; this module answers those requests from the
// local files and refuses every other address, so nothing leaves the frame.
"use strict";

(() => {
  const REMOTE = /^https:\/\/huggingface\.co\/onnx-community\/Kokoro-82M-v1\.0-ONNX\/resolve\/main\/([a-zA-Z0-9_./-]+)$/;
  let tts = null;

  // lockFetch maps the runtime's model requests to local files below base and
  // allows local files only; every other request fails.
  function lockFetch(base) {
    const real = self.fetch.bind(self);
    self.fetch = (input, init) => {
      const url = typeof input === "string" ? input : (input && input.url) || String(input);
      const m = REMOTE.exec(url);
      if (m && !m[1].includes("..")) return real(base + m[1], init);
      if (url.startsWith(base)) return real(url, init);
      return Promise.reject(new TypeError("blocked request"));
    };
  }

  FalcoVoice.register({
    kind: "tts",

    // init loads the runtime and the model.
    async init({ base, progress }) {
      try { Object.defineProperty(self, "caches", { value: undefined, configurable: true }); } catch (e) { /* keep going */ }
      lockFetch(base);
      const lib = await import(base + "kokoro.web.js");
      lib.env.wasmPaths = { mjs: base + "ort-wasm-simd-threaded.jsep.mjs", wasm: base + "ort-wasm-simd-threaded.jsep.wasm" };
      tts = await lib.KokoroTTS.from_pretrained("onnx-community/Kokoro-82M-v1.0-ONNX", {
        dtype: "q8", device: "wasm",
        progress_callback: (p) => progress(p.status || "loading", p.loaded || 0, p.total || 0),
      });
    },

    // speak synthesises one chunk of text and emits it as one audio piece.
    async speak({ text, voice, speed, signal, emit }) {
      if (signal.aborted) return;
      const out = await tts.generate(text, { voice: voice || "af_heart", speed });
      if (!signal.aborted) emit(new Float32Array(out.audio), out.sampling_rate || 24000);
    },
  });
})();
