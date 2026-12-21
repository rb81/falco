package filesdav

import (
	"context"
	"encoding/json"
	"errors"
	"falco/internal/files"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/httpegress"
)

func testBackend(t *testing.T, handler http.Handler) (*Backend, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, portText, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	client, err := httpegress.NewWithOptions(
		[]httpegress.Destination{{Hostname: parsed.Hostname(), Port: uint16(port)}},
		httpegress.Options{AllowPrivate: true, AllowInsecureHTTP: true},
	)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	root := *parsed
	root.Path = "/dav"
	backend := &Backend{
		client: client, root: &root, rootPath: "/dav",
		username: "alice", password: []byte("secret"),
	}
	t.Cleanup(func() {
		_ = backend.Close()
		server.Close()
	})
	return backend, server
}

func TestNewRequiresSafeHTTPSRoot(t *testing.T) {
	client, err := httpegress.New([]httpegress.Destination{
		{Hostname: "example.com", Port: 443},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{
		"http://example.com/dav",
		"https://user@example.com/dav",
		"https://example.com/dav%2fprivate",
		"https://example.com/dav/%252e%252e",
		"https://example.com/dav?next=/private",
	} {
		if _, err := New(client, root, Credentials{}); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("New(%q) error = %v, want ErrInvalidConfig", root, err)
		}
	}
}

func TestListIsShallowBoundedAndUsesPrivateCredentials(t *testing.T) {
	const response = `<?xml version="1.0"?>
<d:multistatus xmlns:d="DAV:">
 <d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
 <d:response><d:href>/dav/file%20one.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>7</d:getcontentlength><d:getetag>&quot;v1&quot;</d:getetag></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
 <d:response><d:href>/dav/folder/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
 <d:response><d:href>/dav/third.txt</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" || r.URL.Path != "/dav/" {
			t.Errorf("request = %s %s, want PROPFIND /dav/", r.Method, r.URL.Path)
		}
		if r.Header.Get("Depth") != "1" {
			t.Errorf("Depth = %q, want 1", r.Header.Get("Depth"))
		}
		if r.Header.Get("Authorization") != "Basic YWxpY2U6c2VjcmV0" {
			t.Error("Basic credentials were not sent to the approved test origin")
		}
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Errorf("read PROPFIND body: %v", err)
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, response)
	}))
	listing, err := backend.List(context.Background(), "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !listing.Truncated || len(listing.Entries) != 2 {
		t.Fatalf("listing = %#v, want two entries and Truncated", listing)
	}
	if listing.Entries[0].Name != "file one.txt" || listing.Entries[0].Kind != "file" ||
		listing.Entries[0].ETag != `"v1"` || listing.Entries[0].Size == nil ||
		*listing.Entries[0].Size != 7 {
		t.Errorf("first entry = %#v", listing.Entries[0])
	}
	if listing.Entries[1].Name != "folder" || listing.Entries[1].Kind != "folder" {
		t.Errorf("second entry = %#v", listing.Entries[1])
	}
	if _, err := backend.List(context.Background(), "../outside", 10); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("invalid locator error = %v, want ErrInvalidRequest", err)
	}
}

func TestListRejectsUnsafeHrefAndOversizedXML(t *testing.T) {
	tests := []struct {
		name string
		body string
		want error
	}{
		{
			name: "cross origin",
			body: `<d:multistatus xmlns:d="DAV:"><d:response><d:href>http://attacker.invalid/dav/file</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`,
			want: ErrMalformedResponse,
		},
		{
			name: "outside root",
			body: `<d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav-other/file</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`,
			want: ErrMalformedResponse,
		},
		{
			name: "oversized xml",
			body: `<d:multistatus xmlns:d="DAV:"><!--` + strings.Repeat("x", MaxListingXMLBytes) + `--></d:multistatus>`,
			want: ErrTooLarge,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusMultiStatus)
				_, _ = io.WriteString(w, test.body)
			}))
			_, err := backend.List(context.Background(), "", MaxListEntries)
			if !errors.Is(err, test.want) {
				t.Fatalf("List error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestListLocatorsStayRelativeToConfiguredRoot(t *testing.T) {
	const response = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/folder/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/folder/child.txt</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/dav/folder/" || r.Header.Get("Depth") != "1" {
			t.Errorf("nested listing request = %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, response)
	}))
	listing, err := backend.List(context.Background(), "folder", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 1 || listing.Entries[0].Name != "child.txt" ||
		listing.Entries[0].Locator != "folder/child.txt" {
		t.Fatalf("nested listing = %#v", listing)
	}
}

