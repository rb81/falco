<!-- Describes voice mode: design, protocol, security and limits (internal/voice, internal/web, internal/web/static). -->
# Voice mode

Voice mode lets you talk to the chat agent and hear short spoken replies. It is
a layer on the normal chat: the same conversation, tools, tasks and history.
Nothing is sent to a third party. Speech recognition and speech synthesis run
**in your browser** from small open models that Falco downloads once, checks
against pinned hashes and keeps on disk. Browser built-in speech recognition
(which sends audio to the browser vendor) is never used.

## Using it

1. Open Settings, **Voice**. The **Voice settings** card holds the **Voice
   mode** switch (off hides the microphone button in chats; read-aloud keeps
   working), the listening and speaking model choices with a status line under
   each, the voice, the speed and the reply depth. **Try voice** speaks a
   sample, **Speed test** times the chosen models, and **Save changes** saves
   the choices (the switch saves as soon as it moves). When no plugin of a
   kind is installed, that kind's section shows a pointer to the Plugins page
   instead of config controls that cannot work, and **Try voice** hides
   without a speaking plugin. When the chosen model is a multi-engine plugin,
   an **Engine** choice appears under it with human labels and a one-line
   tradeoff each (quality, speed, download size); until one is saved it shows
   a "Pick an engine…" placeholder rather than preselecting an engine, and
   picking one saves at once, because the engine lives in the plugin's
   instance, and the voice list follows the engine — a voice the new engine
   does not offer is cleared. Until an engine is picked, voice work refuses
   with a message pointing at this choice rather than silently using the
   first engine, and the model's status line says "No engine picked" instead
   of rendering the empty state as a download state.
2. The **Models & services** table lists every registered voice model with its
   type, download state, size and source — a multi-engine plugin gets one row
   per engine, so each engine's own download state is visible without opening
   its page. A row opens the model's own page
   (`#/settings/voice/<id>`), which shows its facts and, for a local model, the
   sources its files come from: the hosts to approve, optional mirror addresses,
   and the download, cancel and delete actions. A multi-engine plugin's page
   shows one such card per engine, each with its own state, mirrors and
   actions. Each model is downloaded once,
   after the hosts are approved on that page, checked against pinned hashes and
   kept on disk; downloads wait in a queue and run one at a time. An online
   voice's page instead states what is sent, takes the key and the agreement.
3. In a chat, press the microphone button (shown while voice mode is on and
   the chosen listening model is ready — picked, downloaded and with its
   module intact; without one the button stays hidden rather than leading to
   a refusal). The
   text box is replaced by voice controls. Hold **Talk** (or press Space once to start and again to stop),
   speak, release. The state shows *loading, listening, transcribing, thinking,
   speaking*. Listening ends when you release (or press again), after about 1.5 s of quiet once you have spoken, after 10 s with no speech, or after one minute. While you hold the button, quiet never ends it. **Stop speaking** cancels audio; the keyboard icon beside the buttons returns to text. The controls replace the text box inside the same composer box. Animated bars
   beside the state follow the loudness of the speech.
4. **Read aloud:** every closing reply has a speaker button, in or out of voice
   mode and independent of the voice mode switch. It sends the message text to
   `POST /api/voice/prepare` (redacted and
   split like a live reply), then speaks it with the chosen voice. Press it again
   to stop.

Smooth playback: the shared speaker (`voice-speaker.js`) measures how fast the
voice makes speech on this device. If it is slower than real time, it holds
playback until enough audio is ready for the rest to keep up (up to 15 s of
lead), so long replies do not stop and start.

Turning voice mode off releases the microphone and closes the audio output.
The silence check (`silenceGate` in `voice-client.js`) is a fixed margin over
the room noise measured in the first 300 ms; it uses no model.

Voice mode is UI state of the open chat. Each message carries a `voice` flag.

## Two-layer reply

While the flag is set, the chat agent (never a worker) gets one more fixed
instruction, `voice.Instruction`, appended after the personality, general,
workspace and Library layers (autopilot, memory suggestions and notices come
after it; it is counted in the instruction byte budget). It asks the model to start its reply with
`<spoken>one to three short sentences</spoken>` and then do all its normal work
and write the full answer. It cannot widen permissions; fixed policy wins.

- **Format**: a tagged prefix is recognisable while text streams, needs no JSON
  escaping and costs few tokens. `voice.Parse` is a pure function of the text
  so far (a `Tracker` wraps it so only the first complete block emits speech);
  a half-written tag is hidden, never shown.
- **Hidden from the message**: the markers and the spoken text are removed from
  the displayed and stored answer. The written answer that follows normally says
  the same, so a visible spoken line would repeat it. A reply that is only the
  block shows the spoken text as the answer.
- **Event**: the first complete block is sent once as a `speech` event
  `{text, chunks}`. The text is redacted like all output. Chunks come from the
  voice plugin's `prepare` operation, or the core default (strip markdown, URLs
  and code; split by sentence; at most 220 characters and 12 chunks).
