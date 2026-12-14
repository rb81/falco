# Outbound HTTPS egress

`internal/httpegress` is a standalone request adapter. It does not execute
plugins, read plugin metadata or settings, grant permissions, inject secrets,
or provide a sandbox. Trusted integration code must decide what to approve.

Construct a client with `httpegress.New([]httpegress.Destination{...})`, using
an exact hostname and explicit nonzero port for each approval. No approvals
means no access. `NewWithOptions` accepts explicit `Options` for opt-in
exceptions: `AllowPrivate` allows IP literals, single-label hostnames, and
private/loopback addresses for approved destinations (still rejecting invalid,
unspecified, and multicast addresses), and `AllowInsecureHTTP` permits plain
HTTP alongside HTTPS for approved destinations. `MaxStreamBytes` overrides the
16 MiB default stream body ceiling used by `DoStream`. The client copies the
approvals and has no mutation or revocation API; create a new client to change
them. Each call to `Do` takes a context and a `Request` containing a method,
URL, headers and body, returning a buffered `Response`. `DoStream` returns a
`StreamResponse` whose `Body` enforces `MaxStreamBytes` and must be closed by
the caller. Callers must coordinate replacement with in-flight calls if
revocation must be immediate.

By default (`New`), only HTTPS URLs without userinfo or fragments are accepted. Hostnames are
case-insensitive ASCII DNS names with at least two labels; trailing dots,
single-label names, IP literals, numeric final labels and Unicode names are
rejected. Internationalized names must be supplied as ASCII A-labels. A missing
URL port means 443; the hostname and port must exactly match an approval.
Paths and queries are not approval boundaries.

The adapter resolves the absolute hostname for each request and rejects the
entire answer if any address is invalid, private, loopback, link-local,
multicast, unspecified or in its conservative special-purpose range list.
IPv4-mapped addresses are checked as IPv4. IPv6 is restricted to global
unicast space and additionally excludes special and transition ranges.
The adapter dials only the vetted IP addresses and authenticates TLS against
the original hostname with the system trust store. It does not use HTTP
proxies or proxy environment variables, reuse connections, or follow redirects;
all 3xx responses return `ErrRedirect`.

Methods are limited to GET, HEAD, POST, PUT, PATCH, DELETE, PROPFIND and REPORT (the last two are read-only CalDAV queries). URLs are limited
to 8 KiB; request and buffered response bodies to 1 MiB each (`DoStream`
defaults to 16 MiB); caller-provided request headers and wire response headers
to 32 KiB each. Transport-added request headers are extra. Each caller-provided
value is counted as a separate header line, including its name and framing.
Request headers cannot set routing, framing, hop-by-hop or proxy headers. For
`Do`, the complete operation has a 15-second maximum; for `DoStream`, header
negotiation is bounded to 15 seconds while the caller context governs stream
lifetime. An earlier caller context deadline applies. An oversized response body
returns `ErrTooLarge`. Automatic decompression is disabled; callers must
bound any decompression they perform themselves. DNS answers are limited to 64 addresses, and approvals
to 256 destinations. Errors can include network and hostname details; callers
should avoid logging sensitive request data. Callers can supply ordinary
headers themselves, but this package does not retrieve or inject credentials.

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

HTTP proxying, redirects, custom trust roots, client certificates,
secret binding, dynamic policy revocation and path-specific approvals are not
supported. Response data and caller-provided headers may contain sensitive
information; integrations must handle and redact them appropriately.
