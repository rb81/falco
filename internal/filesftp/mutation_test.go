// This file checks version preconditions, explicit risk grants, and SFTP mutation outcomes.
package filesftp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"

	"falco/internal/files"
	"github.com/pkg/sftp"
)

// TestBackendRequiresThePersistedNonAtomicGrantAndCreateCapability checks mutation gating before credentials.
func TestBackendRequiresThePersistedNonAtomicGrantAndCreateCapability(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	var credentialCalls atomic.Int32
	endpoint, err := NewApprovedEndpoint(approval, func(context.Context) (Credential, error) {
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
	backend, err := factory(ctx, files.BackendConfig{
		InstanceID:     backendTestInstance,
		TargetApproval: backendTargetApproval(backendTestInstance, approval, false),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpReplaceFile,
		Arguments:  json.RawMessage(`{"file_id":"AAAAAAAAAAAAAAAAAAAAAA","text":"new","expected_etag":"version1"}`),
	})
	if !errors.Is(err, ErrMutationConsentRequired) {
		t.Fatalf("replace without risk acceptance error = %v, want ErrMutationConsentRequired", err)
	}
	_, err = backend.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpWriteFile,
		Arguments:  json.RawMessage(`{"name":"new.txt","text":"content"}`),
	})
	if !errors.Is(err, ErrMutationConsentRequired) {
		t.Fatalf("create without risk acceptance error = %v, want ErrMutationConsentRequired", err)
	}
	if got := credentialCalls.Load(); got != 0 {
		t.Fatalf("credential provider calls without risk acceptance = %d, want 0", got)
	}

	accepted, err := factory(ctx, files.BackendConfig{
		InstanceID:     backendTestInstance,
		TargetApproval: backendTargetApproval(backendTestInstance, approval, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = accepted.Execute(ctx, files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpWriteFile,
		Arguments:  json.RawMessage(`{"name":"new.txt","text":"content"}`),
	})
	if !errors.Is(err, ErrMutationUnsupported) {
		t.Fatalf("create without exclusive-create approval error = %v, want ErrMutationUnsupported", err)
	}
	if got := credentialCalls.Load(); got != 0 {
		t.Fatalf("credential provider calls without exclusive-create approval = %d, want 0", got)
	}

	mismatched := backendTargetApproval(backendTestInstance, approval, true)
	mismatched.Root = "/different-root"
	if _, err := factory(ctx, files.BackendConfig{
		InstanceID:     backendTestInstance,
		TargetApproval: mismatched,
	}); !errors.Is(err, files.ErrTargetUnapproved) {
		t.Fatalf("mismatched target grant error = %v, want files.ErrTargetUnapproved", err)
	}
}

// TestBackendPerformsVersionCheckedSFTPMutations checks create-independent replace, move, and delete operations.
func TestBackendPerformsVersionCheckedSFTPMutations(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer setup.Close()
	if err := setup.Mkdir(ctx, "destination"); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteFile(ctx, "source.txt", []byte("original")); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteFile(ctx, "destination/occupied.txt", []byte("keep")); err != nil {
		t.Fatal(err)
	}

	var credentialCalls atomic.Int32
	endpoint, err := NewApprovedEndpoint(approval, func(context.Context) (Credential, error) {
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
	backend, err := factory(ctx, files.BackendConfig{
		InstanceID:     backendTestInstance,
		TargetApproval: backendTargetApproval(backendTestInstance, approval, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceID := "AAAAAAAAAAAAAAAAAAAAAA"
	sourceRef := func(name, locator, version string) files.ResolvedReference {
		return files.ResolvedReference{
			Reference: files.Reference{ID: sourceID, Name: name, Kind: files.ReferenceFile, ETag: version},
			Locator:   locator,
		}
	}
	original, err := versionForTest(ctx, setup, "source.txt")
	if err != nil {
		t.Fatal(err)
	}

	replaceArgs, _ := json.Marshal(struct {
		FileID       string `json:"file_id"`
		Text         string `json:"text"`
		ExpectedETag string `json:"expected_etag"`
	}{sourceID, "replaced", original})
	replaceRequest := files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpReplaceFile,
		Arguments:  replaceArgs,
		References: map[string]files.ResolvedReference{"file_id": sourceRef("source.txt", "source.txt", original)},
	}
	raw, err := backend.Execute(ctx, replaceRequest)
	if err != nil {
		t.Fatalf("replace_file: %v", err)
	}
	var replaceOutput struct {
		ProtocolVersion int `json:"protocol_version"`
		Item            struct {
			Name string `json:"name"`
			ETag string `json:"etag"`
		} `json:"item"`
	}
	decodeBackendTestJSON(t, raw, &replaceOutput)
	newVersion := contentVersionBytes([]byte("replaced"))
	if replaceOutput.ProtocolVersion != 1 || replaceOutput.Item.Name != "source.txt" ||
		replaceOutput.Item.ETag != newVersion {
		t.Fatalf("unexpected replace response: %s", raw)
	}
	if _, err := backend.Execute(ctx, replaceRequest); !errors.Is(err, ErrMutationVersionConflict) {
		t.Fatalf("stale replace error = %v, want ErrMutationVersionConflict", err)
	}
	assertRemoteBytes(t, setup, "source.txt", []byte("replaced"))

	const folderID = "BBBBBBBBBBBBBBBBBBBBBB"
	moveArgs, _ := json.Marshal(struct {
		FileID              string `json:"file_id"`
		DestinationFolderID string `json:"destination_folder_id"`
		NewName             string `json:"new_name"`
		ExpectedETag        string `json:"expected_etag"`
	}{sourceID, folderID, "moved.txt", newVersion})
	folderRef := files.ResolvedReference{
		Reference: files.Reference{ID: folderID, Name: "destination", Kind: files.ReferenceFolder},
		Locator:   "destination",
	}
	moveRequest := files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpMoveFile,
		Arguments:  moveArgs,
		References: map[string]files.ResolvedReference{
			"file_id":               sourceRef("source.txt", "source.txt", newVersion),
			"destination_folder_id": folderRef,
		},
	}
	staleMove := moveRequest
	staleMove.Arguments, _ = json.Marshal(struct {
		FileID              string `json:"file_id"`
		DestinationFolderID string `json:"destination_folder_id"`
		NewName             string `json:"new_name"`
		ExpectedETag        string `json:"expected_etag"`
	}{sourceID, folderID, "stale.txt", original})
	staleMove.References = map[string]files.ResolvedReference{
		"file_id":               sourceRef("source.txt", "source.txt", original),
		"destination_folder_id": folderRef,
	}
	if _, err := backend.Execute(ctx, staleMove); !errors.Is(err, ErrMutationVersionConflict) {
		t.Fatalf("stale move error = %v, want ErrMutationVersionConflict", err)
	}
	raw, err = backend.Execute(ctx, moveRequest)
	if err != nil {
		t.Fatalf("move_file: %v", err)
	}
	var moveOutput struct {
		ProtocolVersion int `json:"protocol_version"`
		Item            struct {
			Name    string `json:"name"`
			Locator string `json:"locator"`
			ETag    string `json:"etag"`
		} `json:"item"`
	}
	decodeBackendTestJSON(t, raw, &moveOutput)
	if moveOutput.ProtocolVersion != 1 || moveOutput.Item.Name != "moved.txt" ||
		moveOutput.Item.Locator != "destination/moved.txt" || moveOutput.Item.ETag != newVersion {
		t.Fatalf("unexpected move response: %s", raw)
	}
	if _, err := setup.Stat(ctx, "source.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source after move error = %v, want os.ErrNotExist", err)
	}
	assertRemoteBytes(t, setup, "destination/moved.txt", []byte("replaced"))

	occupiedArgs, _ := json.Marshal(struct {
		FileID              string `json:"file_id"`
		DestinationFolderID string `json:"destination_folder_id"`
		NewName             string `json:"new_name"`
		ExpectedETag        string `json:"expected_etag"`
	}{sourceID, folderID, "occupied.txt", newVersion})
	occupiedMove := moveRequest
	occupiedMove.Arguments = occupiedArgs
	occupiedMove.References = map[string]files.ResolvedReference{
		"file_id":               sourceRef("moved.txt", "destination/moved.txt", newVersion),
		"destination_folder_id": folderRef,
	}
	if _, err := backend.Execute(ctx, occupiedMove); !errors.Is(err, os.ErrExist) {
		t.Fatalf("move to existing destination error = %v, want os.ErrExist", err)
	}
	assertRemoteBytes(t, setup, "destination/occupied.txt", []byte("keep"))
	assertRemoteBytes(t, setup, "destination/moved.txt", []byte("replaced"))

	deleteArgs, _ := json.Marshal(struct {
		FileID       string `json:"file_id"`
		ExpectedETag string `json:"expected_etag"`
	}{sourceID, newVersion})
	deleteRequest := files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpDeleteFile,
		Arguments:  deleteArgs,
		References: map[string]files.ResolvedReference{
			"file_id": sourceRef("moved.txt", "destination/moved.txt", newVersion),
		},
	}
	staleDelete := deleteRequest
	staleDelete.Arguments, _ = json.Marshal(struct {
		FileID       string `json:"file_id"`
		ExpectedETag string `json:"expected_etag"`
	}{sourceID, original})
	staleDelete.References = map[string]files.ResolvedReference{
		"file_id": sourceRef("moved.txt", "destination/moved.txt", original),
	}
	if _, err := backend.Execute(ctx, staleDelete); !errors.Is(err, ErrMutationVersionConflict) {
		t.Fatalf("stale delete error = %v, want ErrMutationVersionConflict", err)
	}
	assertRemoteBytes(t, setup, "destination/moved.txt", []byte("replaced"))
	raw, err = backend.Execute(ctx, deleteRequest)
	if err != nil {
		t.Fatalf("delete_file: %v", err)
	}
	var deleteOutput struct {
		ProtocolVersion int  `json:"protocol_version"`
		Deleted         bool `json:"deleted"`
	}
	decodeBackendTestJSON(t, raw, &deleteOutput)
	if deleteOutput.ProtocolVersion != 1 || !deleteOutput.Deleted {
		t.Fatalf("unexpected delete response: %s", raw)
	}
	if _, err := setup.Stat(ctx, "destination/moved.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted file Stat() error = %v, want os.ErrNotExist", err)
	}
	if got := credentialCalls.Load(); got != 7 {
		t.Fatalf("credential provider calls = %d, want one for each mutation attempt", got)
	}
}

// TestBackendReplaceReportsUncertainWriteWithoutRetry checks the result when truncation succeeds but data transfer fails.
func TestBackendReplaceReportsUncertainWriteWithoutRetry(t *testing.T) {
	ctx := context.Background()
	handlers := sftp.InMemHandler()
	writer := &toggleFailFileWriter{
		delegate: handlers.FilePut,
		failing:  &atomic.Bool{},
		opens:    &atomic.Int32{},
	}
	handlers.FilePut = writer
	listener, fingerprint, _, _ := startTestServerWithHandlers(t, handlers)
	approval := testApproval(t, listener, "/", fingerprint)
	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if err := setup.WriteFile(ctx, "failure.txt", []byte("before")); err != nil {
		t.Fatal(err)
	}
	version, err := versionForTest(ctx, setup, "failure.txt")
	if err != nil {
		t.Fatal(err)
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
	backend, err := factory(ctx, files.BackendConfig{
		InstanceID:     backendTestInstance,
		TargetApproval: backendTargetApproval(backendTestInstance, approval, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	request := files.BackendRequest{
		InstanceID: backendTestInstance,
		Operation:  files.OpReplaceFile,
		Arguments:  json.RawMessage(`{"file_id":"AAAAAAAAAAAAAAAAAAAAAA","text":"after","expected_etag":"` + version + `"}`),
		References: map[string]files.ResolvedReference{
			"file_id": {
				Reference: files.Reference{ID: "AAAAAAAAAAAAAAAAAAAAAA", Name: "failure.txt", Kind: files.ReferenceFile},
				Locator:   "failure.txt",
			},
		},
	}
	writer.failing.Store(true)
	writer.opens.Store(0)
	if _, err := backend.Execute(ctx, request); !errors.Is(err, ErrMutationOutcomeUnknown) || !errors.Is(err, files.ErrMutationUncertain) {
		t.Fatalf("replace after an accepted open error = %v, want ErrMutationOutcomeUnknown", err)
	}
	if got := writer.opens.Load(); got != 1 {
		t.Fatalf("replacement open count = %d, want one with no retry", got)
	}
	entry, err := setup.Stat(ctx, "failure.txt")
	if err != nil || entry.Size != 0 {
		t.Fatalf("file after uncertain replacement = size %d, %v; want visible partial result", entry.Size, err)
	}
}

// versionForTest returns the same content token that the backend emits in read_file responses.
func versionForTest(ctx context.Context, session *Session, locator string) (string, error) {
	entry, err := session.Stat(ctx, locator)
	if err != nil {
		return "", err
	}
	return contentVersion(ctx, session, locator, entry)
}

// assertRemoteBytes compares one remote file with the exact expected bytes.
func assertRemoteBytes(t *testing.T, session *Session, locator string, expected []byte) {
	t.Helper()
	read, err := session.ReadRange(context.Background(), locator, 0, len(expected)+1)
	if err != nil || string(read.Data) != string(expected) {
		t.Fatalf("remote file %q = %q, %v; want %q", locator, read.Data, err, expected)
	}
}

// toggleFailFileWriter wraps an SFTP writer and can reject data after the server has opened or truncated a file.
type toggleFailFileWriter struct {
	delegate sftp.FileWriter
	failing  *atomic.Bool
	opens    *atomic.Int32
}

// Filewrite returns the delegated writer, optionally wrapped to fail subsequent data packets.
func (w *toggleFailFileWriter) Filewrite(request *sftp.Request) (io.WriterAt, error) {
	writer, err := w.delegate.Filewrite(request)
	if err != nil {
		return nil, err
	}
	w.opens.Add(1)
	if w.failing.Load() {
		return failWriteAt{WriterAt: writer}, nil
	}
	return writer, nil
}

// failWriteAt rejects writes while still closing the delegated server handle.
type failWriteAt struct {
	io.WriterAt
}

// WriteAt simulates a storage failure after a remote open request succeeds.
func (failWriteAt) WriteAt([]byte, int64) (int, error) {
	return 0, errors.New("simulated write failure")
}

// Close releases the wrapped server handle when the SFTP client closes it.
func (w failWriteAt) Close() error {
	if closer, ok := w.WriterAt.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}
