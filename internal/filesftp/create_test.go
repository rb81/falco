// This file checks exclusive SFTP creation and uncertain write outcomes.
package filesftp

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/pkg/sftp"
)

// TestCreateFileUsesExclusiveOpenAndEnforcesItsSizeLimit checks no-clobber creation and local bounds.
func TestCreateFileUsesExclusiveOpenAndEnforcesItsSizeLimit(t *testing.T) {
	listener, fingerprint, _, _ := startTestServer(t)
	session, err := Connect(context.Background(), testApproval(t, listener, "/", fingerprint), Credential{
		Username: "test-user",
		Password: []byte("test-password"),
	})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer session.Close()

	ctx := context.Background()
	const directory = "exclusive-create-test"
	const filePath = directory + "/note.txt"
	if err := session.Mkdir(ctx, directory); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}
	if err := session.CreateFile(ctx, filePath, []byte("original")); err != nil {
		t.Fatalf("CreateFile() error = %v", err)
	}
	if err := session.CreateFile(ctx, filePath, []byte("replacement")); !errors.Is(err, ErrCreateOutcomeUnknown) {
		t.Fatalf("duplicate CreateFile() error = %v, want ErrCreateOutcomeUnknown for generic SFTP v3 failure", err)
	}
	contents, err := session.ReadRange(ctx, filePath, 0, 32)
	if err != nil || string(contents.Data) != "original" {
		t.Fatalf("file after duplicate create = %q, %v; want original contents", contents.Data, err)
	}
	if err := session.CreateFile(ctx, directory+"/oversized.txt", make([]byte, MaxCreateBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized CreateFile() error = %v, want ErrTooLarge", err)
	}
	if err := session.CreateFile(ctx, "../outside", []byte("no")); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("traversal CreateFile() error = %v, want ErrInvalidPath", err)
	}
}

// TestCreateFileReportsUncertainWriteFailure prevents a failed transfer from looking successful.
func TestCreateFileReportsUncertainWriteFailure(t *testing.T) {
	handlers := sftp.InMemHandler()
	handlers.FilePut = failedWriteFileHandler{}
	listener, fingerprint, _, _ := startTestServerWithHandlers(t, handlers)
	session, err := Connect(context.Background(), testApproval(t, listener, "/", fingerprint), Credential{
		Username: "test-user",
		Password: []byte("test-password"),
	})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer session.Close()

	err = session.CreateFile(context.Background(), "write-failure.txt", []byte("content"))
	if !errors.Is(err, ErrCreateOutcomeUnknown) {
		t.Fatalf("CreateFile() error = %v, want ErrCreateOutcomeUnknown", err)
	}
}

// failedWriteFileHandler accepts file opens but makes each subsequent data write fail.
type failedWriteFileHandler struct{}

// Filewrite returns a writer that rejects the first file-data packet.
func (failedWriteFileHandler) Filewrite(*sftp.Request) (io.WriterAt, error) {
	return failedWriterAt{}, nil
}

// failedWriterAt simulates a server-side write failure after exclusive open succeeds.
type failedWriterAt struct{}

// WriteAt reports a simulated storage failure without accepting any bytes.
func (failedWriterAt) WriteAt([]byte, int64) (int, error) {
	return 0, errors.New("simulated storage failure")
}
