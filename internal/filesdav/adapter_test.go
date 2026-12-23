// This file tests the fixed files wrapper over bounded WebDAV requests.
package filesdav

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"falco/internal/files"
)

// TestFilesBackendMutationErrors preserves ambiguous outcomes without leaking server details.
func TestFilesBackendMutationErrors(t *testing.T) {
	const fileID = "abcdefghijklmnopqrstuv"
	const folderID = "zyxwvutsrqponmlkjihgfed"
	version, _ := versionFromETag(`"v1"`)
	for _, operation := range []string{files.OpWriteFile, files.OpReplaceFile, files.OpMoveFile, files.OpDeleteFile} {
		for _, status := range []int{http.StatusInternalServerError, http.StatusPreconditionFailed, 0} {
			t.Run(fmt.Sprintf("%s/%d", operation, status), func(t *testing.T) {
				var calls atomic.Int32
				backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if status == 0 {
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						_ = conn.Close()
						return
					}
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "private server detail")
				}))
				wrapper, err := NewFilesBackend("instance-a", backend)
				if err != nil {
					t.Fatal(err)
				}
				args := map[string]any{"file_id": fileID, "expected_etag": version}
				switch operation {
				case files.OpWriteFile:
					args = map[string]any{"name": "new.txt", "text": "content"}
				case files.OpReplaceFile:
					args["text"] = "content"
				case files.OpMoveFile:
					args["destination_folder_id"] = folderID
				}
				rawArgs, _ := json.Marshal(args)
				references := map[string]files.ResolvedReference{}
				if operation != files.OpWriteFile {
					references["file_id"] = resolvedFile(fileID, "source.txt", "source.txt")
				}
				if operation == files.OpMoveFile {
					references["destination_folder_id"] = files.ResolvedReference{Reference: files.Reference{ID: folderID, Name: "folder", Kind: files.ReferenceFolder}, Locator: "folder"}
				}
				_, err = wrapper.Execute(context.Background(), files.BackendRequest{InstanceID: "instance-a", Operation: operation, Arguments: rawArgs, References: references})
				if !errors.Is(err, files.ErrBackendOperation) || errors.Is(err, files.ErrMutationUncertain) != (status != http.StatusPreconditionFailed) {
					t.Fatalf("incorrect mutation outcome: %v", err)
				}
				if calls.Load() != 1 || strings.Contains(err.Error(), "private server detail") {
					t.Fatalf("retried or leaked mutation: calls=%d error=%v", calls.Load(), err)
				}
			})
		}
	}
}

func TestFilesBackendListsOnlyResolvedLocators(t *testing.T) {
	const response = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/notes.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength><d:getetag>&quot;v1&quot;</d:getetag></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" || r.URL.Path != "/dav/" || r.Header.Get("Depth") != "1" {
			t.Errorf("unexpected list request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, response)
	}))
	wrapper, err := NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	result, err := wrapper.Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-a", Operation: files.OpListFiles,
		Arguments: json.RawMessage(`{"limit":10}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		ProtocolVersion int `json:"protocol_version"`
		Items           []struct {
			Locator string `json:"locator"`
			Name    string `json:"name"`
			Kind    string `json:"kind"`
			Size    int64  `json:"size"`
			ETag    string `json:"etag"`
		} `json:"items"`
		Truncated bool `json:"truncated"`
	}
	decodeStrictOutput(t, result, &output)
	wantTag, _ := versionFromETag(`"v1"`)
	if output.ProtocolVersion != 1 || output.Truncated || len(output.Items) != 1 ||
		output.Items[0].Locator != "notes.txt" || output.Items[0].Name != "notes.txt" ||
		output.Items[0].Kind != files.ReferenceFile || output.Items[0].Size != 4 ||
		output.Items[0].ETag != wantTag {
		t.Fatalf("list output = %#v", output)
	}
	if strings.Contains(string(result), `../`) || strings.Contains(string(result), `"/dav/`) {
		t.Fatalf("unexpected path escaped as locator: %s", result)
	}
}

