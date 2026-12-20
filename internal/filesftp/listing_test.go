// This file tests SFTP directory listing limits and overflow handling.
package filesftp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

// TestListDirectoryReturnsSortedBoundedEntries checks listing output and configured-path handling.
func TestListDirectoryReturnsSortedBoundedEntries(t *testing.T) {
	listener, fingerprint, _, _ := startTestServer(t)
	session, err := Connect(context.Background(), testApproval(t, listener, "/", fingerprint), Credential{
		Username: "test-user",
		Password: []byte("test-password"),
	})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer session.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const directory = "listing-test"
	if err := session.Mkdir(ctx, directory); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}
	defer func() {
		_ = session.RemoveFile(ctx, directory+"/zeta")
		_ = session.RemoveFile(ctx, directory+"/alpha")
		_ = session.RemoveEmptyDirectory(ctx, directory+"/folder")
		_ = session.RemoveEmptyDirectory(ctx, directory)
	}()
	if err := session.WriteFile(ctx, directory+"/zeta", []byte("last")); err != nil {
		t.Fatalf("WriteFile(zeta) error = %v", err)
	}
	if err := session.WriteFile(ctx, directory+"/alpha", []byte("first")); err != nil {
		t.Fatalf("WriteFile(alpha) error = %v", err)
	}
	if err := session.Mkdir(ctx, directory+"/folder"); err != nil {
		t.Fatalf("Mkdir(folder) error = %v", err)
	}

	entries, err := session.ListDirectory(ctx, directory)
	if err != nil {
		t.Fatalf("ListDirectory() error = %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("ListDirectory() returned %d entries, want 3: %+v", len(entries), entries)
	}
	want := []Entry{
		{Name: "alpha", Kind: EntryFile, Size: 5},
		{Name: "folder", Kind: EntryDirectory},
		{Name: "zeta", Kind: EntryFile, Size: 4},
	}
	for index := range want {
		if entries[index].Name != want[index].Name ||
			entries[index].Kind != want[index].Kind ||
			entries[index].Size != want[index].Size {
			t.Errorf("entry %d = %+v, want %+v", index, entries[index], want[index])
		}
	}
	if _, err := session.ListDirectory(ctx, "../outside"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("ListDirectory() traversal error = %v, want ErrInvalidPath", err)
	}
}

// TestListingBudgetOverflowClosesTheSession verifies overflow returns no listing and invalidates the connection.
func TestListingBudgetOverflowClosesTheSession(t *testing.T) {
	listener, fingerprint, _, _ := startTestServer(t)
	session, err := Connect(context.Background(), testApproval(t, listener, "/", fingerprint), Credential{
		Username: "test-user",
		Password: []byte("test-password"),
	})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	entries, err := session.listDirectoryWithBudget(ctx, "", 8, MaxDirectoryListingPackets)
	if !errors.Is(err, ErrDirectoryListingTooLarge) {
		t.Fatalf("listDirectoryWithBudget() error = %v, want ErrDirectoryListingTooLarge", err)
	}
	if entries != nil {
		t.Fatalf("overflow returned partial entries: %+v", entries)
	}
	if _, err := session.Stat(ctx, ""); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("Stat() after listing overflow error = %v, want ErrSessionClosed", err)
	}
	_ = session.Close()
}

// TestLargeDirectoryOverflowStopsTheAccumulatingReader uses the production budget against a large listing.
func TestLargeDirectoryOverflowStopsTheAccumulatingReader(t *testing.T) {
	handlers := sftp.InMemHandler()
	handlers.FileList = &syntheticListHandler{
		FileLister: handlers.FileList,
		count:      50000,
	}
	listener, fingerprint, _, _ := startTestServerWithHandlers(t, handlers)
	session, err := Connect(context.Background(), testApproval(t, listener, "/", fingerprint), Credential{
		Username: "test-user",
		Password: []byte("test-password"),
	})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	entries, err := session.ListDirectory(ctx, "")
	if !errors.Is(err, ErrDirectoryListingTooLarge) {
		t.Fatalf("ListDirectory() error = %v, want ErrDirectoryListingTooLarge", err)
	}
	if entries != nil {
		t.Fatalf("overflow returned partial entries: %d", len(entries))
	}
	if _, err := session.Stat(ctx, ""); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("Stat() after listing overflow error = %v, want ErrSessionClosed", err)
	}
	_ = session.Close()
}

