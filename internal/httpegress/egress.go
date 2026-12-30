// Package httpegress makes bounded HTTPS requests to explicitly approved destinations.
package httpegress

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// MaxBodyBytes is the largest accepted request or response body.
	MaxBodyBytes = 1 << 20
	// MaxHeaderBytes bounds request and response headers.
	MaxHeaderBytes = 32 << 10
	// MaxURLBytes bounds the complete request URL.
	MaxURLBytes = 8 << 10
	// Timeout bounds DNS resolution, connection, TLS, and response reading.
	Timeout = 15 * time.Second
	// MaxRequestTimeout is the longest Options.RequestTimeout accepted.
	MaxRequestTimeout = 10 * time.Minute
	// DefaultMaxStreamBytes bounds an authorized streamed request or response body unless overridden.
	DefaultMaxStreamBytes = 16 << 20
	maxDestinations       = 256
	maxAuthorizationRules = 256
)

var (
	// ErrDenied means a request or destination does not meet the egress policy.
	ErrDenied = errors.New("httpegress: request denied")
	// ErrTooLarge means a request or response body exceeds its byte limit.
	ErrTooLarge = errors.New("httpegress: body too large")
	// ErrRedirect means the destination returned a redirect, which is not followed.
	ErrRedirect = errors.New("httpegress: redirect rejected")
)

// RedirectError is returned for a redirect. It matches ErrRedirect and carries
// the target so a caller that has its own approval rules can vet and follow it
// itself; the client never follows a redirect.
type RedirectError struct{ Location string }

// Error describes the rejected redirect.
func (e *RedirectError) Error() string { return ErrRedirect.Error() }

// Is makes errors.Is(err, ErrRedirect) true.
func (e *RedirectError) Is(target error) bool { return target == ErrRedirect }

// Options configures explicit opt-in exceptions to the default public-HTTPS policy.
// Each exception unions with the per-destination flags on Destination, so a
// client-wide option widens every destination while a destination flag widens
// only that one.
type Options struct {
	// AllowPrivate permits IP literals, single-label names, and private or loopback addresses.
	AllowPrivate bool
	// AllowInsecureHTTP permits plain HTTP in addition to HTTPS for approved destinations.
	AllowInsecureHTTP bool
	// MaxStreamBytes bounds streamed request and response bodies when positive.
	MaxStreamBytes int
	// RequestTimeout overrides Timeout for Do and for response headers when positive.
	// Slow, non-streamed model replies need longer than the default; it may not exceed MaxRequestTimeout.
	RequestTimeout time.Duration
}

// Destination identifies an exact approved hostname or IP literal and port.
// The flags grant this destination alone what Options grants globally; the
// effective permission is the union of the two.
type Destination struct {
	Hostname string
	Port     uint16
	// AllowPrivate permits this destination to be an IP literal or
	// single-label name and to resolve to private or loopback addresses.
	AllowPrivate bool
	// AllowInsecureHTTP permits plain HTTP for this destination.
	AllowInsecureHTTP bool
}

// hostPort is the approval key: the exact host and port, without the flags.
type hostPort struct {
	hostname string
	port     uint16
}

// Request contains the bounded data that may be sent to a destination.
type Request struct {
	Method  string
	URL     string
	Headers http.Header
	Body    []byte
}

// Response contains the bounded response from an approved destination.
type Response struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// StreamResponse delivers a bounded, unbuffered response body from an approved destination.
type StreamResponse struct {
	StatusCode int
	Headers    http.Header
	Body       io.ReadCloser
}

// PathRule grants one HTTP method for one URL path.
type PathRule struct {
	Method          string
	Path            string
	DestinationPath string
}

// Authorization limits requests to one HTTPS/HTTP origin, a root path and
// explicit method/path pairs. MOVE rules also fix the destination path. Its
// fields are private so callers cannot widen a grant after it has been checked.
type Authorization struct {
	scheme   string
	hostname string
	port     uint16
	rootPath string
	rules    map[pathGrant]struct{}
}

