# Plugin registry and instances

`internal/plugins` stores versioned JavaScript plugins, configured instances,
non-secret settings, and coordinates encrypted secrets and fail-closed
known-secret redaction across the core.

## The adapter is the only door

A plugin reaches the core only through its adapter. The adapter fixes the
operations, checks input and output, applies access levels and limits, and maps
errors. Core, adapter, web and app code never name a plugin or a vendor and
find plugins by the `adapter:` field in their metadata, never by id. A feature
only one plugin has is declared by that plugin (name, input schema, risk class)
and passed through the adapter generically. `internal/arch`'s test fails
`go test` if production code (outside `internal/bundled`, the vendored QuickJS
engine and test files) names a bundled plugin or a vendor.
Who owns which rule, and how settings pages follow the installed plugins, is in
[adapters](adapters.md).

## Installation and trust

- `InstallBuiltIn` parses leading YAML front matter via
  [pluginmeta](plugin-metadata.md) without executing JavaScript, stores the
  source with its SHA-256 content digest, and seeds any bundled core skill into
  [skills](skills.md) while preserving existing user preferences.
- Re-installing the same `(id, version)` with a different digest returns
  `ErrConflict`.
- `InstallThirdParty` stores a plugin the user added from a zip (see
  [plugin packages](plugin-packages.md)). A third-party plugin cannot take an
  official id, and an official plugin cannot replace a third-party one.
- Every install records where the plugin came from (`plugin_origins`,
  migration v97): `bundled` (ships with Falco), `registry` (installed from
  the official store) or `user` (added by the user). `built_in` stays the
  coarser official class the origin rules use; the settings page labels the
  source with the finer origin. A `user` or `registry` install never moves an
  installed plugin backwards, and the check runs inside the store lock, so two
  concurrent installs cannot both pass it. "Newest" everywhere means the
  highest semantic version installed (`Latest`), not the most recently written
  row.
- Uninstalling removes the plugin, its instances, plugin-owned files and its
  skill in one transaction. Logs
  and audit records are kept, and `plugin_events` (append-only) records every
  install and removal. Files a plugin keeps on a remote server are not touched.

## Instances, secrets, and redaction

- An instance ID is non-empty, at most 128 bytes, valid UTF-8, and free of
  slashes, whitespace and NUL (`records.ValidInstanceID`): the slash would
  break the content-ref prefix record storage builds from it, so the plugin
  store and `records.Bind` share the one rule and an instance can never exist
  that the other refuses.
- Non-secret settings are validated against the plugin schema and stored in
  `plugin_instances.settings_json`. A name the schema does not declare is refused
  as input. A stored value with an undeclared name, such as an SFTP host-key pin
  that an approval saved, is kept by later updates. Only host code can write one.
- Secret settings (`type: secret`) are stored separately in
  [secrets](secrets.md) under scope `plugin:<instance_id>` and never returned
  in `Instance.Settings`. `Instance.ConfiguredSecrets` lists only setting names.
- Before any new or rotated secret is saved, `Store` validates that all stored
  secrets remain within `redact.Redactor` limits; oversized or excess secrets
  fail closed with `ErrRedactionLimit` without modifying the database.
- `RefreshRedactor` rebuilds the live redactor snapshot from all stored
  secrets and returns the snapshot it built, retrying a bounded number of
  times when a compare-and-swap loses to a newer install. Installs are
  compare-and-swap guarded, so a snapshot a concurrent change installed
  meanwhile is never overwritten by an older rebuild. A build error clears the
  snapshot only when it indicates the secret set itself is unreadable and the
  snapshot is still the one the build started from; a canceled or
  deadline-exceeded build returns the context error and keeps the previous
  snapshot, because a canceled read says nothing about whether the secrets are
  redactable. `RuntimeConfig` freshens the snapshot on each call outside the
  store mutex with a single build attempt: a compare-and-swap loss is success
  there, because phase two reads the live snapshot under the lock anyway, so a
  contention burst can neither fail a call whose snapshot is current nor start
  a retry herd.

## OAuth broker

