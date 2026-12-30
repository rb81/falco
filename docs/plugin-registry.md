# Plugin registry

The official plugin registry is a separate repository that holds publishable
plugin packages: the store a Falco app can optionally connect to for
downloading and installing plugins. `cmd/mkregistry` builds and checks it;
this page describes the repository layout and what the build guarantees.

## Layout

- `plugins/<id>/src/` — the plugin source: `plugin.js` with its YAML front
  matter, optionally `module.js` (flat browser voice plugins),
  `module-<engine>.js` (one per engine of a multi-engine voice plugin) and
  `.html` card templates. This is the only hand-edited code; the directory
  name must equal the front matter `id`.
- `plugins/<id>/README.md` — the public description of the plugin.
- `plugins/<id>/versions/<version>/` — generated and immutable once
  published: `plugin.zip`, `plugin.yaml` and a `src/` snapshot for viewing.
- `plugins/<id>/plugin.zip` and `plugin.yaml` — generated mirrors of the
  latest version.
- `index.yaml` — the generated listing of every plugin and version, with
  hashes and download URLs relative to the registry base URL.

## Building and checking

From the falco repository, with `-root` pointing at the registry checkout:

    go run ./cmd/mkregistry -root ../falco-plugins          # write generated files
    go run ./cmd/mkregistry -root ../falco-plugins -check   # fail if anything is stale

Adding or updating a plugin: edit `src/`, bump `version:` (and `published:`)
in the front matter, run the build, review the generated changes and commit.
Published versions are immutable — changing source under a published version
fails the build, so bump the version instead. A candidate older than the
latest published version is refused too.

## Bundled copies

Every first-party plugin's source originates in this registry repository.
Falco still ships the bundled set inside the binary, but the copies in its
`internal/bundled/` are synced snapshots, not origins: `cmd/syncplugins`
(from the falco repository) copies each bundled plugin's `src/` into
`internal/bundled/` and pins the registry commit in
`internal/bundled/sources.txt`. CI re-runs the check with `-check` against
the registry's latest commit, so a source commit without a sync fails and
the two repositories cannot drift silently. Editing a bundled
plugin means editing it here, committing, then re-running the sync in falco:

    go run ./cmd/syncplugins -root ../falco-plugins          # sync the copies
    go run ./cmd/syncplugins -root ../falco-plugins -check   # fail if copies drift

The registry-only plugins (those Falco does not bundle) are simply absent
from the manifest's plugin list; the sync prints a note naming them so a new
plugin is a conscious choice. The sync only copies package file names
(`plugin.js`, `module.js`, `module-<engine>.js`, `.html` card templates — the
same allowlist the registry build enforces) and only files committed in the
registry checkout, so a gitignored or untracked file cannot ride along under
a pin that does not contain it. The `-check` mode also fails on any
non-Go file in `internal/bundled/` outside the synced set, and a test in
`internal/bundled` fails if a synced file is not wired into a `//go:embed`
directive.

## What the build guarantees

- The front matter is parsed by `internal/pluginmeta`, the same parser the
  client uses, so the registry cannot publish metadata Falco would reject.
- The plugin is loaded in the sandbox (`internal/pluginrt.CheckSource`), and a
  browser voice module is loaded the way the voice frame loads it and checked
  against the kind its metadata declares (`internal/pluginrt.CheckModule`).
- The packed zip goes through the full `internal/pluginpkg` review; any
  blocking finding fails the build and warnings are printed for the publisher.
- Zips are built deterministically for a given Go toolchain (sorted entries,
  fixed timestamps and permissions). Immutability is checked on source
  content — the `plugin.js` digest and every packaged file's hash — not on
  zip bytes, because compression output differs between Go versions; a
  rebuild on another machine or toolchain therefore does not false-positive.
- On every run, each published artifact is verified against the hashes
  recorded in its `plugin.yaml`, so a corrupted or hand-edited file fails
  the build and `-check`. The verification is cross-checked, not just
  hash-matched: the version directory name must equal the `version:` in its
  `plugin.yaml` and be a semantic version, the zip must open as a package
  declaring the same id and version, the `plugin.js` inside the zip and in
  the `src/` snapshot must both hash to the recorded `digest:`, and the
  snapshot must contain exactly the files `plugin.yaml` lists — no more, no
  less. A plugin directory with neither `src/plugin.js` nor published
  versions fails the build with a naming error instead of silently
  disappearing from the index.

## index.yaml

`index.yaml` lists every plugin with its latest version and every published
version. Each version entry carries the SHA-256 of `plugin.js` (the digest the
Falco store pins), the SHA-256 and size of the zip, the publishing date and a
`url` relative to the registry base URL, so the same index works from any
host. The plugin-level fields (name, adapter, purpose, author, licence) come
from the latest version. The client verifies a downloaded zip against these
hashes before showing its review. The format types live in
`internal/pluginstore`, shared with the client that reads them (see
[plugin store client](plugin-store.md)).