// pathGrant identifies one exact method, source path and optional MOVE target.
type pathGrant struct {
	method          string
	path            string
	destinationPath string
}

// StreamRequest contains a request body that is read directly from Body.
// ContentLength is required so the transport never buffers or sends an
// unbounded request body.
type StreamRequest struct {
	Method        string
	URL           string
	Headers       http.Header
	Body          io.Reader
	ContentLength int64
}

// boundedRequestBody caps bytes read by the transport and closes a caller's
// source when it implements io.Closer.
type boundedRequestBody struct {
	reader io.Reader
	source io.Closer
	once   sync.Once
	err    error
}

// Read reads at most the bytes exposed by the limited reader.
func (b *boundedRequestBody) Read(p []byte) (int, error) {
	return b.reader.Read(p)
}

// Close closes the original request source when it has a close operation.
func (b *boundedRequestBody) Close() error {
	b.once.Do(func() {
		if b.source != nil {
			b.err = b.source.Close()
		}
	})
	return b.err
}

// Client holds an immutable approval set and uses direct, verified connections.
type Client struct {
	approved map[hostPort]Destination
	opts     Options
	resolve  func(context.Context, string, string) ([]netip.Addr, error)
	dial     func(context.Context, string, string) (net.Conn, error)
	roots    *x509.CertPool // Non-nil only in tests; production uses system roots.
}

// New constructs a strict public-HTTPS client whose approvals are copied; an empty list denies all requests.
func New(approved []Destination) (*Client, error) {
	return NewWithOptions(approved, Options{})
}

// NewWithOptions constructs a client with explicit policy options; an empty list denies all requests.
func NewWithOptions(approved []Destination, opts Options) (*Client, error) {
	if len(approved) > maxDestinations || opts.MaxStreamBytes < 0 ||
		opts.RequestTimeout < 0 || opts.RequestTimeout > MaxRequestTimeout {
		return nil, ErrDenied
	}
	if opts.MaxStreamBytes == 0 {
		opts.MaxStreamBytes = DefaultMaxStreamBytes
	}
	c := &Client{
		approved: make(map[hostPort]Destination, len(approved)),
		opts:     opts,
		resolve:  net.DefaultResolver.LookupNetIP,
		dial:     (&net.Dialer{}).DialContext,
	}
	for _, d := range approved {
		// The destination's own flags union with the client-wide options, so
		// one permissive destination never widens another's vetting.
		allowPrivate := d.AllowPrivate || opts.AllowPrivate
		host, ok := normalizeHost(d.Hostname, allowPrivate)
		if !ok || d.Port == 0 {
			return nil, ErrDenied
		}
		c.approved[hostPort{hostname: host, port: d.Port}] = Destination{
			Hostname: host, Port: d.Port,
			AllowPrivate:      allowPrivate,
			AllowInsecureHTTP: d.AllowInsecureHTTP || opts.AllowInsecureHTTP,
		}
	}
	return c, nil
}

// NewAuthorization creates an immutable exact-method/path grant below baseURL.
// Rule paths are decoded absolute URL paths and must remain inside baseURL's
// path. Queries are not authorized by this API.
func NewAuthorization(baseURL string, rules []PathRule) (*Authorization, error) {
	if len(baseURL) == 0 || len(baseURL) > MaxURLBytes || len(rules) == 0 ||
		len(rules) > maxAuthorizationRules {
		return nil, ErrDenied
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, ErrDenied
	}
	scheme, host, port, rootPath, ok := authorizationOrigin(base)
	if !ok {
		return nil, ErrDenied
	}
	authorization := &Authorization{
		scheme:   scheme,
		hostname: host,
		port:     port,
		rootPath: rootPath,
		rules:    make(map[pathGrant]struct{}),
	}
	for _, rule := range rules {
		path, valid := decodedRulePath(rule.Path)
		if !valid || !pathWithinRoot(path, rootPath) || !validAuthorizedMethod(rule.Method) {
			return nil, ErrDenied
		}
		destinationPath := ""
		if rule.Method == "MOVE" {
			destinationPath, valid = decodedRulePath(rule.DestinationPath)
			if !valid || !pathWithinRoot(destinationPath, rootPath) {
				return nil, ErrDenied
			}
		} else if rule.DestinationPath != "" {
			return nil, ErrDenied
		}
		authorization.rules[pathGrant{
			method: rule.Method, path: path, destinationPath: destinationPath,
		}] = struct{}{}
	}
	return authorization, nil
}

