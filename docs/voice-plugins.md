<!-- A short guide to writing a voice plugin (adapter: voice). -->
# Writing a voice plugin

A voice plugin is a script with metadata (like any plugin, see
[plugin metadata](plugin-metadata.md)) plus, for `runtime: browser`, a
**browser module** that runs in the sandboxed frame (see [voice](voice.md)).
For `runtime: browser` the model runs in the browser; `runtime: remote` (an
online service) is covered at the end.

## Metadata (`voice:` block)

```yaml
adapter: voice
voice:
  kind: tts            # tts or stt
  runtime: browser     # browser (this section) or remote (see below)
  version: 1.0.0
  prepare: true        # the script has a "prepare" operation (used for tts)
  recommended: true    # optional: the choice until the user picks another (installed plugins only)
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
pinned (declared with an exact SHA-256 and size); pin exact versions, never
"latest". Use open licences that allow commercial use.

## Several engines in one plugin

A browser plugin can offer several engines — one plugin, one settings row,
the engine chosen per instance. Instead of the flat fields above it declares
`engine_setting` and `engines`:

```yaml
voice:
  kind: tts
  runtime: browser
  engine_setting: engine     # the instance setting holding the engine id
  engines:
    - id: quality
      label: Quality         # human-friendly picker label
      detail: Best sound, larger download   # tradeoff line shown with it
      version: 1.0.0
      prepare: true
      voices:
        - { id: v1, label: One, gender: female, language: en-US }
      module: { sha256: <hex>, size: <bytes> }
      requirements: { webgpu: none, wasm_threads: false, min_memory_mb: 1024 }
      sources: [...]          # this engine's model files, pinned as above
    - id: fast
      label: Fast
      detail: Quick, smaller download
      ...                     # same fields, its own pins
