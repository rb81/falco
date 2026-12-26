# WebDAV backend

`internal/filesdav` provides a standalone host-side WebDAV backend and a
one-call wrapper for the generic [`files.Backend`](files.md) contract. The app also
registers it as the `webdav` files backend. The bundled integration uses the
account settings and connection flow, then creates the transport from
the persisted host grant and host-held credentials. Trusted Go code may also
use the standalone API, supplying an `httpegress.Client`, an HTTPS collection
root and optional credentials to `filesdav.New`. The egress client must
separately approve the exact origin and port; its DNS, TLS, no-proxy and
no-redirect policies remain in force.

To adapt a preconstructed backend, trusted host code calls
`filesdav.NewFilesBackend(instanceID, backend)` and passes the result one
`files.BackendRequest` with host-resolved references. Its owner-only
`DownloadBinary`, `CreateBinary` and `MoveBinary` hooks each consume the same
one-shot wrapper. The constructor accepts no endpoint or settings and grants no
network access: the supplied backend must already be bound to the independently
approved origin and root. Never derive that approval from plugin settings.
The wrapper uses only resolved reference locators, checks each reference ID
and kind, and rejects path-shaped plugin arguments. It closes the underlying
backend after one operation; call `Close` if the wrapper will not be used.

The backend rejects roots with user information, queries, fragments,
ambiguous encoded paths or non-HTTPS schemes. Relative locators are validated
as normalized paths under the configured root. Requests are authorized
individually for one method and exact path. `MOVE` additionally authorizes its
exact destination under that same origin and root. Response `href` values are
checked against the configured origin and root before becoming locators.

A listing leaves out any entry whose name this client cannot use (for example a
control character, a bidi override or a zero-width format mark), so one odd
entry does not hide the folder; search skips the same entries. Whole `.` or
`..` segments, encoded separators and paths outside the root fail the entire
listing; a name that merely contains two dots inside one segment (for example
`report..final.txt`) is listed normally. Mutation or credential inputs with such names are refused. When a file
operation fails because of the server (login refused, folder missing, unusable
answer), the fixed reason is kept in the error shown to the agent.

Some providers open on a read-only top level and give another address for your
own files; for FastMail, use `myfiles.fastmail.com` (the bundled plugin's help
says so).

## In the app

In the app the account settings are the server address (`root_url`), an
optional username and a password secret; only the address shapes the approved
target. A bare host such as
`webdav.example.com` is accepted (the web layer adds `https://`; the address
box is a plain text input so the browser does not refuse it). The connection
test is one light `Depth: 0` request to the root (`FilesBackend.Check`), so it
does not depend on how big or how formatted the folder listing is; a folder
path may follow the host in the address, and plain `http://` is refused with a
reason. The app's target policy canonicalizes the HTTPS origin and collection path
before review. Saving the account records the grant; because the owner typed
the address, private-network addresses are allowed for it. The grant is stored
bound to the instance, backend, plugin digest and exact endpoint/root, and a
changed target requires a new approval. WebDAV has no separate host-key pin or server-jail confirmation:
TLS verification applies, but the collection path is only a lexical boundary
enforced by this client and does not prove that the server hides other data.
The app exposes the full fixed files operation set for WebDAV, still subject
to the instance's files access level and the adapter's conditional mutation
checks.

## Operations and limits

- `List` sends `PROPFIND` with `Depth: 1`; it never requests recursive
  traversal. The XML response is limited to 8 MiB, 120,000 XML nodes and
  16 nested elements. At most 5,000 direct children are accepted, and the
  caller may request a smaller result limit. `Truncated` indicates local
  result clipping; this backend does not provide a stable WebDAV pagination
  cursor.
- `ReadRange` returns at most 16 KiB per call, validates `Content-Range`, and
  uses a strong ETag for continuation. `OpenDownload` streams a complete
  resource up to 16 MiB; callers must close its body.
- `Put` streams a caller-supplied, known-length body up to 16 MiB. A create
  uses `If-None-Match: *`; a replacement requires a strong expected ETag and
  uses `If-Match`. Empty files use a nil body and zero length.
- The owner binary hooks preserve raw bytes, enforce the same 16 MiB ceiling,
  use strong ETag tokens for conditional downloads when supplied, and expose
  only create-only uploads. They do not replace existing resources.
