# Artifacts (generated images and audio)

A worker whose preset makes images or audio can return files. Falco keeps them
as **artifacts**: blobs in the SQLite database, linked to the worker's result.
Code: `internal/artifacts` (checks and storage), `internal/inference` (asking
for media and reading it), `internal/web/artifacts.go` (serving).

## Design in short

- **Ask:** a worker preset lists output types in its capabilities: `text`,
  `image`, `audio`. The core sends them as neutral `output_modalities`
  (attached by `internal/inference` from the preset's capabilities); the
  provider plugin turns them into the wire `modalities` field (bundled:
  `internal/bundled/openai-compatible.js`). Image or
  audio presets must be **one-shot** (no tools), and the capability test is skipped
  for them because it would create (and bill for) a file.
- **Read:** the bundled provider plugin reads `message.images` (data URLs) and
  `message.audio` (base64, streamed as chunks, PCM16 wrapped into WAV by the
  host) and hands back `message.media`. Provider-claimed types are ignored.
- **Check:** every body is decoded with strict base64, sniffed by its first
  bytes and kept only if it is on the allow-list and matches the requested kind.
- **Store:** the result text, the artifacts and their metadata are saved in one
  transaction. A bad item stores nothing; the worker's text answer is kept and
  says the media was discarded.
- **Tell the agent:** the worker result text ends with `artifact:ID (kind, mime,
  N bytes)` lines. The hand-off to the chat agent carries `artifacts` (id, kind,
  mime, size) and a hint to put `![short description](artifact:ID)` on its own
  line. The agent never sees the bytes, so its context stays small.
- **Show:** the chat draws that marker as an `<img>` or `<audio controls>` only
  when the ID is in `GET /api/conversations/{id}/artifacts`. Unknown IDs stay
  plain text. The Tasks page and the chat's task note show a worker's files too.
  A chat opened by Back Office via `message_user` can also display artifacts
  from its direct origin. The agent's `save_artifact` access does not change.
- **Controls:** images carry three icon buttons over their top-right corner:
  *View larger* opens the image in a modal, *Save to Library* copies the bytes
  into the Library (below), and *Download* saves the file
  (same-origin `download` link). Audio's caption line under the player ends in
  *Download* and *Save to Library* actions, so no control sits on its own row
  below the player.
- **Saved file names:** `falco-<short id>.<ext>`, with the extension from the
  sniffed type (mpeg becomes mp3, jpeg becomes jpg); the server sends the same
  name in Content-Disposition for browsers that save the header's name over the
  link's `download` attribute.

## Saving to the Library

Nothing is preserved automatically: an artifact dies with the chat that made
it (deleting the conversation deletes its workers' artifacts). It survives
only when someone deliberately saves it to the [Library](library.md):

- The chat agent's `save_artifact` tool (`artifact_id`, optional `name`) copies
  an artifact of a worker started from the same chat into the Library, marked
  as the agent's file.
- The user's **Save to Library** control on a media figure in the chat view
  posts to `POST /api/artifacts/{id}/library`, which copies the bytes into the
  Library marked as the user's file. If the bytes already exist, the Library
  reuses that file without changing its workspace links or their context modes.

Saved media is kept for its bytes: it has no text, is not searchable, and can
be viewed inline or downloaded from the Library page like any other original.

## Limits

| Limit | Value | Why |
| --- | --- | --- |
| Allowed types | png, jpeg, webp, gif; mp3, wav, ogg, flac, aac, mp4 (M4A) audio | Never SVG, HTML or anything that can run. |
| Per artifact | 8 MiB | The plugin sandbox holds several copies of the base64 text; 8 MiB was measured to fit. |
| Per result | 4 artifacts | Bounds a reply. |
| Description | 512 bytes, plain text | Used as alt text. |

The normal limits are **not** raised for other calls: 2 MiB plugin output, 1 MiB
HTTP bodies. Only a call that asks for media runs on a second plugin engine with
more memory (built on first use) and raised output (16 MiB) and stream (24 MiB)
limits. Media replies are always read through the streaming helper so the body
never has to fit the 1 MiB non-stream cap. Without that engine a media request
fails as unsupported.

## Not supported

- **Links.** If a provider returns an `https://` URL instead of the bytes, the
  call fails with `unsupported_media`. Falco does not fetch it: that would be a
  second, unreviewed egress path. Use a provider/model that returns data inline.
- Providers' separate image endpoints, video, and speech input (voice mode).
- Audio is requested as PCM16 (24 kHz mono) and stored as WAV.

## Serving: `GET /api/artifacts/{id}`

Requires a session. Sends the stored type, `X-Content-Type-Options: nosniff`,
`Content-Disposition: inline` (only allow-listed image/audio ever reach it),
and `Content-Security-Policy: default-src 'none'; sandbox`. Responses are not
cached; the stored bytes are checked against the type again when served. Unknown,
malformed or unlisted IDs return 404. `<img>`/`<audio>` cannot add the page's marker
header, so this read-only path (like the other media GET paths) accepts `Sec-Fetch-Site: same-origin` instead.
The page policy gains `media-src 'self'`.

## Setting up a preset

Pick the model in the preset dialog. When the model list says it makes images or
audio, all the outputs it reports (text, images, audio) are ticked for you (until you tick or untick one) and
a notice says so. Editing a text-only preset whose model makes media shows a
warning in the dialog and a warning pill in the presets table. If the ticked boxes differ from what the
model reports (for example Images without Text for a model that makes both),
the dialog says so, because some providers refuse that request. If the provider
was added with an older plugin, press **Update** next to it under Providers.

**An audio preset reads its brief aloud.** The goal and instructions the agent
writes at spawn go to the provider's speech endpoint as the text to speak,
verbatim (only the `Goal:`/`Instructions:` labels are stripped). The agent
should put only the words to say in the goal and leave instructions empty; the
preset's Notes field (Advice for the agent) is the place to tell it so.

## Failure behaviour

| Case | Result |
| --- | --- |
| Text-only preset, model returns media anyway (limit, too large, empty reply) | The error says to tick Images/Audio and, for an old plugin, to press Update on the provider. |
| Provider returns text only | Worker completes; its result says no image/audio was returned. |
| Oversize, bad base64, wrong or disallowed type, too many | The model call fails (or the save is rejected); no artifact is stored. |
| Media rejected at save time | The worker's text is saved with a note that the media was discarded. |
| Conversation deleted | Its workers' artifacts are deleted too. |

Artifacts are removed with their result (database cascade).

Interactive-looking widgets (weather, agenda, comparison) are a separate feature: see `cards.md`.