- **Missing block**: a final answer without one is spoken from its first two
  sentences. Narration before a tool call is never spoken.
- **Bad block**: a first block longer than 1 KiB, empty or unclosed means
  ordinary text. Extra copies of the block are removed from the shown answer;
  only the first block is spoken.

## Reply depth and the voice mode switch

Settings, Voice has a **Reply depth** choice. *Deeper* leaves the model alone.
*Faster* asks it to think less (reasoning effort `low`) on voice-mode turns
only, so replies start sooner. It is best effort: it is sent only if the
inference plugin declares `reasoning`, and a provider that rejects it is
retried once without it and not asked again until restart. It is stored in
`voice_options` (schema 27).

The **Voice mode** switch is stored separately in `voice_mode` (schema 79): one
row, on or off. It is off on a fresh install and turns on for an upgrading user
who already saved a listening model. The microphone button in a chat shows only
while it is on and a listening model is ready to use; read-aloud and the
settings themselves do not depend on it.

The speech recognition plugin that declares `recommended: true` is offered as
the default only **before the first save**: once any choice is saved, a saved
"no recognition" is never replaced by the default.

## Plugins and the adapter

The `voice` adapter owns the fixed operations (`prepare`; for remote voices
also `speak` and `voices`), input and output
checks, limits and errors. It finds plugins by `adapter: voice`, never by id.
Core, web and adapter code name no plugin or model (`internal/arch`). The
metadata fields are in [plugin metadata](plugin-metadata.md); how to write a
plugin is in [voice plugins](voice-plugins.md).

`runtime: browser` (model in the sandboxed frame) and `runtime: remote` (an
online text-to-speech service, see *Online voices*) are implemented today.
**Planned, not implemented:** a
server-side local runtime (`runtime: server`) for models that need more than a
browser offers, also useful later for embeddings. It would use the same
metadata, download manager and adapter operations.

## Bundled models and the speed test

| Plugin | Engine | Role | Model files | Notes |
|---|---|---|---|---|
| STT (Local) | Moonshine tiny (English) | speech to text | about 32 MB | Made for live speech; no padding, so short clips are much faster. The recommended default. |
| STT (Local) | Whisper tiny (English) | speech to text | about 40 MB | Pads every clip to 30 s. |
| TTS (Local) | Kokoro 82M | text to speech | about 95 MB | Natural; slow on one WebAssembly thread. |
| TTS (Local) | Heart | text to speech | about 5 MB (two voices) | Tiny distilled model; streams audio within milliseconds. A word missing from its dictionary is spelled out. |

The shared runtime adds about 22 MB (Moonshine, Whisper) or 24 MB (Kokoro) to
the download; Heart totals about 10 MB. Each engine downloads separately, and
the engine choice in Settings, Voice picks which one a plugin runs.

**Upgrading from the four single-engine plugins.** At startup Falco retires
the old plugins, installs STT (Local) and TTS (Local) for every kind you had,
moves your downloaded models into the new engine folders (the files are
identical, so nothing is re-downloaded and partial downloads resume) and
clears the saved listening and speaking choices, which you pick again in
Settings, Voice.

Choose the engines in Settings, Voice, then press **Speed test**. It loads
the chosen models fresh and reports load time, time to first audio, speed
against real time, a speech round-trip word error rate and how smooth the page
stayed. The result is plain text you can copy; it holds timings and the browser
version, no audio or text of yours.

## Isolation and security

- A plugin's browser module runs **only** in an iframe with
  `sandbox="allow-scripts"` (no `allow-same-origin`): an opaque origin, no
  cookies, no API access, no storage.
- The frame page `/voice/host/{plugin}` has its own CSP:
  `default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src blob:; connect-src 'self'`
  and `sandbox allow-scripts`; no frames, forms or base. It can fetch only
  same-origin files, never the internet.
- A multi-engine plugin's frame page names the selected engine twice, both
  resolved once when the page is generated: an external script
  `/voice/engine/{plugin}/{engine}` that sets the global `FALCO_VOICE_ENGINE`,
  and the engine-explicit module URL `/voice/module/{plugin}/{engine}.js`.
  The frame runtime (voice-frame.js) reads the global, appends the engine's
  folder to the model base it hands the module — so the same address reaches a
  worker through the init message — and loads the engine-explicit module
  address for the worker. Both are external same-origin scripts because the
  CSP forbids inline scripts, and the engine comes from the URL, so the page,
  the global and the served module bytes always agree even if the setting
  changes between requests. Flat plugins keep the single
  `/voice/module/{plugin}.js` URL and get no engine script.
- Heavy work runs in a Web Worker started by the frame from a blob, so it never
  blocks the chat page. The worker has the same opaque origin and CSP as the
  frame and loads the same pinned module. If a worker cannot start, or the model
  fails to load in it, the frame runs the module itself (slower for the page).
  The speed test shows which one ran (`runs`). A worker cannot interrupt a
  synthesis step already running; cancel stops the output at the next piece.
