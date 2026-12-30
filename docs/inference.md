# Inference adapter

Package `internal/inference` sends chat requests to a model through an
**inference plugin** (bundled: `openai-compatible.js`). The plugin talks to the
provider. The adapter checks everything that goes in and comes out.

## Pieces

| Piece | Purpose |
| --- | --- |
| `Client` | One plugin instance: `Chat`, `ListModels`, `Test`. |
| `NewWorkerModel`, `NewConversationModel` | Wrap a `Client` as `runner.Model` and `orchestrator.ConversationModel`. They reuse `internal/chatcompletions`. |
| `Resolver` | Picks the model for the orchestrator role, a worker preset or the worker role. Reads config on every call, so settings changes apply to the next turn. |
| One-shot presets | A preset in `one-shot` mode sends a single request with no tools; the whole reply is the result. For models that cannot call tools. The pre-save test then checks text only. |
| `Catalog` | Optional reference list of well-known models, fetched by a plugin that declares `reference_models`. |

## Plugin contract

The plugin exports `chat` (and optionally `list_models`, and the embedding operations below).

`chat` input: `model`, `messages` (`role`, `content`, optional `name`,
`tool_calls`, `tool_call_id`), `tools` (`name`, `description`, `input_schema`, optional `strict`),
`max_output_tokens`, `stream`, and optional `temperature`, `top_p`, `stop`,
`reasoning` (`{effort: low|medium|high}`), `options`, `response_format`
(`{name, schema, strict?}`: ask for a JSON reply shaped like the schema). The adapter also adds
`settings` (non-secret values) and `configured_secrets` (secret **names**
only). Secret values never reach the plugin; the host adds the
`Authorization: Bearer …` header from the `api_key` binding.

`chat` output is either `{message:{content, tool_calls, reasoning?},
finish_reason, usage:{input_tokens, output_tokens}}` or
`{error:{code, message, retryable}}`.

### Embeddings

A plugin that declares the `embeddings` capability may also export two
operations. They let other parts of Falco (today the search index, see
[embeddings](embeddings.md)) use the same provider without a second set of
connection details.

- `embed`: input `model` and `input` (1 to 8 non-empty texts) plus `settings` and
  `configured_secrets`. Output `{vectors: [[number, ...], ...]}` with one vector per text,
  in order, or `{error:{code, message, retryable}}`.
- `embedding_models`: output `{models: [{id, name?}, ...]}`, the models that look
  like embedding models. The plugin may fall back to its whole model list.

`Client.Embed(ctx, model, inputs)` and `Client.ListEmbeddingModels(ctx)` call them.
`Embed` takes at most 8 texts of 12,000 bytes each, valid UTF-8, and checks the
answer: one vector per text, 1 to 4096 finite numbers each, and the same size
for every vector. Both fail with `ErrUnsupported` when the plugin does not
declare `embeddings` or lacks the operation, and plugin errors are redacted like
any other call. `Client.HasEmbeddings(ctx)` tells whether an instance can be used.

While streaming, the plugin calls `ctx.emit({type:"text"|"reasoning", delta})`.
Pass a callback with `inference.WithStream(ctx, fn)` to receive them.

## What the adapter enforces

- Unknown fields, wrong types, oversize values and invalid UTF-8 are rejected in
  both directions. Request JSON is at most 960 KiB; a message at most 1 MiB.
- Optional fields (`temperature`, `top_p`, `stop`, `reasoning`, `options`) need a
  matching `supports` entry in the plugin. Otherwise the call fails with
  `ErrUnsupported`. Nothing is silently dropped.
- `response_format` needs `response_format` in `supports`; a tool with
  `strict: true` needs `strict_tools`.
- `tools` and `stream` need the `tools` and `streaming` capabilities.
- `options` must match the plugin's declared `options` schema.
- `finish_reason` is one of `stop`, `length`, `tool_calls`, `content_filter`,
  `other`. Tool calls must name an offered tool and carry a JSON-object
  argument string up to 32 KiB. If calls are present and the reason is `stop`,
  it becomes `tool_calls`. Empty call IDs get a generated one.
- Usage numbers are non-negative.
- Stream events: only `text` and `reasoning`, each delta up to 32 KiB. Streamed
  text must equal the final message. Events on a non-stream request fail.
- Plugin error messages are redacted of known secrets and cut to 600 bytes.

The worker and conversation wrappers also refuse `tool_choice` or
`parallel_tool_calls` values the neutral contract cannot express.

