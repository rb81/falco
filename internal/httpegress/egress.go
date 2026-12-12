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
	Timeout         = 15 * time.Second
	maxDestinations = 256
)

var (
	// ErrDenied means a request or destination does not meet the egress policy.
	ErrDenied = errors.New("httpegress: request denied")
	// ErrTooLarge means a response exceeds the body limit.
	ErrTooLarge = errors.New("httpegress: response body too large")
	// ErrRedirect means the destination returned a redirect, which is not followed.
	ErrRedirect = errors.New("httpegress: redirect rejected")
)

// Destination identifies an exact approved DNS hostname and port.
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

// Client holds an immutable approval set and uses direct, verified HTTPS.
type Client struct {
	approved map[Destination]struct{}
	resolve  func(context.Context, string, string) ([]netip.Addr, error)
	dial     func(context.Context, string, string) (net.Conn, error)
	roots    *x509.CertPool // Non-nil only in tests; production uses system roots.
}

// New constructs a client whose approvals are copied; an empty list denies all requests.
func New(approved []Destination) (*Client, error) {
	if len(approved) > maxDestinations {
		return nil, ErrDenied
	}
	c := &Client{
		approved: make(map[Destination]struct{}, len(approved)),
		resolve:  net.DefaultResolver.LookupNetIP,
		dial:     (&net.Dialer{}).DialContext,
	}
	for _, d := range approved {
		host, ok := hostname(d.Hostname)
		if !ok || d.Port == 0 {
			return nil, ErrDenied
		}
		c.approved[Destination{Hostname: host, Port: d.Port}] = struct{}{}
	}
	return c, nil
}

// Do validates and sends one request, reading its response within fixed limits.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	if c == nil || ctx == nil || len(r.URL) > MaxURLBytes || len(r.Body) > MaxBodyBytes ||
		!validHeaders(r.Headers) || !validMethod(r.Method) {
		return nil, ErrDenied
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil ||
		u.Fragment != "" || u.Host == "" {
		return nil, ErrDenied
	}
	host, ok := hostname(u.Hostname())
	if !ok {
		return nil, ErrDenied
	}
	port := uint64(443)
	if u.Port() != "" {
		port, err = strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, ErrDenied
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, ErrDenied
	}
	if _, ok := c.approved[Destination{Hostname: host, Port: uint16(port)}]; !ok {
		return nil, ErrDenied
	}

	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	// The trailing dot disables resolver search-domain expansion.
	addresses, err := c.resolve(ctx, "ip", host+".")
	if err != nil {
		return nil, fmt.Errorf("httpegress: DNS resolution failed: %w", err)
	}
	if len(addresses) == 0 || len(addresses) > 64 {
		return nil, ErrDenied
	}
	for _, address := range addresses {
		if !publicAddress(address) {
			return nil, ErrDenied
		}
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: MaxHeaderBytes,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: c.roots},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			var last error
			for _, address := range addresses {
				conn, err := c.dial(ctx, "tcp", net.JoinHostPort(address.Unmap().String(), strconv.FormatUint(port, 10)))
				if err == nil {
					return conn, nil
				}
				last = err
				if ctx.Err() != nil {
					break
				}
			}
			return nil, last
		},
	}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, r.Method, u.String(), bytes.NewReader(r.Body))
	if err != nil {
		return nil, ErrDenied
	}
	request.Header = r.Headers.Clone()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Do(request)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("httpegress: request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return nil, ErrRedirect
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, MaxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("httpegress: response read failed: %w", err)
	}
	if len(body) > MaxBodyBytes {
		return nil, ErrTooLarge
	}
	return &Response{StatusCode: response.StatusCode, Headers: response.Header.Clone(), Body: body}, nil
}

// hostname accepts only unambiguous ASCII DNS names and normalizes their case.
func hostname(s string) (string, bool) {
	if len(s) == 0 || len(s) > 253 || strings.HasSuffix(s, ".") || net.ParseIP(s) != nil {
		return "", false
	}
	s = strings.ToLower(s)
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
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

// validMethod limits requests to conventional non-tunneling HTTP methods.
func validMethod(method string) bool {
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE":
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
