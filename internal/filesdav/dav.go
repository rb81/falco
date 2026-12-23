// Package filesdav implements a bounded WebDAV backend for trusted host code.
package filesdav

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"falco/internal/httpegress"
)

const (
	// MaxTransferBytes bounds one WebDAV upload or download.
	MaxTransferBytes = httpegress.DefaultMaxStreamBytes
	// MaxReadPageBytes bounds one ranged read returned to a caller.
	MaxReadPageBytes = 16 << 10
	// MaxListEntries bounds entries parsed from a shallow collection listing.
	MaxListEntries = 5000
	// MaxListingXMLBytes bounds one PROPFIND response before XML parsing.
	MaxListingXMLBytes = 8 << 20
	maxRootURLBytes    = httpegress.MaxURLBytes
	maxRelativePath    = 4 << 10
	maxPathPart        = 255
)

const propfindBodyXML = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:getcontentlength/><d:getlastmodified/><d:getetag/></d:prop></d:propfind>`

var (
	// ErrInvalidConfig means a WebDAV root or credential set is invalid.
	ErrInvalidConfig = errors.New("filesdav: invalid configuration")
	// ErrInvalidRequest means a path, version token or transfer request is invalid.
	ErrInvalidRequest = errors.New("filesdav: invalid request")
	// ErrClosed means the backend has been closed.
	ErrClosed = errors.New("filesdav: backend is closed")
	// ErrEndpointDenied means the approved HTTP transport rejected the request.
	ErrEndpointDenied = errors.New("filesdav: endpoint is not approved")
	// ErrTransport hides lower-level URL and network details from callers.
	ErrTransport = errors.New("filesdav: transport request failed")
	// ErrRedirect means the server attempted a redirect.
	ErrRedirect = errors.New("filesdav: redirect rejected")
	// ErrTooLarge means a request, response or file exceeds a fixed byte limit.
	ErrTooLarge = errors.New("filesdav: body exceeds size limit")
	// ErrMalformedResponse means a server response is malformed or inconsistent.
	ErrMalformedResponse = errors.New("filesdav: malformed response")
	// ErrListingTooLarge means a shallow listing exceeded its entry ceiling.
	ErrListingTooLarge = errors.New("filesdav: listing exceeds entry limit")
	// ErrNotFound means the requested resource does not exist.
	ErrNotFound = errors.New("filesdav: resource not found")
	// ErrForbidden means the server refused access without exposing its response.
	ErrForbidden = errors.New("filesdav: access denied")
	// ErrConflict means a conditional operation could not be applied.
	ErrConflict = errors.New("filesdav: resource changed or conflicts with the request")
	// ErrLocked means the server reports a write lock.
	ErrLocked = errors.New("filesdav: resource is locked")
	// ErrQuotaExceeded means a non-mutation request was refused for lack of storage.
	ErrQuotaExceeded = errors.New("filesdav: remote quota exceeded")
	// ErrRangeUnsupported means the server did not honor a bounded byte range.
	ErrRangeUnsupported = errors.New("filesdav: byte ranges are unsupported")
	// ErrUncertainOutcome means a mutation may have partially completed.
	ErrUncertainOutcome = errors.New("filesdav: mutation outcome is uncertain")
	// ErrRemoteStatus identifies an otherwise unmapped HTTP status.
	ErrRemoteStatus = errors.New("filesdav: unexpected remote status")
)

// Credentials contains optional HTTP Basic credentials for trusted Go code.
// Password bytes are copied by New and cleared by Backend.Close.
type Credentials struct {
	Username string
	Password []byte
}

// Entry is one shallow collection member. Locator is private host-side data and
// must not be returned directly to a plugin or worker.
type Entry struct {
	Locator    string
	Name       string
	Kind       string
	Size       *int64
	ModifiedAt string
	ETag       string
}

// Listing contains one bounded Depth: 1 result. Truncated means the server
// returned more entries than the requested limit; WebDAV defines no stable
// pagination cursor for this backend.
type Listing struct {
	Entries   []Entry
	Truncated bool
}

// Page contains a bounded byte range and its continuation metadata.
type Page struct {
	Data       []byte
	ETag       string
	NextOffset int64
	EOF        bool
}

// Download streams one complete resource. Size is -1 when the server omitted
// Content-Length; Body must be closed by the caller.
type Download struct {
	Body io.ReadCloser
	ETag string
	Size int64
}

// StatusError carries only a numeric HTTP status, never the server body,
// response headers, URL or configured credentials.
type StatusError struct {
	Code int
}

// Error returns a bounded message that contains only the HTTP status code.
func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: %d", ErrRemoteStatus, e.Code)
}

// Is identifies otherwise unmapped remote status errors.
func (e *StatusError) Is(target error) bool { return target == ErrRemoteStatus }

// Backend owns one exact HTTPS WebDAV root and optional Basic credentials.
type Backend struct {
	client   *httpegress.Client
	root     *url.URL
	rootPath string

	mu       sync.RWMutex
	username string
	password []byte
	closed   bool
}

// New validates an HTTPS collection root and copies the optional credentials.
// The supplied egress client must separately approve that exact origin.
func New(client *httpegress.Client, rootURL string, credentials Credentials) (*Backend, error) {
	if client == nil || len(rootURL) == 0 || len(rootURL) > maxRootURLBytes ||
		strings.Contains(rootURL, "#") {
		return nil, ErrInvalidConfig
	}
	root, err := url.Parse(rootURL)
	if err != nil || !strings.EqualFold(root.Scheme, "https") || root.Host == "" ||
		root.User != nil || root.Opaque != "" || root.Fragment != "" ||
		root.RawQuery != "" || root.ForceQuery {
		return nil, ErrInvalidConfig
	}
	rootPath := root.Path
	if rootPath == "" {
		rootPath = "/"
	}
	if strings.Contains(rootPath, "//") {
		return nil, ErrInvalidConfig
	}
	if _, err := httpegress.NewAuthorization(rootURL, []httpegress.PathRule{
		{Method: "PROPFIND", Path: rootPath},
	}); err != nil {
		return nil, ErrInvalidConfig
	}
	root.Scheme = "https"
	rootPath = strings.TrimSuffix(rootPath, "/")
	if rootPath == "" {
		rootPath = "/"
	}
	root.Path = rootPath
	root.RawPath = ""
	if err := validateCredentials(credentials); err != nil {
		return nil, err
	}
	return &Backend{
		client: client, root: root, rootPath: rootPath,
		username: credentials.Username, password: append([]byte(nil), credentials.Password...),
	}, nil
}

// Close clears the backend's private password copy and prevents later requests.
func (b *Backend) Close() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		clear(b.password)
		b.password = nil
		b.username = ""
		b.closed = true
	}
	return nil
}

// List requests only the configured collection and its immediate members.
func (b *Backend) List(ctx context.Context, folder string, limit int) (Listing, error) {
	if limit < 1 || limit > MaxListEntries {
		return Listing{}, ErrInvalidRequest
	}
	rawURL, pathValue, err := b.target(folder, true, true)
	if err != nil {
		return Listing{}, err
	}
	headers, err := b.requestHeaders(http.Header{
		"Depth":        {"1"},
		"Content-Type": {"application/xml; charset=utf-8"},
	})
	if err != nil {
		return Listing{}, err
	}
	authorization, err := b.authorization("PROPFIND", pathValue, "")
	if err != nil {
		return Listing{}, err
	}
	response, err := b.client.DoStreamAuthorized(ctx, authorization, httpegress.Request{
		Method: "PROPFIND", URL: rawURL, Headers: headers, Body: []byte(propfindBodyXML),
	})
	if err != nil {
		return Listing{}, mapTransportError(ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusMultiStatus {
		return Listing{}, statusError(response.StatusCode)
	}
	if !xmlContentType(response.Headers.Get("Content-Type")) ||
		!identityContentEncoding(response.Headers.Get("Content-Encoding")) {
		return Listing{}, ErrMalformedResponse
	}
	data, err := readBounded(ctx, response.Body, MaxListingXMLBytes)
	if err != nil {
		return Listing{}, err
	}
	entries, err := parseListing(data, rawURL, b.root, b.rootPath)
	if err != nil {
		return Listing{}, err
	}
	listing := Listing{Entries: entries}
	if len(listing.Entries) > limit {
		listing.Entries = listing.Entries[:limit]
		listing.Truncated = true
	}
	return listing, nil
}

// Probe asks the server about the root collection itself (Depth 0) and succeeds on any 207 answer.
// It reads no listing, so the connection test depends only on reaching the server, logging in and
// finding the folder, not on how the server formats or sizes its folder contents.
func (b *Backend) Probe(ctx context.Context) error {
	rawURL, pathValue, err := b.target("", true, true)
	if err != nil {
		return err
	}
	headers, err := b.requestHeaders(http.Header{
		"Depth":        {"0"},
		"Content-Type": {"application/xml; charset=utf-8"},
	})
	if err != nil {
		return err
	}
	authorization, err := b.authorization("PROPFIND", pathValue, "")
	if err != nil {
		return err
	}
	response, err := b.client.DoStreamAuthorized(ctx, authorization, httpegress.Request{
		Method: "PROPFIND", URL: rawURL, Headers: headers, Body: []byte(propfindBodyXML),
	})
	if err != nil {
		return mapTransportError(ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusMultiStatus {
		return statusError(response.StatusCode)
	}
	return nil
}

// OpenDownload opens a bounded full-resource stream, optionally conditioned on
// a strong entity tag. The caller must close the returned Body.
func (b *Backend) OpenDownload(ctx context.Context, relativePath, expectedETag string) (*Download, error) {
	if expectedETag != "" && !strongETag(expectedETag) {
		return nil, ErrInvalidRequest
	}
	rawURL, pathValue, err := b.target(relativePath, false, false)
	if err != nil {
		return nil, err
	}
	headers := make(http.Header)
	if expectedETag != "" {
		headers.Set("If-Match", expectedETag)
	}
	response, err := b.doStream(ctx, "GET", rawURL, pathValue, "", headers, nil)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, statusError(response.StatusCode)
	}
	if !identityContentEncoding(response.Headers.Get("Content-Encoding")) {
		_ = response.Body.Close()
		return nil, ErrMalformedResponse
	}
	etag := responseETag(response.Headers.Get("ETag"))
	if expectedETag != "" && etag != "" && etag != expectedETag {
		_ = response.Body.Close()
		return nil, ErrConflict
	}
	if etag == "" {
		etag = expectedETag
	}
	size, err := contentLength(response.Headers)
	if err != nil {
		_ = response.Body.Close()
		return nil, err
	}
	if size > MaxTransferBytes {
		_ = response.Body.Close()
		return nil, ErrTooLarge
	}
	return &Download{
		Body: &boundedDownload{ctx: ctx, body: response.Body, remaining: MaxTransferBytes},
		ETag: etag, Size: size,
	}, nil
}

// ReadRange reads one bounded byte page and requires a stable validator for
// continuation beyond offset zero.
func (b *Backend) ReadRange(ctx context.Context, relativePath string, offset int64, length int, expectedETag string) (Page, error) {
	if offset < 0 || offset > MaxTransferBytes || length < 1 ||
		length > MaxReadPageBytes || offset+int64(length) > MaxTransferBytes ||
		(offset > 0 && !strongETag(expectedETag)) ||
		(expectedETag != "" && !strongETag(expectedETag)) {
		return Page{}, ErrInvalidRequest
	}
	rawURL, pathValue, err := b.target(relativePath, false, false)
	if err != nil {
		return Page{}, err
	}
	end := offset + int64(length) - 1
	headers := make(http.Header)
	headers.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, end))
	if expectedETag != "" {
		if offset == 0 {
			headers.Set("If-Match", expectedETag)
		} else {
			headers.Set("If-Range", expectedETag)
		}
	}
	response, err := b.doStream(ctx, "GET", rawURL, pathValue, "", headers, nil)
	if err != nil {
		return Page{}, err
	}
	defer response.Body.Close()
	if !identityContentEncoding(response.Headers.Get("Content-Encoding")) {
		return Page{}, ErrMalformedResponse
	}
	if response.StatusCode == http.StatusOK {
		if offset != 0 {
			return Page{}, ErrConflict
		}
		return readWholeFirstPage(ctx, response, length, expectedETag)
	}
	if response.StatusCode != http.StatusPartialContent {
		return Page{}, statusError(response.StatusCode)
	}
	start, last, total, err := parseContentRange(response.Headers.Get("Content-Range"))
	if err != nil || start != offset || last < start || last > end ||
		total <= last || total > MaxTransferBytes {
		return Page{}, ErrMalformedResponse
	}
	responseTag := responseETag(response.Headers.Get("ETag"))
	if expectedETag != "" && responseTag != "" && responseTag != expectedETag {
		return Page{}, ErrConflict
	}
	if responseTag == "" {
		responseTag = expectedETag
	}
	want := last - start + 1
	data, err := readExactBounded(ctx, response.Body, want)
	if err != nil {
		return Page{}, err
	}
	if lengthFromHeaders(response.Headers, want) != nil {
		return Page{}, ErrMalformedResponse
	}
	return Page{
		Data: data, ETag: responseTag, NextOffset: last + 1, EOF: last+1 == total,
	}, nil
}

// readWholeFirstPage accepts an ignored byte range only when the complete
// representation fits in this one bounded page.
func readWholeFirstPage(ctx context.Context, response *httpegress.StreamResponse, limit int, expectedETag string) (Page, error) {
	size, err := contentLength(response.Headers)
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			return Page{}, ErrRangeUnsupported
		}
		return Page{}, err
	}
	if size > int64(limit) {
		return Page{}, ErrRangeUnsupported
	}
	data, err := readBounded(ctx, response.Body, limit)
	if errors.Is(err, ErrTooLarge) {
		return Page{}, ErrRangeUnsupported
	}
	if err != nil {
		return Page{}, err
	}
	etag := responseETag(response.Headers.Get("ETag"))
	if expectedETag != "" && etag != "" && etag != expectedETag {
		return Page{}, ErrConflict
	}
	if etag == "" {
		etag = expectedETag
	}
	return Page{Data: data, ETag: etag, NextOffset: int64(len(data)), EOF: true}, nil
}

// parseContentRange accepts one complete byte range with a known total length.
func parseContentRange(value string) (start, end, total int64, err error) {
	if !strings.HasPrefix(value, "bytes ") {
		return 0, 0, 0, ErrMalformedResponse
	}
	rangeAndTotal := strings.TrimPrefix(value, "bytes ")
	rangePart, totalPart, ok := strings.Cut(rangeAndTotal, "/")
	if !ok || strings.Contains(totalPart, "/") {
		return 0, 0, 0, ErrMalformedResponse
	}
	startPart, endPart, ok := strings.Cut(rangePart, "-")
	if !ok || strings.Contains(endPart, "-") {
		return 0, 0, 0, ErrMalformedResponse
	}
	start, ok = parseDecimal(startPart)
	if !ok {
		return 0, 0, 0, ErrMalformedResponse
	}
	end, ok = parseDecimal(endPart)
	if !ok {
		return 0, 0, 0, ErrMalformedResponse
	}
	total, ok = parseDecimal(totalPart)
	if !ok || end < start || total <= end {
		return 0, 0, 0, ErrMalformedResponse
	}
	return start, end, total, nil
}

// Put creates a resource when expectedETag is empty, or replaces only the
// matching current version when it is present.
func (b *Backend) Put(ctx context.Context, relativePath string, source io.Reader, size int64, expectedETag string) (string, error) {
	if size < 0 || size > MaxTransferBytes ||
		(size == 0 && source != nil) || (size > 0 && source == nil) ||
		(expectedETag != "" && !strongETag(expectedETag)) {
		if size > MaxTransferBytes {
			return "", ErrTooLarge
		}
		return "", ErrInvalidRequest
	}
	rawURL, pathValue, err := b.target(relativePath, false, false)
	if err != nil {
		return "", err
	}
	headers := make(http.Header)
	headers.Set("Content-Type", "application/octet-stream")
	if expectedETag == "" {
		headers.Set("If-None-Match", "*")
	} else {
		headers.Set("If-Match", expectedETag)
	}
	if err := mutationPreflightContextError(ctx); err != nil {
		return "", err
	}
	response, err := b.doStreamRequest(ctx, "PUT", rawURL, pathValue, "", headers, source, size)
	if err != nil {
		return "", mutationRequestError(err)
	}
	defer response.Body.Close()
	if expectedETag == "" && response.StatusCode != http.StatusCreated {
		return "", mutationStatusError(response.StatusCode)
	}
	if expectedETag != "" && response.StatusCode != http.StatusOK &&
		response.StatusCode != http.StatusNoContent {
		return "", mutationStatusError(response.StatusCode)
	}
	return responseETag(response.Headers.Get("ETag")), nil
}

// Move moves one resource within the configured root without overwriting the
// destination. The source must have a current strong entity tag.
func (b *Backend) Move(ctx context.Context, sourcePath, destinationPath, expectedETag string) error {
	if !strongETag(expectedETag) {
		return ErrInvalidRequest
	}
	sourceURL, source, err := b.target(sourcePath, false, false)
	if err != nil {
		return err
	}
	destinationURL, destination, err := b.target(destinationPath, false, false)
	if err != nil {
		return err
	}
	if source == destination {
		return ErrInvalidRequest
	}
	headers := make(http.Header)
	headers.Set("Destination", destinationURL)
	headers.Set("Overwrite", "F")
	headers.Set("If-Match", expectedETag)
	if err := mutationPreflightContextError(ctx); err != nil {
		return err
	}
	response, err := b.doStream(ctx, "MOVE", sourceURL, source, destination, headers, nil)
	if err != nil {
		return mutationRequestError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusNoContent {
		return mutationStatusError(response.StatusCode)
	}
	return nil
}

// Delete conditionally removes one resource and never retries uncertain results.
func (b *Backend) Delete(ctx context.Context, relativePath, expectedETag string) error {
	if !strongETag(expectedETag) {
		return ErrInvalidRequest
	}
	rawURL, pathValue, err := b.target(relativePath, false, false)
	if err != nil {
		return err
	}
	headers := make(http.Header)
	headers.Set("If-Match", expectedETag)
	if err := mutationPreflightContextError(ctx); err != nil {
		return err
	}
	response, err := b.doStream(ctx, "DELETE", rawURL, pathValue, "", headers, nil)
	if err != nil {
		return mutationRequestError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNoContent {
		return mutationStatusError(response.StatusCode)
	}
	return nil
}

// Mkdir creates one collection below the configured root.
func (b *Backend) Mkdir(ctx context.Context, relativePath string) error {
	rawURL, pathValue, err := b.target(relativePath, false, true)
	if err != nil {
		return err
	}
	if err := mutationPreflightContextError(ctx); err != nil {
		return err
	}
	response, err := b.doStream(ctx, "MKCOL", rawURL, pathValue, "", nil, nil)
	if err != nil {
		return mutationRequestError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		return mutationStatusError(response.StatusCode)
	}
	return nil
}

// doStream builds one request-scoped authorization and streams its response.
func (b *Backend) doStream(ctx context.Context, method, rawURL, pathValue, destination string, extra http.Header, body []byte) (*httpegress.StreamResponse, error) {
	headers, err := b.requestHeaders(extra)
	if err != nil {
		return nil, err
	}
	authorization, err := b.authorization(method, pathValue, destination)
	if err != nil {
		return nil, err
	}
	response, err := b.client.DoStreamAuthorized(ctx, authorization, httpegress.Request{
		Method: method, URL: rawURL, Headers: headers, Body: body,
	})
	if err != nil {
		return nil, mapTransportError(ctx, err)
	}
	return response, nil
}

// doStreamRequest sends a known-length upload body under one exact path grant.
func (b *Backend) doStreamRequest(ctx context.Context, method, rawURL, pathValue, destination string, extra http.Header, source io.Reader, size int64) (*httpegress.StreamResponse, error) {
	headers, err := b.requestHeaders(extra)
	if err != nil {
		return nil, err
	}
	authorization, err := b.authorization(method, pathValue, destination)
	if err != nil {
		return nil, err
	}
	response, err := b.client.DoStreamRequestAuthorized(ctx, authorization, httpegress.StreamRequest{
		Method: method, URL: rawURL, Headers: headers, Body: source, ContentLength: size,
	})
	if err != nil {
		return nil, mapTransportError(ctx, err)
	}
	return response, nil
}

// authorization creates the exact method/path grant for one operation.
func (b *Backend) authorization(method, pathValue, destination string) (*httpegress.Authorization, error) {
	if b == nil || b.client == nil || b.root == nil {
		return nil, ErrInvalidConfig
	}
	return httpegress.NewAuthorization(b.root.String(), []httpegress.PathRule{
		{Method: method, Path: pathValue, DestinationPath: destination},
	})
}

// requestHeaders combines fixed operation headers with the private Basic credential.
func (b *Backend) requestHeaders(extra http.Header) (http.Header, error) {
	if b == nil {
		return nil, ErrInvalidConfig
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return nil, ErrClosed
	}
	headers := extra.Clone()
	if headers == nil {
		headers = make(http.Header)
	}
	if b.username == "" {
		return headers, nil
	}
	userPass := make([]byte, 0, len(b.username)+1+len(b.password))
	userPass = append(userPass, b.username...)
	userPass = append(userPass, ':')
	userPass = append(userPass, b.password...)
	encoded := base64.StdEncoding.EncodeToString(userPass)
	clear(userPass)
	headers.Set("Authorization", "Basic "+encoded)
	return headers, nil
}

// target joins a validated relative locator under the immutable root.
func (b *Backend) target(relativePath string, allowRoot, directory bool) (string, string, error) {
	if b == nil || b.root == nil {
		return "", "", ErrInvalidConfig
	}
	parts, err := validateRelativePath(relativePath, allowRoot)
	if err != nil {
		return "", "", err
	}
	pathValue := b.rootPath
	if pathValue == "/" {
		if len(parts) != 0 {
			pathValue += strings.Join(parts, "/")
		}
	} else if len(parts) != 0 {
		pathValue += "/" + strings.Join(parts, "/")
	}
	if directory && !strings.HasSuffix(pathValue, "/") {
		pathValue += "/"
	}
	target := *b.root
	target.Path = pathValue
	target.RawPath = ""
	return target.String(), pathValue, nil
}

// validateRelativePath accepts only slash-separated, normalized private locators.
func validateRelativePath(value string, allowRoot bool) ([]string, error) {
	if value == "" && allowRoot {
		return nil, nil
	}
	if len(value) == 0 || len(value) > maxRelativePath || strings.HasPrefix(value, "/") ||
		strings.HasSuffix(value, "/") || !utf8.ValidString(value) ||
		strings.ContainsAny(value, "\\\x00") {
		return nil, ErrInvalidRequest
	}
	parts := strings.Split(value, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || len(part) > maxPathPart ||
			strings.ContainsAny(part, `:`) || strings.HasSuffix(part, ".") ||
			strings.HasSuffix(part, " ") || hasControl(part) || hasPercentEscape(part) {
			return nil, ErrInvalidRequest
		}
	}
	return parts, nil
}

// validateCredentials rejects partial or ambiguous Basic credential pairs.
func validateCredentials(credentials Credentials) error {
	if credentials.Username == "" && len(credentials.Password) == 0 {
		return nil
	}
	if credentials.Username == "" || len(credentials.Username) > 256 ||
		!utf8.ValidString(credentials.Username) ||
		strings.ContainsAny(credentials.Username, ":\x00\r\n") ||
		hasControl(credentials.Username) || len(credentials.Password) == 0 ||
		len(credentials.Password) > 4096 {
		return ErrInvalidConfig
	}
	for _, value := range credentials.Password {
		if value < 0x20 || value == 0x7f {
			return ErrInvalidConfig
		}
	}
	return nil
}

// strongETag accepts only a bounded strong entity-tag suitable for If-Match.
func strongETag(value string) bool {
	if len(value) < 2 || len(value) > 256 || value[0] != '"' ||
		value[len(value)-1] != '"' || strings.HasPrefix(value, "W/") {
		return false
	}
	for _, ch := range value[1 : len(value)-1] {
		if ch < 0x21 || ch > 0x7e || ch == '"' {
			return false
		}
	}
	return true
}

// responseETag returns only a syntactically valid bounded entity-tag.
func responseETag(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 2 || len(value) > 256 {
		return ""
	}
	strong := value
	if strings.HasPrefix(strong, "W/") {
		strong = strings.TrimPrefix(strong, "W/")
	}
	if strong[0] != '"' || strong[len(strong)-1] != '"' {
		return ""
	}
	for _, ch := range strong[1 : len(strong)-1] {
		if ch < 0x21 || ch > 0x7e || ch == '"' {
			return ""
		}
	}
	return value
}

// mapTransportError converts transport failures to safe backend errors.
func mapTransportError(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, httpegress.ErrRedirect):
		return ErrRedirect
	case errors.Is(err, httpegress.ErrTooLarge):
		return ErrTooLarge
	case errors.Is(err, httpegress.ErrDenied):
		return ErrEndpointDenied
	default:
		return ErrTransport
	}
}

// mutationRequestError preserves provable pre-send failures and treats other
// transport failures as an unknown outcome because the server may have acted.
func mutationRequestError(err error) error {
	switch {
	case errors.Is(err, ErrEndpointDenied), errors.Is(err, httpegress.ErrDenied):
		return ErrEndpointDenied
	case errors.Is(err, ErrInvalidRequest), errors.Is(err, ErrInvalidConfig),
		errors.Is(err, ErrClosed), errors.Is(err, ErrTooLarge):
		return err
	default:
		return ErrUncertainOutcome
	}
}

// mutationPreflightContextError preserves cancellation known to precede a send.
func mutationPreflightContextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// mutationStatusError treats responses that may follow a committed mutation
// as uncertain, while retaining definitive client-side rejection statuses.
func mutationStatusError(status int) error {
	if status >= 200 && status < 400 || status >= 500 && status <= 599 ||
		status == http.StatusRequestTimeout || status == http.StatusFailedDependency {
		return ErrUncertainOutcome
	}
	return statusError(status)
}

// statusError maps common protocol statuses without returning response contents.
func statusError(status int) error {
	switch status {
	case http.StatusNotFound, http.StatusGone:
		return ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrForbidden
	case http.StatusConflict, http.StatusPreconditionFailed, http.StatusMethodNotAllowed:
		return ErrConflict
	case http.StatusLocked:
		return ErrLocked
	case http.StatusRequestEntityTooLarge:
		return ErrTooLarge
	case http.StatusInsufficientStorage:
		return ErrQuotaExceeded
	case http.StatusAccepted, http.StatusMultiStatus:
		return ErrUncertainOutcome
	default:
		return &StatusError{Code: status}
	}
}

// xmlContentType accepts only standard XML media types and ignores parameters.
func xmlContentType(value string) bool {
	mediaType, _, err := mimeParseMediaType(value)
	return err == nil && (mediaType == "application/xml" || mediaType == "text/xml")
}

// identityContentEncoding rejects compressed bodies that this backend never expands.
func identityContentEncoding(value string) bool {
	value = strings.TrimSpace(value)
	return value == "" || strings.EqualFold(value, "identity")
}

// contentLength parses an optional bounded Content-Length response header.
func contentLength(headers http.Header) (int64, error) {
	value := headers.Get("Content-Length")
	if value == "" {
		return -1, nil
	}
	size, ok := parseDecimal(value)
	if !ok {
		return -1, ErrMalformedResponse
	}
	if size > MaxTransferBytes {
		return size, ErrTooLarge
	}
	return size, nil
}

// readBounded reads at most limit plus one byte to detect excess data.
func readBounded(ctx context.Context, reader io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrTransport
	}
	if len(data) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}

// boundedDownload enforces the backend transfer ceiling on top of egress limits.
type boundedDownload struct {
	ctx       context.Context
	body      io.ReadCloser
	remaining int64
}

// Read caps each download read and detects a body that exceeds the backend limit.
func (b *boundedDownload) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.body.Read(probe[:])
		if n > 0 {
			return 0, ErrTooLarge
		}
		return 0, b.safeReadError(err)
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.body.Read(p)
	b.remaining -= int64(n)
	return n, b.safeReadError(err)
}

// Close closes the underlying bounded egress response stream.
func (b *boundedDownload) Close() error {
	if err := b.body.Close(); err != nil {
		return mapTransportError(b.ctx, err)
	}
	return nil
}

// safeReadError preserves EOF and maps transport errors to the backend API.
func (b *boundedDownload) safeReadError(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return err
	}
	return mapTransportError(b.ctx, err)
}

// hasControl reports whether a path segment or username contains a control
// character or an invisible Unicode format character (for example a bidi
// override or a zero-width mark) that the files adapter refuses in names.
// Listed entries with such names are skipped; mutations and credentials fail closed.
func hasControl(value string) bool {
	for _, character := range value {
		if unicode.IsControl(character) || unicode.Is(unicode.Cf, character) {
			return true
		}
	}
	return false
}

// hasPercentEscape rejects a nested escape that a remote intermediary may decode.
func hasPercentEscape(value string) bool {
	for i := 0; i+2 < len(value); i++ {
		if value[i] == '%' && isHex(value[i+1]) && isHex(value[i+2]) {
			return true
		}
	}
	return false
}

// isHex reports whether b is an ASCII hexadecimal digit.
func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

// mimeParseMediaType isolates MIME parsing from untrusted response headers.
func mimeParseMediaType(value string) (string, map[string]string, error) {
	return mime.ParseMediaType(value)
}

// contentRangeLength compares an optional Content-Length to the expected range.
func lengthFromHeaders(headers http.Header, expected int64) error {
	value := headers.Get("Content-Length")
	if value == "" {
		return nil
	}
	length, ok := parseDecimal(value)
	if !ok || length != expected {
		return ErrMalformedResponse
	}
	return nil
}

// parseDecimal accepts only nonempty ASCII decimal digits within int64 range.
func parseDecimal(value string) (int64, bool) {
	if value == "" {
		return 0, false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return 0, false
		}
	}
	number, err := strconv.ParseInt(value, 10, 64)
	return number, err == nil
}

// readExactBounded reads exactly expected bytes and rejects short or long bodies.
func readExactBounded(ctx context.Context, body io.Reader, expected int64) ([]byte, error) {
	if expected < 0 || expected > MaxReadPageBytes {
		return nil, ErrMalformedResponse
	}
	data, err := io.ReadAll(io.LimitReader(body, expected+1))
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrTransport
	}
	if int64(len(data)) != expected {
		return nil, ErrMalformedResponse
	}
	return data, nil
}
