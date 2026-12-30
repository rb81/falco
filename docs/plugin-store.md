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
