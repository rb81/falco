<!-- A short guide to writing a voice plugin (adapter: voice). -->
# Writing a voice plugin

A voice plugin is a script with metadata (like any plugin, see
[plugin metadata](plugin-metadata.md)) plus a **browser module** that runs in the
sandboxed frame (see [voice](voice.md)). Models run in the browser.

## Metadata (`voice:` block)

```yaml
adapter: voice
voice:
  kind: tts            # tts or stt
  runtime: browser     # the only runtime today
  version: 1.0.0
  prepare: true        # tts only: the script has a "prepare" operation
  voices:              # tts: id, label, gender (optional), language
    - { id: v1, label: One, gender: female, language: en-US }
  module: { sha256: <hex>, size: <bytes> }   # the browser module
  requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 1024 }
  sources:
    - id: model                      # unique; users can override it
      base_url: https://host/path/   # https only, ends with /
      licence: Apache-2.0
      version: "1"
      redirect_hosts: ["*.cdn.example"]   # optional host patterns
      files:
        - { path: model.onnx, sha256: <hex>, size: <bytes> }
```

Validation rejects bad hashes, missing or duplicate paths and ids, non-https
URLs, sizes above 2 GiB per source and unknown fields. Every file must be
pinned; pin exact versions, never "latest". Use open licences that allow
commercial use.

## Files

All files of all sources are cached in one folder per plugin, at `path`, and
served from `/voice/model/<plugin>/<path>`. Paths must therefore be unique
across sources. Runtime libraries (`.js`, `.mjs`, `.wasm`) are pinned the same
way as model files and are fetched by the module from that route.

## The browser module

A classic script that calls `FalcoVoice.register(module)` once:

```js
FalcoVoice.register({
  kind: "tts",
  async init({ base, progress }) { /* load the model from base; progress(stage, done, total) */ },
  async speak({ text, voice, speed, signal, emit }) { /* emit(Float32Array, sampleRate) per piece */ },
  // stt: async transcribe({ audio, rate, signal }) -> text   (audio: 16 kHz mono)
});
```

The module may run in a Web Worker or in the frame, so use only `self` (never
`window` or `document`). `base` is an absolute address.

Rules: use only same-origin URLs under `base` (the CSP blocks the rest); stop
work when `signal` aborts; do not use storage or cookies (there are none). One
job runs at a time. After editing a module, update `module.sha256` and `size`:
`sha256sum module.js` and its byte length. The host refuses a module that does
not match.

## Text preparation (`prepare`, tts)

The server-side script may export an operation `prepare` taking
`{text, max_chunk_runes, settings}` and returning `{chunks: [...]}`: speakable
sentence chunks (no markdown, URLs or code). The adapter validates the output
(at most 12 chunks, each non-empty, valid UTF-8 and within the length) and falls
back to the core default if it is missing or wrong.

## Tests

Test a module against a fake model with the frame runtime; see
`internal/web/jstest/voice.test.js`. The bundled catalog test checks that every
voice plugin's metadata is valid and its module matches its pin.

## No browser cache in the frame

The sandboxed frame has an opaque origin and no persistent storage, so the Cache
API is not available. Model libraries that insist on it (for example
Transformers.js with `useBrowserCache` on) throw. A module must install a no-op
`caches` object and turn the library's browser cache off where the library
exposes that switch. The host's own on-disk cache is used instead. A Node test
(`internal/bundled/modules.test.js`) fails if a module relies on `caches`.
