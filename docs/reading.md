<!-- Describes the web-reading adapter: approved addresses, the core fetch, the plugin's job, the agent tools and the approval flow. -->
# Web reading adapter

`internal/reading` lets the chat agent read web pages through a reading
plugin (bundled: `web-scraper`, install it in Settings, Plugins). The adapter
owns the network gate; the plugin only turns what was fetched into stored,
searchable text. Uninstalling the plugin removes the
tools, the approved addresses and the stored pages with it.

## How it is put together

| Layer | Owns |
| --- | --- |
| Plugin (such as `web-scraper`) | Turning a fetched reply into text: HTML-junk removal, entity decoding, simple Markdown, splitting into parts, storing them. |
| Adapter (`reading`) | The address rules, the per-instance grants, the fetch itself, the fixed plugin operations, input and output checks, error mapping. |
| Instance (hidden) | The one instance the core keeps for the feature plugin: on/off, access level, network opt-ins, approved addresses. Never shown as an account. |

**The core fetches, never the plugin.** Reading plugins are refused any
network helpers, destinations, sockets, secret bindings or OAuth of their own
(`pluginmeta` enforces this), so a plugin cannot read an address the owner
never approved. The adapter validates and normalizes the address, checks the
grant, then makes the one GET through [HTTP egress](http-egress.md) — DNS and
TLS vetting, private-address rejection and redirect refusal stay core. The
reply (status, content type, body up to 512 KiB) goes to the plugin's fixed
`fetch` operation; a `read` operation pages through the stored parts.

## Approved addresses

Every address needs the owner's approval, per installation, before it can be read:

- **This page** — an exact address, query string included.
- **Whole site** — any page on one scheme://host:port.

Grants live in `reading_grants` (schema v82) and reference the hidden instance
`ON DELETE CASCADE`, so uninstalling removes them. The agent asks by calling
`web_fetch`; an unapproved address records a pending request in
`reading_requests` (one per address, never duplicated) and the call waits for
the owner's decision, like a held message waiting for release. The Review popup
and page offer Reject, Approve this page or Approve whole site. The decision
writes the grant and an immutable [receipt](approvals.md) in one transaction,
then wakes the waiting call — on approval it fetches and returns the page, on
rejection it returns plain feedback. A call whose request stays undecided for
five minutes returns the approval-needed feedback so the agent can tell the
user. Approved
addresses are listed on the Web reading page as a collection table whose
row menu holds the confirmed Revoke; revoking stops the next fetch at once.

Plain HTTP and private/loopback addresses stay refused unless the instance's
network opt-ins allow them, exactly as for other adapters. Redirects are
followed hop by hop (at most 5): each target is normalized and grant-checked
like the first address, so a redirect within an approved host follows
automatically, while a redirect to a new address records an approval request
for that target and waits for its decision like the first address. Scheme changes (http↔https) are separate grants
and need approval too. Every hop goes through egress vetting.

## Agent tools

- `web_fetch(url, instance_id?)` — read one address. The result names the
  stored page id, title, size in parts and a short excerpt. `instance_id` is
  optional when exactly one reading instance is enabled and approved.
- `web_read(id, start?, count?, instance_id?)` — read whole parts of a stored
  page (1 to 16 per call, within a byte budget, never cut mid-part); the
  answer names the total parts.

Stored text is a `content` field of the plugin's records, so it is searchable
by keyword and meaning through the `plugin_data` area of `search`, marked
untrusted like every outside text. Workers do not get these tools in v1.

## The bundled web-scraper plugin

`internal/bundled/web-scraper.js` declares no settings, no secrets and only
the `crypto` helper. Its `fetch` operation extracts text (script, style,
head and template content removed; headings, lists and links kept as simple
Markdown; entities decoded), stores it in parts of at most 60,000 bytes under
a stable id derived from the address (a re-fetch replaces the page and clears
stale parts), and answers with the summary. `read` returns whole parts within
the adapter's byte budget. Known limits: it is not a full HTML5 parser, so
badly broken markup can leave artifacts; plain text, Markdown, JSON and feeds
pass through untouched; pages over 512 KiB are refused, not truncated.

## The settings page

The scraper is a **feature plugin** (`instances: false`): installed once, no
accounts. The Web reading page shows the plugin's on/off switch (which switches
the whole plugin) and its approved addresses with confirmed revoke; pending
requests wait on the Review page. The core keeps one hidden instance for the
plugin — grants, stored pages and approvals attach to it, and uninstalling
removes everything — but no account list is ever shown. See
[plugins](plugins.md) for the feature-plugin lifecycle.

## Web API

`GET /api/reading` (the plugin's state and its grants), `PUT /api/reading`
(`{enabled}` switches the whole plugin), `DELETE /api/reading/grants` (body:
the grant as listed), `GET /api/reading-requests`,
`POST /api/reading-requests/{id}/decide` (`{decision: "approved"|"rejected",
scope: "page"|"host"}`). Pending requests also count toward the Review badge
in `GET /api/status`. See [web](web.md).

## Tests

`go test ./internal/reading` runs the adapter and both the inline test plugin
and the real bundled scraper through the real plugin runtime: normalization,
grant checks, idempotent requests, decisions with receipts, the fetch and
read flow, byte budgets, error paths, instance resolution, and fetches through the real egress layer
against loopback servers: a plain fetch, a same-host redirect that follows
within the host grant, and a cross-host redirect that waits for the target's
approval.
`internal/web` covers the API; `internal/web/jstest/reading-approval.test.js`
covers the Review row and the decision card.