// authorizationOrigin validates an absolute HTTP URL and returns its
// canonical origin and safe decoded path.
func authorizationOrigin(u *url.URL) (scheme, host string, port uint16, path string, ok bool) {
	if u == nil || u.Opaque != "" || u.User != nil || u.Fragment != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Host == "" {
		return "", "", 0, "", false
	}
	scheme = strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
		port = 443
	case "http":
		port = 80
	default:
		return "", "", 0, "", false
	}
	host, ok = normalizeHost(u.Hostname(), true)
	if !ok {
		return "", "", 0, "", false
	}
	if u.Port() != "" {
		parsedPort, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || parsedPort == 0 {
			return "", "", 0, "", false
		}
		port = uint16(parsedPort)
	} else if strings.HasSuffix(u.Host, ":") {
		return "", "", 0, "", false
	}
	path, ok = safeURLPath(u)
	return scheme, host, port, path, ok
}

// decodedRulePath validates a decoded absolute path supplied to NewAuthorization.
func decodedRulePath(path string) (string, bool) {
	if len(path) == 0 || len(path) > MaxURLBytes || !strings.HasPrefix(path, "/") {
		return "", false
	}
	u := &url.URL{Path: path}
	return safeURLPath(u)
}

// safeURLPath rejects path forms that intermediaries can interpret differently.
func safeURLPath(u *url.URL) (string, bool) {
	path := u.Path
	if path == "" {
		path = "/"
	}
	if len(path) > MaxURLBytes || !strings.HasPrefix(path, "/") {
		return "", false
	}
	escaped := u.EscapedPath()
	if escaped == "" {
		escaped = "/"
	}
	for _, rawSegment := range strings.Split(escaped, "/") {
		segment, err := url.PathUnescape(rawSegment)
		if err != nil || segment == "." || segment == ".." ||
			strings.ContainsAny(segment, "/\\") || hasControlCharacter(segment) ||
			hasPercentEscape(segment) {
			return "", false
		}
	}
	return path, true
}

// hasControlCharacter reports path data that must not reach an HTTP request target.
func hasControlCharacter(s string) bool {
	for _, ch := range s {
		if ch < 0x20 || ch == 0x7f {
			return true
		}
	}
	return false
}

// hasPercentEscape rejects a second encoded layer that a remote intermediary may decode.
func hasPercentEscape(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if s[i] == '%' && isHex(s[i+1]) && isHex(s[i+2]) {
			return true
		}
	}
	return false
}

// isHex reports whether b is an ASCII hexadecimal digit.
func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

// pathWithinRoot checks a path-prefix boundary rather than a textual prefix.
func pathWithinRoot(path, root string) bool {
	if root == "/" {
		return strings.HasPrefix(path, "/")
	}
	root = strings.TrimSuffix(root, "/")
	return path == root || strings.HasPrefix(path, root+"/")
}

