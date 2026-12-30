# Plugin store client

`internal/pluginstore` is the client for the official plugin store: the
listing format shared with `cmd/mkregistry` (see [plugin registry](plugin-registry.md)),
the store's opt-in state, and the fetch-and-cache path for `index.yaml`.
The store is off by default and the app works fully without it.

## Opt-in state

- No row in `plugin_store_state` means the store is off.
- Enabling requires accepting the current terms version
  (`CurrentTermsVersion`): `SetEnabled(true)` fails with `ErrTermsRequired`
  otherwise, and `AcceptTerms` refuses any other version, so stale terms text
  cannot be accepted on the user's behalf. Bump `CurrentTermsVersion` when
  the terms text changes so users re-accept it.
- Disabling never requires terms, and neither action clears the accepted
  version or the cached listing.
- Both tables (`plugin_store_state`, `plugin_store_cache`) are single-row
  tables created by migration v95.

## Fetching and caching

- `BaseURL` is hard-coded; the only approved egress destination is the
  registry host on port 443 (see [outbound HTTPS egress](http-egress.md)), so
  the client can reach nothing else.
- `Client.Index` serves the cached listing while it is fresher than
  `indexTTL` (30 minutes), revalidates with the cached ETag when stale or
  forced, marks the cache fresh again on a 304, and serves a stale cache
  when the network fails — with no cache at all, the fetch error is returned.
- The listing is size-bounded (1 MiB) and parsed with `ParseIndex`. The
  format types (`Index`, `IndexPlugin`, `IndexVersion`, `VersionFile`,
  `FileInfo`) are the same ones `cmd/mkregistry` writes, so the tool and the
  client cannot drift apart.

## HTTP API

`internal/web/store.go` serves the store settings page:

- `GET /api/store` — the opt-in state (`active`, `enabled`, `terms_accepted`,
  both terms versions and the terms text) and, only while active, the cached
  listing. `active` means enabled AND the accepted terms are current, so a
  terms version bump counts as off until re-accepted. The listing entries
  serialize with the same lowercase field names as the index file (`id`,
  `name`, `adapter`, `latest`, `versions`, …) — the format types carry both
  yaml and json tags, and a web test asserts the raw JSON names so the
  browser never sees capitalized Go field names. Each entry also carries the
  installed state of the same plugin id, joined from the plugin store
  (`installed`, `installed_version`, `installed_origin`, and `update` when
  the listing's latest is newer), so the Settings page recognizes what is
  already on this computer instead of offering it as a new install.
- `POST /api/store/enable` with `{"terms_version": ...}` — records acceptance
  of the shown terms and turns the store on; a stale version is refused.
- `POST /api/store/disable` — turns the store off, keeping terms and cache.
- `POST /api/store/refresh` — refetches the listing, ignoring the freshness
  window; requires an active store.

All endpoints answer 501 when the app wired no store client. Adding a
third-party zip is the separate upload flow in `plugin_upload.go`; store
downloads and installs live in `store_download.go`.

The Settings Plugins page has two tabs. Downloaded lists the plugins on this
computer — installed ones and bundled ones not installed yet — with their
source and state, plus the uninstall, delete and zip-upload actions. Plugin
store shows the state above: the turn-on card while off, and while active the
registry listing with each entry's installed state, offering Install for a
plugin that is not on this computer and Update when the listing is newer. The
page reopens on the tab the reader last picked.

## Download, install and removal

- `POST /api/store/download` with `{"id", "version"}` fetches the zip,
  verifies its size and SHA-256 against the listing entry (`ErrIntegrity`
  keeps nothing on mismatch), checks that the package inside declares the
  same id and version the entry names, reviews it and holds it under a
  token. Cached packages are re-verified on every serve, not trusted by
  their recorded hash alone.
- `POST /api/store/install/{token}` re-reviews and installs the plugin as
  official (`plugins.InstallRegistry`), moving instances whose approval
  still applies. The store must still be active: a token issued while the
  store was on stops installing when the store is turned off or the terms
  move on, and works again if re-enabled within the token's lifetime.
- Downloaded zips are cached per id and version (`plugin_store_packages`,
  migration v96), so reinstalls work offline; the cache keeps the newest
  16 packages and evicts older ones. `GET /api/plugins` flags
  plugins with a cached package (`store_package`).
- Removal split: `DELETE /api/plugins/{id}` uninstalls and keeps the cached
  package; `DELETE /api/plugins/{id}?purge=1` also deletes it, so
  reinstalling needs the store. The Downloaded tab offers Uninstall and Delete
  accordingly.
- Installs record their origin (`plugin_origins`, migration v97), so the
  Settings plugin page labels the source honestly: "Plugin store" for
  registry installs, "Ships with Falco" for bundled ones, "Added by you"
  for user uploads. `GET /api/plugins` carries it as `origin`.
- While the store is active, a check at startup and on refresh
  (`pluginstore.CheckUpdates`) installs newer listed versions of installed
  plugins after review; instances move only when the new version asks for no
  new permission (see [plugins](plugins.md)). A version whose `skill` text
  differs from the installed one is never installed automatically — the
  skill text is seeded at install time, before any instance move — and waits
  for the owner's own download and review.
