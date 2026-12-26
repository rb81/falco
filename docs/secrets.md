# Secret storage

The internal secrets package stores scoped values in SQLite using AES-256-GCM.
Each encryption uses a fresh random 96-bit nonce; the format and the exact
scope and name are authenticated as associated data. A separately stored
32-byte key is generated from the operating system's random source. Random
nonces make collisions unlikely, not impossible. Limit a key to fewer than
2^32 encryptions across its lifetime, including failed writes and the key
check; the package does not enforce this limit.

## Key file and initialization

On Linux, create a service-owned `0700` directory for the key. Call
`Initialize(ctx, db, keyPath)` once for a new secrets schema, and call
`Open(ctx, db, keyPath)` thereafter. The caller owns the database connection.
Initialization creates the key exclusively with mode `0600`, syncs it and its
directory, and creates package-specific tables in a transaction without
changing shared migrations. Reopening checks the key against an authenticated
database marker. It refuses missing, malformed, linked, incorrectly owned or
incorrectly permissioned keys, and an unsafe key directory. The final key
directory component must not be a symlink; its ancestors and the filesystem
must be trusted. Key operations on non-Linux platforms fail with
`ErrUnsupportedPlatform` rather than using weaker checks. Linux deployment
volumes have not been validated.

## Backup and recovery

Initialization never overwrites a key or existing secrets schema. Concurrent
creators do not all succeed; callers must handle errors and reopen only after
the successful initialization completes. An interrupted or failed
initialization can leave a partial or unused key. Stop all callers and inspect
the key and database before recovery; do not delete or replace a key belonging
to an existing store. A missing key is not regenerated on reopen. A backup
must preserve both a consistent database snapshot and its matching key, with
the key protected separately; a database-only backup cannot recover values.
The backup and restore workflow that satisfies this lives in
`internal/backup` (see [backup](backup.md)); this package supplies the strict
key reading (`ReadKeyFile`) it uses, and stores no backup itself.

## API

`Set` adds or replaces a credential, `Delete` removes it, and `Get` returns
plaintext to trusted application code. `ListRefs` lists stored `(scope, name)`
identifiers without decrypting values; pass a scope to filter, or an empty
string for all scopes. `AllValues` decrypts all stored
values for trusted core redaction snapshot assembly (failing closed if any
record fails authentication). `WithTx` returns a view of the store that runs
inside a caller-managed transaction, so secret changes commit or roll back
together with related rows. Scopes are namespaces, **not access
control**: the caller must authorize each operation and ensure credentials are
only supplied to the intended request. UI fields must be write-only when
integrated; this package provides no UI, redaction, request injection or
authorization. Replacing a credential is supported; encryption-key rotation
is not. SQLite, its journals, backups and storage media can retain older
encrypted records after deletion or replacement; secure erasure is not
provided.

## Limits

Secret values are limited to 1 MiB. Scope and name are each limited to 256
bytes of valid UTF-8 with no leading or trailing whitespace and no NUL bytes;
violations are rejected with `ErrInvalid`. SQLite queries return ciphertext to Go
only when it is a blob no larger than 1 MiB plus the 28-byte nonce and tag.
The key-check blob must have its exact expected length. Invalid types and
sizes are rejected before those columns are returned to Go; authentication
still checks the contents. These checks do not bound SQLite's own memory,
database size, or other resource use when opening an untrusted database.

## Threat model

Encryption limits exposure from disclosure of the database without the key.
It does not protect against access to both, a compromised service, privileged
operations or all application vulnerabilities. Authentication detects
changed ciphertext and moves between identities, but cannot detect deletion
or replay of a previously valid value at the same identity, or rollback of the
database and key. Plaintext and keys are present in service memory while in
use; the package does not guarantee their erasure from memory.