// allows checks the explicit method/path grant and its fixed origin.
func (a *Authorization) allows(method, rawURL string, headers http.Header) bool {
	if a == nil || len(rawURL) == 0 || len(rawURL) > MaxURLBytes {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	scheme, host, port, path, ok := authorizationOrigin(u)
	if !ok || scheme != a.scheme || host != a.hostname || port != a.port ||
		!pathWithinRoot(path, a.rootPath) {
		return false
	}
	destinationPath, hasDestination, validDestination := destinationHeaderPath(headers, a)
	if method == "MOVE" && (!hasDestination || !validDestination) ||
		method != "MOVE" && hasDestination {
		return false
	}
	_, ok = a.rules[pathGrant{
		method: method, path: path, destinationPath: destinationPath,
	}]
	return ok
}

// destinationHeaderPath validates the single absolute MOVE destination against
// the grant's origin and root path.
func destinationHeaderPath(headers http.Header, authorization *Authorization) (path string, present, valid bool) {
	var values []string
	for name, headerValues := range headers {
		if strings.EqualFold(name, "Destination") {
			values = append(values, headerValues...)
		}
	}
	if len(values) == 0 {
		return "", false, false
	}
	if len(values) != 1 {
		return "", true, false
	}
	u, err := url.Parse(strings.TrimSpace(values[0]))
	if err != nil {
		return "", true, false
	}
	scheme, host, port, path, ok := authorizationOrigin(u)
	if !ok || scheme != authorization.scheme || host != authorization.hostname ||
		port != authorization.port || !pathWithinRoot(path, authorization.rootPath) {
		return "", true, false
	}
	return path, true, true
}

// Do validates and sends one request, reading its response within fixed limits.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	return c.do(ctx, r, false, nil)
}

// DoAuthorized sends a bounded buffered request only when authorization
// grants its exact method and path. Its response headers are allowlisted.
func (c *Client) DoAuthorized(ctx context.Context, authorization *Authorization, r Request) (*Response, error) {
	if authorization == nil || !authorization.allows(r.Method, r.URL, r.Headers) {
		return nil, ErrDenied
	}
	return c.do(ctx, r, true, authorization)
}