func TestPutAndConditionalMutations(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic YWxpY2U6c2VjcmV0" {
			t.Error("request omitted approved Basic credentials")
		}
		switch r.Method {
		case http.MethodPut:
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("PUT body mismatch")
			}
			if r.Header.Get("If-Match") == `"old"` {
				if r.URL.Path != "/dav/existing.txt" || r.ContentLength != 3 ||
					string(data) != "new" {
					t.Error("conditional replacement request was not bounded as expected")
				}
				w.Header().Set("ETag", `"updated"`)
				w.WriteHeader(http.StatusNoContent)
			} else {
				if r.URL.Path != "/dav/new.txt" || r.Header.Get("If-None-Match") != "*" ||
					r.ContentLength != 4 || string(data) != "data" {
					t.Error("create-only PUT request was not bounded as expected")
				}
				w.Header().Set("ETag", `"new"`)
				w.WriteHeader(http.StatusCreated)
			}
		case "MOVE":
			if r.URL.Path != "/dav/old.txt" ||
				r.Header.Get("Destination") != "http://"+r.Host+"/dav/new.txt" ||
				r.Header.Get("Overwrite") != "F" || r.Header.Get("If-Match") != `"old"` {
				t.Error("MOVE request did not carry its exact conditional destination")
			}
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			if r.URL.Path != "/dav/new.txt" || r.Header.Get("If-Match") != `"new"` {
				t.Error("DELETE request did not carry the strong validator")
			}
			w.WriteHeader(http.StatusNoContent)
		case "MKCOL":
			if r.URL.Path != "/dav/folder/" {
				t.Errorf("MKCOL path = %q", r.URL.Path)
			}
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected method %q", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	tag, err := backend.Put(context.Background(), "new.txt", strings.NewReader("data"), 4, "")
	if err != nil || tag != `"new"` {
		t.Fatalf("Put() = %q, %v", tag, err)
	}
	tag, err = backend.Put(context.Background(), "existing.txt", strings.NewReader("new"), 3, `"old"`)
	if err != nil || tag != `"updated"` {
		t.Fatalf("conditional Put() = %q, %v", tag, err)
	}
	if err := backend.Move(context.Background(), "old.txt", "new.txt", `"old"`); err != nil {
		t.Fatalf("Move() error = %v", err)
	}
	if err := backend.Delete(context.Background(), "new.txt", `"new"`); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if err := backend.Mkdir(context.Background(), "folder"); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}
	if _, err := backend.Put(context.Background(), "large", nil, MaxTransferBytes+1, ""); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized Put error = %v, want ErrTooLarge", err)
	}
}

func TestReadRangeAndRedirectHandling(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dav/redirect" {
			http.Redirect(w, r, "/dav/file", http.StatusFound)
			return
		}
		if r.URL.Path == "/dav/compressed" {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusPartialContent)
			return
		}
		if r.Header.Get("Range") != "bytes=2-5" || r.Header.Get("If-Range") != `"v1"` {
			t.Error("GET did not carry the requested range and validator")
		}
		w.Header().Set("Content-Range", "bytes 2-5/10")
		w.Header().Set("Content-Length", "4")
		w.Header().Set("ETag", `"v1"`)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "cdef")
	}))
	page, err := backend.ReadRange(context.Background(), "file", 2, 4, `"v1"`)
	if err != nil {
		t.Fatal(err)
	}
	if string(page.Data) != "cdef" || page.NextOffset != 6 || page.EOF || page.ETag != `"v1"` {
		t.Errorf("page = %#v", page)
	}
	if _, err := backend.OpenDownload(context.Background(), "redirect", ""); !errors.Is(err, ErrRedirect) {
		t.Errorf("redirect error = %v, want ErrRedirect", err)
	}
	if _, err := backend.ReadRange(context.Background(), "file", 0, MaxReadPageBytes+1, ""); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("oversized page error = %v", err)
	}
	if _, err := backend.ReadRange(context.Background(), "compressed", 2, 4, `"v1"`); !errors.Is(err, ErrMalformedResponse) {
		t.Errorf("compressed range error = %v, want ErrMalformedResponse", err)
	}
}

func TestOpenDownloadStreamsAndRejectsOversize(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dav/large" {
			w.Header().Set("Content-Length", strconv.FormatInt(MaxTransferBytes+1, 10))
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Length", "4")
		w.Header().Set("ETag", `"v1"`)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data")
	}))
	download, err := backend.OpenDownload(context.Background(), "file", `"v1"`)
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(download.Body)
	if closeErr := download.Body.Close(); closeErr != nil {
		t.Errorf("close download: %v", closeErr)
	}
	if readErr != nil || string(data) != "data" || download.Size != 4 || download.ETag != `"v1"` {
		t.Errorf("download = %#v, body=%q, err=%v", download, data, readErr)
	}
	if _, err := backend.OpenDownload(context.Background(), "large", ""); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized download error = %v, want ErrTooLarge", err)
	}
}

