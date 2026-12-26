# SFTP transport foundation

`internal/filesftp` establishes one approved SSH connection and opens only
SFTP subsystems on it. It does not expose `ssh.Client`, `sftp.Client`, a socket,
shell or forwarding API. Trusted Go code supplies an exact host, port,
configured remote path, SHA-256 host-key fingerprint and password credential
through `ApproveEndpoint` and `Connect`. The app registers the bounded files
wrapper with fixed SFTP operations: list, read and search; replace, move and
delete after explicit acceptance of non-atomic mutation risk; and text-file
creation after a separate exclusive-create confirmation. The bundled
`sftp-files` plugin exports only `list_files`, `read_file` and `search_files`;
agent mutation calls additionally require a plugin that exports them (the
wrapper and app registry support the full set). The owner Files view
supports approved browsing and binary downloads. The backend also provides
host-only owner upload and move-to-root hooks; they require the grants and
version checks described below.

## Connection and host-key pinning

The host-key callback checks the endpoint and fingerprint during SSH key
exchange, before password authentication. A mismatch fails closed with
`ErrHostKeyMismatch`. Each connection resolves the approved hostname once,
rejects the whole DNS result if any address is unsafe, and dials only the
validated IPs. Private and loopback addresses require explicit approval;
link-local and scoped addresses are rejected. The DNS classification is a
conservative fixed list, not a live registry. DNS is repeated on each new
connection, and no proxy, shell, forwarding, or alternate transport is used.

Before creating an endpoint approval, trusted setup must explicitly call
`ConfirmServerEnforcedAccountRoot(host, port, accountRoot)` after verifying
out of band that the SFTP account is jailed to that account root. The returned
approval is tied to that host, port and SFTP-visible root; `ApproveEndpoint`
requires it and rejects configured paths outside it. This is an operator
assertion, not a server capability check: the client cannot determine whether
the server actually enforces that boundary. The account jail is the security
boundary. `Connect` checks that the account-root and configured paths are
canonical directories, but this does not prove a jail exists.

## Account settings and trust on first use

In the app, SFTP account settings are server host, port (blank means 22), a
starting folder (blank means `/`), username and password. There is no separate
account-root or host-key field. A pasted `sftp://` or `ssh://` prefix or
trailing path in the host is dropped; a username or port in the host is refused
with a reason.
The owner's typed address is treated as approved for private networks, and
saving an account connects it (see [File accounts](files.md)).

**Trust on first use.** Testing a new account with no saved pin reads the
server's `SHA256:...` fingerprint (key exchange only, no login) and asks the
owner to confirm it, together with the non-atomic mutation notice. The
confirmed value is checked again against the live key and saved as the pin
when the account connects. The pin is stored with the account's settings but is
not a settings field: the validator refuses a `host_key_sha256` in a create or
edit request. Deleting the account removes the pin.

A saved pin never changes on its own: when the server key differs from the
saved pin, every check and review fails with a message that asks the owner to
check the server and remove and re-add the account.

Fetch and review checks use the same 15-second ceiling and the same DNS and
private-network rules as connections. Their failures map to fixed categories:
unreachable, timeout, login rejected, unsupported settings, address not
allowed, and identity mismatch (`files.ErrPeer*`). Remote text is never
returned or logged. In addition to
endpoint approval, the app requires explicit acceptance of the non-atomic
mutation warning before replace, move or delete tools become available at the
account's configured access level. Text-file creation has its own optional
confirmation and access-level check. Owner binary upload requires the
mutation-risk grant, a separate create-only confirmation and the independently
verified exclusive-create capability.

## Path scope and session operations

The configured remote path is only a starting path and a lexical scope for
requests; it is **not** an app-enforced security boundary. Relative paths
reject absolute paths, `..`, malformed UTF-8, control characters, and
overlong components. Observed symlinks are refused, but checking a path and
then using it is not race-free. A symlink or concurrent server-side change may
reach another path inside the account jail. Do not rely on this package to
confine an SFTP account to the configured subdirectory.

