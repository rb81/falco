# Plugin packages

How a user adds a third-party plugin, and what Falco checks first. Code:
`internal/pluginpkg`, `internal/web/plugin_upload.go`.

## Package

A zip with `plugin.js` and, for a browser voice plugin only, `module.js` (or
one `module-<engine>.js` per engine for a multi-engine plugin; files
may sit at the top or in one folder). Card templates declared in `cards:` may be added as `.html` files (32 KiB each);
an undeclared `.html` file is refused. Nothing else is allowed. Limits: zip 8 MiB,
`plugin.js` 1 MiB, `module.js` 4 MiB, 16 entries. Unsafe names, links, nested
folders and size lies are refused.

## Steps

1. `POST /api/plugins/upload` reads the zip and returns a review. Nothing is
   stored; a package with no blocking finding waits in memory for 15 minutes.
2. The user reads it. `DELETE /api/plugins/upload/{token}` discards it.
3. `POST /api/plugins/upload/{token}/confirm` reviews again, then installs.
   The install stores every file the review checked — the flat module, each
   engine's `module-<engine>.js` and the card templates — through one shared
   mapping (`Package.InstallFiles`, also used by the store download and update
   paths), and refuses the plugin when a pinned voice module is missing or does
   not match its size and SHA-256.

## Review

- Maker, version, date, licence, repo, digest (the SHA-256 fingerprint of
  `plugin.js`), files and update notice.
- A permissions table (network, secrets and raw secrets, helpers, sockets,
  OAuth sign-in, model downloads, browser module, cards, records).
- Findings: **block** (cannot install), **warn**, **info**.

Blocked:

- no `author` or `published`; an official id;
- the same code, an older version, or the same version number with different
  code;
- code that does not load in the sandbox;
- destinations that are not https or are local or raw IPs (a trailing DNS
  root dot and shorthand address forms such as `127.1` or `0x7f.1` do not
  dodge the screen);
- `eval`, `Function`, `import`, `WebAssembly`, `constructor` tricks;
- a browser voice plugin with no `module.js`, a `module.js` on any other
  plugin, or a `module.js` whose size or SHA-256 does not match the metadata's
  pin;
- a declared card template that is missing or fails the card checks.

Warned: `require`, own network APIs, encoded blobs, hosts in strings that the
metadata does not declare (hosts that can never resolve, such as the
`frame.invalid` placeholder voice modules use, are not reported), a `url`
setting default or preset value whose host the fixed-destination screen would
refuse (not blocked: the user edits the value and the egress layer vetoes
private addresses at dial time), a voice
module that does not load the way the voice frame loads it or does not
register the kind its metadata declares, and similar.

## What this does not guarantee

The scan is a lexical check and can be evaded. The real limits are the sandbox
and the declared permissions. The user is responsible for trusting the author.

## Removal

Deleting a third-party plugin removes it, its stored files and its instances.
Logs and audit history stay; `plugin_events` records the install and removal.
Official plugins ship with Falco: uninstalling one removes it and its accounts,
but it stays in the catalog and can be installed again. Required plugins (part
of the default setup) cannot be uninstalled.
