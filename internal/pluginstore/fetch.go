// This file fetches the registry listing over bounded HTTPS and keeps the
// cache fresh: the only approved destination is the registry host, responses
// are size-bounded, ETags avoid re-downloading an unchanged listing, and a
// stale cache is served when the network fails so the store keeps working
// offline.
package pluginstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"falco/internal/httpegress"
	"falco/internal/pluginpkg"
)

// BaseURL is the official registry's base URL. It is hard-coded on purpose:
// the store is an explicit opt-in and this address is part of the trusted
// binary, not a user-supplied setting.
const BaseURL = "https://raw.githubusercontent.com/rb81/falco-plugins/main/"

// registryHost is the only egress destination the client approves.
const registryHost = "raw.githubusercontent.com"

// indexTTL is how long a cached listing counts as fresh before a refetch.
const indexTTL = 30 * time.Minute

// maxIndexBytes bounds the listing the client accepts; it matches the egress
// buffered-body limit so an oversized answer fails before parsing.
const maxIndexBytes = 1 << 20

// ErrIntegrity means a downloaded package did not match the listing entry it
// was fetched for: wrong size or wrong SHA-256. Nothing is cached or installed.
var ErrIntegrity = errors.New("pluginstore: package does not match the registry listing")

// Doer is the bounded HTTPS transport the client uses. *httpegress.Client
// implements it; tests substitute a fake.
type Doer interface {
	Do(ctx context.Context, req httpegress.Request) (*httpegress.Response, error)
	DoStream(ctx context.Context, req httpegress.Request) (*httpegress.StreamResponse, error)
}

// Client fetches the registry listing over bounded HTTPS.
type Client struct {
	doer Doer
	now  func() time.Time
}

// NewClient builds a Client whose only approved destination is the registry
// host on port 443. Streamed bodies are bounded at the package size limit the
// review enforces, so an oversized download fails before it is read.
func NewClient() (*Client, error) {
	c, err := httpegress.NewWithOptions([]httpegress.Destination{{Hostname: registryHost, Port: 443}},
		httpegress.Options{MaxStreamBytes: pluginpkg.MaxZipBytes})
	if err != nil {
		return nil, fmt.Errorf("pluginstore: egress client: %w", err)
	}
	return &Client{doer: c, now: time.Now}, nil
}

// newClientWithDoer is NewClient with an injected transport and clock, for tests.
func newClientWithDoer(d Doer, now func() time.Time) *Client {
	return &Client{doer: d, now: now}
}

// FetchIndex downloads index.yaml. When etag is non-empty the request carries
// If-None-Match; a 304 answers notModified with no data and the same ETag.
func (c *Client) FetchIndex(ctx context.Context, etag string) (data []byte, newETag string, notModified bool, err error) {
	headers := http.Header{}
	if etag != "" {
		headers.Set("If-None-Match", etag)
	}
	resp, err := c.doer.Do(ctx, httpegress.Request{
		Method:  http.MethodGet,
		URL:     BaseURL + "index.yaml",
		Headers: headers,
	})
	if err != nil {
		return nil, "", false, fmt.Errorf("pluginstore: fetch index: %w", err)
	}
	if resp == nil {
		return nil, "", false, fmt.Errorf("pluginstore: fetch index: empty response")
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, fmt.Errorf("pluginstore: fetch index: unexpected status %d", resp.StatusCode)
	}
	if len(resp.Body) > maxIndexBytes {
		return nil, "", false, fmt.Errorf("pluginstore: index exceeds %d bytes", maxIndexBytes)
	}
	return resp.Body, resp.Headers.Get("ETag"), false, nil
}

// DownloadPackage returns the zip of one listed version. The package cache is
// served when it holds the same SHA-256 as the listing entry, so a reinstall
// works offline; the cached bytes are re-verified rather than trusting the
// recorded hash column. Otherwise the zip is fetched over bounded HTTPS and
// verified against the entry's size and SHA-256 before it is cached. A
// mismatch fails with ErrIntegrity and nothing is cached. Either way the
// package inside must declare the id and version the entry names: the hash
// pin proves the zip matches the entry, but entry and zip come from the same
// registry, so a build bug or a compromised registry must not install one
// plugin under another's name.
func (c *Client) DownloadPackage(ctx context.Context, store *Store, pluginID string, entry IndexVersion) ([]byte, error) {
	data, sha, ok, err := store.CachedPackage(ctx, pluginID, entry.Version)
	if err != nil {
		return nil, err
	}
	if ok && sha == entry.ZipSHA256 {
		sum := sha256.Sum256(data)
		if len(data) == entry.Size && hex.EncodeToString(sum[:]) == entry.ZipSHA256 {
			return checkPackageIdentity(data, pluginID, entry)
		}
		// The cached bytes no longer match their record: refetch rather than
		// serve them.
	}
	resp, err := c.doer.DoStream(ctx, httpegress.Request{Method: http.MethodGet, URL: BaseURL + entry.URL})
	if err != nil {
		return nil, fmt.Errorf("pluginstore: download package: %w", err)
	}
	if resp == nil {
		return nil, fmt.Errorf("pluginstore: download package: empty response")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("pluginstore: download package: unexpected status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("pluginstore: download package: %w", err)
	}
	sum := sha256.Sum256(body)
	if len(body) != entry.Size || hex.EncodeToString(sum[:]) != entry.ZipSHA256 {
		return nil, ErrIntegrity
	}
	if _, err := checkPackageIdentity(body, pluginID, entry); err != nil {
		return nil, err
	}
	if err := store.PutCachedPackage(ctx, pluginID, entry.Version, body, entry.ZipSHA256); err != nil {
		return nil, err
	}
	return body, nil
}

// checkPackageIdentity opens a hash-verified zip and refuses it when the
// package inside declares a different plugin id or version than the listing
// entry it was fetched for.
func checkPackageIdentity(data []byte, pluginID string, entry IndexVersion) ([]byte, error) {
	pkg, err := pluginpkg.Open(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIntegrity, err)
	}
	if pkg.Meta.ID != pluginID || pkg.Meta.Version != entry.Version {
		return nil, ErrIntegrity
	}
	return data, nil
}

// Index returns the listing. A fresh cache is served as-is; otherwise the
// client refetches (force skips the freshness check), revalidating with the
// cached ETag. When the network fails, a stale cache is served rather than
// no listing at all; with no cache the fetch error is returned.
func (c *Client) Index(ctx context.Context, store *Store, force bool) (*Index, error) {
	data, etag, fetchedAt, ok, err := store.CachedIndex(ctx)
	if err != nil {
		return nil, err
	}
	if ok && !force && c.now().Sub(fetchedAt) < indexTTL {
		return ParseIndex(data)
	}
	body, newETag, notModified, err := c.FetchIndex(ctx, etag)
	if err != nil {
		if ok {
			return ParseIndex(data)
		}
		return nil, err
	}
	if notModified {
		// The listing is unchanged; mark the cache fresh again.
		if err := store.PutCachedIndex(ctx, data, etag, c.now()); err != nil {
			return nil, err
		}
		return ParseIndex(data)
	}
	// Parse before caching: a malformed listing is never stored, so it cannot
	// poison every read until a successful refetch.
	idx, err := ParseIndex(body)
	if err != nil {
		return nil, err
	}
	if err := store.PutCachedIndex(ctx, body, newETag, c.now()); err != nil {
		return nil, err
	}
	return idx, nil
}
