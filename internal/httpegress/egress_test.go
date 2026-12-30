// These tests exercise policy and HTTPS using in-memory connections only.
package httpegress

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// testClient builds a client with a deterministic resolver and a failing dialer.
func testClient(t *testing.T, addresses ...string) *Client {
	t.Helper()
	c, err := New([]Destination{{Hostname: "example.com", Port: 443}})
	if err != nil {
		t.Fatal(err)
	}
	c.resolve = func(_ context.Context, network, host string) ([]netip.Addr, error) {
		if network != "ip" || host != "example.com." {
			t.Errorf("unexpected lookup %q %q", network, host)
		}
		var result []netip.Addr
		for _, address := range addresses {
			result = append(result, netip.MustParseAddr(address))
		}
		return result, nil
	}
	c.dial = func(context.Context, string, string) (net.Conn, error) {
		t.Error("unexpected dial")
		return nil, errors.New("unexpected dial")
	}
	return c
}

// TestDeniedRequests checks approvals and malformed requests before DNS or dialing.
func TestDeniedRequests(t *testing.T) {
	c := testClient(t, "8.8.8.8")
	c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
		t.Error("unexpected DNS lookup")
		return nil, nil
	}
	tests := []Request{
		{Method: "GET", URL: "http://example.com"},
		{Method: "GET", URL: "https://user@example.com"},
		{Method: "GET", URL: "https://example.com:444/"},
		{Method: "GET", URL: "https://other.example.com/"},
		{Method: "GET", URL: "https://example.com./"},
		{Method: "GET", URL: "https://example.com:/"},
		{Method: "GET", URL: "https://example.com/#fragment"},
		{Method: "GET", URL: "https://127.0.0.1/"},
		{Method: "GET", URL: "https://[::1]/"},
		{Method: "CONNECT", URL: "https://example.com/"},
		{Method: "GET", URL: "https://example.com/", Headers: http.Header{"Host": {"other.example"}}},
		{Method: "GET", URL: "https://example.com/", Headers: http.Header{"Proxy-Authorization": {"value"}}},
		{Method: "GET", URL: "https://example.com/", Headers: http.Header{"X-Test": {"bad\r\nvalue"}}},
		{Method: "GET", URL: "https://example.com/", Headers: http.Header{"X-Test": {strings.Repeat("x", MaxHeaderBytes)}}},
		{Method: "GET", URL: "https://example.com/", Headers: http.Header{strings.Repeat("X", 8192): {"", "", "", ""}}},
		{Method: "POST", URL: "https://example.com/", Body: make([]byte, MaxBodyBytes+1)},
	}
	for _, request := range tests {
		if _, err := c.Do(context.Background(), request); !errors.Is(err, ErrDenied) {
			t.Errorf("%s %q: got %v", request.Method, request.URL, err)
		}
	}
	empty, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.Do(context.Background(), Request{Method: "GET", URL: "https://example.com"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("empty approvals: %v", err)
	}
	for _, d := range []Destination{{Hostname: "127.0.0.1", Port: 443}, {Hostname: "localhost", Port: 443}, {Hostname: "example.com", Port: 0}, {Hostname: "example.com.", Port: 443}, {Hostname: "example.123", Port: 443}} {
		if _, err := New([]Destination{d}); !errors.Is(err, ErrDenied) {
			t.Errorf("invalid destination %+v: %v", d, err)
		}
	}
}

// TestHeaderLineAccounting counts each repeated name and its framing against the limit.
func TestHeaderLineAccounting(t *testing.T) {
	const name = "X-Test"
	lineOverhead := len(name) + 4
	value := strings.Repeat("x", MaxHeaderBytes-2*lineOverhead)
	if !validHeaders(http.Header{name: {"", value}}) {
		t.Fatal("headers exactly at the limit were rejected")
	}
	if validHeaders(http.Header{name: {"", value + "x"}}) {
		t.Fatal("headers over the limit were accepted")
	}
}

