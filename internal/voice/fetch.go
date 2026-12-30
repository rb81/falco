// This file is the download client for voice files. It uses the shared
// egress client, which allows HTTPS to approved hosts only and never follows
// a redirect by itself. Because model hosts often hand large files to a CDN,
// this client follows a redirect itself, but only a few hops, only over
// HTTPS and only to host names the plugin declared in redirect_hosts, each
// hop through a fresh client that approves just that host.
package voice

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"falco/internal/httpegress"
)

// maxHops bounds how many redirects one download may follow.
const maxHops = 4

// Fetcher opens one file for reading from offset on. It is an interface so
// tests can serve files without a network.
type Fetcher interface {
	Fetch(ctx context.Context, rawURL string, offset, maxBytes int64, redirectHosts []string) (*FetchResponse, error)
}

// FetchResponse is an open download. Status is 200 (whole file) or 206
// (from the requested offset); Start is the byte the body starts at.
type FetchResponse struct {
	Status int
	Start  int64
	Body   io.ReadCloser
}

// EgressFetcher downloads through the egress client.
type EgressFetcher struct {
	// Options relax the egress policy; tests only.
	Options httpegress.Options
}

// Fetch opens rawURL, following redirects to the allowed hosts only.
func (e EgressFetcher) Fetch(ctx context.Context, rawURL string, offset, maxBytes int64, redirectHosts []string) (*FetchResponse, error) {
	current, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("voice: bad download URL")
	}
	first := current.Host
	for hop := 0; hop <= maxHops; hop++ {
		resp, next, err := e.once(ctx, current, offset, maxBytes)
		if err != nil {
			return nil, err
		}
		if resp != nil {
			return resp, nil
		}
		if hop == maxHops || !allowedRedirect(next, current, first, redirectHosts) {
			return nil, fmt.Errorf("voice: redirect to %q is not allowed for this source", next.Hostname())
		}
		current = next
	}
	return nil, errors.New("voice: too many redirects")
}

// once makes one request. It returns either a response or the redirect target.
func (e EgressFetcher) once(ctx context.Context, u *url.URL, offset, maxBytes int64) (*FetchResponse, *url.URL, error) {
	port := uint16(443)
	if u.Port() != "" {
		var p int
		if _, err := fmt.Sscanf(u.Port(), "%d", &p); err != nil || p < 1 || p > 65535 {
			return nil, nil, errors.New("voice: bad port")
		}
		port = uint16(p)
	}
	opts := e.Options
	opts.MaxStreamBytes = int(maxBytes)
	opts.RequestTimeout = 30 * time.Second
	client, err := httpegress.NewWithOptions([]httpegress.Destination{{Hostname: strings.ToLower(u.Hostname()), Port: port}}, opts)
	if err != nil {
		return nil, nil, err
	}
	headers := http.Header{"Accept-Encoding": {"identity"}}
	if offset > 0 {
		headers.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := client.DoStream(ctx, httpegress.Request{Method: "GET", URL: u.String(), Headers: headers})
	var redirect *httpegress.RedirectError
	if errors.As(err, &redirect) {
		next, perr := u.Parse(redirect.Location)
		if perr != nil || redirect.Location == "" {
			return nil, nil, errors.New("voice: the server sent an unusable redirect")
		}
		return nil, next, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("voice: download failed: %w", err)
	}
	out := &FetchResponse{Status: resp.StatusCode, Body: resp.Body}
	if resp.StatusCode == http.StatusPartialContent {
		var start int64
		if _, err := fmt.Sscanf(resp.Headers.Get("Content-Range"), "bytes %d-", &start); err != nil {
			resp.Body.Close()
			return nil, nil, errors.New("voice: the server sent an unusable range")
		}
		out.Start = start
	}
	return out, nil, nil
}

// allowedRedirect says whether a redirect target may be followed: the host
// must be the source's own host or match a declared pattern ("name" or
// "*.suffix"), IP literals are refused, and the scheme must never downgrade —
// an https hop never redirects to plain http; plain http is followed only
// from a plain http hop, which itself required the explicit insecure opt-in.
func allowedRedirect(next, current *url.URL, firstHost string, patterns []string) bool {
	if next.Scheme != "https" && !(next.Scheme == "http" && current.Scheme == "http") {
		return false
	}
	host := strings.ToLower(next.Hostname())
	if net.ParseIP(host) != nil {
		return false
	}
	if next.Host == firstHost {
		return true
	}
	for _, p := range patterns {
		if p == host || strings.HasPrefix(p, "*.") && strings.HasSuffix(host, p[1:]) {
			return true
		}
	}
	return false
}
