# Plugin registry and instances

`internal/plugins` stores versioned JavaScript plugins, configured instances,
non-secret settings, and coordinates encrypted secrets and fail-closed
known-secret redaction across the core.

## Installation and trust

- `InstallBuiltIn` parses leading YAML front matter via
  [pluginmeta](plugin-metadata.md) without executing JavaScript, stores the
  source with its SHA-256 content digest, and seeds any bundled core skill into
  [skills](skills.md) while preserving existing user preferences.
- Re-installing the same `(id, version)` with a different digest returns
  `ErrConflict`.
- `InstallThirdParty` returns `ErrThirdPartyDisabled`; unbundled third-party
  plugins remain unavailable.

## Instances, secrets, and redaction

- Non-secret settings are validated against the plugin schema and stored in
  `plugin_instances.settings_json`.
- Secret settings (`type: secret`) are stored separately in
  [secrets](secrets.md) under scope `plugin:<instance_id>` and never returned
  in `Instance.Settings`. `Instance.ConfiguredSecrets` lists only setting names.
- Before any new or rotated secret is saved, `Store` validates that all stored
  secrets remain within `redact.Redactor` limits; oversized or excess secrets
  fail closed with `ErrRedactionLimit` without modifying the database.
- `RefreshRedactor` decrypts all stored secrets and atomically replaces the
  `LiveRedactor` snapshot. If it fails, the snapshot is cleared so consumers
  fail closed rather than use a stale one.
- Creating, updating and deleting an instance changes settings and secrets in
  one transaction. A redactor for the new secret set is built before commit,
  so a change that cannot be redacted is rolled back and the old snapshot stays.
- Adapters with access levels (calendar) store each instance's level in
  `instance_access`. `CreateInstanceInput.Access` sets it (empty means the
  adapter default), `SetAccess` changes it and `Instance.Access` returns it.
  The adapter enforces it; see [calendar](calendar.md).
- `SetHealth` and `GetHealth` store and read the result of an instance's latest
  connection check (`instance_health`); it goes away with the instance.
- Plugin rows are immutable: database triggers reject updates and deletes.
- `RuntimeConfig` verifies that the instance is enabled and its
  `approved_digest` matches the installed plugin's digest (`ErrUnapproved`
  otherwise), checks explicit opt-in flags for plain HTTP
  (`ApprovedHTTPInsecure`) and private/local addresses (`ApprovedPrivateNet`),
  omits non-`raw_secrets` values from JavaScript settings, and builds a
  [plugin runtime](plugin-runtime.md) call configuration with destination and
  secret-binding grants.
- Non-deletable instances (such as a seeded default instance) reject deletion
  with `ErrConflict`.