func TestErrorsDoNotExposeCredentialOrResponseBody(t *testing.T) {
	const privateResponse = "server echoed secret and private details"
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, privateResponse)
	}))
	_, err := backend.OpenDownload(context.Background(), "file", "")
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("OpenDownload error = %v, want ErrForbidden", err)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), privateResponse) {
		t.Errorf("error exposed sensitive response data: %v", err)
	}
}

func TestCloseClearsCredentialsAndStopsRequests(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request reached server after backend closed")
	}))
	if err := backend.Close(); err != nil {
		t.Fatal(err)
	}
	if len(backend.password) != 0 || backend.username != "" {
		t.Error("Close did not clear the backend credential copy")
	}
	if err := backend.Mkdir(context.Background(), "folder"); !errors.Is(err, ErrClosed) {
		t.Errorf("Mkdir error = %v, want ErrClosed", err)
	}
}

func TestMoveRejectsSameSourceAndDestination(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid MOVE reached server")
	}))
	if err := backend.Move(context.Background(), "same", "same", `"v1"`); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("Move error = %v, want ErrInvalidRequest", err)
	}
}

func TestMutationErrorsAreSanitized(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, "private server reason")
	}))
	err := backend.Delete(context.Background(), "file", `"v1"`)
	if !errors.Is(err, ErrConflict) || strings.Contains(err.Error(), "private server reason") {
		t.Errorf("Delete error was not safely mapped: %v", err)
	}
}

// TestMutationResponseFailuresAreUncertain checks all mutation methods after a server error.
func TestMutationResponseFailuresAreUncertain(t *testing.T) {
	var calls atomic.Int32
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "private server reason")
	}))
	mutations := []struct {
		name string
		run  func() error
	}{
		{"create", func() error {
			_, err := backend.Put(context.Background(), "file", strings.NewReader("x"), 1, "")
			return err
		}},
		{"replace", func() error {
			_, err := backend.Put(context.Background(), "file", strings.NewReader("x"), 1, `"v1"`)
			return err
		}},
		{"move", func() error { return backend.Move(context.Background(), "old", "new", `"v1"`) }},
		{"delete", func() error { return backend.Delete(context.Background(), "file", `"v1"`) }},
		{"mkdir", func() error { return backend.Mkdir(context.Background(), "folder") }},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			before := calls.Load()
			err := mutation.run()
			if !errors.Is(err, ErrUncertainOutcome) || strings.Contains(err.Error(), "private server reason") {
				t.Fatalf("mutation error = %v, want sanitized uncertain outcome", err)
			}
			if calls.Load() != before+1 {
				t.Fatal("mutation was not sent exactly once")
			}
		})
	}
}

// TestPutResponseClassification distinguishes ambiguous results from explicit rejections.
func TestPutResponseClassification(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{http.StatusOK, ErrUncertainOutcome},
		{http.StatusAccepted, ErrUncertainOutcome},
		{http.StatusMultiStatus, ErrUncertainOutcome},
		{http.StatusRequestTimeout, ErrUncertainOutcome},
		{http.StatusFailedDependency, ErrUncertainOutcome},
		{http.StatusInternalServerError, ErrUncertainOutcome},
		{http.StatusBadGateway, ErrUncertainOutcome},
		{http.StatusServiceUnavailable, ErrUncertainOutcome},
		{http.StatusGatewayTimeout, ErrUncertainOutcome},
		{http.StatusInsufficientStorage, ErrUncertainOutcome},
		{http.StatusForbidden, ErrForbidden},
		{http.StatusNotFound, ErrNotFound},
		{http.StatusConflict, ErrConflict},
		{http.StatusPreconditionFailed, ErrConflict},
		{http.StatusRequestEntityTooLarge, ErrTooLarge},
		{http.StatusLocked, ErrLocked},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				calls.Add(1)
				w.WriteHeader(tc.status)
			}))
			_, err := backend.Put(context.Background(), "file", strings.NewReader("x"), 1, "")
			if !errors.Is(err, tc.want) || calls.Load() != 1 {
				t.Fatalf("Put error = %v, calls = %d, want %v and one call", err, calls.Load(), tc.want)
			}
		})
	}
}

