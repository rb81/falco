# Reference cards

The agent can point at a stored item instead of writing it out. It puts this on a line of its own:

```
![label](ref:TYPE/ID)
```

Several markers may share a line when only spaces or `· • , ; |` sit between them; each draws its own card. Any other text on the line leaves it as plain text.

The chat draws a full-width card: item type on top, then title, subtitle and a two-line preview, and a gray footer with an Open button that shows the whole item in a dialog. Every type looks the same.

| Type | ID is | Shows |
| --- | --- | --- |
| `message` | a channel message id | subject, parties, body. Inbound mail must be received and its sender must not be blocked. |
| `contact` | a person id | name, details, notes |
| `file` | an attachment or Library file id | name, size, pages or status; images are shown inline |

The fixed policy tells the agent to use a card whenever it shows or asks about a stored message, file or contact, and never to copy the sender, subject or body into its reply. The new-message event and the `get_message` tool description repeat the rule with the message id.

## How it works

- `internal/refs` holds the neutral `Card` shape and a registry. A source turns an id into a card. Core code never names a plugin.
- `GET /api/refs/{type}/{id}` returns the card with secrets redacted. Unknown types, bad ids and missing items all give the same 404.
- Text is bounded (preview 160 characters, body 20000 bytes) and the browser draws everything as plain text, never HTML.
- A card whose item was deleted shows "no longer available".
- File cards offer downloads only for retained originals. Historical image
  previews are identified as processed copies; historical PDFs may have text
  but no original. An ambiguous file ID present in both sources is rejected.
- This is separate from generated media (`artifact:ID`, see `artifacts.md`).

To add a core type, register a source in `internal/app/refs.go` and an icon in `refs.js`.

## Plugin card types

A plugin of the `calendar` or `channel` adapter can show its own items as cards. It declares the types in its metadata and answers one read-only operation:

```yaml
refs:
  - { type: note, name: Note }   # type: 1-16 lowercase letters; name: label on the card
```

```js
// request: { type, id, settings }. Reply a card, { found: false }, or throw "ref_not_found: …".
async ref(req) { return { card: { title, subtitle, preview, fields: [{ label, value }], body } }; }
```

What the core does, so the plugin cannot do it wrong:

- Ids must match `[A-Za-z0-9_-]{1,64}`; the plugin hands out ids of that form.
- `message`, `contact`, `file` and `artifact` are reserved. Core types always win.
- Only enabled, approved instances whose plugin declares the type are asked (at most 8, 15 s each, 128 KiB reply). The first card found wins; if two accounts share an id, the earlier instance answers.
- Only the five fields above are read. Media, links, HTML and unknown keys are dropped. Text is bounded and drawn as plain text, as for core cards. The label comes from the metadata, not the reply.
- Tool results from such a plugin end with a line naming its declared types, so a worker can put the marker in its answer and the chat agent copies it.
- A failing plugin gives a 500; a missing item or unknown type gives the usual 404.

Code: `internal/pluginmeta/refs.go` (declaration), `internal/pluginrefs` (asking and checking).