func TestFilesBackendReadSupportsUtf8BoundariesAndVersionTokens(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/dav/unicode.txt" {
			t.Errorf("GET path = %q", r.URL.Path)
		}
		switch r.Header.Get("Range") {
		case "bytes=0-1":
			w.Header().Set("Content-Range", "bytes 0-1/5")
			w.Header().Set("Content-Length", "2")
			w.Header().Set("ETag", `"stable"`)
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte{'A', 0xf0})
		case "bytes=1-4":
			if r.Header.Get("If-Range") != `"stable"` {
				t.Error("continuation omitted the stable validator")
			}
			w.Header().Set("Content-Range", "bytes 1-4/5")
			w.Header().Set("Content-Length", "4")
			w.Header().Set("ETag", `"stable"`)
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "😀")
		default:
			t.Errorf("unexpected Range header %q", r.Header.Get("Range"))
		}
	})
	read := func(args string) json.RawMessage {
		t.Helper()
		backend, _ := testBackend(t, handler)
		wrapper, err := NewFilesBackend("instance-a", backend)
		if err != nil {
			t.Fatal(err)
		}
		result, err := wrapper.Execute(context.Background(), files.BackendRequest{
			InstanceID: "instance-a", Operation: files.OpReadFile,
			Arguments: json.RawMessage(args),
			References: map[string]files.ResolvedReference{
				"file_id": resolvedFile("abcdefghijklmnopqrstuv", "unicode.txt", "unicode.txt"),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := read(`{"file_id":"abcdefghijklmnopqrstuv","offset":0,"length":2}`)
	var firstPage struct {
		ProtocolVersion int    `json:"protocol_version"`
		Text            string `json:"text"`
		FileVersion     string `json:"file_version"`
		NextOffset      int64  `json:"next_offset"`
		EOF             bool   `json:"eof"`
	}
	decodeStrictOutput(t, first, &firstPage)
	wantTag, _ := versionFromETag(`"stable"`)
	if firstPage.Text != "A" || firstPage.FileVersion != wantTag ||
		firstPage.NextOffset != 1 || firstPage.EOF {
		t.Fatalf("first page = %#v", firstPage)
	}
	second := read(`{"file_id":"abcdefghijklmnopqrstuv","offset":1,"length":4,"version":"` + wantTag + `"}`)
	var secondPage struct {
		ProtocolVersion int    `json:"protocol_version"`
		Text            string `json:"text"`
		FileVersion     string `json:"file_version"`
		NextOffset      int64  `json:"next_offset"`
		EOF             bool   `json:"eof"`
	}
	decodeStrictOutput(t, second, &secondPage)
	if secondPage.Text != "😀" || secondPage.FileVersion != wantTag ||
		secondPage.NextOffset != 5 || !secondPage.EOF {
		t.Fatalf("second page = %#v", secondPage)
	}
}

func TestFilesBackendRefusesUnpageableResults(t *testing.T) {
	const response = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/one.txt</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/two.txt</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	newWrapper := func(t *testing.T) *FilesBackend {
		t.Helper()
		backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, response)
		}))
		wrapper, err := NewFilesBackend("instance-a", backend)
		if err != nil {
			t.Fatal(err)
		}
		return wrapper
	}
	t.Run("search needs a page cursor", func(t *testing.T) {
		_, err := newWrapper(t).Execute(context.Background(), files.BackendRequest{
			InstanceID: "instance-a", Operation: files.OpSearchFiles,
			Arguments: json.RawMessage(`{"query":"txt","limit":1}`),
		})
		if !errors.Is(err, files.ErrBackendOperation) {
			t.Fatalf("search error = %v, want backend operation unavailable", err)
		}
	})
	t.Run("incoming cursor is unsupported", func(t *testing.T) {
		_, err := newWrapper(t).Execute(context.Background(), files.BackendRequest{
			InstanceID: "instance-a", Operation: files.OpListFiles,
			Arguments: json.RawMessage(`{"after":"cursor_123"}`),
		})
		if !errors.Is(err, files.ErrBackendOperation) {
			t.Fatalf("cursor error = %v, want backend operation unavailable", err)
		}
	})
}

