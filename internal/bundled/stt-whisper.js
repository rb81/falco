/*
---
id: stt-whisper
name: Speech recognition (small English model)
version: 1.0.5
author: Rakan Brahedni
author_url: https://github.com/rb81
published: "2026-12-16"
licence: Apache-2.0
adapter: voice
purpose: Turn your speech into text with a small open model that runs on this device after a one-time download. Audio never leaves your browser.
permissions:
  helpers: [log]
voice:
  kind: stt
  runtime: browser
  version: 1.0.0
  prepare: false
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
      base_url: https://huggingface.co/onnx-community/whisper-tiny.en/resolve/794207fec2761281fe63a23a94b7e9f53a4efbc1/
      licence: Apache-2.0
      version: "794207f"
      redirect_hosts: ["*.hf.co"]
      files:
        - { path: config.json, sha256: 251ea843b5901a99efa58c0b99b8052c6019aa3e7d2baf46693a1128ff606233, size: 2197 }
        - { path: generation_config.json, sha256: 7b2e8451ed5f118e75fdd991409d72119d21d2fef1eba9723f68fb9c57fe5dc9, size: 1646 }
        - { path: preprocessor_config.json, sha256: a6a76d28c93edb273669eb9e0b0636a2bddbb1272c3261e47b7ca6dfdbac1b8d, size: 339 }
        - { path: tokenizer.json, sha256: 5eb60cec1e77aeeb6869a2bb5a8e01a84c3fe5d072d75369343021fe6f5310d0, size: 2405679 }
        - { path: tokenizer_config.json, sha256: 93879c3dccdd4b976f709acd85b44778873f30c275e67026f30ca1e4c975230c, size: 282662 }
        - { path: onnx/encoder_model_quantized.onnx, sha256: e93ec822f16a8fd264e7de972ad17d615ea7334b75a52d54c50c2e18dd503a25, size: 10124993 }
        - { path: onnx/decoder_model_merged_quantized.onnx, sha256: c0592d0749413c960569e1c7fb806b060d5d18f3ebad4a95cbf9a77dc6e9be52, size: 30718858 }
---
*/
// Speech to text runs in the browser, so this server-side part has no
// operations; the adapter finds the plugin through its metadata.
export default {};
