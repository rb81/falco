<!-- The rules between an adapter and its plugins, and how settings pages follow them. -->
# Adapters and plugins

An **adapter** is a socket built into the core. A **plugin** is a device that
plugs into it. Each side has its own job, and neither may do the other's.

## Who owns what

| | The adapter decides | The plugin decides |
|---|---|---|
| Rules | Which metadata blocks a plugin may or must declare, the access levels, limits, checks and error messages | Nothing about the rules. It can only meet them |
| Capabilities | The fixed operations the agent can call and their risk class | Which of the allowed capabilities it has, and any extra feature it declares (name, input schema, risk class) |
| Requirements | What every plugin of the kind needs (for example a way to be checked) | Its own: settings, secrets, network destinations, permissions |
| Settings page | Title, icon, introduction, layout, notices, and the fields every instance has (name, on/off, access level) | The fields of its own form (label, help, type, presets) |
| Wording | All text about the page and its notices | Only text about itself: name, purpose, labels, help |

## The rules

1. **No plugin, no page.** A settings page exists only while at least one
   plugin of its adapter is installed. Removing the last one removes the page.
   The two required plugins (model providers and tool servers) install on every
   start, so those two pages are always there.
2. **Nothing is named.** Web and app code name adapters, never plugins. The page
   for an adapter is found by the `adapter:` field in plugin metadata
   (`internal/arch` enforces this).
3. **The plugin cannot weaken the adapter.** A plugin cannot add access levels,
   raise its own, skip a check, or add a notice or page text. What a plugin
   declares is shown as plain text.
4. **The adapter cannot interpret the plugin.** It validates and gates what a
   plugin declares and passes it on. It never reads meaning into plugin-specific
   fields.
5. **Notices come from the adapter.** A notice is built from live state, such as
   "no guardian model is set". It has an id, a level (`info` or `warn`), a title,
   text and an optional link that points inside the app. It may be about the
   whole page or about one plugin (shown inside that plugin's section). It goes
   away when its cause is fixed.
6. **A new adapter is a core change.** It must list its page (`adapterPages` in
   `internal/web/adapters.go`); a test fails if it does not. If its page can be
   an account list, it needs no browser code: the form is built from the
   plugin's declared settings.

## How it works

`GET /api/adapters` returns one entry for each adapter that has an installed
plugin (the voice page also needs the voice service running), in sidebar order:

```json
{ "adapters": [ {
    "adapter": "channel", "id": "channels", "title": "Channels", "icon": "mail",
    "lede": "…", "layout": "accounts", "raw": "/api/channels", "plugins": 2,
    "noun": "channel", "grouped": true,
    "notices": [ { "id": "guardian-…", "level": "warn", "title": "…", "text": "…",
                   "plugin": "…", "link": { "label": "…", "href": "#/settings/models" } } ]
} ] }
```

The browser draws the settings rail in three groups: **Agent** (core choices),
**Connections** (one tab per entry above) and **System** (plugins, usage,
search index, backup, advanced). It draws each page by its `layout`:

- `accounts`: the generic account list for `/api/<id>`, with a section per
  plugin when `grouped`.
- `providers`, `tools`, `voice`: pages that need their own drawing.
- `storage`: the file-accounts page, an account list that needs its own
  drawing, like `providers`.
- `reading`: the feature-page layout for feature plugins (`instances: false`):
  one plugin, no account list — the plugin's switch and its own data (the web
  scraper's approved addresses). Feature pages are drawn by their own builder,
  like `voice`.

Installing or removing a plugin redraws the sidebar at once. A link to a page
that no longer exists opens the first tab.

Per-instance access levels are the adapter's (see
[plugin metadata](plugin-metadata.md)); the plugin's form and presets are
the plugin's.