## Media output

`chat` input may carry `output_modalities` (`text`, `image`, `audio`). It needs
the plugin capabilities `image_output` / `audio_output` and cannot be combined
with tools. The output message may carry `media`: up to 4 items of `{kind, data
or chunks, format?, sample_rate?, description?}` (base64). The adapter decodes
strictly, wraps `pcm16` into WAV, sniffs the bytes (checks their magic numbers)
and returns `Message.Media`;
see [artifacts](artifacts.md) for the limits and why media calls use a separate,
larger engine (`NewMediaEngine`, passed on with `WithMediaEngine`). Remote media links are refused.

### In the bundled plugin

The bundled plugin (1.9.2) sets `modalities`,
and for audio `audio: {voice, format: pcm16}` with streaming (option
`audio_voice`, set per worker preset).

Speech (TTS) models are a special case: gateways such as OpenRouter serve them
only through their audio endpoint (`POST {base_url}/audio/speech`), and the chat
endpoint answers them with a 400. The bundled plugin detects them (the model is
in the provider's `output_modalities=speech` list), sends `{model, input, voice}`
there, and reads the binary reply with `http.stream`'s `b64` flag (see
[plugin runtime](plugin-runtime.md)). The reply's Content-Type decides the
media shape: a container format (mp3, wav, ...) goes as one base64 blob for the
core to sniff, while bare PCM (OpenRouter's default, `audio/pcm;rate=24000`)
goes as `format: "pcm16"` with the header's sample rate, which the core wraps
into a WAV — raw PCM has no magic bytes to sniff. Only the user message text
is spoken, with the media call's text labels (`Goal:`, `Instructions:`, …)
stripped so the model does not read them aloud. The voice comes from the
preset's `options.audio_voice`.

`reference_models` also reports each model's `outputs` (`text`, `image`,
`audio`; from the provider's `output_modalities`, where the speech output
`"speech"` is stored as `"audio"`). For OpenRouter, `list_models` and
`reference_models` merge in the speech list (`/models?output_modalities=speech`),
because the provider's default list omits those models. The field is optional,
so lists cached before it existed still work. It reaches the preset dialog through
`model-info`.

**Error detail.** When a provider returns an error body, the plugin (1.9.2)
adds `(provider detail: code …; provider …; reason …)` from the error's `code`
and `metadata.provider_name` / `metadata.raw` (string or object), stripped of
control characters and cut to about 480 characters. The same text reaches the
worker call log, so an upstream rejection can be diagnosed from the database.
Error frames inside a stream are handled the same way.

Wire modalities: a media preset sends what is ticked, plus `text` when the
model's known facts list text as an output (providers refuse image-only for a
model that makes text and images; image-only models want just `image`). Media
comes first, as the provider docs list them (`["image","text"]`). With unknown
facts only the ticked ones are sent. Streaming is fine for image output.

**Compatibility rule for media calls.** Image models behind gateways are
picky, so a call that asks for image or audio uses a plain message shape: the
fixed policy and worker text are sent as role `system` (not `developer`), the
goal, instructions and context are plain messages without a `name` field
(labelled in the text: `Goal:`, `Instructions:`), and empty messages are left
out. `max_tokens`, `modalities` and `stream` are unchanged. Ordinary text calls
are not affected. This is a deliberate precaution, not a confirmed fix.

A media call that fails with HTTP 502/503 is retried once after a short pause.
Any failed media call's error lists the output types sent, so the worker call
log shows them (no secrets). A 5xx says the provider failed upstream and may
succeed on retry, or may not accept that combination of output types.

A text-only preset whose call fails with the output limit, a too-large body or
an empty/too-long reply gets a hint: the model may be returning media, so tick
Images or Audio. If the provider's pinned plugin lacks `image_output` and
`audio_output`, the hint adds: press Update next to the provider. A media
request to such a plugin fails with the same Update advice.

## Streaming

`Stream` is a per-role and per-preset setting. The default is **on**.
Turn it off for servers that cannot stream. The final result is validated the
same way either way.

## Endpoints and approval

`base_url` is the plugin's allowed destination. The user must approve the
instance. `http://` URLs and private, local or loopback addresses need
separate explicit approval; without it the provider cannot be saved, and
`Chat` fails — with `plugins.ErrUnapproved` for plain `http://`, with an egress
denial for private or loopback addresses.

## Test and model list