// do sends a buffered request, optionally checking its method and path grant.
func (c *Client) do(ctx context.Context, r Request, extendedMethods bool, authorization *Authorization) (*Response, error) {
	if c == nil || ctx == nil {
		return nil, ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, c.requestTimeout())
	defer cancel()
	response, transport, err := c.openBody(ctx, r, bytes.NewReader(r.Body), int64(len(r.Body)), extendedMethods)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	defer transport.CloseIdleConnections()
	body, err := io.ReadAll(io.LimitReader(response.Body, MaxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("httpegress: response read failed: %w", err)
	}
	if len(body) > MaxBodyBytes {
		return nil, ErrTooLarge
	}
	headers := response.Header.Clone()
	if authorization != nil {
		headers = safeResponseHeaders(headers)
	}
	return &Response{StatusCode: response.StatusCode, Headers: headers, Body: body}, nil
}

// requestTimeout returns the configured per-request bound, or the default.
func (c *Client) requestTimeout() time.Duration {
	if c.opts.RequestTimeout > 0 {
		return c.opts.RequestTimeout
	}
	return Timeout
}

// DoStream validates and opens a streaming response bounded by MaxStreamBytes and ctx.
// Callers must close Body when finished.
func (c *Client) DoStream(ctx context.Context, r Request) (*StreamResponse, error) {
	return c.doStream(ctx, r, bytes.NewReader(r.Body), int64(len(r.Body)), false, nil)
}

// DoStreamAuthorized opens a bounded response stream only when authorization
// grants its exact method and path. Its response headers are allowlisted.
func (c *Client) DoStreamAuthorized(ctx context.Context, authorization *Authorization, r Request) (*StreamResponse, error) {
	if authorization == nil || !authorization.allows(r.Method, r.URL, r.Headers) {
		return nil, ErrDenied
	}
	return c.doStream(ctx, r, bytes.NewReader(r.Body), int64(len(r.Body)), true, authorization)
}

// DoStreamRequestAuthorized sends a bounded request stream and opens a bounded
// response stream, subject to the same exact method/path authorization.
func (c *Client) DoStreamRequestAuthorized(ctx context.Context, authorization *Authorization, r StreamRequest) (*StreamResponse, error) {
	if c == nil || ctx == nil || authorization == nil || r.ContentLength < 0 ||
		(r.ContentLength == 0 && r.Body != nil) || (r.ContentLength > 0 && r.Body == nil) ||
		!authorization.allows(r.Method, r.URL, r.Headers) {
		return nil, ErrDenied
	}
	if r.ContentLength > int64(c.opts.MaxStreamBytes) {
		return nil, ErrTooLarge
	}
	request := Request{Method: r.Method, URL: r.URL, Headers: r.Headers}
	var source io.Closer
	if closer, ok := r.Body.(io.Closer); ok {
		source = closer
	}
	body := &boundedRequestBody{reader: io.LimitReader(r.Body, r.ContentLength), source: source}
	response, err := c.doStream(ctx, request, body, r.ContentLength, true, authorization)
	_ = body.Close()
	return response, err
}

// doStream opens a response stream, optionally checking its method and path grant.
func (c *Client) doStream(ctx context.Context, r Request, body io.Reader, contentLength int64, extendedMethods bool, authorization *Authorization) (*StreamResponse, error) {
	if c == nil || ctx == nil {
		return nil, ErrDenied
	}
	response, transport, err := c.openBody(ctx, r, body, contentLength, extendedMethods)
	if err != nil {
		return nil, err
	}
	headers := response.Header.Clone()
	if authorization != nil {
		headers = safeResponseHeaders(headers)
	}
	return &StreamResponse{
		StatusCode: response.StatusCode,
		Headers:    headers,
		Body: &boundedStreamBody{
			body:      response.Body,
			transport: transport,
			remaining: c.opts.MaxStreamBytes,
		},
	}, nil
}

// boundedStreamBody enforces MaxStreamBytes and closes idle connections on Close.
type boundedStreamBody struct {
	body      io.ReadCloser
	transport *http.Transport
	remaining int
}

func (b *boundedStreamBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.body.Read(probe[:])
		if n > 0 {
			return 0, ErrTooLarge
		}
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	if len(p) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.body.Read(p)
	b.remaining -= n
	return n, err
}

func (b *boundedStreamBody) Close() error {
	err := b.body.Close()
	b.transport.CloseIdleConnections()
	return err
}

// openBody validates the request, resolves and checks addresses, and performs
// an HTTP exchange using a known-length body without buffering it.
func (c *Client) openBody(ctx context.Context, r Request, body io.Reader, contentLength int64, extendedMethods bool) (*http.Response, *http.Transport, error) {
	methodOK := validMethod(r.Method)
	if extendedMethods {
		methodOK = validAuthorizedMethod(r.Method)
	}
	if c == nil || ctx == nil || len(r.URL) > MaxURLBytes || len(r.Body) > MaxBodyBytes ||
		contentLength < 0 || !validHeaders(r.Headers) || !methodOK {
		return nil, nil, ErrDenied
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.Host == "" {
		return nil, nil, ErrDenied
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, nil, ErrDenied
	}
	// Normalize permissively for the approval lookup: a host form no
	// approved destination registered simply misses the map. The matched
	// destination's own flags then govern scheme and address vetting, so one
	// permissive destination never widens another's.
	host, ok := normalizeHost(u.Hostname(), true)
	if !ok {
		return nil, nil, ErrDenied
	}
	var port uint64
	if u.Port() != "" {
		port, err = strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, nil, ErrDenied
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, nil, ErrDenied
	} else if u.Scheme == "https" {
		port = 443
	} else {
		port = 80
	}
	dest, ok := c.approved[hostPort{hostname: host, port: uint16(port)}]
	if !ok {
		return nil, nil, ErrDenied
	}
	if u.Scheme == "http" && !dest.AllowInsecureHTTP {
		return nil, nil, ErrDenied
	}

	addresses, err := c.vet(ctx, host, dest.AllowPrivate)
	if err != nil {
		return nil, nil, err
	}

	var tlsCfg *tls.Config
	if u.Scheme == "https" {
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: c.roots}
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: MaxHeaderBytes,
		ResponseHeaderTimeout:  c.requestTimeout(),
		TLSClientConfig:        tlsCfg,
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			var last error
			for _, address := range addresses {
				conn, err := c.dial(dialCtx, "tcp", net.JoinHostPort(address.Unmap().String(), strconv.FormatUint(port, 10)))
				if err == nil {
					return conn, nil
				}
				last = err
				if dialCtx.Err() != nil {
					break
				}
			}
			return nil, last
		},
	}
	request, err := http.NewRequestWithContext(ctx, r.Method, u.String(), body)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, nil, ErrDenied
	}
	request.ContentLength = contentLength
	request.Header = r.Headers.Clone()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Do(request)
	if err != nil {
		transport.CloseIdleConnections()
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, nil, fmt.Errorf("httpegress: request failed: %w", err)
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		location := response.Header.Get("Location")
		response.Body.Close()
		transport.CloseIdleConnections()
		return nil, nil, &RedirectError{Location: location}
	}
	return response, transport, nil
}

