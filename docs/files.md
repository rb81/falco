<!-- Describes the fixed files-adapter contract and its current integration status. -->
# Files adapter

`internal/files` defines fixed, least-privilege file tools, opaque references,
strict result validation and a generic host-backend contract. App startup
registers managed-local, WebDAV and SFTP backends and routes files tools by
adapter. These optional bundled plugins appear in the plugin catalog; they are
not installed or enabled by default.

The runtime's one-shot `ctx.files.execute()` bridge carries no operation or
arguments, returns only an acknowledgement to JavaScript and keeps backend
output in Go. The adapter validates that host output and frames it as untrusted
data.

## Operations and access

| Level | Operations |
| --- | --- |
| `read` (default) | `list_files`, `read_file`, `search_files` |
| `read_write` | The above, plus `write_file`, `replace_file`, `move_file` |
| `full` | The above, plus `delete_file` |

These are adapter-owned operations. A plugin cannot add an operation or change
its risk class. Listing is ordered and paged; search recursively checks names
only and does not read or index file contents. Reads and writes are limited to
UTF-8 text. Requests use opaque instance-bound file/folder IDs and cursors, not
paths. A write accepts one filename segment, never a path. Cross-instance
moves are not supported. Replace, move and delete require a content-version
token from a prior read; deletion is separate because it is difficult to undo.

The ceilings are 24 KiB per JSON request, 100 entries per page (50 by default),
16 KiB per read page and 16 KiB per text write. The read offset is bounded to
50 MiB. Search visits at most 10,000 entries. The adapter rejects duplicate
JSON keys, unknown fields, malformed Unicode escapes and trailing JSON.

## Account settings

The Settings page is registered as `file-accounts` with the generic accounts
layout. The account API is available:

- `GET /api/file-accounts` lists accounts, plugin setting schemas, available
  access levels, the default access level and whether owner binary upload is
  currently available for each account. Tool names are the exact currently
  authorized worker operations, filtered by access, backend support, endpoint
  approval, required consents and the matching tool-policy approval.
- `POST /api/file-accounts` creates an account after the user approves its
  settings.
- `PUT /api/file-accounts/{id}` updates its name, settings, access and enabled
  state.
- `DELETE /api/file-accounts/{id}` removes the account and its tool approvals.
- `POST /api/file-accounts/{id}/test` runs a bounded, non-mutating account
  check and records a historical success or failure. Remote accounts require
  current endpoint approval before any connection is made. Unsupported checks
  return HTTP 501; a successful check does not prove every operation works.
- `GET /api/file-accounts/{id}/endpoint-review` returns the canonical remote
  target and a short-lived review ID without connecting to it.
- `POST /api/file-accounts/{id}/endpoint-approval` requires an explicit
  private-network choice and any backend-specific identity or jail
  confirmations. SFTP reviews also declare that mutations are non-atomic;
  enabling replace, move and delete requires a separate explicit risk
  acknowledgement. SFTP create-only text writes have another independent
  opt-in that is off by default. Approval is bound to the exact reviewed
  endpoint, root and backend capability policy.

Account creation and editing do not approve a remote target. Remote accounts
must separately pass the endpoint-review and endpoint-approval flow before
their backend can be used. Account requests accept only the settings the plugin
declares. The SFTP host-key pin is not one of them: a `host_key_sha256` sent in
a create or edit request is refused, and the pin is saved only by endpoint
approval (see [SFTP transport](filesftp.md)). Review does not read secrets or contact the server.
Successful changes trigger app reload, which synchronizes the fixed tools
before workers receive them. Disabled, unapproved and endpoint-revoked accounts
report no callable tools even if old policy records remain.

The app injects `web.FileAccountStatus` with `Check` and `Tools` callbacks.
`Client.Check` holds the instance authorization lease while checking current
access and approval, constructing the backend and performing one root listing
with a one-entry limit. It does not invoke plugin JavaScript, issue opaque
references or test mutations. WebDAV and SFTP apply their existing connection,
directory and response limits; an oversized or inaccessible root can fail the
check. The managed-local hook opens storage and lists an existing bound root
without creating an account root or changing files. For an unprovisioned local
account it verifies only that managed storage opens, not that a future root
can be created or that writes will fit. Health describes the last check, not
current connectivity, write permission, available capacity or atomic mutation
support.

The check callback records only generic success or actual check failure while
it still holds that lease; web code must not store health after the callback
returns. A new check records a per-account token and retires prior health
before waiting for the lease. Only the latest started check can store health;
an older concurrent success cannot replace a newer timeout or cancellation.
Superseded checks return a conflict so the owner can retry. Authorization lock
waits honor the check context, including time spent behind a writer.
Unsupported, unavailable, unapproved or canceled checks remain unchecked.
Schema v68 clears stored file health on settings updates
(including secret-only updates), enablement, access, plugin identity/version,
digest or network approval changes, and endpoint-grant insertion, update or
revocation. Earlier unbound file health is discarded during migration.
Schema v69 also clears health and pending tokens when effective file tool
approval or definition changes. No-op discovery, approval and routine reloads
preserve health. Consequently a configuration or policy change cannot retain
or resurrect an old success.