`Session.Stat` returns metadata for a regular file or directory.
`Session.ReadRange` returns at most 1 MiB and an exact next offset.
`Session.WriteFile` creates or replaces a regular file with at most 16 MiB of caller-owned
bytes. A missing leaf uses `CREATE|EXCL`, refusing a destination that appears
after inspection rather than following it. An existing leaf uses `OPEN|TRUNC`
without `CREATE`, so a deleted target is not silently recreated. Existing-file
replacement still has the documented symlink and concurrent-writer race.
Writes truncate an existing target before transferring; an interrupted write
can leave a partial file. New-file permissions follow the server's SFTP
defaults and umask. `Session.Mkdir` creates one directory.
`Session.ReplaceFile` requires a regular file to exist and uses standard
`OPEN|TRUNC` semantics without creating a missing path. It does not provide an
atomic compare-and-swap; after the open request, a transfer or response failure
returns `ErrMutationOutcomeUnknown`.
`Session.CreateFile` uses SFTP v3 `SSH_FXF_CREAT|SSH_FXF_EXCL`, accepts at most
16 MiB, and never performs a destination preflight. It relies on the server
honoring the protocol requirement to fail if the path already exists.
`ErrCreateOutcomeUnknown` means exclusive open may have succeeded but a
transfer or completion response was not confirmed; the target may be partial.
The method deliberately does not try to remove it, because a path-based cleanup
could delete a different actor's replacement. SFTP v3 servers may report an
already-existing destination only as a generic failure; that case is also
reported as `ErrCreateOutcomeUnknown`, not treated as success.
`Session.RemoveFile` removes only a regular file. A lost response after a
remove request returns `ErrMutationOutcomeUnknown`.
`Session.RemoveEmptyDirectory` never recurses. `Session.Rename` uses the
standard SFTP `RENAME` request after checking that the source is a
regular file and the destination is absent. Those path checks are not atomic:
a concurrent destination creation can still be overwritten on servers whose
standard rename replaces existing files. A lost response returns
`ErrMutationOutcomeUnknown`; the operation is not retried.

`Session.ListDirectory` returns sorted metadata for direct children. It omits
`.` and `..`, rejects symbolic links and special files, and validates every
returned name as one allowed path component. The listing subsystem's inbound
SFTP stream is capped at `MaxDirectoryListingBytes` (1 MiB) and
`MaxDirectoryListingPackets` (128), including the subsystem version response.
The reader checks each packet length before handing its header to the SFTP
library, so an over-budget packet body is not allocated by the library. It
uses the exported `NewClientPipe` API and standard SFTP frame format; it does
not access unsafe or unexported library internals. If either limit is exceeded,
the method returns `ErrDirectoryListingTooLarge`, returns no partial entries,
and closes the SSH connection. The operation opens one additional SFTP-only
subsystem on the existing SSH connection; servers that refuse multiple SFTP
subsystems will fail the listing rather than fall back to an unbounded read.

The wrapper uses `pkg/sftp` v1.13.13's standard `Client.Rename`; it never calls
the replacement-oriented `PosixRename` extension. It rejects a destination
already present during its preflight. This reduces ordinary accidental
overwrites but is not atomic: an intervening actor can create the destination,
and server implementations differ on standard-rename replacement behavior.
SFTP has no portable conditional rename, replace or delete operation. The
owner must be warned that version checks are pre-operation checks only and may
race with another writer; the backend makes no atomicity guarantee.