// TestAddressPolicy rejects special ranges, including mixed DNS answers and mapped IPv4.
func TestAddressPolicy(t *testing.T) {
	for _, ip := range []string{
		"0.0.0.0", "10.1.2.3", "100.64.0.1", "127.0.0.1", "169.254.169.254",
		"172.16.0.1", "192.0.2.1", "192.168.1.1", "198.18.0.1", "203.0.113.1",
		"224.0.0.1", "240.0.0.1", "::", "::1", "::ffff:127.0.0.1", "fc00::1",
		"fe80::1", "ff02::1", "2001:db8::1", "2002:0808:0808::1", "3fff::1",
	} {
		t.Run(ip, func(t *testing.T) {
			c := testClient(t, "8.8.8.8", ip)
			_, err := c.Do(context.Background(), Request{Method: "GET", URL: "https://example.com"})
			if !errors.Is(err, ErrDenied) {
				t.Fatalf("got %v", err)
			}
		})
	}
	for _, ip := range []string{"8.8.8.8", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if !publicAddress(netip.MustParseAddr(ip)) {
			t.Errorf("public address rejected: %s", ip)
		}
	}
	for _, addresses := range [][]string{nil, make([]string, 65)} {
		c := testClient(t, addresses...)
		if len(addresses) > 0 {
			c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
				return make([]netip.Addr, 65), nil
			}
		}
		if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "https://example.com"}); !errors.Is(err, ErrDenied) {
			t.Fatalf("address count: %v", err)
		}
	}
}

// testCertificate creates a short-lived in-memory certificate for the approved host.
func testCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "example.com"},
		DNSNames: []string{"example.com"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(parsed)
	return cert, roots
}

// pipeServer installs a TLS peer without opening a network listener.
func pipeServer(t *testing.T, c *Client, response string) <-chan error {
	return pipeServerExpect(t, c, response, "GET", "/path", nil)
}

// pipeServerExpect installs a TLS peer and checks one request without opening a network listener.
func pipeServerExpect(t *testing.T, c *Client, response, method, path string, checkBody func([]byte) error) <-chan error {
	t.Helper()
	cert, roots := testCertificate(t)
	c.roots = roots
	result := make(chan error, 1)
	c.dial = func(_ context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != "8.8.8.8:443" {
			return nil, fmt.Errorf("unexpected dial %s %s", network, address)
		}
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			peer := tls.Server(server, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
			if err := peer.Handshake(); err != nil {
				result <- err
				return
			}
			if peer.ConnectionState().ServerName != "example.com" {
				result <- errors.New("wrong TLS server name")
				return
			}
			req, err := http.ReadRequest(bufio.NewReader(peer))
			if err != nil {
				result <- err
				return
			}
			if req.Host != "EXAMPLE.com" || req.URL.Path != path || req.Method != method {
				result <- fmt.Errorf("wrong request target: %s %s", req.Host, req.URL.Path)
				return
			}
			if checkBody != nil {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					result <- err
					return
				}
				if err := checkBody(body); err != nil {
					result <- err
					return
				}
			}
			_, err = io.WriteString(peer, response)
			result <- err
		}()
		return client, nil
	}
	return result
}