// TestFilesBackendListingSnapshots exercises opaque, snapshot-checked paging.
func TestFilesBackendListingSnapshots(t *testing.T) {
	listing := makeDAVListing(125)
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" || r.Header.Get("Depth") != "1" {
			t.Errorf("unexpected listing request: %s depth %q", r.Method, r.Header.Get("Depth"))
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, listing)
	}))
	const id = "abcdefghijklmnopqrstuv"
	type result struct {
		ProtocolVersion int            `json:"protocol_version"`
		Items           []adapterEntry `json:"items"`
		NextCursor      string         `json:"next_cursor"`
		Truncated       bool           `json:"truncated"`
	}
	call := func(cursor string) (result, error) {
		t.Helper()
		copy := &Backend{client: backend.client, root: backend.root, rootPath: backend.rootPath}
		wrapper, err := NewFilesBackend("instance-a", copy)
		if err != nil {
			t.Fatal(err)
		}
		request := files.BackendRequest{InstanceID: "instance-a", Operation: files.OpListFiles,
			Arguments: json.RawMessage(`{"limit":50}`)}
		if cursor != "" {
			request.Arguments = json.RawMessage(`{"limit":50,"after":"` + id + `"}`)
			request.References = map[string]files.ResolvedReference{
				"after": {Reference: files.Reference{ID: id, Kind: files.ReferenceCursor}, Locator: cursor},
			}
		}
		raw, err := wrapper.Execute(context.Background(), request)
		var out result
		if err == nil {
			decodeStrictOutput(t, raw, &out)
		}
		return out, err
	}
	first, err := call("")
	if err != nil || len(first.Items) != 50 || !first.Truncated || first.NextCursor == "" {
		t.Fatalf("first page: %#v, %v", first, err)
	}
	second, err := call(first.NextCursor)
	if err != nil || len(second.Items) != 50 || !second.Truncated || second.NextCursor == "" {
		t.Fatalf("second page: %#v, %v", second, err)
	}
	third, err := call(second.NextCursor)
	if err != nil || len(third.Items) != 25 || third.Truncated || third.NextCursor != "" {
		t.Fatalf("third page: %#v, %v", third, err)
	}
	all := append(append(first.Items, second.Items...), third.Items...)
	for i, entry := range all {
		if entry.Name != fmt.Sprintf("file%03d.txt", i) {
			t.Fatalf("item %d = %q", i, entry.Name)
		}
	}
	for _, cursor := range []string{
		"invalid", strings.Replace(first.NextCursor, "d1_50_", "d1_51_", 1),
		first.NextCursor[:len(first.NextCursor)-1] + "!",
	} {
		if _, err := call(cursor); !errors.Is(err, files.ErrBackendOperation) {
			t.Errorf("tampered cursor error = %v", err)
		}
	}
	original := listing
	listing = strings.Replace(listing, `<d:href>/dav/file124.txt</d:href><d:propstat><d:prop><d:resourcetype/>`,
		`<d:href>/dav/file124.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>7</d:getcontentlength>`, 1)
	if _, err := call(first.NextCursor); !errors.Is(err, files.ErrBackendOperation) {
		t.Errorf("changed metadata error = %v", err)
	}
	listing = original
	listing = strings.Replace(listing, "file124.txt", "file125.txt", 1)
	if _, err := call(first.NextCursor); !errors.Is(err, files.ErrBackendOperation) {
		t.Errorf("changed snapshot error = %v", err)
	}
}

// TestListingCursorBindsScope checks that a stored cursor cannot cross roots or instances.
func TestListingCursorBindsScope(t *testing.T) {
	entries := []Entry{{Locator: "example.txt", Name: "example.txt", Kind: files.ReferenceFile}}
	first, err := listingCursor("instance-a", "https://example.com/dav", "", 1, entries)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range [][3]string{
		{"instance-b", "https://example.com/dav", ""},
		{"instance-a", "https://example.org/dav", ""},
		{"instance-a", "https://example.com/dav", "folder"},
	} {
		other, err := listingCursor(scope[0], scope[1], scope[2], 1, entries)
		if err != nil || other == first {
			t.Fatalf("cursor was not scoped: %q, %v", other, err)
		}
	}
}

