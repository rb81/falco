# Plugin packages

How a user adds a third-party plugin, and what Falco checks first. Code:
`internal/pluginpkg`, `internal/web/plugin_upload.go`.

## Package

A zip with `plugin.js` and, for a browser voice plugin only, `module.js` (files
may sit at the top or in one folder). Card templates declared in `cards:` may be added as `.html` files (32 KiB each);
an undeclared `.html` file is refused. Nothing else is allowed. Limits: zip 8 MiB,
`plugin.js` 1 MiB, `module.js` 4 MiB, 16 entries. Unsafe names, links, nested
folders and size lies are refused.

## Steps

1. `POST /api/plugins/upload` reads the zip and returns a review. Nothing is
   stored; a package with no blocking finding waits in memory for 15 minutes.
2. The user reads it. `DELETE /api/plugins/upload/{token}` discards it.
3. `POST /api/plugins/upload/{token}/confirm` reviews again, then installs.

## Review

- Maker, version, date, licence, repo, digest, files and update notice.
- A permissions table (network, secrets, helpers, sockets, browser module, cards).
- Findings: **block** (cannot install), **warn**, **info**.

Blocked: no `author` or `published`; an official id; the same or an older
version; code that does not load in the sandbox; destinations that are not https
or are local or raw IPs; `eval`, `Function`, `import`, `WebAssembly`,
`constructor` tricks; a `module.js` that does not match the pinned hash; a declared card template that
is missing or fails the card checks.
Warned: `require`, own network APIs, encoded blobs, hosts in strings that the
metadata does not declare, and similar.

## What this does not guarantee

The scan is a lexical check and can be evaded. The real limits are the sandbox
and the declared permissions. The user is responsible for trusting the author.

## Removal

Deleting a third-party plugin removes it, its stored files and its instances.
Logs and audit history stay; `plugin_events` records the install and removal.
Official plugins can be uninstalled but not deleted from Falco; required ones
cannot be uninstalled.
