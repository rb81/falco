/*
---
id: stt-moonshine
name: Speech recognition (Moonshine, fast English model)
version: 1.0.4
author: Rakan Brahedni
author_url: https://github.com/rb81
published: "2026-12-16"
licence: Apache-2.0
adapter: voice
purpose: Turn your speech into text with a small, fast open model made for live voice that runs on this device after a one-time download. Audio never leaves your browser.
permissions:
  helpers: [log]
voice:
  kind: stt
  runtime: browser
  version: 1.0.0
  prepare: false
  recommended: true
  module: { sha256: 01c86e56bbe927995768bdc9f1d4d2e07a05c67312959422bc7a359b987c0a24, size: 2918 }
  requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 1024 }
  sources:
    - id: runtime
      base_url: https://cdn.jsdelivr.net/npm/@huggingface/transformers@3.8.1/dist/
      licence: Apache-2.0
      version: "3.8.1"
      files:
        - { path: transformers.min.js, sha256: aa5002b70e789798da263f5f99c62bd3e8fcd0c119258a493c40c180648365fa, size: 888173 }
        - { path: ort-wasm-simd-threaded.jsep.mjs, sha256: 08fb86ec433c78bfb032c5d84a68b8e8e5a8d81268fa39e24314179a5767a5b9, size: 44484 }
        - { path: ort-wasm-simd-threaded.jsep.wasm, sha256: c46655e8a94afc45338d4cb2b840475f88e5012d524509916e505079c00bfa39, size: 21596019 }
    - id: model
      base_url: https://huggingface.co/onnx-community/moonshine-tiny-ONNX/resolve/a6da1241cd305dcd64eab1edbd615f2bb9aabb95/
      licence: MIT
      version: "a6da124"
      redirect_hosts: ["*.hf.co"]
      files:
        - { path: config.json, sha256: 558e1e02069137c796ace1e50c48d8fe451f04a295929138e6bea885517f0edb, size: 921 }
        - { path: generation_config.json, sha256: f9b3f711b57be7def2e50a8942f64f36ee0a55fad5b84ff93a687b6c5bcc1d44, size: 147 }
        - { path: preprocessor_config.json, sha256: fa43a7017ef85cd1d0fba0d9aae77c8adb16990ae6f11115631f41ec5d8aa679, size: 128 }
        - { path: tokenizer.json, sha256: 7b913404bdd039af4756783218af4440bc07fb7d6d8258d677e34f95b3ec416f, size: 3761754 }
        - { path: tokenizer_config.json, sha256: edaee394565d428ea98a663ae7209cdcfeefc5585c42d7a570ff7c986df2cd15, size: 135735 }
        - { path: onnx/encoder_model_quantized.onnx, sha256: c6fc4b7bc5af75c0591fd157a1f3829b533d18e9769a888fd95a62e470dd4f4a, size: 7937661 }
        - { path: onnx/decoder_model_merged_quantized.onnx, sha256: eed87831c3a6103534aae7d47a5d485025c659a1323901513961c39fe8a1a367, size: 20243286 }
---
*/
// Speech to text runs in the browser, so this server-side part has no
// operations; the adapter finds the plugin through its metadata. The browser
// module is shared with the Whisper plugin (whisper-module.js).
export default {};