// TestFilesBackendListingLimits refuses oversized snapshots rather than paging partial data.
func TestFilesBackendListingLimits(t *testing.T) {
	for _, tc := range []struct {
		name, listing string
		valid         bool
	}{
		{"maximum entries", makeDAVListing(MaxListEntries), true},
		{"entries", makeDAVListing(MaxListEntries + 1), false},
		{"bytes", `<d:multistatus xmlns:d="DAV:">` + strings.Repeat(" ", MaxListingXMLBytes) + `</d:multistatus>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusMultiStatus)
				_, _ = io.WriteString(w, tc.listing)
			}))
			wrapper, err := NewFilesBackend("instance-a", backend)
			if err != nil {
				t.Fatal(err)
			}
			output, err := wrapper.Execute(context.Background(), files.BackendRequest{
				InstanceID: "instance-a", Operation: files.OpListFiles,
				Arguments: json.RawMessage(`{"limit":10}`),
			})
			if tc.valid {
				var page struct {
					ProtocolVersion int            `json:"protocol_version"`
					Items           []adapterEntry `json:"items"`
					NextCursor      string         `json:"next_cursor"`
					Truncated       bool           `json:"truncated"`
				}
				if err != nil {
					t.Fatal(err)
				}
				decodeStrictOutput(t, output, &page)
				if len(page.Items) != 10 || !page.Truncated || page.NextCursor == "" {
					t.Fatalf("maximum-sized snapshot result = %#v", page)
				}
			} else if !errors.Is(err, files.ErrBackendOperation) {
				t.Fatalf("oversized listing error = %v", err)
			}
		})
	}
}

// makeDAVListing creates a deterministic shallow listing for the test server.
func makeDAVListing(count int) string {
	var out strings.Builder
	out.WriteString(`<d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
	for i := 0; i < count; i++ {
		fmt.Fprintf(&out, `<d:response><d:href>/dav/file%03d.txt</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, i)
	}
	out.WriteString(`</d:multistatus>`)
	return out.String()
}

func TestFilesBackendSearchReturnsCompleteMatchingResults(t *testing.T) {
	const response = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/Needle.txt</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/other.log</d:href><d:propstat><d:prop><d:resourcetype/></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" || r.URL.Path != "/dav/" {
			t.Errorf("unexpected search request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, response)
	}))
	wrapper, err := NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	result, err := wrapper.Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-a", Operation: files.OpSearchFiles,
		Arguments: json.RawMessage(`{"query":"needle","limit":2}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		ProtocolVersion int `json:"protocol_version"`
		Items           []struct {
			Locator string `json:"locator"`
			Name    string `json:"name"`
			Kind    string `json:"kind"`
		} `json:"items"`
		Truncated bool `json:"truncated"`
	}
	decodeStrictOutput(t, result, &output)
	if output.ProtocolVersion != 1 || output.Truncated || len(output.Items) != 1 || output.Items[0].Locator != "Needle.txt" {
		t.Fatalf("search output = %#v", output)
	}
}

func TestFilesBackendMutationsUseDecodedVersionsAndReferences(t *testing.T) {
	oldTag, _ := versionFromETag(`"old"`)
	backendHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			status := http.StatusCreated
			switch r.URL.Path {
			case "/dav/new.txt":
				if r.Header.Get("If-None-Match") != "*" {
					t.Error("create was not conditional")
				}
				body, _ := io.ReadAll(r.Body)
				if string(body) != "new" {
					t.Errorf("create body = %q", body)
				}
			case "/dav/old.txt":
				status = http.StatusNoContent
				if r.Header.Get("If-Match") != `"old"` {
					t.Error("replacement did not decode its version token")
				}
				body, _ := io.ReadAll(r.Body)
				if string(body) != "updated" {
					t.Errorf("replace body = %q", body)
				}
			default:
				t.Errorf("unexpected PUT path %q", r.URL.Path)
			}
			w.Header().Set("ETag", `"new"`)
			w.WriteHeader(status)
		case "MOVE":
			if r.URL.Path != "/dav/old.txt" || r.Header.Get("If-Match") != `"old"` ||
				r.Header.Get("Overwrite") != "F" || !strings.HasSuffix(r.Header.Get("Destination"), "/folder/renamed.txt") {
				t.Error("MOVE did not use the authorized source, destination and validator")
			}
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			if r.URL.Path != "/dav/old.txt" || r.Header.Get("If-Match") != `"old"` {
				t.Error("DELETE did not use the authorized file and validator")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected method %q", r.Method)
		}
	})
	call := func(operation, args string, refs map[string]files.ResolvedReference) json.RawMessage {
		t.Helper()
		backend, _ := testBackend(t, backendHandler)
		wrapper, err := NewFilesBackend("instance-a", backend)
		if err != nil {
			t.Fatal(err)
		}
		result, err := wrapper.Execute(context.Background(), files.BackendRequest{
			InstanceID: "instance-a", Operation: operation,
			Arguments: json.RawMessage(args), References: refs,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	write := call(files.OpWriteFile, `{"name":"new.txt","text":"new"}`, nil)
	var written struct {
		ProtocolVersion int `json:"protocol_version"`
		Item            struct {
			Locator string `json:"locator"`
			Name    string `json:"name"`
			Kind    string `json:"kind"`
			ETag    string `json:"etag"`
		} `json:"item"`
	}
	decodeStrictOutput(t, write, &written)
	if written.Item.Locator != "new.txt" || written.Item.Name != "new.txt" {
		t.Fatalf("write result = %#v", written)
	}

	file := resolvedFile("abcdefghijklmnopqrstuv", "old.txt", "old.txt")
	replace := call(files.OpReplaceFile, `{"file_id":"abcdefghijklmnopqrstuv","text":"updated","expected_etag":"`+oldTag+`"}`,
		map[string]files.ResolvedReference{"file_id": file})
	var replaced itemOutput
	decodeStrictOutput(t, replace, &replaced)
	if replaced.Item.Locator != "old.txt" {
		t.Fatalf("replace result = %#v", replaced)
	}

	folder := files.ResolvedReference{
		Reference: files.Reference{ID: "bcdefghijklmnopqrstuvw", Name: "folder", Kind: files.ReferenceFolder},
		Locator:   "folder",
	}
	moved := call(files.OpMoveFile, `{"file_id":"abcdefghijklmnopqrstuv","destination_folder_id":"bcdefghijklmnopqrstuvw","new_name":"renamed.txt","expected_etag":"`+oldTag+`"}`,
		map[string]files.ResolvedReference{"file_id": file, "destination_folder_id": folder})
	var movedOutput itemOutput
	decodeStrictOutput(t, moved, &movedOutput)
	if movedOutput.Item.Locator != "folder/renamed.txt" || movedOutput.Item.Name != "renamed.txt" {
		t.Fatalf("move result = %#v", movedOutput)
	}

	deleted := call(files.OpDeleteFile, `{"file_id":"abcdefghijklmnopqrstuv","expected_etag":"`+oldTag+`"}`,
		map[string]files.ResolvedReference{"file_id": file})
	var deletedOutput struct {
		ProtocolVersion int  `json:"protocol_version"`
		Deleted         bool `json:"deleted"`
	}
	decodeStrictOutput(t, deleted, &deletedOutput)
	if deletedOutput.ProtocolVersion != 1 || !deletedOutput.Deleted {
		t.Fatalf("delete result = %#v", deletedOutput)
	}
}

// TestFilesBackendWritesEmptyFiles checks conditional creates and replacements.
func TestFilesBackendWritesEmptyFiles(t *testing.T) {
	tag, _ := versionFromETag(`"old"`)
	for _, tc := range []struct {
		name, operation, args, condition, conditionValue string
		status                                           int
		refs                                             map[string]files.ResolvedReference
	}{
		{
			name: "create", operation: files.OpWriteFile,
			args: `{"name":"empty.txt","text":""}`, condition: "If-None-Match",
			conditionValue: "*", status: http.StatusCreated,
		},
		{
			name: "replace", operation: files.OpReplaceFile,
			args:      `{"file_id":"abcdefghijklmnopqrstuv","text":"","expected_etag":"` + tag + `"}`,
			condition: "If-Match", conditionValue: `"old"`, status: http.StatusNoContent,
			refs: map[string]files.ResolvedReference{
				"file_id": resolvedFile("abcdefghijklmnopqrstuv", "empty.txt", "empty.txt"),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				body, err := io.ReadAll(r.Body)
				if err != nil || len(body) != 0 || r.Method != http.MethodPut ||
					r.URL.Path != "/dav/empty.txt" || r.Header.Get(tc.condition) != tc.conditionValue {
					t.Errorf("unexpected empty-file request: method=%s path=%s body=%q read error=%v", r.Method, r.URL.Path, body, err)
				}
				w.WriteHeader(tc.status)
			}))
			wrapper, err := NewFilesBackend("instance-a", backend)
			if err != nil {
				t.Fatal(err)
			}
			result, err := wrapper.Execute(context.Background(), files.BackendRequest{
				InstanceID: "instance-a", Operation: tc.operation,
				Arguments: json.RawMessage(tc.args), References: tc.refs,
			})
			if err != nil {
				t.Fatal(err)
			}
			var output itemOutput
			decodeStrictOutput(t, result, &output)
			if !called || output.ProtocolVersion != 1 || output.Item.Locator != "empty.txt" {
				t.Fatalf("unexpected result: called=%v output=%#v", called, output)
			}
		})
	}
}

func TestFilesBackendBinaryTransfersUseBoundedConditionalOperations(t *testing.T) {
	payload := []byte{0, 0xff, '\n', 0x80}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if r.URL.Path != "/dav/binary.bin" || r.Header.Get("If-Match") != `"stable"` {
				t.Errorf("unexpected binary download request: %s %s If-Match=%q", r.Method, r.URL.Path, r.Header.Get("If-Match"))
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", "4")
			w.Header().Set("ETag", `"stable"`)
			_, _ = w.Write(payload)
		case http.MethodPut:
			if r.URL.Path != "/dav/new.bin" || r.Header.Get("If-None-Match") != "*" ||
				r.Header.Get("Content-Length") != "4" {
				t.Errorf("unexpected binary upload request: %s %s headers=%v", r.Method, r.URL.Path, r.Header)
			}
			got, err := io.ReadAll(r.Body)
			if err != nil || string(got) != string(payload) {
				t.Errorf("uploaded bytes = %v, %v", got, err)
			}
			w.Header().Set("ETag", `"created"`)
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	t.Run("download", func(t *testing.T) {
		backend, _ := testBackend(t, handler)
		wrapper, err := NewFilesBackend("instance-a", backend)
		if err != nil {
			t.Fatal(err)
		}
		expected, _ := versionFromETag(`"stable"`)
		got, err := wrapper.DownloadBinary(context.Background(), "binary.bin", expected)
		if err != nil || string(got) != string(payload) {
			t.Fatalf("DownloadBinary() = %v, %v", got, err)
		}
	})
	t.Run("create", func(t *testing.T) {
		backend, _ := testBackend(t, handler)
		wrapper, err := NewFilesBackend("instance-a", backend)
		if err != nil {
			t.Fatal(err)
		}
		version, err := wrapper.CreateBinary(context.Background(), "", "new.bin", payload)
		expected, _ := versionFromETag(`"created"`)
		if err != nil || version != expected {
			t.Fatalf("CreateBinary() = %q, %v; want %q", version, err, expected)
		}
	})
	t.Run("download rejects oversized response", func(t *testing.T) {
		backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(MaxTransferBytes+1))
			w.WriteHeader(http.StatusOK)
		}))
		wrapper, err := NewFilesBackend("instance-a", backend)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wrapper.DownloadBinary(context.Background(), "large.bin", ""); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("oversized DownloadBinary() error = %v", err)
		}
	})
}