```

Rules: the flat fields and `engines` never mix; `engine_setting` is required
with `engines` and forbidden without; engines are browser-only (remote
plugins keep the flat shape); at most 8 engines, each with a unique id, a
label and its own valid voices, module pin, requirements and sources. Two
engines may pin the same module. The instance setting named by
`engine_setting` holds the engine id; an unset or unknown value means the
plugin is not configured yet, and voice operations refuse with
`ErrNotConfigured` until the user picks an engine — nothing runs on an engine
nobody chose (engine-explicit download and choice routes keep working, since
they are how the user configures it). The setting must be declared in the plugin's
`settings:` schema — as an enum whose options are the engine ids — so seeds,
the settings page and the engine route save it through the normal
schema-checked path. `kind`, `runtime` and `recommended` stay
plugin-level.

Each engine downloads and caches independently. The settings API manages one
engine at a time through `POST /api/voice/plugins/{id}/engines/{engine}/download`,
`POST .../engines/{engine}/cancel` and `DELETE .../engines/{engine}/files`;
the plugin-level routes act on the selected engine. The module route serves
the selected engine's module, so voice mode itself needs no engine
awareness. The host page loads that module from the engine-explicit address
`/voice/module/{plugin}/{engine}.js` and includes a small script that sets
the `FALCO_VOICE_ENGINE` global the frame runtime reads. Saving preferences
validates the chosen voice against the selected engine's voices. The engine
choice itself is saved on the plugin's first enabled instance through
`PUT /api/voice/plugins/{id}/engine`, which also clears a saved voice the new
engine does not offer.

## Files

All files of all sources are cached in the app data directory at
`<plugin>/<version>/<path>` (older versions are pruned after a successful
download), and served from `/voice/model/<plugin>/<path>`. A multi-engine
plugin caches each engine separately at `<plugin>/<engine>/<version>/<path>`
and serves it from `/voice/model/<plugin>/<engine>/<path>`. Paths must
therefore be unique across sources. Runtime libraries (`.js`, `.mjs`, `.wasm`)
are pinned the same way as model files and are fetched by the module from
that route.

A user's mirror address for a source (an override) is saved in the voice
preferences under the source's full name — `plugin/source` for a flat model,
`plugin/engine/source` for one engine — because source ids repeat across
plugins and across the engines of one plugin. Legacy keys (a bare source id)
are rewritten on read when they name exactly one installed source and dropped
when they are ambiguous or unknown.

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
`window` or `document`). `base` is an absolute address. For a multi-engine
plugin the frame runtime appends the selected engine's folder to `base`
before calling `init` — in the frame and in a worker alike — so a module
addresses its engine's files under `base` and never reads the engine global
itself. A module shared by several engines (two engines may pin the same
module) derives what it needs from `base`: the bundled local STT module, for
example, takes its model id from every folder below `/voice/model/` in
`base`, which names the plugin's folder and the engine's folder under it.

Rules: use only same-origin URLs under `base` (the CSP blocks the rest); stop
work when `signal` aborts; do not use storage or cookies (there are none). One
job runs at a time. After editing a module, update `module.sha256` and `size`:
`sha256sum module.js` and its byte length. The host refuses a module that does
not match. Before a plugin is installed (and when the registry builds it), the
review loads the module the way the frame loads it — with `FalcoVoice`
present — and warns unless the module registers the kind its metadata declares
with `init` and the `speak`/`transcribe` function that kind needs
(`internal/pluginrt.CheckModule`).

The host serves the module of the version that is actually installed: the
bundled version's modules ship in the binary, and a different installed
version — a registry upgrade, or a plugin the user added — serves the
`module.js` / `module-<engine>.js` files stored with that version. The install
refuses a plugin whose pinned module files are missing or do not match their
pins, so a stored module always belongs to the metadata that pins it.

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

## Online voices (`runtime: remote`)

An online voice is a text-to-speech plugin that sends the spoken text to a
service and streams the audio back. Nothing is downloaded or run in the
browser. The plugin is one small script with a fixed destination host; Falco
holds the key, makes the request and checks the audio.

Metadata, on top of the usual `voice:` fields (`kind: tts`, `voices`):

| Field | Meaning |
| --- | --- |
| `runtime: remote` | No `module`, `sources` or `requirements`. |
| `sample_rate` | 16000, 22050, 24000 or 44100. The audio is 16-bit mono. |
| `tags` | Up to 24 expression tags such as `[laughs]`, offered to the agent. |
| `disclosure.sends` / `not_sent` | Plain text (600 bytes each) shown on the card. |
| `account_voices` | Optional. The service has voices of its own to browse. The plugin adds a `voices` operation, and any voice id of 6 to 64 letters, digits, `-` or `_` is accepted besides the listed ones. |

The plugin must use the `http` helper with a fixed `url` (not `from_setting`),
declare `secret_bindings` for the key, declare the key as a secret setting
(any name) and a boolean setting named `consent`. Falco never calls the plugin
until every secret setting is saved and `consent` is true.

Operations: `prepare` (text to speakable chunks, as for browser voices) and
`speak`, which takes `{text, voice, speed, settings, configured_secrets}` and
emits `{type: "audio", pcm_b64}` events (at most 8 MiB in total, 45 s, 1000
characters of text). Errors carry a short code (at most 40 characters) and a
user-safe message; the bundled plugin uses `unauthorized`, `not_found`,
`invalid_request`, `rate_limited` and `upstream` (plus `plan_required`
below); the web layer maps `rate_limited` to HTTP 429.

`voices` takes `{search, settings, configured_secrets}` and returns
`{voices: [{id, label, gender, language}]}` (at
most 100; the core drops entries whose id has the wrong shape and cleans the
texts). It runs only once the key and agreement are in place. Use the error
code `plan_required` when the service says the user's plan does not allow a
model or voice, so the page can say so plainly.

Core code only knows these endpoints:

- `POST /api/voice/speak` — text, optional voice, speed and plugin; it
  re-redacts the text, allows two at a time and streams the audio.
- `PUT /api/voice/plugins/{id}/remote` — settings, keys to clear, agreement.
- `GET /api/voice/plugins/{id}/voices?search=` — the account's voices.

The key is stored encrypted like other secrets and never sent to the browser.
To add a provider, start from the ElevenLabs plugin in the official registry
repository (`plugins/tts-elevenlabs/`), which carries its source and tests.
