// Tests for the plugin store client: the listing format round-trips, the
// opt-in state defaults to off and gates enabling on terms acceptance, the
// cache stores and returns listings, and the fetch client revalidates with
// ETags, respects the freshness window and serves a stale cache offline.
package pluginstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"falco/internal/httpegress"
	"falco/internal/storage"
)

// testStore opens a fresh migrated database and returns a Store on it.
func testStore(t *testing.T) *Store {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewStore(db)
}

// fixtureIndex is a small valid listing for parse and fetch tests.
const fixtureIndex = `plugins:
    - id: hello-calendar
      name: Hello Calendar
      adapter: calendar
      purpose: A test plugin.
      author: Test Author
      author_url: ""
      repo: ""
      licence: Apache-2.0
      latest: 1.0.0
      versions:
        - version: 1.0.0
          published: "2026-01-01"
          digest: abc123
          zip_sha256: def456
          size: 100
          url: plugins/hello-calendar/versions/1.0.0/plugin.zip
`

// TestFormatRoundTrip checks that a marshaled index parses back to the same value.
func TestFormatRoundTrip(t *testing.T) {
	idx, err := ParseIndex([]byte(fixtureIndex))
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Plugins) != 1 || idx.Plugins[0].ID != "hello-calendar" || idx.Plugins[0].Latest != "1.0.0" {
		t.Fatalf("unexpected parse: %+v", idx)
	}
	if idx.Plugins[0].Versions[0].URL != "plugins/hello-calendar/versions/1.0.0/plugin.zip" {
		t.Errorf("unexpected version URL: %+v", idx.Plugins[0].Versions[0])
	}
	data, err := Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseIndex(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Plugins) != 1 || back.Plugins[0].Versions[0].Digest != "abc123" {
		t.Errorf("round-trip changed the index: %+v", back)
	}
	if _, err := ParseIndex([]byte("plugins: [not valid")); err == nil {
		t.Errorf("invalid YAML was accepted")
	}
}

// TestStateDefaultsOff checks that a fresh database has the store off and no terms.
func TestStateDefaultsOff(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	enabled, err := s.Enabled(ctx)
	if err != nil || enabled {
		t.Fatalf("Enabled = %v, %v; want false, nil", enabled, err)
	}
	v, err := s.TermsVersion(ctx)
	if err != nil || v != "" {
		t.Fatalf("TermsVersion = %q, %v; want empty", v, err)
	}
	if _, _, _, ok, err := s.CachedIndex(ctx); err != nil || ok {
		t.Fatalf("CachedIndex ok = %v, %v; want false, nil", ok, err)
	}
}

// TestEnableRequiresTerms checks the terms gate: enabling without accepting
// the current terms fails, accepting a wrong version fails, and accepting the
// current version allows enabling. Disabling never needs terms.
func TestEnableRequiresTerms(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if err := s.SetEnabled(ctx, true); !errors.Is(err, ErrTermsRequired) {
		t.Fatalf("SetEnabled(true) error = %v, want ErrTermsRequired", err)
	}
	if err := s.AcceptTerms(ctx, "1999-01-01"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("AcceptTerms(wrong) error = %v, want ErrInvalid", err)
	}
	if err := s.AcceptTerms(ctx, CurrentTermsVersion); err != nil {
		t.Fatal(err)
	}
	if err := s.SetEnabled(ctx, true); err != nil {
		t.Fatalf("SetEnabled(true) after acceptance: %v", err)
	}
	if on, _ := s.Enabled(ctx); !on {
		t.Fatalf("store not enabled after SetEnabled(true)")
	}
	if err := s.SetEnabled(ctx, false); err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}
	if on, _ := s.Enabled(ctx); on {
		t.Fatalf("store still enabled after SetEnabled(false)")
	}
	// Terms survive a disable, so re-enabling does not ask again.
	if err := s.SetEnabled(ctx, true); err != nil {
		t.Fatalf("re-enable after disable: %v", err)
	}
}

