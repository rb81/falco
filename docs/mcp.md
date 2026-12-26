# MCP adapter

Code: `internal/mcpclient` (adapter) and `internal/bundled/mcp.js` (plugin).
The plugin talks to a remote MCP server over Streamable HTTP. The adapter
validates everything and connects it to the tool policy.

## External observations

The following were observed against live sources at the time of writing and
can change without notice. Treat them as point-in-time notes, not guarantees;
the plugin handles protocol negotiation and error mapping defensively
regardless.

- The plugin tries the newest MCP protocol version first and falls back to
  older session-based protocols when a server rejects it (see *Version
  handling* below).
- Some MCP servers (for example Exa) may not support the newest protocol
  version and answer with an "unsupported version" error; the fallback path
  handles this.
- Some servers work without an API key at a limited rate and list only
  read-only tools; providing a key may unlock additional billable tools. The
  exact behaviour depends on the server.
- Authentication errors from a server may arrive as a JSON-RPC error result
  inside an HTTP 200 response rather than as an HTTP error status; the plugin
  maps these to an auth error.

## Version handling

The plugin tries 2026-07-28 first. If the server answers HTTP 400/404/405 —
including a JSON-RPC "unsupported version" error (-32022) — it falls back to
the session protocols 2025-11-25 and 2025-06-18: `initialize`, check the
returned version, send `notifications/initialized`, then reuse `Mcp-Session-Id`.
A well-formed modern-protocol error (-32020/-32602) is treated as a real error
and not retried. An expired session (404) is renewed once. Any other version,
`input_required` results or task results fail with `ErrUnsupportedProtocol`.

## Security

- Discovery records tools as **denied**. New or changed tools stay denied until
  a user approves the exact definition (`toolpolicy.Store`). Tools the server
  stops listing are removed. A run that fails (unreadable reply, duplicate
  names, too many pages) records nothing; tools that fail individual validation
  are skipped and reported as rejected, and the rest are recorded.
- `Execute` re-checks the stored approval and version before every call.
- Server text is untrusted. Results are framed as external data; names and
  descriptions are bounded and tool names must match `[A-Za-z0-9_.-]{1,128}`.
- Limits: 32 KiB schema (depth 32), 4 KiB description, 256 tools, 16 pages,
  64 KiB result text by default (cut on a character boundary, marked
  truncated), 64 content blocks. Non-text blocks are dropped; the result notes
  how many were omitted and of what type (e.g. `image (image/png)`).
  Unknown fields in plugin output are rejected.
- The API key is write-only, injected by the host into `x-api-key` for the
  server URL only. The plugin and its logs never see it.
- Each call has a deadline (default 60 s) and follows context cancellation.

## Custom configurations

A user can paste a server configuration JSON (the `servers`/`mcpServers` shape
with an `inputs` list, as editor tools use) on the tool server's page, under
Advanced. On the new-server page the pasted URL and name fill the form; on an
existing server's page only the headers are replaced. A header value with
exactly one `${input:id}` placeholder becomes a secret entry whose prefix and
suffix keep the text around the placeholder (`Bearer ${input:x}` keeps
`Bearer `), and the `inputs` list names the secret field in human words. One
placeholder per header; more is refused with a readable sentence.

- The headers are stored on the instance as the declared `mcp_headers` string
  setting (a JSON list of `plugins.HeaderEntry`), validated by
  `plugins.ParseHeaderEntries` on the way in and again at call time.
- Each placeholder's value is stored through
  `plugins.Store.SetInstanceSecrets` in the instance's secret scope under
  `input_<id>` (lowercase, identifier-safe), so it is encrypted like every
  other secret and never returned by the API.
- The plugin declares a `header_bindings` entry (see
  [plugin metadata](plugin-metadata.md)); at call time the core turns each
  secret entry into a secret binding to the server URL, and the runtime
  injects the value only into that header towards that destination. The
  plugin receives the header shapes — names, prefixes, secret names — never
  the values.
- A configuration whose secret is missing fails the call closed; the page
  shows which inputs have no saved value yet.

## API

- `New(engine, plugins, policy, Options) *Client`
- `Client.Discover(ctx, instanceID)` lists, validates and records tools.
- `Client.Execute(ctx, workerID, tool, args)` implements `tooldispatch.Executor`.
- `Client.CallTool(ctx, instanceID, name, args)` raw call, no policy check.
- `NewIndex(policy, maxBytes)`: `List` gives approved tools (name, one-line
  description) within a byte budget; `Schema` returns one input schema on demand.
- The `exa` instance (not deletable, enabled, seeded with
  `https://mcp.exa.ai/mcp`) is a seed in the
  `internal/bundled` catalog, created once at startup. It approves nothing. The
  adapter knows no server by name; the catalog's `RecommendedTools` gives a
  suggestion list (`web_search_exa`, `web_fetch_exa`) for one-click consent in the
  UI. Billable agent tools stay denied.

Errors: `ErrAuth`, `ErrRateLimited`, `ErrTimeout`, `ErrUnsupportedProtocol`,
`ErrMalformed`, `ErrServer`, `ErrServerDisabled`, `ErrToolDenied`,
`ErrToolChanged`, `ErrInvalidArguments`, `ErrNotMCP` (instance is not an MCP
server).

## Limits

- No stdio servers, OAuth, server-initiated requests, tasks or `input_required`.
- No explicit cancel message; a cancelled call closes the connection.
- The plugin store does not lock the Exa URL and the UI currently still offers
  editing it — a known gap.
- Live Exa check: `FALCO_LIVE_EXA=1 go test -run TestLiveExa ./internal/mcpclient`.
