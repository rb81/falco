# Plugin metadata

`internal/pluginmeta` reads metadata without executing JavaScript. It does not
install plugins, grant permissions, make requests or provide a runtime.

A UTF-8 plugin starts immediately with a comment containing one YAML document:

```js
/*
---
id: example-provider
name: Example provider
version: 1.0.0
adapter: inference
purpose: Connect to a compatible service.
permissions:
  helpers: [http, log]
  destinations:
    - from_setting: base_url
  secret_bindings:
    - setting: api_key
      destination:
        from_setting: base_url
      header: Authorization
  raw_secrets: []
settings:
  - name: base_url
    label: Base URL
    type: url
    required: true
  - name: api_key
    label: API key
    type: secret
skill: |
  Describe how to use this provider here.
supports: [temperature]
capabilities: [tools, streaming]
---
*/
```

The whole file is limited to 1 MiB and the YAML to 64 KiB. LF and CRLF line
endings work. Unknown or duplicate keys, aliases, anchors, nulls, multiple
documents and incompatible YAML types are rejected. The parser also limits
YAML depth and node count. A comment terminator cannot occur in the YAML.

IDs use lowercase letters, digits and internal hyphens; versions use semantic
versioning. `name`, `purpose`, `adapter` and `permissions` are required.
Adapters currently recognized are `inference`, `mcp`, `calendar`, `channel`,
`voice`, `files` and `reading`. An adapter may define access levels for its instances
(see [calendar](calendar.md) and the [files contract](files.md)). Only inference accepts
`supports`, `capabilities`, and `options`. The current supported declarations
are `temperature`, `top_p`, `stop`, `reasoning`, `options`, `strict_tools`,
`response_format` and capabilities
`tools`, `streaming`, `vision` (the plugin can send pictures to the model), `image_output`, `audio_output`, `embeddings` (the plugin can create embeddings; see [inference](inference.md)). An `options` schema requires `options` in
`supports`; it uses the same list format as settings. The inference adapter
checks these declarations before sending the corresponding request fields.

**Account plugins and feature plugins.** By default a plugin is an account
plugin: the user configures one instance per account (a mail account, a
calendar, a model provider). A plugin that is a feature extension rather than
an account — the bundled web scraper is the first — declares `instances:
false`. The core then installs it once, keeps one hidden instance for it
(grants, records and approvals still attach to that instance), refuses manual
instance creation, and shows no account list: the settings page presents the
plugin itself, its on/off switch and its own data. A feature plugin cannot
require a setting without a default, because there is no account form to fill
one in. See [plugins](plugins.md).

Any plugin may list `presets`: ready-made starting points for a new instance,
each with an `id`, a `label`, and optional `detail`, `name` and `settings`
(a map of declared text settings: `string`, `url` or `enum`, never a secret).
The web page offers them when adding an instance, so no provider is named in
core code or in the page.

An inference plugin may set `reference_models: true` and implement a
`reference_models` operation that returns a public list of well-known models
(same shape as `list_models`). The URL it reads must be one of its declared
destinations. The core only uses the list to fill facts a provider leaves out.

Each setting has a unique lowercase underscore-separated `name`, a `label`,
and a `type`: `string`, `url`, `secret`, `integer`, `number`, `boolean` or
`enum`. Optional fields are `help`, `required`, `min_length`, `max_length`,
`pattern`, `min`, `max`, `options` and `default`. Text lengths count Unicode
code points; patterns use Go's RE2 syntax. Enum options are unique nonempty
strings. Rules must match the setting type and defaults must satisfy the rules.
Secret defaults are forbidden. URLs must be absolute HTTP(S), without user
credentials or fragments. This syntax check does not authorize destinations,
resolve DNS, or block private addresses.

For `inference` plugins, a setting named `api_key` must be `type: secret` and
a setting named `base_url` must be `type: url`: the web provider flow hardcodes
these names and promises write-only key handling, so the schema layer enforces
the types that make that promise true.

`ValidateSettings` accepts a map of setting names to Go values: strings,
booleans, and `int`, `int64`, or `float64` numbers. Integers must be exact and
within the safe JSON integer range. Text values are bounded to 64 KiB.
Unknown, missing required and invalid values return errors without printing the
values. A valid default satisfies a missing required setting, but the method
does not insert defaults. Call it only on metadata returned by `Parse`.

The helper allow-list is `http`, `log`, `crypto`, `time` and `tcp` (`tcp` only
together with declared sockets, see Channel plugins). Each destination
specifies either `url` or `from_setting`; the latter must refer to a URL
setting. Destinations require the `http` helper. A `raw_secrets` entry names a
secret setting the plugin asks to read. Every other secret setting needs at
least one `secret_bindings` entry naming a declared destination and an HTTP
header (a `socket_secrets` entry also satisfies this; secrets held by a files
`backend` or the OAuth broker are exempt — see below). At call time the core decrypts the bound secrets and injects them into
matching request headers — a plugin passes `{"secret": name, "prefix": ...,
"suffix": ...}` (or `basic_user` for HTTP Basic) as a header value, and the
runtime replaces it only when the binding matches the request's destination
and header. Destination matching, redirects, DNS and network restrictions are
enforced by the egress layer before a request leaves the machine.

