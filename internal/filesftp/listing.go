// This file implements bounded directory listing over an SFTP-only SSH subsystem.
package filesftp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	// MaxDirectoryListingBytes is the maximum SFTP response data read for one directory listing.
	MaxDirectoryListingBytes = 1 << 20
	// MaxDirectoryListingPackets is the maximum SFTP response packets read for one directory listing.
	MaxDirectoryListingPackets = 128
)

var (
	// ErrDirectoryListingTooLarge means the listing exceeded a fixed response-byte or packet limit.
	ErrDirectoryListingTooLarge = errors.New("SFTP directory listing exceeds its size limit")
)

// ListDirectory returns bounded metadata for direct children of a directory under the configured path.
func (s *Session) ListDirectory(ctx context.Context, relativePath string) ([]Entry, error) {
	return s.listDirectoryWithBudget(ctx, relativePath, MaxDirectoryListingBytes, MaxDirectoryListingPackets)
}

// listDirectoryWithBudget reads one complete listing under limits no greater than the production budgets.
func (s *Session) listDirectoryWithBudget(ctx context.Context, relativePath string, byteBudget, packetBudget int) ([]Entry, error) {
	if byteBudget <= 0 || byteBudget > MaxDirectoryListingBytes ||
		packetBudget <= 0 || packetBudget > MaxDirectoryListingPackets {
		return nil, ErrTooLarge
	}
	remotePath, err := s.remotePath(relativePath, true)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, errors.New("SFTP operation requires a context")
	}
	operationCtx, cancel := context.WithTimeout(ctx, maxOperationTime)
	defer cancel()

	reader := newSFTPResponseBudgetReader(nil, byteBudget, packetBudget)
	var entries []Entry
	err = s.withOperation(operationCtx, nil, func(_ *sftp.Client) error {
		defer func() {
			if reader.Exceeded() {
				s.closed.Store(true)
			}
		}()
		listingSession, listingClient, readerErr := openBudgetedSFTPClient(s.sshClient, reader)
		if readerErr != nil {
			return fmt.Errorf("open bounded SFTP listing subsystem: %w", readerErr)
		}
		defer func() {
			closeListingSubsystem(listingSession, listingClient)
		}()

		if relativePath != "" {
			if err := checkRemoteParents(listingClient, s.configuredPath, relativePath); err != nil {
				return err
			}
		}
		info, err := listingClient.Lstat(remotePath)
		if err != nil {
			return fmt.Errorf("inspect SFTP directory before listing: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrSymlink
		}
		if !info.IsDir() {
			return ErrUnsupportedEntry
		}
		items, err := listingClient.ReadDirContext(operationCtx, remotePath)
		if err != nil {
			return fmt.Errorf("read SFTP directory: %w", err)
		}
		result := make([]Entry, 0, len(items))
		for _, item := range items {
			name := item.Name()
			if name == "." || name == ".." {
				continue
			}
			if strings.Contains(name, "/") {
				return ErrInvalidPath
			}
			if err := validateRelativePath(name, false); err != nil {
				return fmt.Errorf("invalid SFTP directory entry name: %w", err)
			}
			kind, err := supportedEntryKind(item)
			if err != nil {
				return err
			}
			result = append(result, Entry{
				Name:    name,
				Kind:    kind,
				Size:    item.Size(),
				ModTime: item.ModTime().UTC(),
				Mode:    uint32(item.Mode().Perm()),
			})
		}
		sort.Slice(result, func(i, j int) bool {
			return result[i].Name < result[j].Name
		})
		entries = result
		return nil
	})
	if reader.Exceeded() {
		s.interrupt()
		return nil, ErrDirectoryListingTooLarge
	}
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// openBudgetedSFTPClient opens a separate SFTP-only subsystem whose receive stream enforces listing limits.
func openBudgetedSFTPClient(sshClient *ssh.Client, reader *sftpResponseBudgetReader) (*ssh.Session, *sftp.Client, error) {
	session, err := sshClient.NewSession()
	if err != nil {
		return nil, nil, err
	}
	closeSession := func(err error) (*ssh.Session, *sftp.Client, error) {
		_ = session.Close()
		return nil, nil, err
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		return closeSession(err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		return closeSession(err)
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		return closeSession(err)
	}
	go func() {
		_, _ = io.Copy(io.Discard, stderr)
	}()
	if err := session.RequestSubsystem("sftp"); err != nil {
		return closeSession(err)
	}
	reader.setSource(stdout)
	client, err := sftp.NewClientPipe(
		reader,
		stdin,
		sftp.MaxPacket(maxSFTPPacket),
		sftp.MaxConcurrentRequestsPerFile(maxSFTPRequests),
	)
	if err != nil {
		return closeSession(err)
	}
	return session, client, nil
}

// sftpResponseBudgetReader checks each complete response frame before exposing its header to pkg/sftp.
type sftpResponseBudgetReader struct {
	source        io.Reader
	byteBudget    uint64
	packetBudget  uint32
	bytesRead     uint64
	packetsRead   uint32
	header        [4]byte
	headerOffset  int
	headerReady   bool
	bodyRemaining uint32
	exceeded      atomic.Bool
}

// newSFTPResponseBudgetReader creates a packet-aware reader with strict response limits.
func newSFTPResponseBudgetReader(source io.Reader, byteBudget, packetBudget int) *sftpResponseBudgetReader {
	return &sftpResponseBudgetReader{
		source:       source,
		byteBudget:   uint64(byteBudget),
		packetBudget: uint32(packetBudget),
	}
}

// setSource attaches the SFTP subsystem reader after its SSH session is opened.
func (r *sftpResponseBudgetReader) setSource(source io.Reader) {
	r.source = source
}

// Exceeded reports whether the response stream attempted to exceed a configured limit.
func (r *sftpResponseBudgetReader) Exceeded() bool {
	return r.exceeded.Load()
}

// Read rejects packets that exceed the remaining budget before returning their length header to pkg/sftp.
func (r *sftpResponseBudgetReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.source == nil {
		return 0, errors.New("SFTP response reader has no source")
	}
	if r.headerReady && r.headerOffset == len(r.header) && r.bodyRemaining == 0 {
		r.headerReady = false
		r.headerOffset = 0
	}
	if !r.headerReady {
		if r.packetsRead >= r.packetBudget || r.byteBudget-r.bytesRead < uint64(len(r.header)) {
			r.exceeded.Store(true)
			return 0, ErrDirectoryListingTooLarge
		}
		n, err := io.ReadFull(r.source, r.header[:])
		r.bytesRead += uint64(n)
		if err != nil {
			return copy(p, r.header[:n]), err
		}
		packetLength := binary.BigEndian.Uint32(r.header[:])
		r.packetsRead++
		if uint64(packetLength) > r.byteBudget-r.bytesRead {
			r.exceeded.Store(true)
			return 0, ErrDirectoryListingTooLarge
		}
		r.bodyRemaining = packetLength
		r.headerReady = true
	}
	if r.headerOffset < len(r.header) {
		n := copy(p, r.header[r.headerOffset:])
		r.headerOffset += n
		return n, nil
	}
	if r.bodyRemaining == 0 {
		return 0, io.ErrNoProgress
	}
	maxRead := min(len(p), int(r.bodyRemaining), int(r.byteBudget-r.bytesRead))
	if maxRead == 0 {
		r.exceeded.Store(true)
		return 0, ErrDirectoryListingTooLarge
	}
	n, err := r.source.Read(p[:maxRead])
	r.bytesRead += uint64(n)
	r.bodyRemaining -= uint32(n)
	return n, err
}

// closeListingSubsystem closes the SSH channel before waiting for the SFTP reader goroutine.
func closeListingSubsystem(session *ssh.Session, client *sftp.Client) {
	if session != nil {
		_ = session.Close()
	}
	if client != nil {
		_ = client.Close()
	}
}
