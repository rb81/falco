/*
---
id: tts-kokoro
name: Text to speech (small open model)
version: 1.0.3
author: Rakan Brahedni
author_url: https://github.com/rb81
published: "2026-12-16"
licence: Apache-2.0
adapter: voice
purpose: Speak replies aloud with a small open model that runs on this device after a one-time download. Text never leaves your browser.
permissions:
  helpers: [log]
voice:
  kind: tts
  runtime: browser
  version: 1.0.0
  prepare: true
  voices:
    - { id: af_heart, label: Heart (US), gender: female, language: en-US }
    - { id: af_bella, label: Bella (US), gender: female, language: en-US }
    - { id: am_michael, label: Michael (US), gender: male, language: en-US }
    - { id: bf_emma, label: Emma (UK), gender: female, language: en-GB }
    - { id: bm_george, label: George (UK), gender: male, language: en-GB }
  module: { sha256: 7d43b707f4e4d8b3fb9131f41665b3bdd7b10ffb08937ff7febb3c7116fb51f9, size: 3116 }
  requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 1024 }
  sources:
    - id: runtime
      base_url: https://cdn.jsdelivr.net/npm/kokoro-js@1.2.1/dist/
      licence: Apache-2.0
      version: "1.2.1"
      files:
        - { path: kokoro.web.js, sha256: 6067712fe4c43cdb36c762f860a5ab8d96ea1d9c8882466438eb9f3d0d20be8f, size: 2135146 }
    - id: ort
      base_url: https://cdn.jsdelivr.net/npm/@huggingface/transformers@3.5.1/dist/
      licence: Apache-2.0
      version: "3.5.1"
      files:
        - { path: ort-wasm-simd-threaded.jsep.mjs, sha256: 08fb86ec433c78bfb032c5d84a68b8e8e5a8d81268fa39e24314179a5767a5b9, size: 44484 }
        - { path: ort-wasm-simd-threaded.jsep.wasm, sha256: c46655e8a94afc45338d4cb2b840475f88e5012d524509916e505079c00bfa39, size: 21596019 }
    - id: model
      base_url: https://huggingface.co/onnx-community/Kokoro-82M-v1.0-ONNX/resolve/1939ad2a8e416c0acfeecc08a694d14ef25f2231/
      licence: Apache-2.0
      version: "1939ad2"
      redirect_hosts: ["*.hf.co"]
      files:
        - { path: config.json, sha256: df34b4f930b23447cd4dc410fabfb42eb3f24e803e6c3f97d618fb359380a36f, size: 44 }
        - { path: tokenizer.json, sha256: 77a02c8e164413299b4b4c403b14f8e0e1c1b727db4d46a09d6327b861060a34, size: 3497 }
        - { path: tokenizer_config.json, sha256: be1cb066d6ef6b074b3f15e6a6dd21ac88ff3cdaedf325f0aaed686c70f75d20, size: 113 }
        - { path: onnx/model_quantized.onnx, sha256: fbae9257e1e05ffc727e951ef9b9c98418e6d79f1c9b6b13bd59f5c9028a1478, size: 92361116 }
        - { path: voices/af_heart.bin, sha256: d583ccff3cdca2f7fae535cb998ac07e9fcb90f09737b9a41fa2734ec44a8f0b, size: 522240 }
        - { path: voices/af_bella.bin, sha256: f69d836209b78eb8c66e75e3cda491e26ea838a3674257e9d4e5703cbaf55c8b, size: 522240 }
        - { path: voices/am_michael.bin, sha256: 1d1f21dd8da39c30705cd4c75d039d265e9bc4a2a93ed09bc9e1b1225eb95ba1, size: 522240 }
        - { path: voices/bf_emma.bin, sha256: 669fe0647f9dd04fcab92f1439a40eeb4c8b4ab1f82e4996fe3d918ce4a63b73, size: 522240 }
        - { path: voices/bm_george.bin, sha256: c4b235a4c1f2cd3b939fed08b899ce9385638b763f7b73a59616c4fc9bd6c9bc, size: 522240 }
---
*/
// The prepare operation turns a reply into short speakable chunks: it removes
// code, links and markdown, then packs whole sentences into chunks of at most
// max_chunk_runes characters, so the first sound can start early. The model
// itself runs in the browser (see the module file).

// plain strips what the ear cannot use.
function plain(text) {
  return String(text)
    .replace(/```[\s\S]*?(```|$)/g, '\n')
    .replace(/!\[[^\]]*\]\([^)]*\)/g, '')
    .replace(/\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/\b(?:https?:\/\/|www\.)\S+/gi, '')
    .replace(/<[^>\n]{1,200}>/g, ' ')
    .replace(/^\s*(?:[-+*>]|\d+[.)])\s+/gm, '')
    .replace(/[`*_~#|]+/g, ' ')
    .split('\n').map((l) => l.replace(/\s+/g, ' ').trim()).filter(Boolean).join('\n');
}

// sentences splits prose at sentence ends and line breaks.
function sentences(text) {
  const out = [];
  for (const line of text.split('\n')) {
    const parts = line.match(/[^.!?]+(?:[.!?]+(?=\s|$)|$)/g) || [];
    for (const p of parts) if (p.trim()) out.push(p.trim());
  }
  return out;
}

// cut splits one overlong sentence at spaces so no piece exceeds max.
function cut(s, max) {
  const out = [];
  while (s.length > max) {
    let i = s.lastIndexOf(' ', max);
    if (i <= 0) i = max;
    out.push(s.slice(0, i).trim());
    s = s.slice(i).trim();
  }
  if (s) out.push(s);
  return out;
}

// prepare returns {chunks}; the adapter checks the count and lengths again.
function prepare(req) {
  const max = Math.min(Math.max(Number(req.max_chunk_runes) || 220, 40), 400);
  const chunks = [];
  let cur = '';
  for (const s of sentences(plain(req.text || ''))) {
    for (const piece of cut(s, max)) {
      if (cur && (cur + ' ' + piece).length > max) { chunks.push(cur); cur = piece; }
      else cur = cur ? cur + ' ' + piece : piece;
    }
  }
  if (cur) chunks.push(cur);
  return { chunks };
}

export default { prepare };
