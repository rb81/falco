# Cards

A card is a small widget shown in the chat: a layout (a **template**) filled
with **data**. The core does not know what any card means. It checks, stores and
draws them; plugins and the chat agent decide what they show.

## Who makes cards

- **Plugins** ship templates (see `cards:` in [plugin metadata](plugin-metadata.md))
  and return `cards` from a tool. This works for the calendar, channel and MCP
  adapters; the adapter removes the field before its own reply checks.

  ```json
  { "events": [], "cards": [ { "template": "agenda", "label": "Today", "data": { "title": "Today", "events": [] } } ] }
  ```

  Only plugins of those three adapters may declare `cards:`; any other adapter is
  refused at install. A card is filled from the template of the exact plugin
  version that replied, not a newer one that is installed but not yet applied.
  Up to 4 cards per call are kept. The worker's tool result ends with
  `![Today](card:ID)` lines; the chat agent copies them into its answer.
- **The chat agent** uses the `presentation_card` tool: `list`, `add`, `edit`,
  `delete` (saved templates, max 50) and `show`. `show` takes a saved
  `template` or one-time `html`, plus `data` and a `label`, and returns the marker.
  A one-time template lives only in its card, which is deleted with the chat.
  Saving needs no per-save approval; the limits above apply and Settings, Skills
  lists saved templates with a delete button.

## Template rules

An HTML snippet with inline CSS: no `html`, `head` or `body` tags, no script,
form, iframe, link, external file, event handler or `javascript:` URL. Data is
inserted with Go template placeholders: `{{.title}}`, `{{if .x}}…{{end}}`,
`{{range .items}}{{.name}}{{end}}` (one level), `{{with}}`, and the comparison
functions. Values are escaped for their place (text, attribute, URL, CSS). A
template never contains data. The card has no border of its own, since the
chat draws one; use the design tokens (see [design language](design-language.md)).
The frame already has 16 px padding, so a template adds no outer padding. The card is as wide as the chat column and never taller than its own width (the height is at most 1 × the width); a template should stay compact, and anything taller scrolls.
Links must be `https` and open in a new tab: a template with any other fixed link is
refused, and a link filled from data is dropped unless it is `https`.

Known secrets are removed before anything is stored: from the data (after JSON
decoding, so escapes cannot hide one), the label (before and after cleaning), a
one-time template, and a saved template's HTML and description. Data must be one
JSON object with nothing after it; `{}` is valid when a template has no fields.

Limits: template 32 KiB, data 64 KiB, output 256 KiB, height 40 to 1600 px. Leave the height out to fit the card to its content.

## Drawing

The page loads `/api/conversations/{id}/cards/{id}/frame` (the card must belong to that conversation) in an iframe with `sandbox="allow-popups
allow-popups-to-escape-sandbox allow-same-origin"` (no scripts, so nothing in the card can run; same-origin
only lets the page measure the card) and a CSP that allows no network. A card
without a declared height is as tall as its content, and no frame is taller than
it is wide; longer content scrolls. The label and source sit under the frame as a small muted line. A marker is drawn only if its ID is in the conversation's card list
(`GET /api/conversations/{id}/cards`), so a reply cannot point at another chat's card.

## What this does and does not guarantee

- Each card is a **snapshot** taken when it was made; it is not updated later.
- Secret values known to Falco are removed from the data and label before storing.
- The template check is lexical. The real defence is the sandbox, the CSP and
  escaping, which could not be tested in every browser here.
- Cards from untrusted tool output are data, not instructions to the agent.