// TestActiveFailClosed checks that Active requires both the enabled flag and
// a current terms acceptance, so a terms bump counts as off.
func TestActiveFailClosed(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if active, err := s.Active(ctx); err != nil || active {
		t.Fatalf("Active on fresh store = %v, %v", active, err)
	}
	if err := s.AcceptTerms(ctx, CurrentTermsVersion); err != nil {
		t.Fatal(err)
	}
	if err := s.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if active, err := s.Active(ctx); err != nil || !active {
		t.Fatalf("Active after enable = %v, %v", active, err)
	}
	// Simulate a terms text change: the accepted version is no longer current.
	if _, err := s.db.Exec(`UPDATE plugin_store_state SET terms_version = '2000-01-01' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if active, err := s.Active(ctx); err != nil || active {
		t.Fatalf("Active after terms bump = %v, %v; want false", active, err)
	}
	if on, _ := s.Enabled(ctx); !on {
		t.Fatalf("terms bump should not clear the enabled flag")
	}
}

// fakeStreamDoer answers DoStream with scripted bodies for download tests.
type fakeStreamDoer struct {
	fakeDoer
	streams    []*httpegress.StreamResponse
	streamErrs []error
}

func (f *fakeStreamDoer) DoStream(ctx context.Context, req httpegress.Request) (*httpegress.StreamResponse, error) {
	f.requests = append(f.requests, req)
	if len(f.streamErrs) > 0 {
		err := f.streamErrs[0]
		f.streamErrs = f.streamErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	if len(f.streams) == 0 {
		return nil, errors.New("no scripted stream")
	}
	resp := f.streams[0]
	f.streams = f.streams[1:]
	return resp, nil
}

// streamResponse builds a 200 StreamResponse over body.
func streamResponse(body []byte) *httpegress.StreamResponse {
	return &httpegress.StreamResponse{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}
}

// downloadTestZip packs a minimal valid plugin with the given id and version,
// so download tests exercise the identity check against a real package.
func downloadTestZip(t *testing.T, id, version string) []byte {
	t.Helper()
	src := `/*
---
id: ` + id + `
name: X
version: ` + version + `
author: Test Author
published: "2026-01-01"
adapter: calendar
purpose: A test plugin.
permissions:
  helpers: [log]
---
*/
export function list_events() { return []; }
`
	return updateZip(t, src)
}

// TestDownloadPackage checks the package cache and the verified download:
// a cache hit makes no request, a fetch verifies size and hash before
// caching, and a mismatch fails with ErrIntegrity and caches nothing.
func TestDownloadPackage(t *testing.T) {
	ctx := context.Background()
	body := downloadTestZip(t, "x", "1.0.0")
	sum := sha256.Sum256(body)
	entry := IndexVersion{Version: "1.0.0", Size: len(body), ZipSHA256: hex.EncodeToString(sum[:]), URL: "plugins/x/versions/1.0.0/plugin.zip"}

	// Fetch, verify, cache.
	s := testStore(t)
	d := &fakeStreamDoer{streams: []*httpegress.StreamResponse{streamResponse(body)}}
	c := newClientWithDoer(d, func() time.Time { return time.Now() })
	data, err := c.DownloadPackage(ctx, s, "x", entry)
	if err != nil || !bytes.Equal(data, body) {
		t.Fatalf("DownloadPackage = %d bytes, %v", len(data), err)
	}
	if len(d.requests) != 1 || d.requests[0].URL != BaseURL+entry.URL {
		t.Fatalf("unexpected request: %+v", d.requests)
	}
	if cached, sha, ok, _ := s.CachedPackage(ctx, "x", "1.0.0"); !ok || !bytes.Equal(cached, body) || sha != entry.ZipSHA256 {
		t.Fatalf("package not cached: %d bytes %q %v", len(cached), sha, ok)
	}

	// Cache hit: no request, even offline.
	d2 := &fakeStreamDoer{streamErrs: []error{errors.New("offline")}}
	c2 := newClientWithDoer(d2, func() time.Time { return time.Now() })
	if data, err := c2.DownloadPackage(ctx, s, "x", entry); err != nil || !bytes.Equal(data, body) {
		t.Fatalf("cache hit = %d bytes, %v", len(data), err)
	}
	if len(d2.requests) != 0 {
		t.Fatalf("cache hit still fetched: %v", d2.requests)
	}

	// Hash mismatch: ErrIntegrity, nothing cached.
	s3 := testStore(t)
	bad := entry
	bad.ZipSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	d3 := &fakeStreamDoer{streams: []*httpegress.StreamResponse{streamResponse(body)}}
	c3 := newClientWithDoer(d3, func() time.Time { return time.Now() })
	if _, err := c3.DownloadPackage(ctx, s3, "x", bad); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("hash mismatch error = %v, want ErrIntegrity", err)
	}
	if _, _, ok, _ := s3.CachedPackage(ctx, "x", "1.0.0"); ok {
		t.Fatalf("mismatched package was cached")
	}

	// Size mismatch: also ErrIntegrity.
	badSize := entry
	badSize.Size = len(body) + 1
	d4 := &fakeStreamDoer{streams: []*httpegress.StreamResponse{streamResponse(body)}}
	c4 := newClientWithDoer(d4, func() time.Time { return time.Now() })
	if _, err := c4.DownloadPackage(ctx, testStore(t), "x", badSize); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("size mismatch error = %v, want ErrIntegrity", err)
	}

	// A stale cache with a different hash is refetched, not served.
	s5 := testStore(t)
	if err := s5.PutCachedPackage(ctx, "x", "1.0.0", []byte("old!"), "deadbeef"); err != nil {
		t.Fatal(err)
	}
	d5 := &fakeStreamDoer{streams: []*httpegress.StreamResponse{streamResponse(body)}}
	c5 := newClientWithDoer(d5, func() time.Time { return time.Now() })
	if data, err := c5.DownloadPackage(ctx, s5, "x", entry); err != nil || !bytes.Equal(data, body) {
		t.Fatalf("stale cache refetch = %d bytes, %v", len(data), err)
	}
	if len(d5.requests) != 1 {
		t.Fatalf("stale cache was served without a fetch")
	}
}

// TestPackageCacheDelete checks the uninstall-keeps / delete-purges split.
func TestPackageCacheDelete(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if err := s.PutCachedPackage(ctx, "x", "1.0.0", []byte("a"), "sa"); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCachedPackage(ctx, "x", "1.1.0", []byte("b"), "sb"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCachedPackage(ctx, "x", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := s.CachedPackage(ctx, "x", "1.0.0"); ok {
		t.Fatalf("deleted version still cached")
	}
	if _, _, ok, _ := s.CachedPackage(ctx, "x", "1.1.0"); !ok {
		t.Fatalf("other version lost")
	}
	if err := s.DeleteCachedPackages(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := s.CachedPackage(ctx, "x", "1.1.0"); ok {
		t.Fatalf("delete did not purge every version")
	}
}

// TestCacheRoundTrip checks that a stored listing comes back with its ETag and time.
func TestCacheRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	when := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	if err := s.PutCachedIndex(ctx, []byte(fixtureIndex), "etag-1", when); err != nil {
		t.Fatal(err)
	}
	data, etag, fetchedAt, ok, err := s.CachedIndex(ctx)
	if err != nil || !ok {
		t.Fatalf("CachedIndex ok = %v, %v", ok, err)
	}
	if string(data) != fixtureIndex || etag != "etag-1" || !fetchedAt.Equal(when) {
		t.Errorf("cache returned %q %q %v", data, etag, fetchedAt)
	}
}

// fakeDoer answers Do with scripted responses and records requests.
type fakeDoer struct {
	responses []*httpegress.Response
	errs      []error
	requests  []httpegress.Request
}

func (f *fakeDoer) Do(ctx context.Context, req httpegress.Request) (*httpegress.Response, error) {
	f.requests = append(f.requests, req)
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		if err != nil {
			return nil, err
		}
	}
	if len(f.responses) == 0 {
		return nil, errors.New("no scripted response")
	}
	resp := f.responses[0]
	f.responses = f.responses[1:]
	return resp, nil
}

// DoStream is not scripted on the plain fake; download tests use fakeStreamDoer.
func (f *fakeDoer) DoStream(ctx context.Context, req httpegress.Request) (*httpegress.StreamResponse, error) {
	return nil, errors.New("no scripted stream")
}

// okResponse builds a 200 response with a body and ETag.
func okResponse(body string, etag string) *httpegress.Response {
	return &httpegress.Response{
		StatusCode: 200,
		Headers:    map[string][]string{"Etag": {etag}},
		Body:       []byte(body),
	}
}

// TestFetchIndex checks the plain fetch, the ETag revalidation request and
// the status and size guards.
func TestFetchIndex(t *testing.T) {
	ctx := context.Background()
	now := func() time.Time { return time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC) }

	d := &fakeDoer{responses: []*httpegress.Response{okResponse(fixtureIndex, "e1")}}
	c := newClientWithDoer(d, now)
	data, etag, notModified, err := c.FetchIndex(ctx, "")
	if err != nil || notModified || etag != "e1" || string(data) != fixtureIndex {
		t.Fatalf("FetchIndex = %q %q %v %v", data, etag, notModified, err)
	}
	if d.requests[0].URL != BaseURL+"index.yaml" || d.requests[0].Headers.Get("If-None-Match") != "" {
		t.Errorf("unexpected request: %+v", d.requests[0])
	}

	d = &fakeDoer{responses: []*httpegress.Response{{StatusCode: 304}}}
	c = newClientWithDoer(d, now)
	_, etag, notModified, err = c.FetchIndex(ctx, "e1")
	if err != nil || !notModified || etag != "e1" {
		t.Fatalf("304 FetchIndex = %q %v %v", etag, notModified, err)
	}
	if d.requests[0].Headers.Get("If-None-Match") != "e1" {
		t.Errorf("304 request did not send If-None-Match: %+v", d.requests[0].Headers)
	}

	d = &fakeDoer{responses: []*httpegress.Response{{StatusCode: 500}}}
	c = newClientWithDoer(d, now)
	if _, _, _, err := c.FetchIndex(ctx, ""); err == nil {
		t.Errorf("status 500 was accepted")
	}

	d = &fakeDoer{responses: []*httpegress.Response{okResponse(string(make([]byte, maxIndexBytes+1)), "e")}}
	c = newClientWithDoer(d, now)
	if _, _, _, err := c.FetchIndex(ctx, ""); err == nil {
		t.Errorf("oversized index was accepted")
	}
}

// TestIndexCaching checks the cache-aside behavior: fresh cache is served
// without a request, a stale cache revalidates, a 304 refreshes the fetch
// time, a force refetches, and a network failure serves the stale cache.
func TestIndexCaching(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	now := start
	clock := func() time.Time { return now }

	// Fresh cache: no request at all.
	s := testStore(t)
	if err := s.PutCachedIndex(ctx, []byte(fixtureIndex), "e1", start); err != nil {
		t.Fatal(err)
	}
	d := &fakeDoer{}
	c := newClientWithDoer(d, clock)
	if _, err := c.Index(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	if len(d.requests) != 0 {
		t.Errorf("fresh cache still fetched: %d requests", len(d.requests))
	}

	// Stale cache: revalidates with the ETag; a 304 marks it fresh again.
	now = start.Add(indexTTL + time.Minute)
	d = &fakeDoer{responses: []*httpegress.Response{{StatusCode: 304}}}
	c = newClientWithDoer(d, clock)
	if _, err := c.Index(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	if len(d.requests) != 1 || d.requests[0].Headers.Get("If-None-Match") != "e1" {
		t.Errorf("stale cache did not revalidate: %+v", d.requests)
	}
	if _, _, fetchedAt, _, _ := s.CachedIndex(ctx); !fetchedAt.Equal(now) {
		t.Errorf("304 did not refresh fetched_at: %v", fetchedAt)
	}

	// Force refetches even when fresh, and stores the new listing.
	now = start.Add(indexTTL + 2*time.Minute)
	d = &fakeDoer{responses: []*httpegress.Response{okResponse(fixtureIndex, "e2")}}
	c = newClientWithDoer(d, clock)
	if _, err := c.Index(ctx, s, true); err != nil {
		t.Fatal(err)
	}
	if _, etag, _, _, _ := s.CachedIndex(ctx); etag != "e2" {
		t.Errorf("force refetch did not store the new etag: %q", etag)
	}

	// Network failure with a cache serves the stale listing; without a cache it fails.
	now = start.Add(indexTTL + 3*time.Minute)
	d = &fakeDoer{errs: []error{errors.New("offline")}}
	c = newClientWithDoer(d, clock)
	if _, err := c.Index(ctx, s, false); err != nil {
		t.Errorf("stale cache not served offline: %v", err)
	}
	empty := testStore(t)
	d = &fakeDoer{errs: []error{errors.New("offline")}}
	c = newClientWithDoer(d, clock)
	if _, err := c.Index(ctx, empty, false); err == nil {
		t.Errorf("fetch failure without cache was not returned")
	}
}

// TestDownloadPackageIdentityMismatch checks that a hash-verified zip whose
// inside declares a different id or version than the listing entry is refused
// with ErrIntegrity and never cached: the hash pin alone cannot catch a
// registry that publishes one plugin under another's entry.
func TestDownloadPackageIdentityMismatch(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		zipID, zipVersion string
	}{
		"wrong id":      {"y", "1.0.0"},
		"wrong version": {"x", "2.0.0"},
	} {
		body := downloadTestZip(t, tc.zipID, tc.zipVersion)
		sum := sha256.Sum256(body)
		entry := IndexVersion{Version: "1.0.0", Size: len(body), ZipSHA256: hex.EncodeToString(sum[:]), URL: "plugins/x/versions/1.0.0/plugin.zip"}
		s := testStore(t)
		d := &fakeStreamDoer{streams: []*httpegress.StreamResponse{streamResponse(body)}}
		c := newClientWithDoer(d, func() time.Time { return time.Now() })
		if _, err := c.DownloadPackage(ctx, s, "x", entry); !errors.Is(err, ErrIntegrity) {
			t.Errorf("%s: error = %v, want ErrIntegrity", name, err)
		}
		if _, _, ok, _ := s.CachedPackage(ctx, "x", "1.0.0"); ok {
			t.Errorf("%s: mismatched package was cached", name)
		}
	}
}

// TestDownloadPackageCacheHitReverified checks that a cache hit re-hashes the
// cached bytes instead of trusting the recorded hash column: tampered bytes
// whose record still matches the listing are not served, and the client
// falls through to a refetch.
func TestDownloadPackageCacheHitReverified(t *testing.T) {
	ctx := context.Background()
	body := downloadTestZip(t, "x", "1.0.0")
	sum := sha256.Sum256(body)
	entry := IndexVersion{Version: "1.0.0", Size: len(body), ZipSHA256: hex.EncodeToString(sum[:]), URL: "plugins/x/versions/1.0.0/plugin.zip"}

	// The record claims the entry's hash, but the bytes were tampered with.
	s := testStore(t)
	if err := s.PutCachedPackage(ctx, "x", "1.0.0", []byte("tampered"), entry.ZipSHA256); err != nil {
		t.Fatal(err)
	}
	// Offline: the refetch fails, and the tampered bytes are not served.
	d := &fakeStreamDoer{streamErrs: []error{errors.New("offline")}}
	c := newClientWithDoer(d, func() time.Time { return time.Now() })
	data, err := c.DownloadPackage(ctx, s, "x", entry)
	if err == nil {
		t.Fatalf("tampered cache served %d bytes", len(data))
	}
	if string(data) == "tampered" {
		t.Fatal("tampered bytes were served")
	}

	// Online: the refetch replaces the tampered row with the verified zip.
	d2 := &fakeStreamDoer{streams: []*httpegress.StreamResponse{streamResponse(body)}}
	c2 := newClientWithDoer(d2, func() time.Time { return time.Now() })
	data, err = c2.DownloadPackage(ctx, s, "x", entry)
	if err != nil || !bytes.Equal(data, body) {
		t.Fatalf("refetch after tamper = %d bytes, %v", len(data), err)
	}
}

// TestPackageCacheBounded checks the package cache evicts the oldest entries
// beyond its bound, so browsing the store cannot grow the database forever.
func TestPackageCacheBounded(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	for i := 0; i < maxCachedPackages+4; i++ {
		version := fmt.Sprintf("1.0.%d", i)
		if err := s.PutCachedPackage(ctx, "x", version, []byte(version), "sha"); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM plugin_store_packages`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != maxCachedPackages {
		t.Fatalf("cache holds %d packages, want %d", n, maxCachedPackages)
	}
	// The newest version survives; the oldest was evicted.
	if _, _, ok, _ := s.CachedPackage(ctx, "x", fmt.Sprintf("1.0.%d", maxCachedPackages+3)); !ok {
		t.Fatal("newest package was evicted")
	}
	if _, _, ok, _ := s.CachedPackage(ctx, "x", "1.0.0"); ok {
		t.Fatal("oldest package was not evicted")
	}
}

// TestIndexMalformedNotCached checks that a 200 answer that does not parse as
// a listing is returned as an error and never written to the cache, so it
// cannot poison every read until a successful refetch.
func TestIndexMalformedNotCached(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	d := &fakeDoer{responses: []*httpegress.Response{okResponse("this is not yaml: [", "e1")}}
	c := newClientWithDoer(d, func() time.Time { return time.Now() })
	if _, err := c.Index(ctx, s, false); err == nil {
		t.Fatal("malformed listing accepted")
	}
	if _, _, _, ok, _ := s.CachedIndex(ctx); ok {
		t.Fatal("malformed listing was cached")
	}
}
