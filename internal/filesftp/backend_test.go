// This file verifies the files-backend wrapper's trust boundary and read contract.
package filesftp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"falco/internal/files"
)

const backendTestInstance = "sftp-files-test"

// TestFilesBackendListsReadsAndSearchesThroughPrivateLocators exercises the bounded read-only adapter.
func TestFilesBackendListsReadsAndSearchesThroughPrivateLocators(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if err := setup.Mkdir(ctx, "adapter-root"); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteFile(ctx, "adapter-root/a.txt", []byte("a😀b")); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteFile(ctx, "adapter-root/b.txt", []byte("two")); err != nil {
		t.Fatal(err)
	}
	if err := setup.Mkdir(ctx, "adapter-root/nested"); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteFile(ctx, "adapter-root/nested/needle.txt", []byte("found")); err != nil {
		t.Fatal(err)
	}

	var credentialCalls atomic.Int32
	approved, err := NewApprovedEndpoint(approval, func(context.Context) (Credential, error) {
		credentialCalls.Add(1)
		return Credential{Username: "test-user", Password: []byte("test-password")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	factory, err := NewBackendFactory(map[string]ApprovedEndpoint{backendTestInstance: approved})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := factory(ctx, files.BackendConfig{
		InstanceID: backendTestInstance,
		Settings:   map[string]any{"host": "untrusted.invalid", "root": "/outside"},
		Secrets:    map[string]string{"password": "untrusted"},
	})
	if err != nil {
		t.Fatal(err)
	}
	folderID := "AAAAAAAAAAAAAAAAAAAAAA"
	fileID := "BBBBBBBBBBBBBBBBBBBBBB"
	folderRef := files.ResolvedReference{
		Reference: files.Reference{ID: folderID, Kind: files.ReferenceFolder},
		Locator:   "adapter-root",
	}
	fileRef := files.ResolvedReference{
		Reference: files.Reference{ID: fileID, Kind: files.ReferenceFile},
		Locator:   "adapter-root/a.txt",
	}

	var firstPage struct {
		ProtocolVersion int `json:"protocol_version"`
		Items           []struct {
			Locator string `json:"locator"`
			Name    string `json:"name"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
		Truncated  bool    `json:"truncated"`
	}
	raw, err := backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpListFiles,
		Arguments:  json.RawMessage(`{"folder_id":"` + folderID + `","limit":1}`),
		References: map[string]files.ResolvedReference{"folder_id": folderRef},
	})
	if err != nil {
		t.Fatalf("list first page: %v", err)
	}
	decodeBackendTestJSON(t, raw, &firstPage)
	if len(raw) > backendReplyLimit || firstPage.ProtocolVersion != 1 || len(firstPage.Items) != 1 ||
		firstPage.Items[0].Name != "a.txt" || firstPage.Items[0].Locator != "adapter-root/a.txt" ||
		firstPage.NextCursor == nil || !firstPage.Truncated || strings.HasPrefix(firstPage.Items[0].Locator, "/") {
		t.Fatalf("unexpected bounded list page: %s", raw)
	}
	cursorID := "CCCCCCCCCCCCCCCCCCCCCC"
	var secondPage struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
		Truncated  bool    `json:"truncated"`
	}
	raw, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpListFiles,
		Arguments:  json.RawMessage(`{"folder_id":"` + folderID + `","limit":1,"after":"` + cursorID + `"}`),
		References: map[string]files.ResolvedReference{
			"folder_id": folderRef,
			"after": {
				Reference: files.Reference{ID: cursorID, Kind: files.ReferenceCursor},
				Locator:   *firstPage.NextCursor,
			},
		},
	})
	if err != nil {
		t.Fatalf("list second page: %v", err)
	}
	decodeBackendTestJSON(t, raw, &secondPage)
	if len(secondPage.Items) != 1 || secondPage.Items[0].Name != "b.txt" || !secondPage.Truncated {
		t.Fatalf("unexpected second list page: %s", raw)
	}
	if secondPage.NextCursor == nil {
		t.Fatal("second list page is missing its continuation cursor")
	}
	if err := setup.WriteFile(ctx, "adapter-root/c.txt", []byte("new entry")); err != nil {
		t.Fatal(err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpListFiles,
		Arguments:  json.RawMessage(`{"folder_id":"` + folderID + `","limit":1,"after":"DDDDDDDDDDDDDDDDDDDDDD"}`),
		References: map[string]files.ResolvedReference{
			"folder_id": folderRef,
			"after": {
				Reference: files.Reference{ID: "DDDDDDDDDDDDDDDDDDDDDD", Kind: files.ReferenceCursor},
				Locator:   *secondPage.NextCursor,
			},
		},
	})
	if !errors.Is(err, files.ErrBackendOperation) {
		t.Fatalf("stale list cursor error = %v, want generic backend failure", err)
	}

	var firstRead struct {
		Text        string `json:"text"`
		FileVersion string `json:"file_version"`
		NextOffset  int64  `json:"next_offset"`
		EOF         bool   `json:"eof"`
	}
	raw, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpReadFile,
		Arguments:  json.RawMessage(`{"file_id":"` + fileID + `","length":2}`),
		References: map[string]files.ResolvedReference{"file_id": fileRef},
	})
	if err != nil {
		t.Fatalf("read first page: %v", err)
	}
	decodeBackendTestJSON(t, raw, &firstRead)
	if firstRead.Text != "a" || firstRead.NextOffset != 1 || firstRead.EOF ||
		firstRead.FileVersion == "" || len(raw) > backendReplyLimit {
		t.Fatalf("unexpected UTF-8 first page: %s", raw)
	}
	var secondRead struct {
		Text        string `json:"text"`
		FileVersion string `json:"file_version"`
		NextOffset  int64  `json:"next_offset"`
		EOF         bool   `json:"eof"`
	}
	raw, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpReadFile,
		Arguments:  json.RawMessage(`{"file_id":"` + fileID + `","offset":1,"length":4,"version":"` + firstRead.FileVersion + `"}`),
		References: map[string]files.ResolvedReference{"file_id": fileRef},
	})
	if err != nil {
		t.Fatalf("read second page: %v", err)
	}
	decodeBackendTestJSON(t, raw, &secondRead)
	if secondRead.Text != "😀" || secondRead.NextOffset != 5 || secondRead.EOF ||
		secondRead.FileVersion != firstRead.FileVersion {
		t.Fatalf("unexpected UTF-8 continuation page: %s", raw)
	}
	if err := setup.WriteFile(ctx, "adapter-root/a.txt", []byte("changed")); err != nil {
		t.Fatal(err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpReadFile,
		Arguments:  json.RawMessage(`{"file_id":"` + fileID + `","offset":1,"version":"` + firstRead.FileVersion + `"}`),
		References: map[string]files.ResolvedReference{"file_id": fileRef},
	})
	if !errors.Is(err, files.ErrBackendOperation) {
		t.Fatalf("stale read version error = %v, want generic backend failure", err)
	}

	var searchOutput struct {
		Items []struct {
			Locator string `json:"locator"`
			Name    string `json:"name"`
		} `json:"items"`
		Truncated bool `json:"truncated"`
	}
	raw, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpSearchFiles,
		Arguments:  json.RawMessage(`{"query":"needle","folder_id":"` + folderID + `"}`),
		References: map[string]files.ResolvedReference{"folder_id": folderRef},
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	decodeBackendTestJSON(t, raw, &searchOutput)
	if len(searchOutput.Items) != 1 || searchOutput.Items[0].Name != "needle.txt" ||
		searchOutput.Items[0].Locator != "adapter-root/nested/needle.txt" || searchOutput.Truncated {
		t.Fatalf("unexpected recursive search result: %s", raw)
	}
	if got := credentialCalls.Load(); got != 7 {
		t.Fatalf("credential provider calls = %d, want one per supported backend call", got)
	}
}

// TestFilesBackendRequiresTrustedEndpointCapability verifies settings cannot supply endpoint authority.
func TestFilesBackendRequiresTrustedEndpointCapability(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	if _, err := NewApprovedEndpoint(EndpointApproval{}, func(context.Context) (Credential, error) {
		return Credential{}, nil
	}); !errors.Is(err, ErrEndpointDenied) {
		t.Fatalf("zero endpoint approval error = %v, want ErrEndpointDenied", err)
	}
	endpoint, err := NewApprovedEndpoint(approval, func(context.Context) (Credential, error) {
		return Credential{Username: "test-user", Password: []byte("test-password")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	factory, err := NewBackendFactory(map[string]ApprovedEndpoint{"approved-instance": endpoint})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := factory(ctx, files.BackendConfig{InstanceID: "different-instance"}); !errors.Is(err, files.ErrBackendUnavailable) {
		t.Fatalf("unknown instance backend error = %v, want ErrBackendUnavailable", err)
	}
}

// TestFilesBackendRejectsMutationsBeforeCredentialLookup requires persisted owner consent before any mutation.
func TestFilesBackendRejectsMutationsBeforeCredentialLookup(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	var credentialCalls atomic.Int32
	endpoint, err := NewApprovedEndpoint(testApproval(t, listener, "/", fingerprint), func(context.Context) (Credential, error) {
		credentialCalls.Add(1)
		return Credential{Username: "test-user", Password: []byte("test-password")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	factory, err := NewBackendFactory(map[string]ApprovedEndpoint{backendTestInstance: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := factory(ctx, files.BackendConfig{InstanceID: backendTestInstance})
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpWriteFile,
		Arguments:  json.RawMessage(`{"name":"new.txt","text":"content"}`),
	})
	if !errors.Is(err, ErrMutationConsentRequired) {
		t.Fatalf("write error = %v, want ErrMutationConsentRequired", err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpMoveFile,
		Arguments:  json.RawMessage(`{"file_id":"AAAAAAAAAAAAAAAAAAAAAA","destination_folder_id":"BBBBBBBBBBBBBBBBBBBBBB","expected_etag":"version1"}`),
	})
	if !errors.Is(err, ErrMutationConsentRequired) {
		t.Fatalf("move error = %v, want ErrMutationConsentRequired", err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpReplaceFile,
		Arguments:  json.RawMessage(`{"file_id":"AAAAAAAAAAAAAAAAAAAAAA","text":"new","expected_etag":"version1"}`),
	})
	if !errors.Is(err, ErrMutationConsentRequired) {
		t.Fatalf("replace error = %v, want ErrMutationConsentRequired", err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpDeleteFile,
		Arguments:  json.RawMessage(`{"file_id":"AAAAAAAAAAAAAAAAAAAAAA","expected_etag":"version1"}`),
	})
	if !errors.Is(err, ErrMutationConsentRequired) {
		t.Fatalf("delete error = %v, want ErrMutationConsentRequired", err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpListFiles,
		Arguments:  json.RawMessage(`{"folder_id":"AAAAAAAAAAAAAAAAAAAAAA"}`),
		References: map[string]files.ResolvedReference{
			"folder_id": {
				Reference: files.Reference{ID: "AAAAAAAAAAAAAAAAAAAAAA", Kind: files.ReferenceFolder},
				Locator:   "../outside",
			},
		},
	})
	if !errors.Is(err, files.ErrBackendOperation) {
		t.Fatalf("unconfined locator error = %v, want generic backend failure", err)
	}
	if got := credentialCalls.Load(); got != 0 {
		t.Fatalf("credential provider calls = %d, want no lookups for unsupported operations or invalid locators", got)
	}
}

// TestFilesBackendCreatesOnlyWithMatchingExclusiveCreateApproval checks the create-only capability boundary.
func TestFilesBackendCreatesOnlyWithMatchingExclusiveCreateApproval(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	createApproval, err := ConfirmServerExclusiveCreate(approval)
	if err != nil {
		t.Fatal(err)
	}
	mismatchedApproval := testApproval(t, listener, "/different-root", fingerprint)
	if _, err := NewApprovedEndpointWithExclusiveCreate(mismatchedApproval, createApproval, func(context.Context) (Credential, error) {
		return Credential{Username: "test-user", Password: []byte("test-password")}, nil
	}); !errors.Is(err, ErrEndpointDenied) {
		t.Fatalf("mismatched exclusive-create approval error = %v, want ErrEndpointDenied", err)
	}

	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if err := setup.Mkdir(ctx, "create-adapter-test"); err != nil {
		t.Fatal(err)
	}

	var credentialCalls atomic.Int32
	var cleanupCalls atomic.Int32
	endpoint, err := NewApprovedEndpointWithExclusiveCreateAndCleanup(
		approval,
		createApproval,
		func(context.Context) (Credential, error) {
			credentialCalls.Add(1)
			return Credential{Username: "test-user", Password: []byte("test-password")}, nil
		},
		func() { cleanupCalls.Add(1) },
	)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := NewBackendFactory(map[string]ApprovedEndpoint{backendTestInstance: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	targetApproval := backendTargetApproval(backendTestInstance, approval, true)
	targetApproval.CreateOnlyWritesAccepted = true
	backend, err := factory(ctx, files.BackendConfig{
		InstanceID:     backendTestInstance,
		TargetApproval: targetApproval,
	})
	if err != nil {
		t.Fatal(err)
	}

	const parentID = "AAAAAAAAAAAAAAAAAAAAAA"
	request := files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpWriteFile,
		Arguments:  json.RawMessage(`{"parent_id":"` + parentID + `","name":"new.txt","text":"hello"}`),
		References: map[string]files.ResolvedReference{
			"parent_id": {
				Reference: files.Reference{ID: parentID, Kind: files.ReferenceFolder},
				Locator:   "create-adapter-test",
			},
		},
	}
	raw, err := backend.Execute(ctx, request)
	if err != nil {
		t.Fatalf("exclusive write_file: %v", err)
	}
	var response struct {
		ProtocolVersion int `json:"protocol_version"`
		Item            struct {
			Name    string `json:"name"`
			Kind    string `json:"kind"`
			Locator string `json:"locator"`
		} `json:"item"`
	}
	decodeBackendTestJSON(t, raw, &response)
	if response.ProtocolVersion != 1 || response.Item.Name != "new.txt" ||
		response.Item.Kind != files.ReferenceFile || response.Item.Locator != "create-adapter-test/new.txt" {
		t.Fatalf("unexpected create response: %s", raw)
	}
	if _, err := backend.Execute(ctx, request); !errors.Is(err, ErrCreateOutcomeUnknown) {
		t.Fatalf("duplicate write_file error = %v, want ErrCreateOutcomeUnknown for generic SFTP v3 failure", err)
	}
	contents, err := setup.ReadRange(ctx, "create-adapter-test/new.txt", 0, 16)
	if err != nil || string(contents.Data) != "hello" {
		t.Fatalf("file after duplicate write_file = %q, %v; want original contents", contents.Data, err)
	}
	oversized := request
	oversized.Arguments = json.RawMessage(`{"parent_id":"` + parentID + `","name":"oversized.txt","text":"` +
		strings.Repeat("x", files.MaxWriteBytes+1) + `"}`)
	if _, err := backend.Execute(ctx, oversized); !errors.Is(err, files.ErrInvalidArguments) {
		t.Fatalf("oversized write_file error = %v, want ErrInvalidArguments", err)
	}
	if got := credentialCalls.Load(); got != 2 {
		t.Fatalf("credential provider calls = %d, want lookups only for the two create attempts", got)
	}
	closer, ok := backend.(interface{ Close() error })
	if !ok {
		t.Fatal("backend does not expose host credential cleanup")
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if got := cleanupCalls.Load(); got != 1 {
		t.Fatalf("credential cleanup calls = %d, want 1", got)
	}
}

// backendTargetApproval builds the exact test grant expected by NewBackendFactory.
func backendTargetApproval(instanceID string, endpoint EndpointApproval, acceptNonAtomic bool) *files.TargetApproval {
	return &files.TargetApproval{
		InstanceID:                 instanceID,
		Backend:                    "sftp",
		Endpoint:                   net.JoinHostPort(endpoint.host, strconv.Itoa(int(endpoint.port))),
		Root:                       endpoint.configured,
		ServerRoot:                 endpoint.serverRoot.accountRoot,
		HostKeyPin:                 endpoint.fingerprint,
		AllowPrivateNetwork:        endpoint.allowPrivate,
		PeerIdentityConfirmed:      true,
		ServerRootConfirmed:        true,
		NonAtomicMutationsAccepted: acceptNonAtomic,
	}
}

// TestFilesBackendRejectsOversizedResults verifies JSON replies cannot exceed the adapter wrapper's ceiling.
func TestFilesBackendRejectsOversizedResults(t *testing.T) {
	_, err := marshalBackendOutput(strings.Repeat("x", backendReplyLimit))
	if !errors.Is(err, files.ErrBackendOperation) {
		t.Fatalf("oversized backend result error = %v, want generic backend failure", err)
	}
}

// decodeBackendTestJSON decodes one backend result and reports useful test failures.
func decodeBackendTestJSON(t *testing.T, raw []byte, target any) {
	t.Helper()
	if len(raw) == 0 || len(raw) > backendReplyLimit {
		t.Fatalf("backend output length = %d, want 1..%d bytes", len(raw), backendReplyLimit)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("decode backend output: %v (%s)", err, raw)
	}
}

// TestFilesBackendSkipsUnusableRemoteNames verifies one oddly named remote entry cannot fail a whole list or search page.
func TestFilesBackendSkipsUnusableRemoteNames(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if err := setup.Mkdir(ctx, "odd-root"); err != nil {
		t.Fatal(err)
	}
	// Names the files adapter refuses: a colon, a trailing dot, a trailing
	// space, a bidi override and a zero-width mark, interleaved with good files.
	for _, name := range []string{"a.txt", "b:", "c.", "d ", "e\u202E.txt", "f\u200B.txt", "m.txt", "z.txt"} {
		if err := setup.WriteFile(ctx, "odd-root/"+name, []byte("x")); err != nil {
			t.Fatalf("write %q: %v", name, err)
		}
	}
	endpoint, err := NewApprovedEndpoint(approval, func(context.Context) (Credential, error) {
		return Credential{Username: "test-user", Password: []byte("test-password")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	factory, err := NewBackendFactory(map[string]ApprovedEndpoint{backendTestInstance: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := factory(ctx, files.BackendConfig{InstanceID: backendTestInstance})
	if err != nil {
		t.Fatal(err)
	}
	folderRef := files.ResolvedReference{
		Reference: files.Reference{ID: "AAAAAAAAAAAAAAAAAAAAAA", Kind: files.ReferenceFolder},
		Locator:   "odd-root",
	}

	// Paged lists must return exactly the three usable names, in order.
	var names []string
	afterID, afterLocator := "", ""
	for page := 0; ; page++ {
		args := `{"folder_id":"AAAAAAAAAAAAAAAAAAAAAA","limit":2}`
		references := map[string]files.ResolvedReference{"folder_id": folderRef}
		if afterID != "" {
			args = `{"folder_id":"AAAAAAAAAAAAAAAAAAAAAA","limit":2,"after":"` + afterID + `"}`
			references["after"] = files.ResolvedReference{
				Reference: files.Reference{ID: afterID, Kind: files.ReferenceCursor},
				Locator:   afterLocator,
			}
		}
		raw, err := backend.Execute(ctx, files.BackendRequest{
			InstanceID: backendTestInstance, Operation: files.OpListFiles,
			Arguments: json.RawMessage(args), References: references,
		})
		if err != nil {
			t.Fatalf("list page %d: %v", page, err)
		}
		var output struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
			NextCursor *string `json:"next_cursor"`
			Truncated  bool    `json:"truncated"`
		}
		decodeBackendTestJSON(t, raw, &output)
		for _, item := range output.Items {
			names = append(names, item.Name)
		}
		if !output.Truncated {
			break
		}
		if output.NextCursor == nil {
			t.Fatal("truncated page is missing its continuation cursor")
		}
		afterID = "CCCCCCCCCCCCCCCCCCCCCC"
		afterLocator = *output.NextCursor
		if page > 4 {
			t.Fatal("list pagination did not terminate")
		}
	}
	if len(names) != 3 || names[0] != "a.txt" || names[1] != "m.txt" || names[2] != "z.txt" {
		t.Fatalf("listed names = %v, want [a.txt m.txt z.txt]", names)
	}

	// Search must also succeed and skip the unusable names.
	var searchOutput struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	raw, err := backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance, Operation: files.OpSearchFiles,
		Arguments:  json.RawMessage(`{"query":"txt","folder_id":"AAAAAAAAAAAAAAAAAAAAAA"}`),
		References: map[string]files.ResolvedReference{"folder_id": folderRef},
	})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	decodeBackendTestJSON(t, raw, &searchOutput)
	if len(searchOutput.Items) != 3 {
		t.Fatalf("search returned %d items, want the 3 usable matches: %s", len(searchOutput.Items), raw)
	}
	// A query that only matches unusable names returns an empty page, not an error.
	raw, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance, Operation: files.OpSearchFiles,
		Arguments:  json.RawMessage(`{"query":"b:","folder_id":"AAAAAAAAAAAAAAAAAAAAAA"}`),
		References: map[string]files.ResolvedReference{"folder_id": folderRef},
	})
	if err != nil {
		t.Fatalf("search for an unusable name: %v", err)
	}
	decodeBackendTestJSON(t, raw, &searchOutput)
	if len(searchOutput.Items) != 0 {
		t.Fatalf("search for an unusable name returned items: %s", raw)
	}
}