// TestSFTPResponseBudgetReaderRejectsBeforeDeliveringOversizedHeader protects the client from pre-allocation overflow.
func TestSFTPResponseBudgetReaderRejectsBeforeDeliveringOversizedHeader(t *testing.T) {
	wire := make([]byte, 4+16)
	binary.BigEndian.PutUint32(wire[:4], 16)
	source := bytes.NewReader(wire)
	reader := newSFTPResponseBudgetReader(source, 8, 1)

	var header [4]byte
	n, err := reader.Read(header[:])
	if n != 0 || !errors.Is(err, ErrDirectoryListingTooLarge) {
		t.Fatalf("Read() = (%d, %v), want (0, ErrDirectoryListingTooLarge)", n, err)
	}
	if reader.bytesRead != 4 || source.Len() != 16 || reader.Exceeded() != true {
		t.Fatalf("overflow state = bytes %d, unread %d, exceeded %t; want 4, 16, true",
			reader.bytesRead, source.Len(), reader.Exceeded())
	}
}

// TestSFTPResponseBudgetReaderEnforcesPacketCount verifies packet limits before a later packet is exposed.
func TestSFTPResponseBudgetReaderEnforcesPacketCount(t *testing.T) {
	wire := make([]byte, 2*(4+1))
	binary.BigEndian.PutUint32(wire[:4], 1)
	wire[4] = 0x65
	binary.BigEndian.PutUint32(wire[5:9], 1)
	wire[9] = 0x65
	source := bytes.NewReader(wire)
	reader := newSFTPResponseBudgetReader(source, len(wire), 1)

	var first [5]byte
	if _, err := io.ReadFull(reader, first[:]); err != nil {
		t.Fatalf("read first packet: %v", err)
	}
	var next [4]byte
	n, err := reader.Read(next[:])
	if n != 0 || !errors.Is(err, ErrDirectoryListingTooLarge) {
		t.Fatalf("Read() for second packet = (%d, %v), want (0, ErrDirectoryListingTooLarge)", n, err)
	}
	if source.Len() != 5 || !reader.Exceeded() {
		t.Fatalf("second packet state = unread %d, exceeded %t; want 5, true", source.Len(), reader.Exceeded())
	}
}

type syntheticListHandler struct {
	sftp.FileLister
	count int
}

// Filelist returns a finite generated directory listing for the oversized-list test.
func (h *syntheticListHandler) Filelist(request *sftp.Request) (sftp.ListerAt, error) {
	if request.Method == "List" && request.Filepath == "/" {
		return syntheticLister{count: h.count}, nil
	}
	return h.FileLister.Filelist(request)
}

type syntheticLister struct {
	count int
}

// ListAt fills each server page with generated file metadata without storing the whole directory.
func (l syntheticLister) ListAt(entries []os.FileInfo, offset int64) (int, error) {
	if offset < 0 || offset >= int64(l.count) {
		return 0, io.EOF
	}
	n := min(len(entries), l.count-int(offset))
	for index := 0; index < n; index++ {
		entries[index] = syntheticFileInfo{name: fmt.Sprintf("entry-%08d", int(offset)+index)}
	}
	if int(offset)+n >= l.count {
		return n, io.EOF
	}
	return n, nil
}

type syntheticFileInfo struct {
	name string
}

// Name returns the generated path component used in the test listing.
func (i syntheticFileInfo) Name() string { return i.name }

// Size returns the synthetic file size.
func (i syntheticFileInfo) Size() int64 { return 1 }

// Mode returns a regular-file mode.
func (i syntheticFileInfo) Mode() os.FileMode { return 0o600 }

// ModTime returns a stable modification time.
func (i syntheticFileInfo) ModTime() time.Time { return time.Unix(0, 0) }

// IsDir reports that the generated entry is a file.
func (i syntheticFileInfo) IsDir() bool { return false }

// Sys has no platform-specific synthetic metadata.
func (i syntheticFileInfo) Sys() any { return nil }