// validAuthorizedMethod permits only the initial WebDAV file-management
// methods; MKCOL and MOVE still require an explicit Authorization grant.
func validAuthorizedMethod(method string) bool {
	switch method {
	case "PROPFIND", "GET", "PUT", "MOVE", "DELETE", "MKCOL":
		return true
	default:
		return false
	}
}

// safeResponseHeaders keeps protocol metadata while withholding cookie and
// authentication-related response headers from scoped callers.
func safeResponseHeaders(headers http.Header) http.Header {
	result := make(http.Header)
	for name, values := range headers {
		switch strings.ToLower(name) {
		case "accept-ranges", "content-encoding", "content-length", "content-range",
			"content-type", "dav", "etag", "last-modified", "allow":
			result[name] = append([]string(nil), values...)
		}
	}
	return result
}

// vet resolves an already normalized, approved host and returns its addresses,
// or ErrDenied when any address breaks the policy. allowPrivate is the matched
// destination's own permission, not a client-wide flag.
func (c *Client) vet(ctx context.Context, host string, allowPrivate bool) ([]netip.Addr, error) {
	var addresses []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		if !allowPrivate || !allowedAddress(ip, true) {
			return nil, ErrDenied
		}
		return []netip.Addr{ip.Unmap()}, nil
	}
	// The trailing dot disables resolver search-domain expansion, so the
	// name resolves exactly as approved. It applies to single-label names
	// too: approved names never carry a dot themselves (hostLabels rejects
	// them), so appending one is always safe and keeps an approved "nas"
	// from resolving as nas.<search-suffix>.
	lookupHost := host + "."
	resolveCtx, resolveCancel := context.WithTimeout(ctx, Timeout)
	addresses, err := c.resolve(resolveCtx, "ip", lookupHost)
	resolveCancel()
	if err != nil {
		return nil, fmt.Errorf("httpegress: DNS resolution failed: %w", err)
	}
	if len(addresses) == 0 || len(addresses) > 64 {
		return nil, ErrDenied
	}
	for _, address := range addresses {
		if !allowedAddress(address, allowPrivate) {
			return nil, ErrDenied
		}
	}
	return addresses, nil
}

// DialTCP opens a plain TCP connection to an approved host and port using the
// same rules as HTTP requests: exact approval, public addresses only unless
// private networks are allowed, and dialling only the vetted addresses. It
// returns the connection and the canonical host name for TLS verification. The
// caller must add TLS; nothing is encrypted here.
func (c *Client) DialTCP(ctx context.Context, hostname string, port uint16) (net.Conn, string, error) {
	if c == nil || ctx == nil {
		return nil, "", ErrDenied
	}
	host, ok := normalizeHost(hostname, true)
	if !ok {
		return nil, "", ErrDenied
	}
	dest, ok := c.approved[hostPort{hostname: host, port: port}]
	if !ok {
		return nil, "", ErrDenied
	}
	addresses, err := c.vet(ctx, host, dest.AllowPrivate)
	if err != nil {
		return nil, "", err
	}
	dialCtx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	var last error
	for _, address := range addresses {
		conn, err := c.dial(dialCtx, "tcp", net.JoinHostPort(address.Unmap().String(), strconv.FormatUint(uint64(port), 10)))
		if err == nil {
			return conn, host, nil
		}
		last = err
		if dialCtx.Err() != nil {
			break
		}
	}
	return nil, "", fmt.Errorf("httpegress: connect failed: %w", last)
}