// TestAuthorizationScopesMethodsAndPaths checks that new HTTP methods and all
// scoped calls are limited to immutable exact method/path grants.
func TestAuthorizationScopesMethodsAndPaths(t *testing.T) {
	authorization, err := NewAuthorization("https://example.com/dav/root/", []PathRule{
		{Method: "MKCOL", Path: "/dav/root/new"},
		{Method: "MOVE", Path: "/dav/root/old", DestinationPath: "/dav/root/new"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		method, rawURL string
		headers        http.Header
		want           bool
	}{
		{"MKCOL", "https://example.com/dav/root/new", nil, true},
		{"MOVE", "https://example.com/dav/root/old", http.Header{"Destination": {"https://example.com/dav/root/new"}}, true},
		{"MOVE", "https://example.com/dav/root/old", http.Header{"Destination": {"https://example.com/dav/root/other"}}, false},
		{"MOVE", "https://example.com/dav/root/old", http.Header{"Destination": {"https://other.example/dav/root/new"}}, false},
		{"MOVE", "https://example.com/dav/root/old", nil, false},
		{"MKCOL", "https://example.com/dav/root/new", http.Header{"Destination": {"https://example.com/dav/root/old"}}, false},
		{"GET", "https://example.com/dav/root/new", nil, false},
		{"MKCOL", "https://example.com/dav/root/other", nil, false},
		{"MKCOL", "https://example.com/dav/rooted/new", nil, false},
		{"MKCOL", "https://other.example/dav/root/new", nil, false},
		{"MKCOL", "https://example.com/dav/root/new?overwrite=true", nil, false},
		{"MKCOL", "https://example.com/dav/root/%2e%2e/escape", nil, false},
	} {
		if got := authorization.allows(test.method, test.rawURL, test.headers); got != test.want {
			t.Errorf("%s %q: allows=%v, want %v", test.method, test.rawURL, got, test.want)
		}
	}
	for _, test := range []struct {
		base string
		rule PathRule
	}{
		{"https://example.com/dav/root/", PathRule{Method: "MOVE", Path: "/dav/elsewhere"}},
		{"https://example.com/dav/root/", PathRule{Method: "OPTIONS", Path: "/dav/root/new"}},
		{"https://example.com/dav/root/", PathRule{Method: "HEAD", Path: "/dav/root/new"}},
		{"https://example.com/dav/root/", PathRule{Method: "REPORT", Path: "/dav/root/new"}},
		{"https://example.com/dav/root/", PathRule{Method: "MOVE", Path: "/dav/root/old"}},
		{"https://example.com/dav/root/", PathRule{Method: "MKCOL", Path: "/dav/root/new", DestinationPath: "/dav/root/new"}},
		{"https://example.com/dav/root/", PathRule{Method: "MKCOL", Path: "/dav/root/../escape"}},
		{"https://example.com/dav/root/?query=1", PathRule{Method: "MKCOL", Path: "/dav/root/new"}},
	} {
		if _, err := NewAuthorization(test.base, []PathRule{test.rule}); !errors.Is(err, ErrDenied) {
			t.Errorf("invalid grant accepted: base %q rule %+v: %v", test.base, test.rule, err)
		}
	}

	c := testClient(t, "8.8.8.8")
	c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
		t.Error("global method allow-list unexpectedly performed DNS lookup")
		return nil, nil
	}
	for _, method := range []string{"MKCOL", "MOVE"} {
		if _, err := c.Do(context.Background(), Request{Method: method, URL: "https://example.com/dav/root/new"}); !errors.Is(err, ErrDenied) {
			t.Errorf("unscoped %s accepted: %v", method, err)
		}
	}
	if _, err := c.DoAuthorized(context.Background(), authorization, Request{
		Method: "MKCOL", URL: "https://example.com/dav/root/other",
	}); !errors.Is(err, ErrDenied) {
		t.Fatalf("ungranted scoped path accepted: %v", err)
	}
	if _, err := c.DoAuthorized(context.Background(), authorization, Request{
		Method: "MOVE", URL: "https://example.com/dav/root/old",
		Headers: http.Header{"Destination": {"https://example.com/dav/root/other"}},
	}); !errors.Is(err, ErrDenied) {
		t.Fatalf("ungranted MOVE destination accepted: %v", err)
	}

	c = testClient(t, "8.8.8.8")
	server := pipeServerExpect(t, c, "HTTP/1.1 201 Created\r\nSet-Cookie: private=value\r\nWWW-Authenticate: Basic realm=test\r\nETag: \"safe\"\r\nContent-Length: 0\r\n\r\n", "MKCOL", "/dav/root/new", nil)
	response, err := c.DoAuthorized(context.Background(), authorization, Request{
		Method: "MKCOL", URL: "https://EXAMPLE.com/dav/root/new",
	})
	if err != nil || response.StatusCode != http.StatusCreated {
		t.Fatalf("authorized MKCOL: %#v, %v", response, err)
	}
	if response.Headers.Get("ETag") != `"safe"` || response.Headers.Get("Set-Cookie") != "" ||
		response.Headers.Get("WWW-Authenticate") != "" {
		t.Fatalf("unexpected scoped response headers: %v", response.Headers)
	}
	if serverErr := <-server; serverErr != nil {
		t.Fatal(serverErr)
	}

	c = testClient(t, "8.8.8.8")
	server = pipeServerExpect(t, c, "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n", "MOVE", "/dav/root/old", nil)
	response, err = c.DoAuthorized(context.Background(), authorization, Request{
		Method: "MOVE", URL: "https://EXAMPLE.com/dav/root/old",
		Headers: http.Header{"Destination": {"https://EXAMPLE.com/dav/root/new"}},
	})
	if err != nil || response.StatusCode != http.StatusNoContent {
		t.Fatalf("authorized MOVE: %#v, %v", response, err)
	}
	if serverErr := <-server; serverErr != nil {
		t.Fatal(serverErr)
	}
}

// TestAuthorizedResponseStreamBounds checks scoped response streaming and its
// byte limit while keeping authentication response headers private.
func TestAuthorizedResponseStreamBounds(t *testing.T) {
	c := testClient(t, "8.8.8.8")
	c.opts.MaxStreamBytes = 3
	authorization, err := NewAuthorization("https://example.com/dav/root/", []PathRule{
		{Method: "GET", Path: "/dav/root/file"},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := pipeServerExpect(t, c, "HTTP/1.1 200 OK\r\nSet-Cookie: private=value\r\nETag: \"stream\"\r\nContent-Length: 4\r\n\r\nfour", "GET", "/dav/root/file", nil)
	response, err := c.DoStreamAuthorized(context.Background(), authorization, Request{
		Method: "GET", URL: "https://EXAMPLE.com/dav/root/file",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Headers.Get("ETag") != `"stream"` || response.Headers.Get("Set-Cookie") != "" {
		t.Fatalf("unexpected scoped response headers: %v", response.Headers)
	}
	_, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("response stream limit: got %v, want ErrTooLarge", err)
	}
	if serverErr := <-server; serverErr != nil {
		t.Fatal(serverErr)
	}
}

// TestAuthorizedStreamingRequest checks direct request streaming and independent
// request/response byte ceilings without buffering the body.
func TestAuthorizedStreamingRequest(t *testing.T) {
	c := testClient(t, "8.8.8.8")
	c.opts.MaxStreamBytes = 5
	authorization, err := NewAuthorization("https://example.com/dav/root/", []PathRule{
		{Method: "PUT", Path: "/dav/root/file"},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := pipeServerExpect(t, c, "HTTP/1.1 201 Created\r\nSet-Cookie: private=value\r\nETag: \"upload\"\r\nContent-Length: 0\r\n\r\n", "PUT", "/dav/root/file", func(body []byte) error {
		if string(body) != "hello" {
			return fmt.Errorf("server received %q", body)
		}
		return nil
	})
	response, err := c.DoStreamRequestAuthorized(context.Background(), authorization, StreamRequest{
		Method: "PUT", URL: "https://EXAMPLE.com/dav/root/file",
		Body: strings.NewReader("hello extra"), ContentLength: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || response.Headers.Get("ETag") != `"upload"` ||
		response.Headers.Get("Set-Cookie") != "" {
		t.Fatalf("unexpected stream response: %#v", response)
	}
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if serverErr := <-server; serverErr != nil {
		t.Fatal(serverErr)
	}

	c = testClient(t, "8.8.8.8")
	c.opts.MaxStreamBytes = 4
	c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
		t.Error("oversized request stream unexpectedly performed DNS lookup")
		return nil, nil
	}
	if _, err := c.DoStreamRequestAuthorized(context.Background(), authorization, StreamRequest{
		Method: "PUT", URL: "https://example.com/dav/root/file",
		Body: strings.NewReader("hello"), ContentLength: 5,
	}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized request stream: %v", err)
	}
}

// TestHTTPSRequests checks verified TLS, direct vetted dialing, redirects and response limits.
func TestHTTPSRequests(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	tests := []struct {
		name, response string
		wantErr        error
	}{
		{"success", "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok", nil},
		{"redirect", "HTTP/1.1 302 Found\r\nLocation: https://other.example/\r\nContent-Length: 0\r\n\r\n", ErrRedirect},
		{"body limit", "HTTP/1.1 200 OK\r\nContent-Length: 1048577\r\n\r\n" + strings.Repeat("x", MaxBodyBytes+1), ErrTooLarge},
		{"header limit", "HTTP/1.1 200 OK\r\nX-Large: " + strings.Repeat("x", MaxHeaderBytes+1) + "\r\n\r\n", errors.New("header")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testClient(t, "8.8.8.8")
			server := pipeServer(t, c, tt.response)
			resp, err := c.Do(context.Background(), Request{Method: "GET", URL: "https://EXAMPLE.com/path"})
			if tt.wantErr == nil {
				if err != nil || resp.StatusCode != 200 || string(resp.Body) != "ok" {
					t.Fatalf("response %#v, error %v", resp, err)
				}
			} else if err == nil || tt.name != "header limit" && !errors.Is(err, tt.wantErr) {
				t.Fatalf("got %v, want %v", err, tt.wantErr)
			}
			if serverErr := <-server; serverErr != nil && tt.name != "redirect" && tt.name != "header limit" {
				t.Fatal(serverErr)
			}
		})
	}
}

// TestCancellationAndTLSFailure checks DNS cancellation and certificate verification.
func TestCancellationAndTLSFailure(t *testing.T) {
	c := testClient(t, "8.8.8.8")
	c.resolve = func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Do(ctx, Request{Method: "GET", URL: "https://example.com"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	c = testClient(t, "8.8.8.8")
	server := pipeServer(t, c, "")
	c.roots = x509.NewCertPool()
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "https://example.com"}); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	<-server
	c, err := New([]Destination{{Hostname: "other.example", Port: 443}})
	if err != nil {
		t.Fatal(err)
	}
	c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}
	server = pipeServer(t, c, "")
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "https://other.example"}); err == nil {
		t.Fatal("certificate for a different hostname accepted")
	}
	<-server
}

// TestDialCancellationAndFallback checks that dialing uses vetted IPs and stops on cancellation.
func TestDialCancellationAndFallback(t *testing.T) {
	c := testClient(t, "8.8.8.8", "1.1.1.1")
	var dialed []string
	stopped := make(chan struct{})
	c.dial = func(ctx context.Context, _, address string) (net.Conn, error) {
		dialed = append(dialed, address)
		if len(dialed) == 1 {
			return nil, errors.New("unreachable")
		}
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := c.Do(ctx, Request{Method: "GET", URL: "https://example.com"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dial cancellation: %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("dial continued after request deadline")
	}
	if strings.Join(dialed, ",") != "8.8.8.8:443,1.1.1.1:443" {
		t.Fatalf("unexpected dial sequence: %v", dialed)
	}
}

// TestApprovalCopiesAndPorts checks exact port matching and copied configuration.
func TestApprovalCopiesAndPorts(t *testing.T) {
	approvals := []Destination{{Hostname: "EXAMPLE.com", Port: 8443}}
	c, err := New(approvals)
	if err != nil {
		t.Fatal(err)
	}
	approvals[0] = Destination{Hostname: "other.example", Port: 443}
	c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}
	dialed := ""
	c.dial = func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = address
		return nil, errors.New("test dial failure")
	}
	_, err = c.Do(context.Background(), Request{Method: "GET", URL: "https://example.com:8443/path"})
	if err == nil || errors.Is(err, ErrDenied) || dialed != "8.8.8.8:8443" {
		t.Fatalf("approved port: dialed %q, error %v", dialed, err)
	}
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "https://example.com"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("unapproved port: %v", err)
	}
}

// TestPrivateAndInsecureOptions checks opt-in private IP/hostname and HTTP exceptions.
func TestPrivateAndInsecureOptions(t *testing.T) {
	// Default options deny HTTP and private IPs even when explicitly approved.
	if _, err := NewWithOptions([]Destination{{Hostname: "127.0.0.1", Port: 8080}}, Options{}); !errors.Is(err, ErrDenied) {
		t.Fatalf("default options accepted IP literal: %v", err)
	}
	c, err := NewWithOptions([]Destination{{Hostname: "127.0.0.1", Port: 8080}, {Hostname: "localhost", Port: 11434}}, Options{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "http://127.0.0.1:8080/v1/models"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("HTTP accepted without AllowInsecureHTTP: %v", err)
	}
	// Plain HTTP requires AllowInsecureHTTP alongside an exact host/port approval.
	c, err = NewWithOptions([]Destination{{Hostname: "127.0.0.1", Port: 8080}}, Options{AllowPrivate: true, AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	c.dial = func(_ context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != "127.0.0.1:8080" {
			return nil, fmt.Errorf("unexpected dial %s %s", network, address)
		}
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			if _, err := http.ReadRequest(bufio.NewReader(server)); err != nil {
				return
			}
			_, _ = io.WriteString(server, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nhi")
		}()
		return client, nil
	}
	resp, err := c.Do(context.Background(), Request{Method: "GET", URL: "http://127.0.0.1:8080/v1/models"})
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "hi" {
		t.Fatalf("approved local HTTP failed: %#v, %v", resp, err)
	}
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "http://127.0.0.1:8081/v1/models"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("unapproved local port accepted: %v", err)
	}
}

// TestDoStream checks streamed reads, redirect rejection and the stream byte ceiling.
func TestDoStream(t *testing.T) {
	c := testClient(t, "8.8.8.8")
	c.opts.MaxStreamBytes = 10
	server := pipeServer(t, c, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello")
	sr, err := c.DoStream(context.Background(), Request{Method: "GET", URL: "https://EXAMPLE.com/path"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(sr.Body)
	sr.Body.Close()
	if err != nil || string(data) != "hello" {
		t.Fatalf("stream read: %q, %v", data, err)
	}
	if serverErr := <-server; serverErr != nil {
		t.Fatal(serverErr)
	}

	c = testClient(t, "8.8.8.8")
	c.opts.MaxStreamBytes = 4
	server = pipeServer(t, c, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\n123456")
	sr, err = c.DoStream(context.Background(), Request{Method: "GET", URL: "https://EXAMPLE.com/path"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(sr.Body)
	sr.Body.Close()
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("stream limit: got %v, want ErrTooLarge", err)
	}
	<-server

	c = testClient(t, "8.8.8.8")
	server = pipeServer(t, c, "HTTP/1.1 302 Found\r\nLocation: https://other.example/\r\nContent-Length: 0\r\n\r\n")
	if _, err := c.DoStream(context.Background(), Request{Method: "GET", URL: "https://EXAMPLE.com/path"}); !errors.Is(err, ErrRedirect) {
		t.Fatalf("stream redirect: got %v, want ErrRedirect", err)
	}
	<-server
}

// TestDialTCPAppliesTheSamePolicy checks that raw TCP dialling needs an exact
// approval and public addresses, and dials only the vetted address.
func TestDialTCPAppliesTheSamePolicy(t *testing.T) {
	ctx := context.Background()
	c := testClient(t, "8.8.8.8")
	if _, _, err := c.DialTCP(ctx, "example.com", 25); !errors.Is(err, ErrDenied) {
		t.Fatalf("unapproved port: %v", err)
	}
	if _, _, err := c.DialTCP(ctx, "other.example.com", 443); !errors.Is(err, ErrDenied) {
		t.Fatalf("unapproved host: %v", err)
	}
	var dialed string
	c.dial = func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = address
		a, b := net.Pipe()
		_ = b.Close()
		return a, nil
	}
	conn, host, err := c.DialTCP(ctx, "EXAMPLE.com", 443)
	if err != nil || host != "example.com" || dialed != "8.8.8.8:443" {
		t.Fatalf("dial %q host %q err %v", dialed, host, err)
	}
	_ = conn.Close()
	private := testClient(t, "10.0.0.1")
	if _, _, err := private.DialTCP(ctx, "example.com", 443); !errors.Is(err, ErrDenied) {
		t.Fatalf("private address: %v", err)
	}
}

// TestSingleLabelLookupIsPinned checks that the resolver is asked for the
// exact approved name, single-label names included: the trailing dot that
// disables search-domain expansion must not depend on the name containing a
// dot, or an approved "nas" could resolve as nas.<search-suffix>.
func TestSingleLabelLookupIsPinned(t *testing.T) {
	c, err := NewWithOptions([]Destination{{Hostname: "nas", Port: 80}, {Hostname: "example.com", Port: 443}}, Options{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	var lookups []string
	c.resolve = func(_ context.Context, network, host string) ([]netip.Addr, error) {
		lookups = append(lookups, host)
		return []netip.Addr{netip.MustParseAddr("192.0.2.10")}, nil
	}
	if _, err := c.vet(context.Background(), "nas", true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.vet(context.Background(), "example.com", true); err != nil {
		t.Fatal(err)
	}
	if len(lookups) != 2 || lookups[0] != "nas." || lookups[1] != "example.com." {
		t.Fatalf("lookups not pinned to the approved names: %q", lookups)
	}
}

// TestPerDestinationFlagsAreNotShared checks that one destination's private or
// insecure permission never widens another's: with two approved hosts, only
// the one carrying the flag may resolve to a private address or use plain
// HTTP, even though both are approved.
func TestPerDestinationFlagsAreNotShared(t *testing.T) {
	c, err := NewWithOptions([]Destination{
		{Hostname: "nas.example.com", Port: 443, AllowPrivate: true, AllowInsecureHTTP: true},
		{Hostname: "api.example.com", Port: 443},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	c.resolve = func(_ context.Context, network, host string) ([]netip.Addr, error) {
		switch host {
		case "nas.example.com.":
			return []netip.Addr{netip.MustParseAddr("192.168.1.10")}, nil
		case "api.example.com.":
			return []netip.Addr{netip.MustParseAddr("192.168.1.20")}, nil
		}
		return nil, fmt.Errorf("unexpected lookup %s", host)
	}
	dialed := ""
	c.dial = func(_ context.Context, network, address string) (net.Conn, error) {
		dialed = address
		return nil, fmt.Errorf("no server in test")
	}

	// The flagged destination may resolve private and gets as far as dialing.
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "https://nas.example.com/"}); err == nil || errors.Is(err, ErrDenied) {
		t.Fatalf("flagged destination denied before dial: %v", err)
	}
	if dialed != "192.168.1.10:443" {
		t.Fatalf("flagged destination dialed %q", dialed)
	}

	// The unflagged destination resolving to a private address is denied,
	// even though the other approved destination allows private networks.
	dialed = ""
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "https://api.example.com/"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("unflagged destination reached private address: %v (dialed %q)", err, dialed)
	}
	if dialed != "" {
		t.Fatalf("unflagged destination dialed %q", dialed)
	}

	// Plain HTTP is likewise per destination.
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "http://api.example.com/"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("unflagged destination used plain HTTP: %v", err)
	}
}