// TestFilesBackendMoveBinaryToRootPreservesConditionalMutation checks a root move without a fabricated folder reference.
func TestFilesBackendMoveBinaryToRootPreservesConditionalMutation(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destination, err := url.Parse(r.Header.Get("Destination"))
		if err != nil || r.Method != "MOVE" || r.URL.Path != "/dav/nested/source.bin" ||
			destination.Path != "/dav/renamed.bin" || r.Header.Get("If-Match") != `"current"` ||
			r.Header.Get("Overwrite") != "F" {
			t.Errorf("unsafe root MOVE request: method=%s path=%s headers=%v", r.Method, r.URL.Path, r.Header)
		}
		w.WriteHeader(http.StatusCreated)
	})
	backend, _ := testBackend(t, handler)
	wrapper, err := NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	version, _ := versionFromETag(`"current"`)
	if err := wrapper.MoveBinary(context.Background(), "nested/source.bin", "renamed.bin", version); err != nil {
		t.Fatalf("MoveBinary() = %v", err)
	}
}

func TestFilesBackendRejectsCrossInstanceAndPathArguments(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("invalid backend request reached the server")
	}))
	wrapper, err := NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrapper.Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-b", Operation: files.OpListFiles,
		Arguments: json.RawMessage(`{}`),
	}); !errors.Is(err, files.ErrInvalidArguments) {
		t.Errorf("cross-instance error = %v", err)
	}

	backend, _ = testBackend(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("path-shaped arguments reached the server")
	}))
	wrapper, err = NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrapper.Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-a", Operation: files.OpListFiles,
		Arguments: json.RawMessage(`{"path":"../private"}`),
	}); !errors.Is(err, files.ErrInvalidArguments) {
		t.Errorf("path-shaped argument error = %v", err)
	}

	backend, _ = testBackend(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unsafe resolved locator reached the server")
	}))
	wrapper, err = NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrapper.Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-a", Operation: files.OpReadFile,
		Arguments: json.RawMessage(`{"file_id":"abcdefghijklmnopqrstuv","offset":0,"length":1}`),
		References: map[string]files.ResolvedReference{
			"file_id": resolvedFile("abcdefghijklmnopqrstuv", "private", "../private"),
		},
	}); !errors.Is(err, files.ErrBackendOperation) {
		t.Errorf("unsafe resolved locator error = %v", err)
	}
}

