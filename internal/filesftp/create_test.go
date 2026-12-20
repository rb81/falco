// This file checks exclusive SFTP creation and uncertain write outcomes.
package filesftp

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"falco/internal/files"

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

// TestWriteFileExclusiveCreationRefusesALateDestination models an entry appearing after Lstat.
func TestWriteFileExclusiveCreationRefusesALateDestination(t *testing.T) {
	handlers := sftp.InMemHandler()
	handlers.FilePut = &lateDestinationWriter{delegate: handlers.FilePut, t: t}
	listener, fingerprint, _, _ := startTestServerWithHandlers(t, handlers)
	session, err := Connect(context.Background(), testApproval(t, listener, "/", fingerprint), Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	ctx := context.Background()
	if err := session.WriteFile(ctx, "late.txt", []byte("overwrite")); err == nil {
		t.Fatal("late destination was overwritten")
	}
	data, err := session.ReadRange(ctx, "late.txt", 0, 32)
	if err != nil || string(data.Data) != "keep" {
		t.Fatalf("late destination: %q %v", data.Data, err)
	}
	if err := session.WriteFile(ctx, "existing.txt", []byte("before")); err != nil {
		t.Fatal(err)
	}
	if err := session.WriteFile(ctx, "existing.txt", []byte("after")); err != nil {
		t.Fatal(err)
	}
	data, err = session.ReadRange(ctx, "existing.txt", 0, 32)
	if err != nil || string(data.Data) != "after" {
		t.Fatalf("replacement: %q %v", data.Data, err)
	}
}

// lateDestinationWriter checks open flags and creates a competing entry immediately before open.
type lateDestinationWriter struct {
	delegate sftp.FileWriter
	t        *testing.T
	injected bool
	existing bool
}

// Filewrite inserts the competing file once, then delegates the original open unchanged.
func (w *lateDestinationWriter) Filewrite(request *sftp.Request) (io.WriterAt, error) {
	flags := request.Pflags()
	if strings.HasSuffix(request.Filepath, "/late.txt") && !w.injected {
		w.injected = true
		if !flags.Creat || !flags.Excl || flags.Trunc {
			w.t.Error("missing file did not use exclusive non-truncating creation")
		}
		writer, err := w.delegate.Filewrite(request)
		if err != nil {
			return nil, err
		}
		if _, err := writer.WriteAt([]byte("keep"), 0); err != nil {
			return nil, err
		}
		if closer, ok := writer.(io.Closer); ok {
			if err := closer.Close(); err != nil {
				return nil, err
			}
		}
	}
	if strings.HasSuffix(request.Filepath, "/existing.txt") {
		if w.existing && (flags.Creat || flags.Excl || !flags.Trunc) {
			w.t.Error("replacement could recreate a missing file")
		}
		w.existing = true
	}
	return w.delegate.Filewrite(request)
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
	if !errors.Is(err, ErrCreateOutcomeUnknown) || !errors.Is(err, files.ErrMutationUncertain) {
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
