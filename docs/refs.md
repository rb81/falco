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

To add a type, register a source in `internal/app/refs.go` and an icon in `refs.js`.

Widgets that plugins and the agent make themselves are a separate feature: see `cards.md`.
