// This file verifies host-only SFTP owner upload and root-move capabilities.
package filesftp

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"falco/internal/files"
	"github.com/pkg/sftp"
)

type ownerBinaryCreator interface {
	CreateBinary(context.Context, string, string, []byte) (string, error)
}

type ownerBinaryMover interface {
	MoveBinary(context.Context, string, string, string) error
}

// TestOwnerHooksAreAdvertisedOnlyForAcceptedCapabilities checks the optional method set matches both grants.
func TestOwnerHooksAreAdvertisedOnlyForAcceptedCapabilities(t *testing.T) {
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	createApproval, err := ConfirmServerExclusiveCreate(approval)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name                 string
		acceptMutations      bool
		acceptCreateOnly     bool
		exclusiveCreate      bool
		wantMove, wantCreate bool
	}{
		{name: "no risk grant"},
		{name: "create grant without risk grant", acceptCreateOnly: true, exclusiveCreate: true},
		{name: "risk only", acceptMutations: true, wantMove: true},
		{name: "endpoint exclusive create without target consent", acceptMutations: true, exclusiveCreate: true, wantMove: true},
		{name: "create consent without endpoint capability", acceptMutations: true, acceptCreateOnly: true, wantMove: true},
		{name: "both create approvals", acceptMutations: true, acceptCreateOnly: true, exclusiveCreate: true, wantMove: true, wantCreate: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			credentialCalls := &atomic.Int32{}
			provider := func(context.Context) (Credential, error) {
				credentialCalls.Add(1)
				return Credential{Username: "test-user", Password: []byte("test-password")}, nil
			}
			var endpoint ApprovedEndpoint
			var err error
			if test.exclusiveCreate {
				endpoint, err = NewApprovedEndpointWithExclusiveCreate(approval, createApproval, provider)
			} else {
				endpoint, err = NewApprovedEndpoint(approval, provider)
			}
			if err != nil {
				t.Fatal(err)
			}
			factory, err := NewBackendFactory(map[string]ApprovedEndpoint{backendTestInstance: endpoint})
			if err != nil {
				t.Fatal(err)
			}
			target := backendTargetApproval(backendTestInstance, approval, test.acceptMutations)
			target.CreateOnlyWritesAccepted = test.acceptCreateOnly
			backend, err := factory(context.Background(), files.BackendConfig{
				InstanceID: backendTestInstance, TargetApproval: target,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, gotMove := backend.(ownerBinaryMover)
			_, gotCreate := backend.(ownerBinaryCreator)
			if gotMove != test.wantMove || gotCreate != test.wantCreate {
				t.Fatalf("owner hooks present: move=%t create=%t, want move=%t create=%t",
					gotMove, gotCreate, test.wantMove, test.wantCreate)
			}
			if test.acceptMutations && test.exclusiveCreate && !test.acceptCreateOnly {
				_, err := backend.Execute(context.Background(), files.BackendRequest{
					InstanceID: backendTestInstance,
					Operation:  files.OpWriteFile,
					Arguments:  []byte(`{"parent_id":"AAAAAAAAAAAAAAAAAAAAAA","name":"upload.bin","text":"text"}`),
				})
				if !errors.Is(err, ErrCreateConsentRequired) {
					t.Fatalf("write_file without current create consent = %v, want ErrCreateConsentRequired", err)
				}
			}
			if !test.acceptMutations && test.exclusiveCreate && test.acceptCreateOnly {
				_, err := backend.Execute(context.Background(), files.BackendRequest{
					InstanceID: backendTestInstance,
					Operation:  files.OpWriteFile,
					Arguments:  []byte(`{"parent_id":"AAAAAAAAAAAAAAAAAAAAAA","name":"upload.bin","text":"text"}`),
				})
				if !errors.Is(err, ErrMutationConsentRequired) {
					t.Fatalf("write_file without current risk consent = %v, want ErrMutationConsentRequired", err)
				}
			}
			if got := credentialCalls.Load(); got != 0 {
				t.Fatalf("capability inspection requested credentials %d times", got)
			}
		})
	}
}

