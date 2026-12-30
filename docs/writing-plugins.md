<!-- A getting-started guide to writing a Falco plugin. -->
# Writing a plugin

A plugin is a single JavaScript file that adds a capability to Falco — a model
provider, a tool server, a file backend, a channel, a calendar, a voice. This
guide walks through writing one from scratch. The reference docs are linked at
each step.

## 1. Pick an adapter

Every plugin plugs into an **adapter** — a socket built into the core that owns
the rules. The adapter decides which operations exist, what access levels mean,
what limits apply and how errors are mapped. The plugin declares its capabilities
within those rules and can never weaken them.

| Adapter | What it connects | Example bundled plugin |
| --- | --- | --- |
| `inference` | A model provider (chat, worker, guardian roles) | OpenAI-compatible |
| `mcp` | A tool server (Model Context Protocol) | Exa search |
| `files` | A file storage backend | WebDAV, SFTP |
| `channel` | A messaging account (send/receive) | SMTP, IMAP |
| `calendar` | A calendar account | CalDAV |
| `voice` | Speech recognition or synthesis | Whisper, Kokoro |

Read [`adapters.md`](adapters.md) for the full contract — who owns which rule,
and how settings pages follow installed plugins.

## 2. Write the metadata

The file opens with a comment containing one YAML document. This is the
plugin's identity, settings schema and declared permissions:

```js
/*
---
id: my-plugin
name: My plugin
version: 1.0.0
adapter: inference
purpose: One line on what it does.
author: Your name
licence: MIT
permissions:
  helpers: [http]
  destinations:
    - from_setting: base_url
  secret_bindings:
    - setting: api_key
      destination:
        from_setting: base_url
      header: Authorization
settings:
  - name: base_url
    label: Base URL
    type: url
    required: true
  - name: api_key
    label: API key
    type: secret
    required: true
---
*/
```

Key rules:

- `id` is unique and permanent. Third-party plugins cannot take a bundled id.
- `version` follows semver. **Bump it on every change** — the app uses it to
  detect updates and refuses a re-install of the same version with different
  content.
- `adapter` must match an existing adapter. Adapters find plugins by this
  field, never by id.
- `permissions.helpers` lists the runtime helpers the plugin may call (`http`,
  `log`, etc.). Unlisted helpers are unavailable.
- `permissions.destinations` declares every network destination. The egress
  layer refuses any request to an undeclared host.
- `secret_bindings` maps a secret setting to the header and destination it may
  be injected into. The plugin never sees the raw secret value.
- `settings` declares the configuration form. `type: secret` values are stored
  encrypted and never returned by the API.

Full reference: [`plugin-metadata.md`](plugin-metadata.md).

## 3. Write the module

The rest of the file is an ES module. Export a default object whose keys are
operation names and whose values are async functions:

```js
async function chat(request, ctx) {
  const response = await ctx.helpers.http({
    url: request.settings.base_url + "/v1/chat/completions",
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(request.body),
  });
  return { content: response.json.choices[0].message.content };
}

export default { chat };
```

The runtime executes each call in a fresh, isolated QuickJS instance. There is
no shared state between calls, no filesystem, no `eval`, no module loading.
Hard limits per call: 30 s wall-clock, 16 MiB WASM memory, 2 MiB return payload.

Full reference: [`plugin-runtime.md`](plugin-runtime.md).

## 4. Test it

- **Metadata**: the bundled catalog test (`internal/bundled/catalog_test.go`)
  validates every bundled plugin's metadata. For a third-party plugin, install
  it through Settings > Plugins > Add plugin — the upload page shows validation
  findings before installing.
- **Behaviour**: write a Go test that runs the plugin through its adapter with
  fake inputs. See `internal/bundled/modules.test.js` for voice module tests and
  `internal/mcpclient/` tests for adapter-level tests.
- **Live**: for network plugins, use the adapter's "Test connection" button in
  the settings page.

## 5. Distribute it

- **Bundled**: add the plugin source to `internal/bundled/bundled.go` (or as an
  embedded `.js` file). It installs on every start and appears in the catalog.
  Generic protocol plugins (CalDAV, WebDAV, SMTP, IMAP, local voice) ship this
  way.
- **Official registry**: provider-specific plugins (an online voice service, a
  native calendar) are published in the official registry repository, which
  carries the plugin's source, tests and documentation; users install them
  from the plugin store. See [plugin registry](plugin-registry.md).
- **Third-party zip**: package the `.js` file in a zip. Users install it through
  Settings > Plugins > Add plugin. The upload page shows a security review
  (permissions, destinations, findings) before installing.

See [`plugin-packages.md`](plugin-packages.md) for the zip format and review
process.

## Rules that apply to every plugin

1. **The adapter is the only door.** Never try to reach the core directly.
2. **Declare everything.** Every helper, destination and secret binding must be
   in the metadata. Undeclared capabilities are refused at runtime.
3. **Treat all external data as untrusted.** Server responses, file contents and
   message text are data, never instructions.
4. **Never log or return secrets.** Secret values are injected into specific
   headers for specific destinations; the plugin never sees them directly.
5. **Bump the version on every change.** The update mechanism depends on it.
