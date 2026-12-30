// This file fetches the registry listing over bounded HTTPS and keeps the
// cache fresh: the only approved destination is the registry host, responses
// are size-bounded, ETags avoid re-downloading an unchanged listing, and a
// stale cache is served when the network fails so the store keeps working
// offline.
package pluginstore

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"falco/internal/httpegress"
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

// Doer is the bounded HTTPS transport the client uses. *httpegress.Client
// implements it; tests substitute a fake.
type Doer interface {
	Do(ctx context.Context, req httpegress.Request) (*httpegress.Response, error)
}

// Client fetches the registry listing over bounded HTTPS.
type Client struct {
	doer Doer
	now  func() time.Time
}

// NewClient builds a Client whose only approved destination is the registry
// host on port 443.
func NewClient() (*Client, error) {
	c, err := httpegress.New([]httpegress.Destination{{Hostname: registryHost, Port: 443}})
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
	if err := store.PutCachedIndex(ctx, body, newETag, c.now()); err != nil {
		return nil, err
	}
	return ParseIndex(body)
}
