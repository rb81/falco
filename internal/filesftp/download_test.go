// This file verifies bounded, single-open binary downloads for trusted host code.
package filesftp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"

	"falco/internal/files"
	"github.com/pkg/sftp"
)

// TestBackendDownloadsBinaryThroughOneOpenHandle checks version matching, mismatch refusal, and the transfer ceiling.
func TestBackendDownloadsBinaryThroughOneOpenHandle(t *testing.T) {
	handlers := sftp.InMemHandler()
	openCount := &atomic.Int32{}
	handlers.FileGet = countingFileReader{FileReader: handlers.FileGet, openCount: openCount}
	listener, fingerprint, _, _ := startTestServerWithHandlers(t, handlers)
	approval := testApproval(t, listener, "/", fingerprint)
	setup, err := Connect(context.Background(), approval, Credential{
		Username: "test-user",
		Password: []byte("test-password"),
	})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer setup.Close()

	payload := []byte{0x00, 0xff, 0x80, 'b', 0x00}
	if err := setup.WriteFile(context.Background(), "binary.dat", payload); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	large, err := setup.sftpClient.OpenFile("oversized.dat", os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		t.Fatalf("open oversized test file: %v", err)
	}
	if n, err := large.WriteAt([]byte{1}, MaxTransferBytes); err != nil || n != 1 {
		t.Fatalf("extend oversized test file = %d bytes, %v; want 1", n, err)
	}
	if err := large.Close(); err != nil {
		t.Fatalf("close oversized test file: %v", err)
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
	backend, err := factory(context.Background(), files.BackendConfig{InstanceID: backendTestInstance})
	if err != nil {
		t.Fatal(err)
	}
	downloader, ok := backend.(interface {
		DownloadBinary(context.Context, string, string) ([]byte, error)
	})
	if !ok {
		t.Fatal("backend does not implement the host-only binary download hook")
	}

	if _, err := downloader.DownloadBinary(context.Background(), "binary.dat", "version-1"); !errors.Is(err, ErrBinaryVersionUnsupported) {
		t.Fatalf("unsupported-version DownloadBinary() error = %v, want ErrBinaryVersionUnsupported", err)
	}
	if _, err := downloader.DownloadBinary(context.Background(), "../outside", ""); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("traversal DownloadBinary() error = %v, want ErrInvalidPath", err)
	}
	if got := credentialCalls.Load(); got != 0 {
		t.Fatalf("credential provider calls before a valid download = %d, want 0", got)
	}

	openCount.Store(0)
	expectedVersion := contentVersionBytes(payload)
	got, err := downloader.DownloadBinary(context.Background(), "binary.dat", expectedVersion)
	if err != nil {
		t.Fatalf("version-matched DownloadBinary() error = %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("version-matched DownloadBinary() = %v, want exact binary bytes %v", got, payload)
	}
	if openCount.Load() != 1 {
		t.Fatalf("version-matched remote file read opens = %d, want one", openCount.Load())
	}

	openCount.Store(0)
	got, err = downloader.DownloadBinary(context.Background(), "binary.dat", contentVersionBytes([]byte("different")))
	if !errors.Is(err, ErrMutationVersionConflict) {
		t.Fatalf("version-mismatched DownloadBinary() error = %v, want ErrMutationVersionConflict", err)
	}
	if got != nil {
		t.Fatalf("version-mismatched DownloadBinary() returned %d bytes, want no data", len(got))
	}
	if openCount.Load() != 1 {
		t.Fatalf("version-mismatched remote file read opens = %d, want one", openCount.Load())
	}

	openCount.Store(0)
	got, err = downloader.DownloadBinary(context.Background(), "binary.dat", "")
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("unversioned DownloadBinary() = %v, %v; want exact binary bytes %v", got, err, payload)
	}
	if openCount.Load() != 1 {
		t.Fatalf("unversioned remote file read opens = %d, want one", openCount.Load())
	}
	if _, err := downloader.DownloadBinary(context.Background(), "oversized.dat", ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized DownloadBinary() error = %v, want ErrTooLarge", err)
	}
	if got := credentialCalls.Load(); got != 4 {
		t.Fatalf("credential provider calls = %d, want one per valid-path download", got)
	}
}

// countingFileReader counts server-side file opens to verify the client uses one read handle.
type countingFileReader struct {
	sftp.FileReader
	openCount *atomic.Int32
}

// Fileread increments the open counter before delegating the requested file read.
func (r countingFileReader) Fileread(request *sftp.Request) (io.ReaderAt, error) {
	r.openCount.Add(1)
	return r.FileReader.Fileread(request)
}