## Plugin and host boundary

`adapter: files` accepts an optional generic `backend` registry key. It is not a
plugin or vendor identifier. Core code resolves that key to a `BackendFactory`;
backends receive the already validated fixed operation and only the
instance-bound references it needs. This lets a future remote implementation
use the same adapter contract without provider-specific branches.

Files plugins cannot request HTTP or TCP helpers, network destinations,
socket access, secret bindings or raw secrets. A registered host backend may
use host-held settings and credentials; the runtime does not expose them to
JavaScript. The guest bridge executes at most once per call, without accepting
plugin-selected arguments. Its reply is only `{"ok":true}`. The adapter ignores
plugin-generated file results and validates the backend's host-side response
instead.

`ManagedLocalBackend` uses `internal/managedfiles` rooted operations. Schema
v63 separates durable roots from instance bindings: deleting or uninstalling
an instance cascades only its binding, while the root and bytes stay detached.
Recreating an account with the same ID receives a new root. The owner-only
service can list detached roots, recover one to an enabled and approved
managed-local account without a current root binding, or queue its deletion.
Recovery and cleanup are serialized against owner file operations and each
other. Cleanup is durable and bounded; failed jobs retain the root and can be
retried. Its storage implementation is Linux-only and fails closed elsewhere.
Detached roots belong to the administrator, not to a surviving account identity.
The owner may explicitly recover one to any eligible managed-local account;
remote accounts are rejected. Accounts cannot adopt detached roots through worker tools.

The WebDAV backend supports the fixed operations at the account's access
level. It uses HTTPS and the approved private-network choice. Its configured
collection is an application-enforced path boundary, not a server-enforced
jail. Owner browsing and binary download use the same current endpoint grant;
create-only upload uses a conditional no-overwrite request. The transport
caps each upload and download at 16 MiB.

SFTP owner browsing and binary download require a confirmed host-key
fingerprint (saved on first use, see [SFTP transport](filesftp.md)),
an explicit server-root setting and confirmation that the remote account is
jailed there. That confirmation is an operator assertion, not something the
client can verify. SFTP owner downloads are capped at 16 MiB and do not have a
stable remote version token. A server-side change during the read may produce
a mixed or otherwise non-atomic byte snapshot; the client does not claim
snapshot consistency. The SFTP files tools offer replace, move and delete
only after the user accepts the non-atomic mutation warning during target
approval. These operations compare a content hash before mutation, but the
remote server does not provide an atomic compare-and-swap; another actor can
change the target after that check, and a lost response can leave the result
uncertain. `write_file` can create a new UTF-8 text file only after a separate,
unchecked-by-default confirmation that the owner independently verified this
pinned server honors exclusive-create requests. Falco cannot test that
behavior; a server that ignores the request could overwrite an existing file.
This limited file creation is not general write support. The owner Files view
supports SFTP moves to an existing referenced folder or the account root and
file deletion after the same non-atomic-risk acknowledgement. Binary upload
also requires the independent exclusive-create confirmation and never
intentionally replaces an existing destination; a nonconforming server could
still overwrite it.

Remote grants are stored in schema v64 and bound to the instance, backend,
approved plugin digest, canonical endpoint and root, plus any SFTP server-root
and host-key identity. Private-network access is an explicit choice in this
approval flow; it does not follow from confirming the SFTP jail. The grant is
rechecked against current account settings before backend use. Changing
settings, plugin identity/version, approved digest or network permissions
invalidates the grant. Grant insertion, update and revocation also clear
cached file references. Worker backend calls and owner remote writes hold a
shared authorization lease from their fresh grant check through completion.
Owner remote downloads hold that lease as well.
Local worker and owner calls hold the same instance-scoped lease while checking
access and executing, so disabling or lowering access cannot return before an
already-authorized local mutation finishes.
Owner calls acquire that lease before the managed-storage lock. Their immediate
SQLite transaction also excludes account changes while issuing references and
performing local file work; the lease stays held if cancellation rolls back
the transaction before a filesystem operation finishes.
Approval changes, revocations, account settings or access changes, disabling,
upgrading and deletion wait for these calls to finish; later calls must pass
the fresh grant and access checks. Instance changes and endpoint-grant changes
are scoped to the affected account, so unrelated accounts remain responsive
even when a backend call is waiting on the network. Plugin-wide upgrades and
removal wait for that plugin's active calls. This coordinates Falco's own changes, not
concurrent changes made by other clients on the remote server.
Review IDs are unpredictable, expire after five
minutes and are invalidated when the reviewed target changes.
The owner endpoint revoke action removes the grant and its cached references,
then reloads the app to remove the account's worker tools. Remote browsing,
transfers and mutations remain unavailable until the owner approves a fresh
endpoint review; an earlier approval decision cannot restore the revoked grant.
Schema v66 persists the non-atomic mutation acknowledgement. It is required
only when the selected backend declares that risk, and becomes invalid if the
backend's target policy changes. Schema v67 separately persists create-only
write consent; existing grants do not inherit it.

## Authorization and output