// TestOwnerBinaryCreateUsesExclusiveCreateAndReturnsVersion checks bounded binary creation and no-overwrite behavior.
func TestOwnerBinaryCreateUsesExclusiveCreateAndReturnsVersion(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	createApproval, err := ConfirmServerExclusiveCreate(approval)
	if err != nil {
		t.Fatal(err)
	}
	var credentialCalls atomic.Int32
	endpoint, err := NewApprovedEndpointWithExclusiveCreate(
		approval, createApproval,
		func(context.Context) (Credential, error) {
			credentialCalls.Add(1)
			return Credential{Username: "test-user", Password: []byte("test-password")}, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := NewBackendFactory(map[string]ApprovedEndpoint{backendTestInstance: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	target := backendTargetApproval(backendTestInstance, approval, true)
	target.CreateOnlyWritesAccepted = true
	backend, err := factory(ctx, files.BackendConfig{InstanceID: backendTestInstance, TargetApproval: target})
	if err != nil {
		t.Fatal(err)
	}
	creator, ok := backend.(ownerBinaryCreator)
	if !ok {
		t.Fatal("backend lacks owner binary create hook after both approvals")
	}

	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if err := setup.Mkdir(ctx, "upload-parent"); err != nil {
		t.Fatal(err)
	}

	payload := []byte{0, 0xff, '\n', 0x80}
	version, err := creator.CreateBinary(ctx, "upload-parent", "payload.bin", payload)
	if err != nil {
		t.Fatalf("CreateBinary() error = %v", err)
	}
	if version != contentVersionBytes(payload) {
		t.Fatalf("CreateBinary() version = %q, want %q", version, contentVersionBytes(payload))
	}
	assertRemoteBytes(t, setup, "upload-parent/payload.bin", payload)

	if _, err := creator.CreateBinary(ctx, "upload-parent", "payload.bin", []byte("replace")); !errors.Is(err, ErrCreateOutcomeUnknown) {
		t.Fatalf("duplicate CreateBinary() error = %v, want ErrCreateOutcomeUnknown for a generic SFTP v3 status", err)
	}
	assertRemoteBytes(t, setup, "upload-parent/payload.bin", payload)

	if _, err := creator.CreateBinary(ctx, "", "../outside", payload); !errors.Is(err, files.ErrInvalidArguments) {
		t.Fatalf("invalid CreateBinary() name error = %v, want invalid arguments", err)
	}
	beforeOversized := credentialCalls.Load()
	if _, err := creator.CreateBinary(ctx, "", "too-large.bin", make([]byte, MaxCreateBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized CreateBinary() error = %v, want ErrTooLarge", err)
	}
	if got := credentialCalls.Load(); got != beforeOversized {
		t.Fatalf("validation called credentials: before=%d after=%d", beforeOversized, got)
	}
	if got := credentialCalls.Load(); got != 2 {
		t.Fatalf("credential provider calls = %d, want one for each remote create attempt", got)
	}
}

// TestOwnerRootMoveRequiresVersionAndRefusesExistingDestination checks the precondition and root destination.
func TestOwnerRootMoveRequiresVersionAndRefusesExistingDestination(t *testing.T) {
	ctx := context.Background()
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if err := setup.Mkdir(ctx, "move-parent"); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteFile(ctx, "move-parent/source.bin", []byte("source-data")); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteFile(ctx, "occupied.bin", []byte("keep-data")); err != nil {
		t.Fatal(err)
	}
	version, err := versionForTest(ctx, setup, "move-parent/source.bin")
	if err != nil {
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
	mover, ok := backend.(ownerBinaryMover)
	if !ok {
		t.Fatal("backend lacks owner root-move hook after risk acceptance")
	}

	if err := mover.MoveBinary(ctx, "move-parent/source.bin", "renamed.bin", ""); !errors.Is(err, ErrMutationVersionConflict) {
		t.Fatalf("MoveBinary() without a version = %v, want ErrMutationVersionConflict", err)
	}
	if err := mover.MoveBinary(ctx, "../outside", "renamed.bin", version); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("MoveBinary() with traversal locator = %v, want ErrInvalidPath", err)
	}
	if got := credentialCalls.Load(); got != 0 {
		t.Fatalf("invalid root move called credentials %d times", got)
	}
	if err := mover.MoveBinary(ctx, "move-parent/source.bin", "renamed.bin", "stale-version"); !errors.Is(err, ErrMutationVersionConflict) {
		t.Fatalf("stale MoveBinary() error = %v, want ErrMutationVersionConflict", err)
	}
	if _, err := setup.Stat(ctx, "move-parent/source.bin"); err != nil {
		t.Fatalf("source after stale move: %v", err)
	}
	if err := mover.MoveBinary(ctx, "move-parent/source.bin", "occupied.bin", version); !errors.Is(err, os.ErrExist) {
		t.Fatalf("MoveBinary() to existing root destination error = %v, want os.ErrExist", err)
	}
	assertRemoteBytes(t, setup, "occupied.bin", []byte("keep-data"))
	if err := mover.MoveBinary(ctx, "move-parent/source.bin", "", version); err != nil {
		t.Fatalf("MoveBinary() to root with preserved name: %v", err)
	}
	if _, err := setup.Stat(ctx, "move-parent/source.bin"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source after root move = %v, want os.ErrNotExist", err)
	}
	assertRemoteBytes(t, setup, "source.bin", []byte("source-data"))
	if got := credentialCalls.Load(); got != 3 {
		t.Fatalf("credential provider calls = %d, want one for each move attempt", got)
	}
}

// TestOwnerBinaryCreateReportsUncertainPartialResult checks an interrupted exclusive upload is not retried or cleaned up.
func TestOwnerBinaryCreateReportsUncertainPartialResult(t *testing.T) {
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
	createApproval, err := ConfirmServerExclusiveCreate(approval)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := NewApprovedEndpointWithExclusiveCreate(approval, createApproval, func(context.Context) (Credential, error) {
		return Credential{Username: "test-user", Password: []byte("test-password")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	factory, err := NewBackendFactory(map[string]ApprovedEndpoint{backendTestInstance: endpoint})
	if err != nil {
		t.Fatal(err)
	}
	target := backendTargetApproval(backendTestInstance, approval, true)
	target.CreateOnlyWritesAccepted = true
	backend, err := factory(ctx, files.BackendConfig{InstanceID: backendTestInstance, TargetApproval: target})
	if err != nil {
		t.Fatal(err)
	}
	creator, ok := backend.(ownerBinaryCreator)
	if !ok {
		t.Fatal("backend lacks owner binary create hook after both approvals")
	}

	writer.failing.Store(true)
	if _, err := creator.CreateBinary(ctx, "", "partial.bin", []byte("binary")); !errors.Is(err, ErrCreateOutcomeUnknown) {
		t.Fatalf("interrupted CreateBinary() error = %v, want ErrCreateOutcomeUnknown", err)
	}
	if got := writer.opens.Load(); got != 1 {
		t.Fatalf("exclusive open count = %d, want one with no retry", got)
	}
	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	entry, err := setup.Stat(ctx, "partial.bin")
	if err != nil || entry.Size != 0 {
		t.Fatalf("partial upload after uncertain result = size %d, %v; want visible empty file", entry.Size, err)
	}
}

type removeRenamedTarget struct {
	delegate sftp.FileCmder
	renames  atomic.Int32
}

// Filecmd removes the renamed destination after success to simulate an intervening remote change.
func (h *removeRenamedTarget) Filecmd(request *sftp.Request) error {
	if err := h.delegate.Filecmd(request); err != nil {
		return err
	}
	if request.Method == "Rename" {
		h.renames.Add(1)
		return h.delegate.Filecmd(sftp.NewRequest("Remove", request.Target))
	}
	return nil
}

// TestOwnerRootMoveReportsUncertainVerificationFailure checks a post-rename mismatch is never reported as success.
func TestOwnerRootMoveReportsUncertainVerificationFailure(t *testing.T) {
	ctx := context.Background()
	handlers := sftp.InMemHandler()
	remover := &removeRenamedTarget{delegate: handlers.FileCmd}
	handlers.FileCmd = remover
	listener, fingerprint, _, _ := startTestServerWithHandlers(t, handlers)
	approval := testApproval(t, listener, "/", fingerprint)
	setup, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.Mkdir(ctx, "move-parent"); err != nil {
		t.Fatal(err)
	}
	if err := setup.WriteFile(ctx, "move-parent/source.bin", []byte("source-data")); err != nil {
		t.Fatal(err)
	}
	version, err := versionForTest(ctx, setup, "move-parent/source.bin")
	if err != nil {
		t.Fatal(err)
	}
	_ = setup.Close()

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
	mover, ok := backend.(ownerBinaryMover)
	if !ok {
		t.Fatal("backend lacks owner root-move hook after risk acceptance")
	}
	if err := mover.MoveBinary(ctx, "move-parent/source.bin", "source.bin", version); !errors.Is(err, ErrMutationOutcomeUnknown) {
		t.Fatalf("MoveBinary() after post-rename change = %v, want ErrMutationOutcomeUnknown", err)
	}
	if got := remover.renames.Load(); got != 1 {
		t.Fatalf("rename requests = %d, want one with no retry", got)
	}
}
