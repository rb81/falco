---
applyTo: "internal/plugins/**,internal/pluginmeta/**,internal/pluginpkg/**,internal/pluginrt/**,internal/bundled/**,internal/calendar/**,internal/channel/**,internal/inference/**,internal/mcpclient/**,internal/voice/**,internal/web/adapters*.go,internal/app/adapters*.go"
---
Before changing anything here, read `docs/adapters.md` (the rules), then `docs/plugins.md` and `docs/plugin-metadata.md`.

- The adapter is the only door between a plugin and the core. It owns the rules: fixed operations, checks, access levels, limits, error mapping.
- Core, adapter, web and app code never name a plugin or a vendor. Find plugins by the `adapter:` field in their metadata, never by id (`internal/arch` enforces this).
- A plugin cannot weaken its adapter. The adapter validates and gates what a plugin declares but never interprets plugin-specific fields.
- A new adapter is a core change and must list its settings page (`adapterPages` in `internal/web/adapters.go`).
- Do not search or edit `internal/pluginrt/qjs/` (the vendored script engine).
- Check with `go test ./internal/arch` and the tests of the packages you changed.