func TestFilesBackendCloseIsIdempotent(t *testing.T) {
	backend, _ := testBackend(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("close made an unexpected request")
	}))
	wrapper, err := NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := wrapper.Close(); err != nil {
		t.Fatal(err)
	}
	if err := wrapper.Close(); err != nil {
		t.Fatal(err)
	}
}

func resolvedFile(id, name, locator string) files.ResolvedReference {
	return files.ResolvedReference{
		Reference: files.Reference{ID: id, Name: name, Kind: files.ReferenceFile},
		Locator:   locator,
	}
}

func decodeStrictOutput(t *testing.T, raw []byte, target any) {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		t.Fatalf("decode backend output: %v: %s", err, raw)
	}
}

// TestFilesBackendCheckUsesLightProbe checks the owner's connection test asks only about the root
// folder (Depth 0), succeeds on any 207 answer, and reports a bad login as an auth failure.
func TestFilesBackendCheckUsesLightProbe(t *testing.T) {
	var depth atomic.Value
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		depth.Store(r.Header.Get("Depth"))
		if _, _, ok := r.BasicAuth(); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<d:multistatus xmlns:d="DAV:"></d:multistatus>`))
	}))
	wrapped, err := NewFilesBackend("acct", backend)
	if err != nil {
		t.Fatal(err)
	}
	if err := wrapped.Check(context.Background(), "acct"); err != nil {
		t.Fatalf("check failed: %v", err)
	}
	if depth.Load() != "0" {
		t.Fatalf("depth %v, want 0", depth.Load())
	}

	denied, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	wrapped, _ = NewFilesBackend("acct", denied)
	if err := wrapped.Check(context.Background(), "acct"); !errors.Is(err, files.ErrPeerAuthFailed) {
		t.Fatalf("want auth failure, got %v", err)
	}
}

// TestFilesBackendSkipsNamesTheFilesAdapterRefuses verifies listed entries whose names carry bidi
// overrides, zero-width marks or C1 controls are skipped instead of failing the whole list or search
// page, while mutation paths with such names stay fail-closed.
func TestFilesBackendSkipsNamesTheFilesAdapterRefuses(t *testing.T) {
	const response = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/good.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/bidi%E2%80%AEoverride.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/zero%E2%80%8Bwidth.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/c1%C2%85control.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/report..final%E2%80%AE.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/also-good.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, response)
	})
	newWrapper := func() *FilesBackend {
		backend, _ := testBackend(t, handler)
		wrapper, err := NewFilesBackend("instance-a", backend)
		if err != nil {
			t.Fatal(err)
		}
		return wrapper
	}
	type page struct {
		ProtocolVersion int `json:"protocol_version"`
		Items           []struct {
			Locator string `json:"locator"`
			Name    string `json:"name"`
			Kind    string `json:"kind"`
			Size    int64  `json:"size"`
		} `json:"items"`
		Truncated bool `json:"truncated"`
	}

	// List succeeds and omits the entries the files adapter would reject.
	result, err := newWrapper().Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-a", Operation: files.OpListFiles,
		Arguments: json.RawMessage(`{"limit":10}`),
	})
	if err != nil {
		t.Fatalf("list with unusable names: %v", err)
	}
	var listed page
	decodeStrictOutput(t, result, &listed)
	if listed.Truncated || len(listed.Items) != 2 ||
		listed.Items[0].Name != "also-good.txt" || listed.Items[1].Name != "good.txt" {
		t.Fatalf("list output = %#v, want only the two usable names", listed)
	}

	// Search succeeds over the same listing and also skips the unusable names.
	result, err = newWrapper().Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-a", Operation: files.OpSearchFiles,
		Arguments: json.RawMessage(`{"query":"txt","limit":10}`),
	})
	if err != nil {
		t.Fatalf("search with unusable names: %v", err)
	}
	var found page
	decodeStrictOutput(t, result, &found)
	if found.Truncated || len(found.Items) != 2 ||
		found.Items[0].Name != "also-good.txt" || found.Items[1].Name != "good.txt" {
		t.Fatalf("search output = %#v, want only the two usable matches", found)
	}

	// Mutation paths with such names still fail closed before any request is sent.
	if _, err := newWrapper().Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-a", Operation: files.OpWriteFile,
		Arguments: json.RawMessage(`{"name":"bad\u202Ename.txt","text":"x"}`),
	}); !errors.Is(err, files.ErrInvalidArguments) {
		t.Fatalf("write with a bidi name error = %v, want invalid arguments", err)
	}
	if err := newWrapper().MoveBinary(context.Background(), "good.txt", "bad\u200Bname.txt", ""); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("MoveBinary with a zero-width name error = %v, want invalid request", err)
	}
}

// TestFilesBackendDotSubstringNamesSkipWhileTraversalFails verifies names that merely contain two
// dots are skipped like other unusable names, including under a folder whose own name contains two
// dots, while real dot-segment traversal still fails the whole listing.
func TestFilesBackendDotSubstringNamesSkipWhileTraversalFails(t *testing.T) {
	const folderResponse = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/my..folder/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/my..folder/good.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/my..folder/odd%E2%80%AE.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	const traversalResponse = `<d:multistatus xmlns:d="DAV:">
<d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/dav/%2e%2e/secret.txt</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>4</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`
	backend, _ := testBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		if r.URL.Path == "/dav/my..folder/" {
			_, _ = io.WriteString(w, folderResponse)
			return
		}
		_, _ = io.WriteString(w, traversalResponse)
	}))

	// A folder whose own name contains two dots lists fine and skips its odd child.
	listing, err := backend.List(context.Background(), "my..folder", 10)
	if err != nil {
		t.Fatalf("list under dot-substring folder: %v", err)
	}
	if listing.Truncated || len(listing.Entries) != 1 || listing.Entries[0].Name != "good.txt" {
		t.Fatalf("listing under dot-substring folder = %#v, want only good.txt", listing)
	}

	// Real dot-segment traversal still fails the whole listing instead of being skipped.
	wrapper, err := NewFilesBackend("instance-a", backend)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrapper.Execute(context.Background(), files.BackendRequest{
		InstanceID: "instance-a", Operation: files.OpListFiles,
		Arguments: json.RawMessage(`{"limit":10}`),
	}); err == nil {
		t.Fatal("listing containing dot-segment traversal was accepted")
	}
}
