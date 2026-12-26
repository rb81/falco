# Architecture rules

`internal/arch` holds tests that enforce the plugin architecture rules:
**the core never names a plugin or a vendor.** A plugin reaches the core only
through its adapter, and
adapters find plugins by the `adapter` field in their metadata (see
[plugin metadata](plugin-metadata.md) and [plugins](plugins.md)).

## What the test checks

`TestCoreNamesNoPlugin` reads every `.go`, `.js`, `.html` and `.css` file under
`internal`, skipping Go test files (`*_test.go`), and fails on any whole word that is:

- a vendor or service name (such as an AI provider, mail provider or search
  service), or
- the id of a bundled plugin listed in the test's `pluginWords` function that
  is not also an adapter name, or
- the name of a speech model a voice plugin runs — these are part of the same
  hardcoded `vendors` list in the test.

The same file also runs `TestWorkersNeverImportUserInstructions`: the
worker-side packages (`internal/workers`, `internal/runner`,
`internal/workertools`) must not reach `internal/instructions`,
`internal/workspaces` or `internal/voice`, directly or through other packages —
workers never receive user-configured instruction text.

The failure shows the file, line and word.

## Exceptions

- `internal/bundled` (the plugins themselves), `internal/pluginrt/qjs` (the
  vendored script engine) and `internal/arch` are skipped.
- `internal/chatcompletions/codec.go` may say "openai" because it names a wire
  protocol, not a plugin.

To add an exception, add an entry to `allowedFiles` in the test: the file path
as key, the single word it may say as value, and the reason in a comment.
Prefer a generic wording or plugin-declared metadata instead.

## Adapters name pages, not plugins

Settings pages follow adapters: web code may name an adapter (it is core
vocabulary) but never a plugin. A page exists only while a plugin of its adapter
is installed. See [adapters](adapters.md).
