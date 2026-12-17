/*
---
id: tts-heart
name: Text to speech (Heart, tiny fast model)
version: 1.0.4
author: Rakan Brahedni
author_url: https://github.com/rb81
published: "2026-12-16"
licence: Apache-2.0
adapter: voice
purpose: Speak replies aloud with a tiny open model (a few megabytes) that starts speaking within milliseconds and runs on this device after a one-time download. Text never leaves your browser.
permissions:
  helpers: [log]
voice:
  kind: tts
  runtime: browser
  version: 1.0.0
  prepare: true
  voices:
    - { id: heart, label: Heart (US - fastest), gender: female, language: en-US }
    - { id: heart_hq, label: Heart (US - higher quality), gender: female, language: en-US }
  module: { sha256: a4d4d5f48cba73b6ffdb7cc9806d20d25ba2a6a6129dd47f0d6e497b8a4f6712, size: 4055 }
  requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 256 }
  sources:
    - id: engine
      base_url: https://huggingface.co/mesmertech/mesm-tts/resolve/1b14d5c9f905ab40a43bac50c0c80babca407b02/web/v2/
      licence: Apache-2.0
      version: "1b14d5c"
      redirect_hosts: ["*.hf.co"]
      files:
        - { path: paradee.mjs, sha256: 3863178f614a00df0ed40182529b336130bd199484a12159990f8b5ee2cf5498, size: 8889 }
        - { path: engine/pdn.mjs, sha256: 8b5bc5937f7529933bec7c5b55a0617fd17c1eea7e57d9941a52720852a2bf5d, size: 6765 }
        - { path: engine/pdn.wasm, sha256: 03bb25d967a3210eea7338dfca6e0d8b3be35b11eaf0e515b41b905cac1be040, size: 135997 }
        - { path: engine/pdn_r.wasm, sha256: 5db821f8315660348bedb2d502547f937a988e90c03410eeb7de6a1f524e04be, size: 136294 }
        - { path: frontend/misaki_lite.mjs, sha256: 0972110a5a89eda1f73f25ae0c0e8f070443cdf5be6f1daa3e2f68e2caa3f300, size: 24562 }
        - { path: frontend/misaki.js, sha256: 84072f9db03f1139448044ca2549271de1e29d9e7b43da09607cd2cc413a5e39, size: 1568 }
        - { path: frontend/tokenizer.mjs, sha256: f01427283e594601308c188902ac6bc132c964ab049e78dcfa9c4c57b34a0192, size: 864 }
        - { path: frontend/tokenizer.json, sha256: 77a02c8e164413299b4b4c403b14f8e0e1c1b727db4d46a09d6327b861060a34, size: 3497 }
        - { path: frontend/espeak_chain.mjs, sha256: 5d2c1c339329c3fa9276e0e00b620ccfed1c6c36fcce001b0513b872a5798593, size: 1240 }
        - { path: frontend/us_gold.fc.txt, sha256: b487f6d416a655af9287f521424025dccaa84a34f4161543d13179588e1f81eb, size: 1878013 }
        - { path: frontend/us_silver.fc.txt, sha256: 19c0182d144699d3e5101ea7039396cbae7f5945167206161029278071e6dece, size: 1923458 }
        - { path: models/v2g.pdn, sha256: e265507ca8387a9d5874748fa4b99304d0522a2964aba431150e7a5acaeb24b4, size: 2338472 }
        - { path: models/v2f.pdn, sha256: 76d9c59ce57e4c91c79747608d6c04528c97fd8c7f726ae4d2fe3cc2480010c7, size: 3526456 }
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