`Client.Test(ctx, model, opts)` runs a small text request and a tool-call
request and reports each result. Use it before saving a model. `ListModels`
calls the plugin's `list_models`. Both are optional helpers: a model name can
always be typed by hand.

`Catalog.Suggestions` asks the first enabled inference plugin that declares
`reference_models: true` in its metadata to run its `reference_models`
operation. The call goes through the adapter like any other, with the plugin's
own permissions and the same output checks as `list_models`. The core knows no
provider or list format. The result is cached for 24 hours. If a refresh fails
(or no plugin offers a list) it returns the old cache and an error that callers
may ignore.

The bundled OpenAI-compatible plugin builds this list in its own code: it asks
the provider's `/models` first (with the key), then uses OpenRouter's public
list as the fallback when the provider cannot answer, and to add sizes and
prices when the provider's list has none (OpenAI's does not). The public
request never carries the key. If both fail, the provider's error is shown, as
that is the one the user can fix. `list_models` is not changed: it never falls
back, because the model picker must show only what the provider offers.

A provider saved with an older plugin version has no `reference_models`, so
nothing can fetch a fresh list for it. The core then serves the newest list it
stored earlier (under any source name) and `GET /api/model-info` sets
`needs_update`; the Models tab tells the user to press **Update** next to the
provider. The update needs the user's approval because the new version adds a
network destination.

`BestMatch(list, name)` finds the list entry closest to a provider's model
name. Names are split into lower-case words (vendor prefix and `:variant`
removed, so `v4-1` and `v4.1` agree) and compared with a Dice score; a score
below 0.7 is no match, and only a score of 1 is flagged `Exact`. Plain models
beat `:free` or `:batch` variants on a tie. A match is a guess; screens say so.

## Limits to know

- One plugin call, streaming or not, may take up to the call timeout
  (5 minutes by default, `DefaultTimeout`).
- Request and non-stream response bodies are limited to 1 MiB, so
  `list_models` fails on very large lists. Streams are capped at 16 MiB.
  Media calls (image/audio output) are the only exception: see [artifacts](artifacts.md).
- `developer` messages are passed to the provider as-is.

## Structured output policy

Strict tools and `response_format` are best-effort. The plugin only maps them
to the vendor's fields. The adapter decides whether to send them: only when the
plugin declares support **and** the model is known to accept them (from
the reference list's `strict_tool_schemas`, `structured_outputs` and `response_format`
flags; an unknown model gets neither). If a provider answers `invalid_request`
to a request that used them, the adapter retries once without them and
remembers the refusal for that provider and model until the app restarts.
Replies are always validated, and the lenient final-answer parser stays as the
last resort. Existing built-in provider instances move to a newer bundled
plugin version at start-up when its permissions and settings are unchanged.

## Where model facts come from

Context size, prices and features come from two sources, in this order:

1. **The provider itself.** `list_models` passes on what the provider states
   (context size, prices, supported features, input kinds). The core validates
   it and remembers entries that say more than a name in
   `instance_model_facts` (set when the list is fetched). The row is deleted
   with the instance, so uninstalling a plugin leaves nothing behind. An entry
   whose id equals the model name wins field by field.
2. **The public reference list** (`Catalog`, see `catalog.go`). It is the
   default and fills what the provider did not say, but only on a full-word
   match. Without a provider entry it is matched by name as a guess.

`Lookup` does the merge. Usage screens record only the model name, so they use
the first provider whose list names the model exactly. The reference list is
core data, independent of every inference plugin; provider presets and
addresses live in plugin `presets`, never here.

### Context window

`ResolveWindow` (`window.go`) decides the context size that pruning and result
reads depend on. Order: the size the user saved for that provider and model
(`model_context_windows`, set on Settings > Models; it never changes the
provider or model in use), then a `context_window`/`context_length` number in
the role's or preset's options JSON, then the provider's list, then the reference list
(both on a full-word match). If neither has an exact entry, near matches are
used only when they all report the same size. Otherwise the source is
`unknown`: Falco assumes 8,192 tokens, warns once, and the Models page lists the
similar models with their sizes so the user can pick one or type a size.

## Picture input

A message may carry `images` (MIME type and base64). Only user messages may, at most 4 images and `MaxImageChars` base64 characters per request, types png, jpeg, gif or webp. A request with images needs the plugin `vision` capability. The codec writes them as `image_url` data-URL content parts. The conversation model drops them unless the model facts show the model reads images. See [attachments](attachments.md).