- The host serves the plugin module only if its SHA-256 and size match the
  metadata. Model files are served only if pinned and re-verified (size and
  hash, cached by modification time). Paths are exact matches against the pins,
  so traversal finds nothing. These routes are public and read-only because an
  opaque-origin frame sends no cookies; they never serve anything else.
- The page and frame talk only through `postMessage`
  (`voice-protocol.js`). Each side checks message source (the parent window,
  or the frame's own window with origin `"null"`), type, id, field types and
  sizes, and passes on a clean copy. Audio is transferred as `Float32Array` PCM
  (bounded). Unknown messages are dropped. The parent also watches the frame's
  load event: any load after the first means the frame navigated to another
  document, so the parent destroys the frame, fails every waiting call and
  stops listening — navigated content cannot inherit the frame's trusted
  identity or keep receiving pushed microphone audio.
- The page needs `microphone=(self)`. Audio is recorded in the page, resampled to
  16 kHz mono, sent to the frame and never leaves the device.

## Downloads

`voice.Downloader` keeps a first-in first-out queue (at most 8 models, the
running one included). A request while another download runs is queued; asking
again for a model that is already queued or running changes nothing. Jobs run
**one at a time**: the files are large, parallel downloads would only share the
same bandwidth (each finishing later, none usable sooner) and hold several
partial files and hash states at once. A failed or cancelled job never blocks
the ones behind it. **Cancel** removes a queued model, or stops the running one;
a stopped download **keeps its partial file** and resumes when requested again
(Delete files removes it). The queue lives in memory only and is empty after a
restart; partial files on disk still resume. Each pinned file is fetched from
the plugin's sources (or the user's override for a source), through the egress
client, resumable (range requests), with a per-file size cap from the pin, SHA-256 check
before a file is made visible, and the cache under `<data>/voice/`. A download
starts only when the approved hosts equal exactly the hosts that will be
contacted (an override replaces a source's redirect hosts), and a redirect
never downgrades to plain HTTP: an https source stays https, and http is
followed only from an http hop, which itself required the explicit insecure
opt-in. A mirror override
is saved under the source's full name — `plugin/source` for a flat model,
`plugin/engine/source` for one engine — because source ids repeat across
plugins and engines; a legacy bare source id is rewritten on read when it
names exactly one source and dropped when it is ambiguous or unknown. The cache
is on disk
rather than IndexedDB because an opaque-origin frame has no persistent storage.
Deleting files is on the model's own page in Settings, Voice. With a
multi-engine plugin each engine is a separate model — its own queue key,
cache directory and download state — managed through the engine-explicit
settings routes (see [voice plugins](voice-plugins.md)). State: `none`, `partial`, `queued` (with `position`), `downloading` (with `file`
and `speed`), `ready`, `error`.

Storage: one row in `voice_prefs` (migration 25), the reply depth in
`voice_options` (migration 27) and the voice mode switch in `voice_mode`
(migration 79).

Startup migration: the four retired single-engine local voice plugins
consolidate into `TTS (Local)` and `STT (Local)` at startup
(`internal/app/voice_migration.go`). The migration installs the consolidated
plugin for every kind the user had, moves the retired plugins' downloaded
models into the new engine folders (also when the retired plugin was already
uninstalled — no route could remove those files otherwise), and clears choices
and mirrors that name a retired plugin; retiring the recognition plugin turns
voice mode off rather than leaving a microphone that cannot work. A migration
failure does not brick startup: the old plugins keep working, their removal is
skipped, and the next start retries. Retired plugin ids are refused at install
on every path, so an upload or registry download reusing one cannot be
silently uninstalled with all its data at the next start.

## Online voices

Besides the voices that run on this device, a plugin can speak through an
online service (provider plugins such as ElevenLabs install from the official
plugin store). Open the voice's row in
Settings, Voice → Models & services, add the key on its page, tick the
agreement and save. Only the short spoken text (the audio
block of a reply, a sample or a read-aloud passage, after redaction) is sent,
together with the voice and speed. Your chat, files, history and other keys
are not sent. The audio streams back and plays as it arrives. The key is stored
encrypted and is never shown again; "Remove key" deletes it. Every operation
that hands text to a remote plugin — speak, voice listing and text preparation
— requires the same consent and stored key; withdrawing consent also clears
the plugin from the voice preferences. With an online voice plugin installed,
the Voice list on the same page shows the voices in your account with the
provider (the premade ones and any you added from their
library); type a word and press Enter to search them. Free plans with the
provider cannot use library voices or some models through the API: Falco then says so,
and you can pick another model or voice. Using an online
voice may cost money with the provider. Writers of new providers: see
[voice plugins](voice-plugins.md).

## Not verified here

Real browsers, audio devices and model downloads were not available during
development. The Whisper, Moonshine, Kokoro and Heart runtime configuration (library options, ONNX
WebAssembly paths, the phonemiser under the CSP) follows the libraries'
documentation and is covered by tests only with tiny fake modules. Treat the
first run on real hardware as the test. The online voice was tested against a
fake service only; try it with a real key. Its built-in voice names map to
provider ids that should be checked, and a custom voice id can be set instead.