- The owner move hook accepts only one new filename and uses the source's
  strong ETag. Moving to the collection root therefore does not require
  exposing or fabricating a folder reference.
- `Move` and `Delete` require a strong expected ETag. `MOVE` also sends
  `Overwrite: F`, so an existing destination is not replaced. `Mkdir` creates
  one collection and does not recurse.

ETags and sizes are server-provided metadata, not proof of content integrity.
Mutations are never retried.

- An ambiguous transport failure — a timeout, cancellation after sending
  begins, a rejected redirect, or connection loss before a response arrives —
  returns `ErrUncertainOutcome`: the server may have applied the operation. Do
  not retry blindly; inspect the remote state first.
- Unexpected success or redirect statuses, request timeout, failed dependency,
  and server errors including insufficient storage also produce an uncertain
  outcome: receiving one does not prove that no change occurred.
- Failures known to occur before a send (invalid paths, a closed backend, an
  oversized upload, an already canceled context, an egress approval denial)
  and explicit rejections (a failed precondition, access denial) retain their
  specific errors. Read-only requests keep their normal status mapping.
- The transport does not expose send-phase certainty for every network error,
  so connection failures whose phase cannot be proven are treated as
  uncertain.
- The files wrapper maps `ErrUncertainOutcome` to the backend-neutral
  `files.ErrMutationUncertain` warning, preserving it through worker execution
  without exposing server details. Known precondition rejections remain
  ordinary failures, not ambiguous outcomes.

Response bodies and authentication headers are not returned to callers.
Unmapped HTTP statuses expose only their numeric code.

Basic credentials are accepted only by trusted Go setup code. They are sent
only over HTTPS to the approved origin, never included in an error or result,
and the copied password bytes are cleared when `Backend.Close` is called.
Call `Close` when the backend is no longer needed. This is best-effort memory
clearing; it cannot erase other copies retained by the caller or runtime.

The backend does not expose arbitrary methods, headers, request URLs, lock
tokens, recursive operations, partial writes, or server error bodies. It does
not implement WebDAV locking, sync collections, pagination, symlink
semantics, compressed response decoding, or conflict resolution beyond
conditional requests. The configured root is an application-enforced lexical
boundary, not a server-side jail:
the server may expose other data on the same origin through its own behavior.

The `files.Backend` wrapper converts strong ETags into reversible,
URL-safe version tokens for the generic files protocol. A list call retrieves
the entire bounded shallow listing, then returns one page. Continuations
re-fetch the listing and fail if its sorted entries or returned metadata
changed. The files reference store keeps the continuation locator private,
issues opaque IDs, and scopes them to the instance and folder. The locator
also binds the snapshot to the instance, root, folder and offset; it is not
an authentication mechanism and must only come from the trusted reference
store. Listings exceeding the entry, XML byte, node or depth limits fail
instead of returning a partial snapshot.
This is deliberate: clipping an oversized snapshot would omit files and cannot
produce a reliable continuation. `Listing.Truncated` is only for a standalone
caller requesting fewer results than a complete listing within those limits;
the files wrapper pages the complete bounded listing instead.

WebDAV does not guarantee atomic or complete listing snapshots. This check
detects differences between observed responses, not changes that occur and
disappear between requests, omitted server data, or content changes that do
not alter returned metadata. Search remains complete-only within its bounds:
it recursively scans shallow listings and rejects results needing pagination
or exceeding its entry or depth ceilings. Read pages split only at valid UTF-8
boundaries and retain the strong ETag between pages. The wrapper does not
implement root-grant creation, secret binding or a sandbox; those remain
trusted integrator duties. In the app integration, credentials remain
host-side and are not passed to JavaScript. Target revocation clears cached
file references and refreshes the worker tools. A remote request already in
progress cannot be recalled after it starts.

## Protocol references

The implementation follows [RFC 4918](https://www.rfc-editor.org/rfc/rfc4918)
for `Depth`, `PROPFIND`, `PUT`, `DELETE`, `MOVE`, `MKCOL` and multistatus
responses. It uses conditional request and range semantics from
[RFC 9110](https://www.rfc-editor.org/rfc/rfc9110), including strong
`If-Match`, `If-Range` and byte ranges. Basic authentication follows
[RFC 7617](https://www.rfc-editor.org/rfc/rfc7617) and is used only with
HTTPS.
