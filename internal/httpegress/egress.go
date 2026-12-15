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
	// DefaultMaxStreamBytes bounds a streamed response body unless overridden.
	DefaultMaxStreamBytes = 16 << 20
	maxDestinations       = 256
)

var (
	// ErrDenied means a request or destination does not meet the egress policy.
	ErrDenied = errors.New("httpegress: request denied")
	// ErrTooLarge means a response exceeds the body limit.
	ErrTooLarge = errors.New("httpegress: response body too large")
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
type Options struct {
	// AllowPrivate permits IP literals, single-label names, and private or loopback addresses.
	AllowPrivate bool
	// AllowInsecureHTTP permits plain HTTP in addition to HTTPS for approved destinations.
	AllowInsecureHTTP bool
	// MaxStreamBytes overrides DefaultMaxStreamBytes when positive.
	MaxStreamBytes int
	// RequestTimeout overrides Timeout for Do and for response headers when positive.
	// Slow, non-streamed model replies need longer than the default; it may not exceed MaxRequestTimeout.
	RequestTimeout time.Duration
}

// Destination identifies an exact approved hostname or IP literal and port.
type Destination struct {
	Hostname string
	Port     uint16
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

// Client holds an immutable approval set and uses direct, verified connections.
type Client struct {
	approved map[Destination]struct{}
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
		approved: make(map[Destination]struct{}, len(approved)),
		opts:     opts,
		resolve:  net.DefaultResolver.LookupNetIP,
		dial:     (&net.Dialer{}).DialContext,
	}
	for _, d := range approved {
		host, ok := normalizeHost(d.Hostname, opts.AllowPrivate)
		if !ok || d.Port == 0 {
			return nil, ErrDenied
		}
		c.approved[Destination{Hostname: host, Port: d.Port}] = struct{}{}
	}
	return c, nil
}

// Do validates and sends one request, reading its response within fixed limits.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	if ctx == nil {
		return nil, ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, c.requestTimeout())
	defer cancel()
	response, transport, err := c.open(ctx, r)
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
	return &Response{StatusCode: response.StatusCode, Headers: response.Header.Clone(), Body: body}, nil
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
	if ctx == nil {
		return nil, ErrDenied
	}
	response, transport, err := c.open(ctx, r)
	if err != nil {
		return nil, err
	}
	return &StreamResponse{
		StatusCode: response.StatusCode,
		Headers:    response.Header.Clone(),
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

// open validates the request, resolves and checks addresses, and performs the HTTP exchange.
func (c *Client) open(ctx context.Context, r Request) (*http.Response, *http.Transport, error) {
	if c == nil || ctx == nil || len(r.URL) > MaxURLBytes || len(r.Body) > MaxBodyBytes ||
		!validHeaders(r.Headers) || !validMethod(r.Method) {
		return nil, nil, ErrDenied
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.Host == "" {
		return nil, nil, ErrDenied
	}
	var defaultPort uint64
	switch u.Scheme {
	case "https":
		defaultPort = 443
	case "http":
		if !c.opts.AllowInsecureHTTP {
			return nil, nil, ErrDenied
		}
		defaultPort = 80
	default:
		return nil, nil, ErrDenied
	}
	host, ok := normalizeHost(u.Hostname(), c.opts.AllowPrivate)
	if !ok {
		return nil, nil, ErrDenied
	}
	port := defaultPort
	if u.Port() != "" {
		port, err = strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, nil, ErrDenied
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, nil, ErrDenied
	}
	if _, ok := c.approved[Destination{Hostname: host, Port: uint16(port)}]; !ok {
		return nil, nil, ErrDenied
	}

	addresses, err := c.vet(ctx, host)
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
	request, err := http.NewRequestWithContext(ctx, r.Method, u.String(), bytes.NewReader(r.Body))
	if err != nil {
		transport.CloseIdleConnections()
		return nil, nil, ErrDenied
	}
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

// vet resolves an already normalized, approved host and returns its addresses,
// or ErrDenied when any address breaks the policy.
func (c *Client) vet(ctx context.Context, host string) ([]netip.Addr, error) {
	var addresses []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		if !c.opts.AllowPrivate || !allowedAddress(ip, true) {
			return nil, ErrDenied
		}
		return []netip.Addr{ip.Unmap()}, nil
	}
	lookupHost := host
	if strings.Contains(host, ".") {
		// The trailing dot disables resolver search-domain expansion.
		lookupHost = host + "."
	}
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
		if !allowedAddress(address, c.opts.AllowPrivate) {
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
	host, ok := normalizeHost(hostname, c.opts.AllowPrivate)
	if !ok {
		return nil, "", ErrDenied
	}
	if _, ok := c.approved[Destination{Hostname: host, Port: port}]; !ok {
		return nil, "", ErrDenied
	}
	addresses, err := c.vet(ctx, host)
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