A `header_bindings` entry covers headers the plugin could not name in advance
(a user-pasted server configuration, see [MCP adapter](mcp.md#custom-configurations)).
It names a declared **string** setting (`from_setting`) holding a JSON list of
`{"header", "value"}` or `{"header", "secret", "prefix", "suffix", "label"}`
entries, and a declared destination. At call time the core validates the list
(`plugins.ParseHeaderEntries`: legal header names, no duplicates ignoring
case, no control characters, bounded count and size) and turns every entry
that names a secret into a secret binding to that destination — the secret
itself lives in the instance's secret scope under the entry's name, stored
through `plugins.Store.SetInstanceSecrets`, and is injected only into that
header towards that destination. Entries with a plain value need no binding:
plain headers to an approved destination are already allowed. A list that no
longer parses fails the call closed. Adding or changing `header_bindings` in an
upgrade requires the user's approval, and package review shows the row.

## OAuth broker

A plugin may declare an `oauth` block to connect its accounts through the
core's OAuth 2.0 broker instead of a pasted password. The core owns the whole
token lifecycle, so plugin code never sees a credential:

```yaml
oauth:
  authorization_url: "{accounts_url}/oauth/v2/auth"   # {setting} placeholders resolve from instance settings
  token_url: "{accounts_url}/oauth/v2/token"
  scope: "Scope.One Scope.Two"
  pkce: false                                          # true adds a code challenge and verifier
  extra_auth_params: {access_type: "offline"}          # extra consent-URL query parameters
  client_id_setting: client_id                         # declared string setting
  client_secret_setting: client_secret                 # declared secret setting, optional (PKCE clients omit it)
  refresh_token_setting: refresh_token                 # declared secret setting the core stores the refresh token under
```

The plugin never declares where the login code returns. The browser flow:
Settings shows a Connect button and the redirect address to register with the
provider; the core builds the consent URL with that address — the Falco
server's own origin plus the fixed path `/oauth/callback` — a one-time `state`
nonce and a PKCE verifier when declared. The user authorizes at the provider,
the provider redirects the browser back to that address, and the core
exchanges the code at `token_url` through the egress client built from the
instance's approved destinations — the token URL must resolve to one of them.
The refresh token is stored encrypted under
`refresh_token_setting`; the access token lives in a bounded in-memory cache
and is refreshed before expiry. Providers that silently reuse an existing
grant (Zoho, Google) need `prompt: "consent"` in `extra_auth_params`, otherwise
a re-connect can re-issue a token with the old scope set instead of showing
the consent screen where new scopes are granted.

At call time the core substitutes the current access token under the
refresh-token setting's name, so a plain secret binding on that setting
injects the header the plugin asks for. The Zoho Calendar plugin (official
registry), for example, declares a binding on `refresh_token` and sends
`authorization: {secret: "refresh_token", prefix: "Bearer "}`; the header that
leaves the core is `Authorization: Bearer <access token>`. Rules: the
refresh-token setting must carry a secret binding (that is the injection
path), and neither oauth secret setting may appear in `raw_secrets`. Files
plugins cannot declare `oauth`. Adding or changing the `oauth` block in an
upgrade requires the user's approval, and package review shows a row naming
the sign-in host and noting that the login code returns to the Falco server
itself. Declaring a `redirect_uri` is refused: the code returns only to the
server the user is looking at.

The `files` adapter accepts an optional `backend` key that names a registered
host backend, never a plugin or vendor. Files plugins cannot request `http` or
`tcp`, network destinations, socket permissions, secret bindings or raw
secrets. A secret setting is permitted only with a declared backend; the host
keeps its value out of JavaScript. Remote backends use host-owned endpoint
reviews and persisted grants; plugin settings describe the target but do not
approve it or confer network access. See [files](files.md) for the managed
local, WebDAV and read-only SFTP integrations and their limits.

Reading plugins are held to the same rule for a different reason: the
[reading adapter](reading.md) fetches approved addresses itself, so a reading
plugin cannot request `http` or `tcp`, network destinations, socket
permissions, secret or header bindings, raw secrets or OAuth — otherwise it
could read addresses the owner never approved. It parses what the adapter
fetched and keeps the result in its records.

## Provenance

Plugins added by the user must also give `author` (text, up to 100 characters)
and `published` (a quoted `"YYYY-MM-DD"` date). `author_url` (a link to the
author), `repo` (the code) and `licence` are optional; both URLs must be https
with no credentials. Bundled plugins name Rakan Brahedni and
`https://github.com/rb81`. They are shown in the review the user
approves.

## Upgrades

`upgrades` is an optional list of steps that tell the core how an instance's
saved settings move to this version. It is data, not code, so an upgrade cannot
run anything, read secrets or reach the network.

```yaml
upgrades:
  - version: 1.2.0          # the version that introduced this change
    rename: { old_name: new_name }
    set: { region: "eu" }   # text; only used if the setting is not set yet
    remove: [legacy]
```

- Steps are listed in increasing version order and none is newer than the plugin.
- An instance saved at version V gets every step newer than V, in order. Within
  a step the order is rename, then set, then remove.
- Rules touch plain settings only. `set` values are text, read as the type of
  the setting (`"5"` for an integer). Secrets cannot be renamed, set or dropped.
- The result must be valid for the new version, or the instance stays where it is.

## Voice plugins

A plugin with `adapter: voice` declares a `voice:` block: `kind` (`tts`/`stt`),
`runtime` (`browser` or `remote`), `version`, `voices`, `recommended`,
`prepare`, `module`
(sha256, size — the module pin never names a `path`; the module is located by
package file name), `requirements` and `sources` with pinned `files`. A `remote`
voice has no module or sources; it adds `sample_rate`, `tags`, `account_voices`
and `disclosure`
(`sends`, `not_sent`).

A browser plugin may instead declare several engines: `engine_setting` names
the instance setting that picks the engine, and `engines` lists them, each
with its own `id`, `label`, `detail`, `version`, `prepare`, `voices`,
`module`, `requirements` and `sources`. The flat fields and `engines` never
mix, and remote plugins keep the flat shape. See
[voice plugins](voice-plugins.md).

## Channel plugins

A plugin with `adapter: channel` also declares:

- `identifiers`: the address types it handles (`email`, `phone`, `handle`, `id`).
  The first is the default for new contacts.
- `actions` (optional): extra operations that only some providers have. Each has
  `name`, `description`, `class` (`read`, `write` or `send`), `schedulable` and
  `fields` (`name`, `type` of `string`, `integer`, `boolean` or `enum`,
  `description`, `required`, `options`, `max_length`). The adapter turns each one
  into a tool and checks input against the fields; it never interprets them.
- `permissions.sockets`: text connections the plugin may open, each with a
  `name` and the settings that hold its host (`host_setting`, `string`), port
  (`port_setting`, `integer`) and security (`security_setting`, `enum` of
  `tls` or `starttls`). Plain connections are not possible.
  Sockets need the `tcp` helper.
- `permissions.socket_secrets`: secret settings the core may write into a
  socket on the plugin's behalf, after TLS. The plugin never sees them.
- `replies` (optional, channel only): `true` when `send` accepts a `reply_ref`; the
  adapter then offers an `in_reply_to` field (see [channels](channels.md#replies)).
- `attachments` (optional, channel only): `true` when `send` supports typed
  original-file references. The adapter validates and snapshots them; the plugin
  receives metadata and call-scoped transport tokens, not paths or raw bytes.
  Package review discloses this file-sending authority. Adding it in an upgrade
  requires approval.
- `inbound` (optional): lets the plugin receive messages. `scale` lists 2–5
  verdicts, most severe first (`malicious`, `undetermined`, `benign`). `checks`
  is a list of 1–16 short statements the [guardian](guardian.md) compares each
  message against. `quarantine_at` is the verdict (or `all`) at which a message
  is held. `threshold_setting` (optional) names an enum setting so the user can
  choose a stricter level; its options must be scale verdicts or `all`. `watch`
  says the plugin has a `watch` operation. `receive_only` means the plugin never
  sends: it gets no `send` tool.

- `pair_group` (optional): a short name (`email`) shared by plugins that belong
  together, such as the sending and the receiving half of email. After a user adds
  an account, Settings offers the other half. A setting marked `shared: true`
  (for example the login) is copied into that new account; nothing else is. The
  core never treats a group specially: it only drives this offer.

- `calendar_mail` (optional, boolean) and `sender_setting`: the plugin can send
  calendar invitations by email; `sender_setting` names the setting holding the
  address it sends from. Both are required together, and the plugin must list
  `email` in `identifiers`. See [channels](channels.md).

## Cards

`cards` (optional, up to 8; `mcp`, `calendar` and `channel` plugins only)
declares the card templates a plugin ships: `name`
(1–32 lowercase letters, digits, underscores, starting with a letter), `file` (a lowercase `.html` file in
the package), optional `height` (40 to 1600 px) and `description`. See [cards](cards.md).

## Records

`records` (optional, channel, calendar and reading only) declares the collections a plugin
keeps in the record store, and for each field whether it is `content` (searchable by
the agent) or `data` (private, the default). See [plugin records](plugin-records.md).