// TestCreateBinaryReportsUncertainResponse verifies owner uploads retain uncertainty.
func TestCreateBinaryReportsUncertainResponse(t *testing.T) {
	var stored atomic.Bool
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "content" {
			t.Errorf("unexpected upload body %q: %v", body, err)
		}
		stored.Store(true)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	wrapper, err := NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	_, err = wrapper.CreateBinary(context.Background(), "", "file", []byte("content"))
	if !stored.Load() || !errors.Is(err, ErrUncertainOutcome) {
		t.Fatalf("CreateBinary error = %v, stored = %v", err, stored.Load())
	}
}

// TestReadServerErrorsKeepStatus verifies mutation uncertainty does not change reads.
func TestReadServerErrorsKeepStatus(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	_, err := backend.List(context.Background(), "", 1)
	var status *StatusError
	if !errors.As(err, &status) || status.Code != http.StatusInternalServerError ||
		errors.Is(err, ErrUncertainOutcome) {
		t.Fatalf("read error = %v, want HTTP 500 status", err)
	}
}

func TestMutationConnectionLossIsUncertain(t *testing.T) {
	received := make(chan string, 4)
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		received <- r.Method
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack mutation response: %v", err)
			return
		}
		_ = connection.Close()
	}))
	mutations := []struct {
		name string
		run  func() error
	}{
		{
			name: "PUT",
			run: func() error {
				_, err := backend.Put(context.Background(), "file", strings.NewReader("x"), 1, "")
				return err
			},
		},
		{
			name: "MOVE",
			run: func() error {
				return backend.Move(context.Background(), "old", "new", `"v1"`)
			},
		},
		{
			name: "DELETE",
			run: func() error {
				return backend.Delete(context.Background(), "file", `"v1"`)
			},
		},
		{
			name: "MKCOL",
			run: func() error {
				return backend.Mkdir(context.Background(), "folder")
			},
		},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			if err := mutation.run(); !errors.Is(err, ErrUncertainOutcome) {
				t.Fatalf("mutation error = %v, want ErrUncertainOutcome", err)
			}
			select {
			case method := <-received:
				if method != mutation.name {
					t.Fatalf("server received %q, want %q", method, mutation.name)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("server did not receive mutation")
			}
		})
	}
}

func TestMutationCancellationAfterSendIsUncertain(t *testing.T) {
	received := make(chan struct{})
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(received)
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- backend.Delete(ctx, "file", `"v1"`)
	}()
	select {
	case <-received:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("server did not receive mutation before cancellation")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, ErrUncertainOutcome) {
			t.Fatalf("mutation error = %v, want ErrUncertainOutcome", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("mutation did not return after cancellation")
	}
}

func TestMutationPreflightDenialsRemainDefinitive(t *testing.T) {
	requests := make(chan struct{}, 1)
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		w.WriteHeader(http.StatusCreated)
	}))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := backend.Mkdir(canceled, "folder"); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled request error = %v, want context.Canceled", err)
	}
	if err := backend.Mkdir(context.Background(), "../outside"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid path error = %v, want ErrInvalidRequest", err)
	}
	deniedClient, err := httpegress.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	backend.client = deniedClient
	if err := backend.Mkdir(context.Background(), "folder"); !errors.Is(err, ErrEndpointDenied) {
		t.Fatalf("denied endpoint error = %v, want ErrEndpointDenied", err)
	}
	select {
	case <-requests:
		t.Fatal("preflight denial reached the server")
	default:
	}
}

// TestListSkipsEntryWithUnusableName checks one entry this client cannot name does not break the whole
// folder: the usable entry is still listed.
func TestListSkipsEntryWithUnusableName(t *testing.T) {
	const response = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/.hidden..</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/bad%0Aname</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/good.txt</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, response)
	}))
	listing, err := backend.List(context.Background(), "", MaxListEntries)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range listing.Entries {
		found = found || e.Name == "good.txt"
	}
	if !found {
		t.Fatalf("good.txt missing: %#v", listing.Entries)
	}
}

// TestListIgnoresFolderSize checks a server that reports a content length for a folder (some do) still
// lists, and the folder carries no size.
func TestListIgnoresFolderSize(t *testing.T) {
	const response = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/docs/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype><d:getcontentlength>4096</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, response)
	}))
	wrapped, err := NewFilesBackend("acct", backend)
	if err != nil {
		t.Fatal(err)
	}
	out, err := wrapped.Execute(context.Background(), files.BackendRequest{
		InstanceID: "acct", Operation: files.OpListFiles, Arguments: json.RawMessage(`{}`),
	})
	if err != nil || !strings.Contains(string(out), `"name":"docs"`) || strings.Contains(string(out), `"size"`) {
		t.Fatalf("out=%s err=%v", out, err)
	}
}
