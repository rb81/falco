# Administrator authentication core

`internal/auth` is a standalone SQLite-backed core for one administrator.
Call `auth.InitSchema(ctx, db)` explicitly before using `auth.New(db)`. Schema
creation is transactional and repeatable and does not change
`PRAGMA user_version`; it must be incorporated into the shared migration
system before application integration. It assumes its table names are not
already used by another schema. The caller owns the database and must configure
SQLite connection and busy-timeout settings. Lock or database errors are
returned to the caller; a failed setup can be retried.

The package requires `golang.org/x/crypto` v0.61.0, including its Argon2
implementation; integrating that version also requires `golang.org/x/sys`
v0.51.0 or later.

`Setup` creates the administrator once, using a database-enforced singleton
insert. Concurrent callers cannot replace the winning password. Passwords are
accepted exactly as supplied, without normalization. New passwords must be valid
UTF-8, at least 15 Unicode code points and at most 1,024 bytes; all 64-character
Unicode passwords fit within that limit. This minimum follows
[NIST SP 800-63B](https://pages.nist.gov/800-63-4/sp800-63b/authenticators/#passwordver)
for single-factor passwords. Different Unicode representations of the same
text are treated as different passwords.

The database stores a random 16-byte
salt and a 32-byte Argon2id hash in a versioned encoding. The current fixed
parameters are 64 MiB, three passes and four lanes, following the lower-memory
recommendation in [RFC 9106](https://www.rfc-editor.org/rfc/rfc9106.html#section-4)
and the [Go Argon2 documentation](https://pkg.go.dev/golang.org/x/crypto/argon2).
For comparison, [OWASP](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html)
recommends at least 19 MiB, two passes and one lane.
Unexpected hash formats and parameters are rejected instead of being executed.
Changing these parameters later requires explicitly supporting existing hashes.

`Login` verifies the password and returns a random 32-byte bearer token encoded
as unpadded URL-safe base64. Only its SHA-256 digest and expiry are stored.
Sessions expire after 24 hours, remain valid across restarts until expiry or
revocation, and can be checked with `CheckSession` and removed with
`RevokeSession`. Expired rows are not automatically deleted. Keep tokens out of
logs and protect the database and backups. These sessions do not protect against
an attacker who can modify the database or control the host.

This package does not provide HTTP endpoints, cookies, CSRF protection, login
throttling, password reset, account recovery, automatic session cleanup, secret
encryption or a user interface. It is not a complete web authentication system.
Before any HTTP exposure, integration must add login and setup throttling,
resource limits, secure cookie handling, CSRF defenses and appropriate transport
security. Default network binding should be loopback; remote access requires an
explicit TLS-protected deployment. NIST's compromised/common-password blocklist
and recommended Unicode normalization are not implemented; the minimum length
alone does not make this package NIST-compliant.