Each SFTP operation is serialized and has a 30-second ceiling. Cancellation
closes the SSH transport and makes that session unusable. Connection setup has
a 15-second ceiling. SFTP data-request payloads are limited to 32 KiB and
per-file request concurrency to four. The selected library's
`ReadDirContext` accumulates entries until the server ends the directory; the
bounded subsystem reader limits the complete SFTP response stream before that
accumulation can exceed its byte or packet budget. The official v2 client's
[v2.0.0-alpha2 API](https://pkg.go.dev/github.com/pkg/sftp/v2@v2.0.0-alpha2)
also has a paged `Dir.ReadDirContext(ctx, n)` method, but remains alpha; this
implementation uses the stable v1 client with a public `NewClientPipe`
boundary instead. Recursive delete is not exposed.
The session reports the configured path via `ConfiguredPath`; that value must
not be presented as the server jail.

The package accepts password authentication only. Private-key authentication,
pin rotation, continuation for oversized directories, streaming transfers and
conditional atomic mutations remain unsupported.
The app supplies the approved endpoint, password credential, target-review
flow and backend wiring. The optional owner hooks below are host-only
integration points; they are not plugin operations.
Credentials must remain in trusted Go code; this package never returns or logs
them. Upstream SFTP errors can include remote path details; the files wrapper
maps operation failures to fixed backend errors and never forwards raw remote
text to a plugin or model.

## Files backend wrapper

`NewBackendFactory` returns a `files.BackendFactory` for host integration. The
app's SFTP factory reconstructs an `EndpointApproval` from the current
host target grant and account settings, then supplies a host-owned
`CredentialProvider` for the stored password. The provider returns a fresh
password byte slice, which the wrapper clears after connection setup; plugin
code does not receive settings or secrets. For standalone integrations, create
an `EndpointApproval` using `ConfirmServerEnforcedAccountRoot` and
`ApproveEndpoint`, then wrap it with `NewApprovedEndpoint` and a trusted
credential provider. The factory maps exact files-instance IDs to these
approved endpoint capabilities and ignores `BackendConfig.Settings` and
`BackendConfig.Secrets`.

The app registers the fixed list/read/search and mutation operations for SFTP.
`TargetPolicy` marks `TargetSpec.NonAtomicMutations` true; the endpoint review
shows a risk notice and requires explicit owner acceptance before replace,
move and delete tools become available at the account's configured access
level. `NewBackendFactory` enables those
operations only when the current `BackendConfig.TargetApproval` matches the
bound endpoint, jail, pin and private-network decision, and has
`NonAtomicMutationsAccepted: true`. Without that persisted host approval,
`Execute` returns `ErrMutationConsentRequired` before asking for credentials.
This acknowledgement is an authorization gate, not a server-side
conditional-write capability. Standalone integrations can use
`SFTPMutationWarning` when presenting the same risk.

The wrapper uses only resolved, instance-bound locators from
`BackendRequest.References`. It supports `list_files`, `search_files`,
`read_file`, and the separately gated mutations described below; JSON results
are capped at 256 KiB. Listing cursors are opaque indices bound to a metadata
snapshot. A subsequent page fails if the observed directory metadata changed.
Search is limited to 10,000 entries, 64 directories, depth 32, and 1 MiB of
matched locator metadata; an over-budget or partially unreadable traversal
fails without returning partial results. Each individual SFTP directory
response retains the 1 MiB and 128 packet limits above. List and search skip a
remote entry whose name the files adapter cannot accept (for example a colon,
a trailing dot or space, or a bidi override) instead of failing the whole
page; such entries stay invisible, and anything that could escape the
configured root still fails closed in the listing layer.

Read pages are limited by the files adapter to 16 KiB. The wrapper computes a
SHA-256 content version before and after each page, reading at most 50 MiB per
hash and respecting the call context. A changed content hash or metadata
fingerprint rejects the page. SFTP does not provide an atomic file snapshot, so
this detects ordinary concurrent changes but cannot guarantee consistency
against a server that mutates and restores content during the operation.

The backend also implements the optional
`DownloadBinary(ctx, relativePath, expectedVersion)` hook used by the app's
owner-only file download service. It is not part of `files.Backend`, is not
reachable through the plugin bridge, and returns raw bytes only to trusted
host code holding the backend. An empty `expectedVersion` returns the bounded
file without a version check. A non-empty value must use the wrapper's
`sha256_` plus unpadded URL-safe Base64 SHA-256 token format; the hook compares
it with the bytes read and returns `ErrMutationVersionConflict` with no data
when they do not match. Unsupported token formats return
`ErrBinaryVersionUnsupported`. The app can pass the version bound to its
owner reference rather than clearing it. The path is validated before
credentials are requested, and the operation uses the same pinned endpoint and
server-enforced account jail as the other backend calls.

The hook opens the remote file once, checks metadata through that open handle,
reads the entire file through that same handle and checks handle metadata again.
It returns at most `MaxTransferBytes` (16 MiB); oversized files fail with
`ErrTooLarge` without returning partial bytes. This single-open behavior avoids
reopening a path between metadata and data reads. Version matching ensures the
returned byte sequence hashes to the expected token, but the operation is not
an atomic snapshot: a server may change file contents during the read without
a detectable metadata change. Cancellation closes the SFTP session. The hook
adds no upload or mutation capability by itself.

## Host-only owner mutation hooks

The backend exposes optional owner hooks outside `files.Backend` and the
plugin bridge:

```go
CreateBinary(ctx context.Context, parent, name string, data []byte) (string, error)
MoveBinary(ctx context.Context, sourceLocator, name, expectedVersion string) error
```

`sourceLocator` and `parent` must come from host-resolved, instance-bound
references; these methods validate them as configured-root-relative paths and
never accept an endpoint or absolute path. An empty move name preserves the
source basename. The move destination is the configured root.

The factory returns a backend with `MoveBinary` only when its current matching
`TargetApproval` accepts non-atomic mutations. It exposes `CreateBinary` only
when that risk is accepted, the current target grant also accepts create-only
writes, and the endpoint capability includes a matching
`ExclusiveCreateApproval`. Hosts can detect current capability availability
by interface assertion: risk consent enables `MoveBinary`; all three create
conditions enable `CreateBinary`. Without the required grant, the optional
method is absent rather than advertised and rejected later.

`CreateBinary` accepts one validated filename under the approved root or a
resolved parent folder, with data capped at `MaxCreateBytes` (16 MiB). It uses
SFTP `CREATE|EXCL` without a destination preflight and returns a SHA-256
content version only after checking the created file's size and bytes. A
duplicate request may return `os.ErrExist` when the server identifies that
condition, or `ErrCreateOutcomeUnknown` when SFTP v3 reports only a generic
failure. A lost response or failed verification returns
`ErrCreateOutcomeUnknown`; a partial file may remain. The hook does not retry
or remove it, since path-based cleanup could delete another actor's file.
Other unclassified failures return `ErrOwnerBinaryUploadFailed`.

`MoveBinary` requires a non-empty expected content version bound to the
host-issued source reference. It hashes the current regular source file,
bounded to 50 MiB, and rejects a stale version before moving. Directory
listings do not contain SFTP content versions, so a host issuing owner
references directly from listings must obtain and bind a content hash before
enabling this move. The hook then uses standard SFTP `RENAME` to the root,
rejects a destination found during preflight, and verifies the destination
hash and source absence. These checks are not atomic: concurrent source or
destination changes can race them. A failed post-move verification returns
`ErrMutationOutcomeUnknown`, not success. There is no automatic retry,
rollback, or no-clobber guarantee if another actor creates the destination
after preflight. A missing or stale version returns
`ErrMutationVersionConflict`; a known existing destination returns
`os.ErrExist`; oversized sources fail with `ErrTooLarge`. Other certain
request failures return `ErrOwnerRootMoveFailed`.

`write_file` is available to the agent only after a separate create-only
confirmation and when the account's access level permits it. In the app,
endpoint review asks the owner to attest that they independently verified
this server's exclusive-create behavior. The app persists that choice
separately from non-atomic mutation consent and
constructs the `ExclusiveCreateApproval` for the pinned endpoint only when the
choice is accepted. The current target grant must also carry
`NonAtomicMutationsAccepted: true`. Standalone integrations create this
capability with `ConfirmServerExclusiveCreate` and
`NewApprovedEndpointWithExclusiveCreate`. The operation uses
`SSH_FXF_CREAT|SSH_FXF_EXCL`, never the truncating write path. SFTP v3 servers
may report an existing path only as a generic failure, so duplicate creation
can return `ErrCreateOutcomeUnknown`. A nonconforming server may ignore
exclusive create; the out-of-band confirmation remains an operator assertion,
not a protocol proof. If setup cannot verify this behavior for the exact
pinned endpoint, do not enable the capability; `write_file` then fails before
credential lookup or network access.

Replace, move and delete require a non-empty `expected_etag` matching a
freshly computed content version immediately before the operation. Hashing is
limited to 50 MiB per file; larger files cannot be mutated through this
wrapper. This check is not atomic with the subsequent mutation:

- `replace_file` opens an existing regular file with `OPEN|TRUNC`, writes at
  most 16 KiB of UTF-8 text, then checks the resulting content. A concurrent
  write after the version check can be overwritten. A failed transfer can
  leave a truncated or partial file.
- `move_file` checks the source version and rejects a destination that exists
  at preflight, then sends one standard SFTP `RENAME`. A destination created
  between that check and the request may be replaced by some servers.
- `delete_file` checks the version, sends one SFTP `REMOVE`, then confirms the
  path is absent. A concurrent change between the version check and remove
  can be deleted.

`ErrMutationVersionConflict` reports a version mismatch found before the
operation. `ErrMutationOutcomeUnknown` reports that a mutation may have reached
the server without a confirmed result; create uses
`ErrCreateOutcomeUnknown`. No mutation is retried automatically. If a
successful SFTP response is followed by a failed verification or result
encoding, the wrapper returns an uncertain outcome rather than claiming
success. No atomic compare-and-swap, no-clobber rename guarantee or rollback is
provided.
Both uncertain-outcome sentinels also match `files.ErrMutationUncertain`, so
worker callers retain the safe inspect-before-retry warning after adapter error
sanitization. Owner downloads pass any content hash bound to their reference;
a mismatch is a conflict, not a request to silently download a newer version.

The app's worker files adapter registers replace, move and delete as fixed
SFTP operations and makes them available only after the current target grant
records the non-atomic risk acceptance. Host owner-file integration can use
the optional hooks above for root moves and binary uploads. It must resolve
opaque IDs to locators, pass the current content version for moves, and hold
its current-target authorization through the operation and reference update.
These hooks do not implement that host authorization lease.
`write_file` creates UTF-8 text files for the agent only. Owner binary uploads
use `CreateBinary` and require both mutation-risk and independent
exclusive-create consent; they remain bounded to 16 MiB.

## Dependency review

The SFTP client uses `github.com/pkg/sftp` v1.13.13, the current stable tagged
release checked on 2026-12-20. Its release includes the fix for
[GO-2026-7077 / GHSA-2cq8-f6vp-3rjq](https://github.com/pkg/sftp/security/advisories/GHSA-2cq8-f6vp-3rjq),
a client race fixed in v1.13.13. Earlier server-side SFTP advisories were
fixed by v1.13.12; this transport does not instantiate an SFTP server in
production or use `RemoveAll`.

SSH uses the repository's existing `golang.org/x/crypto` v0.61.0. It is newer
than v0.56.0, the fixed version for
[GO-2026-6354](https://pkg.go.dev/vuln/GO-2026-6354) and
[GO-2026-6355](https://pkg.go.dev/vuln/GO-2026-6355), which address SSH channel
deadlocks. The dependency review used the
[pkg/sftp API documentation](https://pkg.go.dev/github.com/pkg/sftp),
[x/crypto/ssh API documentation](https://pkg.go.dev/golang.org/x/crypto/ssh),
the [pkg/sftp v1.13.13 release](https://github.com/pkg/sftp/releases/tag/v1.13.13),
the [SFTP v3 draft's rename semantics](https://datatracker.ietf.org/doc/html/draft-ietf-secsh-filexfer-02#section-6.5),
[pkg/sftp's v1.13.13 client rename implementation](https://github.com/pkg/sftp/blob/v1.13.13/client.go#L1015-L1045),
[OpenSSH's standard rename handler and racy fallback](https://github.com/openssh/openssh-portable/blob/master/sftp-server.c#L1356-L1393),
and the [Go vulnerability database](https://pkg.go.dev/vuln/GO-2026-7077).
