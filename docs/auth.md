<!-- Describes administrator authentication and its storage requirements. -->
# Administrator authentication core

`internal/auth` is a SQLite-backed core for one administrator. Open the database
with `storage.Open(ctx, path)` before calling `auth.New(db)`. The caller owns
and closes the database. Lock or database errors are returned; a failed setup
can be retried.

Shared migrations create the auth tables and preserve recognized standalone
auth records. `auth.InitSchema(ctx, db)` remains available for an existing
caller-owned connection; it now applies all shared migrations (currently up to
schema version 82; the auth tables are created by the version 5 migration) and
does not configure connection settings. See [storage](storage.md) for schema
compatibility and rollback limits.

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

## HTTP handler

### Endpoints and request checks

After schema initialization, create `auth.NewHTTPHandler(auth.New(db), origin)`.
The origin is an explicit scheme and authority, such as
`http://127.0.0.1:8080` or `https://example.com`. HTTP origins must use
`localhost` or a loopback IP; the constructor rejects any other HTTP origin.
The handler serves `/setup`,
`/login`, `/logout` and `/session`; mounting it under a prefix requires
`http.StripPrefix`. It checks the request Host, whether the connection uses
TLS, and the configured origin. Falco's proxy mode instead uses
`NewProxyHTTPHandler`: it requires an HTTPS origin and accepts plain HTTP
only from a trusted TCP peer. Neither constructor trusts forwarding headers.
See [reverse proxy deployment](web.md#reverse-proxy).

All requests require `X-Falco-Request: 1`. Setup, login and logout are POSTs
requiring the exact `Origin` as well. The handler also applies Go's
`CrossOriginProtection`, returns no CORS permissions and disallows preflight
requests. Setup and login take JSON with exactly one `password` string field;
setup returns 204 without logging in, and login returns 204 with a session
cookie. Malformed UTF-8 and unpaired Unicode surrogate escapes are rejected
rather than silently changing the password. A legacy non-UTF-8 password accepted
by the core cannot be used through this JSON interface. An already initialized
setup returns 409. Errors do not expose storage details. Request bodies for
setup and login are limited to 8,192 bytes.

### Sessions and CSRF

`GET /session` returns `{"csrf_token":"..."}` for a valid cookie, or 401.
The response is not cacheable. Send this session-specific token as
`X-Falco-CSRF` with `POST /logout`; logout checks and revokes that session before
clearing the cookie. CSRF tokens are derived from the session secret and change
with it. Do not log either token. Login creates a new session but does not
revoke other sessions. Other application endpoints are **not** protected by this
handler: their integration needs its own session authorization and CSRF
enforcement for every mutation.

The application embedding this handler can use `CSRFToken(sessionToken)` and
`CookieName(secure)` to check a session and CSRF header on its own endpoints,
and `HasAdministrator` to tell the UI whether first-run setup is needed.
`internal/web` does this for every `/api` route except the auth handler's own
endpoints (setup, login, logout, session) and the setup-state check; logout and
session enforce their own session and CSRF checks. Concurrent setup attempts
yield one success; the others get 409, or 503 when two password operations are
already in progress.

### Cookies and deployment

Cookies are host-only, HttpOnly, SameSite=Strict and scoped to `/`. HTTPS uses
the Secure `__Host-falco_session` cookie; loopback HTTP uses a non-Secure
`falco_session` cookie, which provides no transport encryption. Server-side
expiry remains authoritative. The origin and cookie settings do not secure a
listener by themselves: keep an HTTP backend private, and configure and verify
TLS for remote access. The handler cannot verify listener exposure, certificate
trust or whether a trusted peer actually forwarded a request. Direct non-browser clients
can forge browser headers; same-origin and CSRF checks are not authentication.
Initialize the first admin before allowing untrusted clients to reach setup,
since the first successful setup wins.

### Rate limits

Each handler instance allows at most 10 setup and login requests per fixed
one-minute window, including malformed and successful attempts, and at most
two concurrent password operations; excess work returns 429 or 503 respectively.
The window permits bursts around its boundary and all clients share one budget,
so an attacker can deny service. Limits are in-memory, reset on restart, are not
coordinated across instances and do not cover direct store calls. Run a single
handler instance or add coordinated limits at integration. Configure server
header limits, timeouts, connection limits and deployment-level abuse controls;
this handler does not bound the number of open HTTP connections or slow bodies.

Password reset, account recovery, automatic session cleanup, secret encryption,
and a user interface are not provided. NIST's compromised/common-password
blocklist and recommended Unicode normalization are not implemented; the
minimum length alone does not make this package NIST-compliant.