- `Tools` returns the fixed definitions permitted at an instance's access level.
- `Client.Sync` and `SyncAll` record and approve exactly those definitions.
- `Client.AuthorizedTools` reports callable definitions from current account
  state rather than returning the cached policy list.
- `Client.Check` runs the bounded, non-mutating account check; host backends
  can implement `ConnectionChecker` to avoid provisioning storage during it.
- `Client.AuthorizeRequest` validates arguments and rechecks that the instance
  is enabled, its digest is approved, the current access level permits the
  exact definition and tool policy still contains its approval.
- `Client.Execute` binds a one-shot backend request to the runtime call, checks
  authorization again at execution time, requires the plugin to invoke the
  bridge, and validates the backend output before returning it.
- If a replace, move or delete may have run but the runtime or reply fails,
  `Client.Execute` retires the prior file reference with a separate five-second
  cleanup context. A cleanup failure is returned as `ErrReferenceCleanup`
  alongside the original operation error.
- Backends mark ambiguous mutations with `ErrMutationUncertain`. The worker
  adapter preserves this safe error without forwarding remote details. A
  dispatched mutation whose runtime or result validation fails also carries
  this warning. Creation is included, though it has no prior file ID to retire.
  Inspect the files before retrying; a failed call is not proof of no change.
- `ValidateOutput` accepts only the versioned response shape for the requested
  operation, hides private locators behind random IDs and frames JSON as
  untrusted external data.
- `NewReferenceStore` provides 15-minute, instance- and plugin-version-bound
  references. `IssueReplacing` rotates a file ID after replace/move;
  `InvalidateReference` retires it after delete. Per-instance and global
  reference counts are capped; instance deletion cascades cached references.
  Continuation cursors are bound to their operation, folder and search query.

The reference cache is schema v61. A schema v63 database trigger clears an
instance's references whenever its settings, plugin identity/version,
approved digest or network-approval flags change. Schema v64 target-grant
changes also clear references. Instance deletion cascades both its grant and
references. Missing, expired, cross-instance and stale references have the
same not-found result.

Plugin replies use `protocol_version: 1`. List/search replies contain `items`,
optional `next_cursor` and `truncated`; mutations return one item, reads return
one bounded text page and a version/offset/EOF tuple, and deletion requires
explicit confirmation. Unknown fields, malformed metadata, oversized replies
and inconsistent offsets or page sizes are rejected. Public results never
contain a private locator or cursor. Framing marks returned data as untrusted;
it does not make file content trustworthy.

The Library remains a separate store for deliberately imported and indexed
reference material; the files adapter does not copy files into it. The
owner-only `OwnerFiles` service is injected by the app and supports managed
local browse, binary upload and download, retained-root listing, recovery and
cleanup. Remote browse/download are available for approved WebDAV and SFTP
accounts; create-only upload is available for WebDAV and for SFTP accounts with
both required mutation and exclusive-create confirmations. The owner API caps
transfers at 50 MiB, while each remote wrapper applies its stricter 16 MiB
limit. Owner transfers use opaque instance-bound references and do not pass
through the worker's UTF-8 text contract. Every operation rechecks current
account approval, access and endpoint grant. A revoked or changed account
cannot use an earlier browser authorization to continue.
Remote downloads hold the current grant lease through transfer and re-resolve
their ID after acquiring it. Downloads compare a bound version with the bytes
returned; an unversioned reference still permits a bounded download, without
claiming snapshot consistency.

The app also injects `OwnerFileMutations` for version-checked owner moves and
deletions. Managed-local moves and deletions require the content digest bound
to the issued reference and never overwrite a destination. Remote owner
mutations are enabled only when the trusted backend registry advertises the
fixed operation; WebDAV uses conditional ETags and no-overwrite moves,
including a dedicated single-name move to the collection root. SFTP owner
mutations require the non-atomic-risk acknowledgement and support moves to an
existing referenced folder or the account root and deletion. Other backends
need a host-owned root-move hook before that operation is enabled. Mutation
results and uncertain outcomes retire cached references so the browser must
refresh before another operation.
Local browsing uses a single bounded content hash per file while excluding
worker mutations, rather than reading a one-byte page with two full-file hashes.
The managed root's 50 MiB quota bounds the normal aggregate file bytes on a page.
Continuation IDs are scoped to the root and folder. Upload versions are computed
from the bytes atomically published by the store, without rereading the new file.

SFTP listings do not supply a content version. Before returning an owner file
ID, the app reads bounded files and binds the observed bytes' content hash to
the ID; it checks that the byte count matches the listed size. These reads use
a shared 16 MiB budget per page. Unknown-size files and files beyond that
budget keep unversioned IDs: download remains available within the backend's
transfer limit, but move and delete fail with a conflict. `mutation_available`
reports whether an individual file ID has a usable version, not account
permission or server operation support. No new version is silently substituted
at mutation time. The backend checks the bound hash before moving or deleting,
so a file changed after ID issuance fails the check. A hash read is not an
atomic snapshot, and an external writer can still race between the backend's
check and mutation; the accepted non-atomic warning continues to apply.