`internal/plugins/oauth.go` runs the generic OAuth 2.0 broker for any plugin
whose metadata declares an `oauth` block (see
[plugin metadata](plugin-metadata.md#oauth-broker)):

- Consent URLs carry a one-time `state` nonce and optional PKCE; the redirect
  URI is always the server's own origin plus the fixed path `OAuthCallbackPath`
  (`/oauth/callback`), served by the web layer — the login code returns only to
  the Falco server the user is looking at, never to an address a plugin
  declared.
- Codes are exchanged server-side at the token endpoint through an egress
  client built from the instance's approved destinations, when the browser
  arrives back. The refresh runs outside the store mutex under a per-instance
  lock, and the broker's token request has its own short timeout (10 seconds),
  so a slow or hanging provider endpoint stalls only that instance's calls,
  never the whole plugin store.
- The refresh token is stored encrypted under the declared secret setting
  through a secret-only update that changes no other setting, so an edit made
  while the exchange was in flight is never reverted. The access token lives in
  a bounded in-memory cache tied to the hash of the refresh token it was
  derived from, so rotating or reconnecting an account never serves the
  previous account's token; it refreshes before expiry, and a token whose
  lifetime is shorter than the refresh skew is cached only until its real
  expiry.
- Endpoint templates are substituted in a single pass over the original
  template, so a setting value that itself contains braces is inserted verbatim
  and cannot loop.
- `RuntimeConfig` substitutes the current access token under the refresh-token
  setting's name after the JavaScript settings are built, so the plugin's
  ordinary secret binding injects a Bearer header while the short-lived access
  token never appears in the JavaScript settings — it is host-injected into
  the binding header only. The access token is not a stored secret, so the
  shared redactor snapshot cannot know it; the per-call redactor is extended
  with it (`redact.Redactor.With`), so an echo of the token in plugin output
  is still scrubbed.
- If the instance's plugin identity, version, settings, secret names or
  approval change while a refresh runs, `RuntimeConfig` notices when it re-reads
  the instance and plugin under the store lock and rebuilds the config once
  with fresh state, failing with `ErrConflict` if the instance keeps changing.
  Secret values themselves are re-read fresh under the lock rather than
  compared.
- Failures surface as `ErrOAuth`, which adapters map to their authentication
  error.

## Instance changes, access, leases and health

- Creating, updating and deleting an instance changes settings and secrets in
  one transaction. A redactor for the new secret set is built before commit,
  so a change that cannot be redacted is rolled back and the old snapshot stays.
- Adapters with access levels (calendar) store each instance's level in
  `instance_access`. `CreateInstanceInput.Access` sets it (empty means the
  adapter default), `SetAccess` changes it and `Instance.Access` returns it.
  The adapter enforces it; see [calendar](calendar.md) and [channels](channels.md).
- Remote files accounts require a separate host endpoint grant in addition to
  their normal plugin approval. The grant binds the instance and backend to
  the approved plugin digest, canonical endpoint and root, and any required
  peer-identity or server-root confirmations. Changing settings, plugin
  identity/version, approved digest or network permissions invalidates it.
  The files adapter rechecks the grant before creating a backend. See
  [files](files.md) for the owner review flow and backend-specific limits.
- Host operations can hold `AcquireAuthorizationLease(ctx, instanceID)` while
  checking and using one instance's approval. Settings, access, enablement,
  approval and deletion take an exclusive lock for that instance; auxiliary
  endpoint grants use `AcquireAuthorizationChange`. Plugin-wide upgrades and
  uninstall take an exclusive lock for the affected plugin. Locks are always
  acquired in plugin-then-instance order before the store mutex, and unused
  locks are retired after their holders and waiters leave. An active operation
  does not block changes to unrelated instances, including another account of
  the same plugin; upgrading or removing that plugin still waits for all its
  active operations. Callers must release leases after bounded work and must
  not change the affected instance or plugin while holding one. Ordinary
  plugin calls do not acquire a lease. Waiting for either lock honors the
  caller's context; waiting writers have priority over new readers.
- `SetHealth` and `GetHealth` store and read the result of an instance's latest
  connection check (`instance_health`); it goes away with the instance.
  `ClearHealth` retires a prior check. File-account checks record their generic
  result under the authorization lease, and storage invalidates it when the
  account's settings, secrets, enabled state, access, plugin approval or
  endpoint grant changes. Other adapters keep their existing health behavior.
  `BeginHealthCheck` starts an adapter-bound generation and clears prior
  health; `FinishHealthCheck` writes only the current generation, and
  `AbandonHealthCheck` retires a canceled or unsupported check without changing
  a newer result. File tool-policy changes invalidate pending generations;
  no-op tool synchronization does not.
- Plugin rows are immutable: database triggers reject updates, and reject
  deletes except inside `Uninstall` (which holds a `plugin_removal` marker row).

## Upgrading instances

When a newer version of a plugin is installed (bundled, or a newer zip the user
added and reviewed), `UpgradeInstances` moves each
instance and migrates its settings with the plugin's `upgrades` rules (see
[plugin metadata](plugin-metadata.md)). It moves an instance by itself only when the new version
asks for no permission beyond the old one; the approval is then pinned to the
new digest. Adding inbound message receiving, a new or changed `oauth` browser
sign-in declaration, or new `header_bindings` also requires explicit approval,
and so does any added or changed capability declaration: channel `actions`,
`replies`, `identifiers` and `sender_setting`, `reference_models`, new card
templates, a changed voice consent text, or a required secret setting the
instance does not hold yet. A version that changes the plugin's `adapter` or
`backend` never moves an instance at all. If the new version asks for more,
the instance keeps working on its old version. `PendingUpgrade` lists what the update adds in plain words, and
`ApplyUpgrade` moves the instance once the user agrees. The apply is pinned to
the reviewed version: the update page sends the version it showed, and the
store refuses the apply when the waiting update has moved on since (another
tab applied it, or a newer one appeared), so an approval never pins to a plan
the user did not see. This works the same for
every adapter: the model providers, tool servers, calendars and channels pages
all show an **Update** button (`POST /api/instances/{id}/upgrade`), because they
build their rows with `viewOf` (a test enforces this). An instance never
upgrades if the new version drops one of its secrets or the migrated settings
are invalid; `PendingUpgrade.Blocked` then says why and the page shows it, so
nothing stays behind silently. Every plugin upgrades, but only within its own
origin: an official plugin never moves to a user-added one or the reverse. A
newer version with no automatic path is listed as blocked, rather than hidden.
For a user-added plugin the review the user approved when adding the new zip
stands in for the per-instance approval, so unchanged permissions move on
their own and added ones wait.

Updates are shown in four places: an **Update available** pill and an **Update**
button on every instance row, a count pill per plugin in Settings, Plugins, a
warning notice at the top of Settings listing every outdated instance
(`GET /api/updates`), and the error a worker gets when a request needs a newer
version. The update review page (`#/settings/updates/<instance id>`, opened
from any Update or Review button) states the version change and the destinations
or permissions it adds before the user approves.

## Life cycle: install and uninstall

Plugins are installable and removable. `internal/bundled/catalog.go` is the only
place that lists the shipped plugins, whether each is protected, and any seed
instance. At startup `Sync` installs protected plugins, and upgrades optional
ones only if the user already installed them; everything else is offered in
`GET /api/plugins` and installed on request.

- `Protect(id)` marks a default plugin that cannot be uninstalled (`ErrProtected`,
  an `ErrConflict`). Otherwise it behaves like any plugin.
- `Uninstall(ctx, id)` deletes, in one transaction, all instances, all versions,
  and the instances' secrets, then the plugin's skill. It fails with `ErrConflict`
  while a model role still uses one of its instances. After a successful
  uninstall the web handler revokes the instances' tool approvals. Per-tool skill copies are pruned on the
  next tool sync.
- `SetPluginEnabled(ctx, id, on)` and `PluginEnabled` switch a whole plugin. A
  plugin is on unless `plugin_state` says otherwise. The instance query returns
  `Enabled = instance switch AND plugin switch`, so every `inst.Enabled` check
  honours it, while the instance's own switch is left alone and turning the
  plugin on again restores it. Protected plugins cannot be switched off
  (`ErrConflict`); `Uninstall` deletes the state row.
- **Feature plugins** (`instances: false` in metadata, see
  [plugin metadata](plugin-metadata.md)) are installed once with no account
  list. At install the core keeps one hidden instance for the plugin — it
  adopts a single existing instance if there is one, so data survives the
  change, and creates the implicit instance (id = plugin id, not deletable,
  permissions approved) otherwise. `CreateInstance` refuses feature plugins
  (`ErrConflict`). Grants, records, secrets and approvals still attach to the
  hidden instance, so uninstalling removes everything as usual; the plugin
  switch (`SetPluginEnabled`) is the on/off the settings page shows.
- Past conversations, results and logs may still mention the plugin; no code or
  plugin-owned data remains.
- Adapters find plugins by the `adapter` field, never by id. Inference and MCP
  define fixed setting names (`base_url` + `api_key`, `server_url` + `api_key`;
  the URL is required, the key optional); the calendar adapter has none and
  uses the plugin's declared ones.
- `RuntimeConfig` verifies that the instance is enabled and its
  `approved_digest` matches the installed plugin's digest (`ErrUnapproved`
  otherwise), checks explicit opt-in flags for plain HTTP
  (`ApprovedHTTPInsecure`) and private/local addresses (`ApprovedPrivateNet`),
  omits non-`raw_secrets` values from JavaScript settings, and builds a
  [plugin runtime](plugin-runtime.md) call configuration with destination and
  secret-binding grants. It never holds the store mutex across network I/O or
  the redactor rebuild: the OAuth refresh runs first without the lock, and the
  lock is only taken for the final consistent read, which re-reads the instance
  and the plugin and compares plugin identity, version, approval flags,
  settings and secret names against the first read, retrying once with fresh
  state when they changed.
- Non-deletable instances (such as a seeded default instance) reject deletion
  with `ErrConflict`.
