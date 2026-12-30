# Outbound HTTPS egress

`internal/httpegress` is a standalone request adapter. It does not execute
plugins, read plugin metadata or settings, grant permissions, inject secrets,
or provide a sandbox. Trusted integration code must decide what to approve.

Construct a client with `httpegress.New([]httpegress.Destination{...})`, using
an exact hostname and explicit nonzero port for each approval. No approvals
means no access. `NewWithOptions` accepts explicit `Options` for opt-in
exceptions: `AllowPrivate` allows IP literals, single-label hostnames, and
private/loopback addresses for approved destinations (still rejecting invalid,
unspecified, and multicast addresses), `AllowInsecureHTTP` permits plain
HTTP alongside HTTPS for approved destinations, and `RequestTimeout` raises the
per-request bound above the 15-second default, up to `MaxRequestTimeout`
(10 minutes). Each `Destination` also carries its own `AllowPrivate` and
`AllowInsecureHTTP` flags; a request is vetted against the matched
destination's flags unioned with the client-wide options, so one permissive
destination never widens another's. `MaxStreamBytes` overrides the
16 MiB default stream body ceiling used by `DoStream` and authorized upload
streams. The client copies the approvals and has no mutation or revocation
API; create a new client to change them. `Do` takes a context and a `Request`
containing a method, URL, headers and body, and returns a buffered `Response`.
`DoStream` returns a `StreamResponse` whose `Body` enforces `MaxStreamBytes`
and must be closed by the caller. Callers must coordinate replacement with in-flight calls if
revocation must be immediate.

`NewAuthorization(baseURL, rules)` creates an immutable, exact-origin grant
whose `PathRule` entries each authorize one method for one decoded absolute
URL path under the base URL's path. A `MOVE` rule also names an exact
`DestinationPath`; the request's single `Destination` header must use that
same origin and remain under the approved root. Scoped calls use `DoAuthorized`,
`DoStreamAuthorized` or `DoStreamRequestAuthorized`; each rejects other paths,
methods, origins and query strings before network access. Create the grant for
the specific operation and do not share a broader grant across less-trusted
calls. This additional check does not replace the client's exact host-and-port
approval or DNS and TLS checks.

Unscoped `Do`/`DoStream` allow only the methods listed below. Scoped grants permit
only `PROPFIND`, `GET`, `PUT`, `MOVE`, `DELETE` and `MKCOL`; `MKCOL` and `MOVE`
require a scoped grant. Scoped responses
include only protocol metadata headers (`Content-Type`, `Content-Length`,
`ETag`, `DAV` and related transfer metadata); cookie and authentication
response headers are withheld. Request headers are supplied by trusted
callers, and this package does not fetch or inject credentials.

`DoStreamRequestAuthorized` reads a `StreamRequest.Body` directly rather than
buffering it. Its declared `ContentLength` must be nonnegative, no larger
than `MaxStreamBytes`, and agree with `Body`: zero means no body; a positive
length requires one; the transport sends no more than that length and reports
an early end as a request failure. The request source is closed after
authorization when it implements `io.Closer`. Its response is also a bounded
`StreamResponse`, whose body the caller must close. Neither direction is
unlimited; callers must close streams on cancellation or when they stop early.

By default (`New`), only HTTPS URLs without userinfo or fragments are accepted.
Hostnames are case-insensitive ASCII DNS names with at least two labels;
trailing dots, single-label names, IP literals, numeric final labels and
Unicode names are rejected. Internationalized names must be supplied as ASCII
A-labels. A missing URL port means 443; the hostname and port must exactly
match an approval.
For unscoped requests, paths and queries are not destination-approval
boundaries; scoped authorization separately checks an exact path and rejects
query strings.

The adapter resolves the absolute hostname for each request and rejects the
entire answer if any address is invalid, private, loopback, link-local,
multicast, unspecified or in its conservative special-purpose range list.
IPv4-mapped addresses are checked as IPv4. IPv6 is restricted to global
unicast space and additionally excludes special and transition ranges.
The adapter dials only the vetted IP addresses and authenticates TLS against
the original hostname with the system trust store. It does not use HTTP
proxies or proxy environment variables, reuse connections, or follow redirects;
all 3xx responses return a `*RedirectError` (matching `ErrRedirect` via
`errors.Is`) carrying the `Location` header; the client never follows it.
`DialTCP` opens a plain TCP connection to an approved host and port under the
same approval and address-vetting rules, returning the canonical hostname so
the caller can add TLS itself.

- **Methods:** unscoped `Do`/`DoStream` allow GET, HEAD, POST, PUT, PATCH,
  DELETE, PROPFIND and REPORT (the last two are read-only CalDAV queries).
  Scoped grants use only the file-management methods listed above.
- **Size limits:** URLs are limited to 8 KiB; request and buffered response
  bodies to 1 MiB each (`DoStream` defaults to 16 MiB); caller-provided request
  headers and wire response headers to 32 KiB each. Transport-added request
  headers are extra. Each caller-provided value is counted as a separate header
  line, including its name and framing. Request headers cannot set routing,
  framing, hop-by-hop or proxy headers.
- **Timeouts:** by default, `Do` bounds the complete operation to 15 seconds
  and stream calls bound response headers to 15 seconds after the request body
  is sent (`Options.RequestTimeout` raises both, up to 10 minutes); the caller
  context governs upload and response-stream lifetime, and an earlier caller
  deadline applies. An oversized streamed request or response body returns
  `ErrTooLarge`.
- **Other limits:** automatic decompression is disabled; callers must bound any
  decompression they perform themselves. DNS answers are limited to 64
  addresses, and approvals to 256 destinations. Errors can include network and
  hostname details; callers should avoid logging sensitive request data.

## Limits and residual risks

This is not a complete sandbox or a network firewall. Code that can open its
own sockets can bypass it. Approved services can relay requests, redirect users
outside the adapter, accept attacker-controlled paths or queries, or return
malicious content. DNS and network routing, system trust roots, approved hosts,
and the remote service remain trust dependencies. IP classification is a
conservative fixed list, not a live registry; new special-purpose allocations,
local routing, NAT, transparent interception, and globally numbered internal
networks can defeat assumptions about where an address leads. Deployments
requiring stronger isolation need independent network enforcement.

HTTP proxying, redirects, custom trust roots, client certificates, secret
binding and dynamic policy revocation are not supported. The scoped methods
provide exact path grants for trusted integration code; they do not create or
enforce runtime/adapter grants. Response data and caller-provided headers may
contain sensitive information; integrations must handle and redact them
appropriately.