// normalizeHost validates and canonicalizes a DNS name or, when allowPrivate is true, an IP literal or single-label host.
func normalizeHost(s string, allowPrivate bool) (string, bool) {
	if allowPrivate {
		if ip, err := netip.ParseAddr(s); err == nil && ip.IsValid() && ip.Zone() == "" {
			return ip.Unmap().String(), true
		}
		return hostLabels(s, 1)
	}
	return hostname(s)
}

// hostname accepts only unambiguous multi-label ASCII DNS names and normalizes their case.
func hostname(s string) (string, bool) {
	return hostLabels(s, 2)
}

// hostLabels checks ASCII DNS label rules with a minimum label count.
func hostLabels(s string, minLabels int) (string, bool) {
	if len(s) == 0 || len(s) > 253 || strings.HasSuffix(s, ".") || net.ParseIP(s) != nil {
		return "", false
	}
	s = strings.ToLower(s)
	labels := strings.Split(s, ".")
	if len(labels) < minLabels {
		return "", false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return "", false
			}
		}
	}
	// A numeric final label can be interpreted as an unconventional IPv4 literal.
	last := labels[len(labels)-1]
	if last[0] >= '0' && last[0] <= '9' {
		return "", false
	}
	return s, true
}

// validMethod limits requests to conventional non-tunneling HTTP methods, including the WebDAV PROPFIND and REPORT queries.
func validMethod(method string) bool {
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "PROPFIND", "REPORT":
		return true
	default:
		return false
	}
}

// validHeaders rejects hop-by-hop and routing headers and bounds caller-supplied headers.
func validHeaders(headers http.Header) bool {
	total := 0
	for name, values := range headers {
		if name == "" || len(name) > MaxHeaderBytes || len(values) == 0 {
			return false
		}
		for _, ch := range name {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' ||
				ch >= '0' && ch <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", ch)) {
				return false
			}
		}
		switch strings.ToLower(name) {
		case "host", "connection", "proxy-connection", "proxy-authorization", "proxy-authenticate",
			"transfer-encoding", "content-length", "upgrade", "te", "trailer", "expect":
			return false
		}
		for _, value := range values {
			// Each value is serialized as its own "Name: value\r\n" line.
			lineOverhead := len(name) + 4
			remaining := MaxHeaderBytes - total
			if lineOverhead > remaining || len(value) > remaining-lineOverhead {
				return false
			}
			for _, ch := range value {
				if ch == 127 || ch < 32 && ch != '\t' {
					return false
				}
			}
			total += lineOverhead + len(value)
		}
	}
	return true
}

var blockedPrefixes = func() []netip.Prefix {
	// Conservative special-purpose ranges, including documentation and transition space.
	cidrs := []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24",
		"192.31.196.0/24", "192.52.193.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"192.175.48.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	}
	prefixes := make([]netip.Prefix, 0, len(cidrs))
	for _, cidr := range cidrs {
		prefixes = append(prefixes, netip.MustParsePrefix(cidr))
	}
	return prefixes
}()

// allowedAddress enforces non-multicast/unspecified checks and optional public-only IP restrictions.
func allowedAddress(ip netip.Addr, allowPrivate bool) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if allowPrivate {
		return ip.Is4() || ip.Is6()
	}
	return publicAddress(ip)
}

// publicAddress excludes non-global and special-purpose IP ranges before dialing.
func publicAddress(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}
