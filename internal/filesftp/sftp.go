// Package filesftp provides pinned SFTP connections and bounded file operations for trusted host code.
package filesftp

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"falco/internal/files"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	maxConnectDuration = 15 * time.Second
	maxOperationTime   = 30 * time.Second
	maxDNSAnswers      = 64
	maxUsernameBytes   = 256
	maxPasswordBytes   = 4096
	maxSFTPPacket      = 32 * 1024
	maxSFTPRequests    = 4
	maxRemotePathBytes = 4096
	maxPathPartBytes   = 255
	maxRangeBytes      = 1 << 20
	maxTransferBytes   = 16 << 20
	sftpFileExistsCode = 11
)

var (
	// ErrHostKeyMismatch means the connected server did not present the approved key.
	ErrHostKeyMismatch = errors.Join(errors.New("SFTP host key does not match the approved pin"), files.ErrPeerIdentityMismatch)
	// ErrEndpointDenied means the endpoint or one of its resolved addresses is not approved.
	ErrEndpointDenied = errors.New("SFTP endpoint is not approved")
	// ErrRootMismatch means the server did not resolve an approved account or configured path exactly.
	ErrRootMismatch = errors.New("SFTP server resolved a different remote root")
	// ErrServerRootUnconfirmed means trusted setup did not confirm an enforced server-side account root.
	ErrServerRootUnconfirmed = errors.New("SFTP server-enforced account root was not confirmed")
	// ErrSessionClosed means the SFTP session is closed or has been interrupted.
	ErrSessionClosed = errors.New("SFTP session is closed")
	// ErrInvalidPath means a requested path is not a valid root-relative path.
	ErrInvalidPath = errors.New("invalid SFTP relative path")
	// ErrSymlink means an operation encountered a symbolic link and refused to follow it.
	ErrSymlink = errors.New("SFTP symbolic links are not supported")
	// ErrUnsupportedEntry means a file operation encountered an unsupported remote object type.
	ErrUnsupportedEntry = errors.New("unsupported SFTP object type")
	// ErrTooLarge means an SFTP operation exceeds its fixed transfer limit.
	ErrTooLarge = errors.New("SFTP transfer exceeds the size limit")
	// ErrCreateOutcomeUnknown means exclusive creation may have happened but completion was not confirmed.
	ErrCreateOutcomeUnknown = errors.Join(errors.New("SFTP file creation outcome is uncertain"), files.ErrMutationUncertain)
)

var errBinaryChangedDuringDownload = errors.New("SFTP binary file changed during download")

// MaxRangeBytes is the largest byte range returned by ReadRange.
const MaxRangeBytes = maxRangeBytes

// MaxTransferBytes is the largest complete file accepted by bounded transfers.
const MaxTransferBytes = maxTransferBytes

// MaxCreateBytes is the largest complete file accepted by CreateFile.
const MaxCreateBytes = maxTransferBytes

// Session owns one SSH connection and SFTP-only subsystems; it exposes neither protocol handle.
type Session struct {
	sshClient      *ssh.Client
	sftpClient     *sftp.Client
	sessionCtx     context.Context
	cancel         context.CancelFunc
	endpoint       string
	configuredPath string
	fingerprint    string
	closeOnce      sync.Once
	stopContext    func() bool
	closeErr       error
	operation      chan struct{}
	closed         atomic.Bool
}

// EntryKind identifies a supported remote object type.
type EntryKind uint8

const (
	// EntryFile is a regular remote file.
	EntryFile EntryKind = iota + 1
	// EntryDirectory is a remote directory.
	EntryDirectory
)

// Entry contains bounded metadata without an absolute server path.
type Entry struct {
	Name    string
	Kind    EntryKind
	Size    int64
	ModTime time.Time
	Mode    uint32
}

// ReadResult contains one bounded range and the offset at which a subsequent range begins.
type ReadResult struct {
	Data       []byte
	NextOffset int64
	EOF        bool
}

// ServerRootApproval records trusted setup's endpoint-specific confirmation of server-side account confinement.
type ServerRootApproval struct {
	host        string
	port        uint16
	accountRoot string
}

// ConfirmServerEnforcedAccountRoot binds trusted setup's out-of-band jail confirmation to one endpoint and account root.
func ConfirmServerEnforcedAccountRoot(host string, port uint16, accountRoot string) (ServerRootApproval, error) {
	canonical, err := canonicalHost(host)
	if err != nil {
		return ServerRootApproval{}, err
	}
	if port == 0 {
		return ServerRootApproval{}, fmt.Errorf("%w: port must be nonzero", ErrEndpointDenied)
	}
	if err := validateRemoteRoot(accountRoot); err != nil {
		return ServerRootApproval{}, err
	}
	return ServerRootApproval{host: canonical, port: port, accountRoot: accountRoot}, nil
}

// EndpointApproval is an immutable endpoint, configured path, host-key pin, and account-root approval.
type EndpointApproval struct {
	host         string
	port         uint16
	configured   string
	fingerprint  string
	allowPrivate bool
	serverRoot   ServerRootApproval
}

// ApproveEndpoint validates an endpoint and configured path within an explicitly confirmed account jail.
func ApproveEndpoint(host string, port uint16, configuredPath, fingerprint string, allowPrivate bool, serverRoot ServerRootApproval) (EndpointApproval, error) {
	canonicalHost, err := canonicalHost(host)
	if err != nil {
		return EndpointApproval{}, err
	}
	if port == 0 {
		return EndpointApproval{}, fmt.Errorf("%w: port must be nonzero", ErrEndpointDenied)
	}
	if err := validateRemoteRoot(configuredPath); err != nil {
		return EndpointApproval{}, err
	}
	if err := validateFingerprint(fingerprint); err != nil {
		return EndpointApproval{}, err
	}
	if serverRoot.host != canonicalHost || serverRoot.port != port || validateRemoteRoot(serverRoot.accountRoot) != nil ||
		!pathWithin(serverRoot.accountRoot, configuredPath) {
		return EndpointApproval{}, ErrServerRootUnconfirmed
	}
	return EndpointApproval{
		host:         canonicalHost,
		port:         port,
		configured:   configuredPath,
		fingerprint:  fingerprint,
		allowPrivate: allowPrivate,
		serverRoot:   serverRoot,
	}, nil
}

// Credential carries password authentication for trusted host code and is never returned by this package.
type Credential struct {
	Username string
	Password []byte
}

// Connect dials only vetted addresses, verifies the pinned host key before authentication, and opens only SFTP.
func Connect(ctx context.Context, approval EndpointApproval, credential Credential) (*Session, error) {
	if ctx == nil {
		return nil, errors.New("SFTP connection requires a context")
	}
	if err := validateApproval(approval); err != nil {
		return nil, err
	}
	if err := validateCredential(credential); err != nil {
		return nil, err
	}
	connectCtx, cancel := context.WithTimeout(ctx, maxConnectDuration)
	defer cancel()

	addresses, err := resolveApproved(connectCtx, approval)
	if err != nil {
		return nil, classifyPeerError(connectCtx, err)
	}
	endpoint := net.JoinHostPort(approval.host, strconv.Itoa(int(approval.port)))
	conn, err := dialAddresses(connectCtx, addresses, approval.port)
	if err != nil {
		return nil, classifyPeerError(connectCtx, err)
	}
	connected := false
	defer func() {
		if !connected {
			_ = conn.Close()
		}
	}()
	deadline, ok := connectCtx.Deadline()
	if !ok {
		return nil, errors.New("SFTP connection deadline is missing")
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, fmt.Errorf("set SFTP connection deadline: %w", err)
	}
	stopCancellation := context.AfterFunc(connectCtx, func() {
		_ = conn.Close()
	})
	defer stopCancellation()

	password := append([]byte(nil), credential.Password...)
	defer clear(password)
	var pinErr error
	var verifiedFingerprint string
	config := &ssh.ClientConfig{
		User: credential.Username,
		Auth: []ssh.AuthMethod{ssh.Password(string(password))},
		HostKeyCallback: func(hostname string, _ net.Addr, key ssh.PublicKey) error {
			if hostname != endpoint {
				return fmt.Errorf("%w: SSH handshake target changed", ErrEndpointDenied)
			}
			actual := ssh.FingerprintSHA256(key)
			if subtle.ConstantTimeCompare([]byte(actual), []byte(approval.fingerprint)) != 1 {
				pinErr = ErrHostKeyMismatch
				return pinErr
			}
			verifiedFingerprint = actual
			return nil
		},
	}
	clientConn, channels, requests, err := ssh.NewClientConn(conn, endpoint, config)
	if err != nil {
		if pinErr != nil {
			return nil, pinErr
		}
		return nil, classifyPeerError(connectCtx, err)
	}
	sshClient := ssh.NewClient(clientConn, channels, requests)
	fail := func(err error) (*Session, error) {
		_ = sshClient.Close()
		return nil, err
	}
	if connectCtx.Err() != nil {
		return fail(connectCtx.Err())
	}
	sftpClient, err := sftp.NewClient(
		sshClient,
		sftp.MaxPacket(maxSFTPPacket),
		sftp.MaxConcurrentRequestsPerFile(maxSFTPRequests),
	)
	if err != nil {
		return fail(fmt.Errorf("open SFTP subsystem: %w", err))
	}
	canonicalAccountRoot, err := sftpClient.RealPath(approval.serverRoot.accountRoot)
	if err != nil {
		_ = sftpClient.Close()
		return fail(fmt.Errorf("resolve confirmed SFTP account root: %w", err))
	}
	if canonicalAccountRoot != approval.serverRoot.accountRoot {
		_ = sftpClient.Close()
		return fail(ErrRootMismatch)
	}
	accountRootInfo, err := sftpClient.Lstat(approval.serverRoot.accountRoot)
	if err != nil || accountRootInfo.Mode()&os.ModeSymlink != 0 || !accountRootInfo.IsDir() {
		_ = sftpClient.Close()
		if err != nil {
			return fail(fmt.Errorf("inspect confirmed SFTP account root: %w", err))
		}
		return fail(ErrRootMismatch)
	}
	canonicalConfiguredPath, err := sftpClient.RealPath(approval.configured)
	if err != nil {
		_ = sftpClient.Close()
		return fail(fmt.Errorf("resolve configured SFTP path: %w", err))
	}
	if canonicalConfiguredPath != approval.configured {
		_ = sftpClient.Close()
		return fail(ErrRootMismatch)
	}
	configuredPathInfo, err := sftpClient.Lstat(approval.configured)
	if err != nil || configuredPathInfo.Mode()&os.ModeSymlink != 0 || !configuredPathInfo.IsDir() {
		_ = sftpClient.Close()
		if err != nil {
			return fail(fmt.Errorf("inspect configured SFTP path: %w", err))
		}
		return fail(ErrRootMismatch)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = sftpClient.Close()
		return fail(fmt.Errorf("clear SFTP connection deadline: %w", err))
	}
	if !stopCancellation() || connectCtx.Err() != nil {
		_ = sftpClient.Close()
		return fail(connectCtx.Err())
	}
	sessionCtx, cancelSession := context.WithCancel(ctx)
	session := &Session{
		sshClient:      sshClient,
		sftpClient:     sftpClient,
		sessionCtx:     sessionCtx,
		cancel:         cancelSession,
		endpoint:       endpoint,
		configuredPath: approval.configured,
		fingerprint:    verifiedFingerprint,
		operation:      make(chan struct{}, 1),
	}
	session.stopContext = context.AfterFunc(sessionCtx, func() {
		session.interrupt()
	})
	if ctx.Err() != nil {
		_ = session.Close()
		return nil, ctx.Err()
	}
	connected = true
	return session, nil
}

// Stat returns bounded metadata for a regular file or directory beneath the configured path.
func (s *Session) Stat(ctx context.Context, relativePath string) (Entry, error) {
	remotePath, err := s.remotePath(relativePath, true)
	if err != nil {
		return Entry{}, err
	}
	var entry Entry
	err = s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if relativePath != "" {
			if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
				return err
			}
		}
		info, err := client.Lstat(remotePath)
		if err != nil {
			return fmt.Errorf("stat SFTP object: %w", err)
		}
		kind, err := supportedEntryKind(info)
		if err != nil {
			return err
		}
		name := "."
		if relativePath != "" {
			name = path.Base(relativePath)
		}
		entry = Entry{
			Name:    name,
			Kind:    kind,
			Size:    info.Size(),
			ModTime: info.ModTime().UTC(),
			Mode:    uint32(info.Mode().Perm()),
		}
		return nil
	})
	return entry, err
}

// ReadRange reads a fixed-size range from a regular file and reports whether the range reached EOF.
func (s *Session) ReadRange(ctx context.Context, relativePath string, offset int64, maxBytes int) (ReadResult, error) {
	if maxBytes <= 0 || maxBytes > MaxRangeBytes {
		return ReadResult{}, ErrTooLarge
	}
	if offset < 0 || offset > int64(^uint64(0)>>1)-int64(maxBytes)-1 {
		return ReadResult{}, fmt.Errorf("%w: invalid byte offset", ErrInvalidPath)
	}
	remotePath, err := s.remotePath(relativePath, false)
	if err != nil {
		return ReadResult{}, err
	}
	var result ReadResult
	err = s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
			return err
		}
		info, err := client.Lstat(remotePath)
		if err != nil {
			return fmt.Errorf("inspect SFTP file before read: %w", err)
		}
		if _, err := supportedRegularFile(info); err != nil {
			return err
		}
		file, err := client.Open(remotePath)
		if err != nil {
			return fmt.Errorf("open SFTP file for read: %w", err)
		}
		buffer := make([]byte, maxBytes+1)
		n, readErr := file.ReadAt(buffer, offset)
		closeErr := file.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("read SFTP range: %w", readErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close SFTP file after read: %w", closeErr)
		}
		if n < 0 || n > len(buffer) {
			return errors.New("SFTP server returned an invalid read length")
		}
		if n < len(buffer) && readErr == nil {
			return io.ErrUnexpectedEOF
		}
		hasMore := n > maxBytes
		if hasMore {
			n = maxBytes
		}
		result.Data = make([]byte, n)
		copy(result.Data, buffer[:n])
		result.NextOffset = offset + int64(n)
		result.EOF = !hasMore && errors.Is(readErr, io.EOF)
		return nil
	})
	return result, err
}

// readBinary reads one regular file from a single open handle beneath the configured path.
func (s *Session) readBinary(ctx context.Context, relativePath string) ([]byte, error) {
	remotePath, err := s.remotePath(relativePath, false)
	if err != nil {
		return nil, err
	}
	var result []byte
	err = s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
			return err
		}
		pathInfo, err := client.Lstat(remotePath)
		if err != nil {
			return fmt.Errorf("inspect SFTP binary file: %w", err)
		}
		if _, err := supportedRegularFile(pathInfo); err != nil {
			return err
		}
		file, err := client.Open(remotePath)
		if err != nil {
			return fmt.Errorf("open SFTP binary file: %w", err)
		}
		closed := false
		defer func() {
			if !closed {
				_ = file.Close()
			}
		}()

		openInfo, err := file.Stat()
		if err != nil {
			return fmt.Errorf("inspect opened SFTP binary file: %w", err)
		}
		if _, err := supportedRegularFile(openInfo); err != nil {
			return err
		}
		if !sameRemoteFileInfo(pathInfo, openInfo) {
			return errBinaryChangedDuringDownload
		}
		if openInfo.Size() < 0 || openInfo.Size() > MaxTransferBytes {
			return ErrTooLarge
		}

		data := make([]byte, int(openInfo.Size()))
		if n, err := io.ReadFull(file, data); err != nil || n != len(data) {
			return errBinaryChangedDuringDownload
		}
		var extra [1]byte
		if n, err := io.ReadFull(file, extra[:]); n != 0 || !errors.Is(err, io.EOF) {
			return errBinaryChangedDuringDownload
		}
		afterInfo, err := file.Stat()
		if err != nil {
			return fmt.Errorf("verify opened SFTP binary file: %w", err)
		}
		if !sameRemoteFileInfo(openInfo, afterInfo) {
			return errBinaryChangedDuringDownload
		}
		if err := file.Close(); err != nil {
			closed = true
			return fmt.Errorf("close SFTP binary file: %w", err)
		}
		closed = true
		result = data[:len(data):len(data)]
		return nil
	})
	return result, err
}

// ReplaceFile truncates one regular file and reports uncertain results after mutation may have started.
func (s *Session) ReplaceFile(ctx context.Context, relativePath string, data []byte) error {
	if len(data) > MaxTransferBytes {
		return ErrTooLarge
	}
	remotePath, err := s.remotePath(relativePath, false)
	if err != nil {
		return err
	}
	openSent := false
	err = s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
			return err
		}
		info, err := client.Lstat(remotePath)
		if err != nil {
			return fmt.Errorf("inspect SFTP file before replacement: %w", err)
		}
		if _, err := supportedRegularFile(info); err != nil {
			return err
		}
		openSent = true
		file, err := client.OpenFile(remotePath, os.O_WRONLY|os.O_TRUNC)
		if err != nil {
			if isSFTPStatusError(err) {
				return fmt.Errorf("open SFTP file for replacement: %w", err)
			}
			return ErrMutationOutcomeUnknown
		}
		n, writeErr := file.Write(data)
		closeErr := file.Close()
		if writeErr != nil || n != len(data) || closeErr != nil {
			return ErrMutationOutcomeUnknown
		}
		return nil
	})
	if err != nil && openSent && !isSFTPStatusError(err) {
		return ErrMutationOutcomeUnknown
	}
	return err
}

// WriteFile creates or replaces one bounded file beneath the configured path.
// Missing files use exclusive creation; replacing an existing file is not race-free.
func (s *Session) WriteFile(ctx context.Context, relativePath string, data []byte) error {
	if len(data) > MaxTransferBytes {
		return ErrTooLarge
	}
	remotePath, err := s.remotePath(relativePath, false)
	if err != nil {
		return err
	}
	return s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
			return err
		}
		flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
		if info, exists, err := inspectLeaf(client, remotePath); err != nil {
			return err
		} else if exists {
			if _, err := supportedRegularFile(info); err != nil {
				return err
			}
			// Do not recreate a target that disappears after inspection.
			flags = os.O_WRONLY | os.O_TRUNC
		}
		file, err := client.OpenFile(remotePath, flags)
		if err != nil {
			return fmt.Errorf("open SFTP file for upload: %w", err)
		}
		n, writeErr := file.Write(data)
		closeErr := file.Close()
		if writeErr != nil {
			return fmt.Errorf("upload SFTP file: %w", writeErr)
		}
		if n < 0 || n > len(data) {
			return errors.New("SFTP server returned an invalid write length")
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
		if closeErr != nil {
			return fmt.Errorf("close uploaded SFTP file: %w", closeErr)
		}
		return nil
	})
}

// CreateFile creates a new file using SFTP's server-enforced CREATE|EXCL flags.
// The server must implement the SFTP v3 exclusive-create requirement correctly.
func (s *Session) CreateFile(ctx context.Context, relativePath string, data []byte) error {
	if len(data) > MaxCreateBytes {
		return ErrTooLarge
	}
	remotePath, err := s.remotePath(relativePath, false)
	if err != nil {
		return err
	}
	openSent := false
	err = s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
			return err
		}
		openSent = true
		file, err := client.OpenFile(remotePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err != nil {
			return createOpenError(err)
		}
		n, writeErr := file.Write(data)
		closeErr := file.Close()
		if writeErr != nil || n != len(data) || closeErr != nil {
			return ErrCreateOutcomeUnknown
		}
		return nil
	})
	if err != nil && openSent && !errors.Is(err, os.ErrExist) {
		return ErrCreateOutcomeUnknown
	}
	return err
}

// createOpenError distinguishes a protocol-level existing-file response from uncertain transport errors.
func createOpenError(err error) error {
	if errors.Is(err, os.ErrExist) {
		return os.ErrExist
	}
	var status *sftp.StatusError
	if errors.As(err, &status) && status.Code == sftpFileExistsCode {
		return os.ErrExist
	}
	return ErrCreateOutcomeUnknown
}

// Mkdir creates one directory beneath the configured path without creating parent directories.
func (s *Session) Mkdir(ctx context.Context, relativePath string) error {
	remotePath, err := s.remotePath(relativePath, false)
	if err != nil {
		return err
	}
	return s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
			return err
		}
		if _, exists, err := inspectLeaf(client, remotePath); err != nil {
			return err
		} else if exists {
			return os.ErrExist
		}
		if err := client.Mkdir(remotePath); err != nil {
			return fmt.Errorf("create SFTP directory: %w", err)
		}
		return nil
	})
}

// RemoveFile removes one regular file and refuses links, directories, and special files.
func (s *Session) RemoveFile(ctx context.Context, relativePath string) error {
	remotePath, err := s.remotePath(relativePath, false)
	if err != nil {
		return err
	}
	removeSent := false
	err = s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
			return err
		}
		info, err := client.Lstat(remotePath)
		if err != nil {
			return fmt.Errorf("inspect SFTP file before removal: %w", err)
		}
		if _, err := supportedRegularFile(info); err != nil {
			return err
		}
		removeSent = true
		if err := client.Remove(remotePath); err != nil {
			return fmt.Errorf("remove SFTP file: %w", err)
		}
		return nil
	})
	if err != nil && removeSent && !isSFTPStatusError(err) {
		return ErrMutationOutcomeUnknown
	}
	return err
}

// RemoveEmptyDirectory removes one empty directory and never recurses.
func (s *Session) RemoveEmptyDirectory(ctx context.Context, relativePath string) error {
	remotePath, err := s.remotePath(relativePath, false)
	if err != nil {
		return err
	}
	return s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, relativePath); err != nil {
			return err
		}
		info, err := client.Lstat(remotePath)
		if err != nil {
			return fmt.Errorf("inspect SFTP directory before removal: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrSymlink
		}
		if !info.IsDir() {
			return ErrUnsupportedEntry
		}
		if err := client.Remove(remotePath); err != nil {
			return fmt.Errorf("remove empty SFTP directory: %w", err)
		}
		return nil
	})
}

// Rename uses one standard SFTP rename request after best-effort source and destination checks.
func (s *Session) Rename(ctx context.Context, oldRelativePath, newRelativePath string) error {
	if s == nil || s.closed.Load() {
		return ErrSessionClosed
	}
	if ctx == nil {
		return errors.New("SFTP operation requires a context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := s.remotePath(oldRelativePath, false); err != nil {
		return err
	}
	if _, err := s.remotePath(newRelativePath, false); err != nil {
		return err
	}
	if oldRelativePath == newRelativePath {
		return fmt.Errorf("%w: source and destination are the same", ErrInvalidPath)
	}
	oldPath, err := s.remotePath(oldRelativePath, false)
	if err != nil {
		return err
	}
	newPath, err := s.remotePath(newRelativePath, false)
	if err != nil {
		return err
	}
	renameSent := false
	err = s.withOperation(ctx, nil, func(client *sftp.Client) error {
		if err := checkRemoteParents(client, s.configuredPath, oldRelativePath); err != nil {
			return err
		}
		if err := checkRemoteParents(client, s.configuredPath, newRelativePath); err != nil {
			return err
		}
		source, err := client.Lstat(oldPath)
		if err != nil {
			return fmt.Errorf("inspect SFTP source before rename: %w", err)
		}
		if _, err := supportedRegularFile(source); err != nil {
			return err
		}
		if _, exists, err := inspectLeaf(client, newPath); err != nil {
			return err
		} else if exists {
			return os.ErrExist
		}
		renameSent = true
		if err := client.Rename(oldPath, newPath); err != nil {
			return fmt.Errorf("rename SFTP file: %w", err)
		}
		return nil
	})
	if err != nil && renameSent && !isSFTPStatusError(err) {
		return ErrMutationOutcomeUnknown
	}
	return err
}

// remotePath joins a validated relative path to the configured path without treating it as the server security boundary.
func (s *Session) remotePath(relativePath string, allowConfiguredRoot bool) (string, error) {
	if s == nil || s.configuredPath == "" {
		return "", ErrSessionClosed
	}
	if err := validateRelativePath(relativePath, allowConfiguredRoot); err != nil {
		return "", err
	}
	if relativePath == "" {
		return s.configuredPath, nil
	}
	remotePath := path.Join(s.configuredPath, relativePath)
	if s.configuredPath != "/" && remotePath != s.configuredPath && !strings.HasPrefix(remotePath, s.configuredPath+"/") {
		return "", ErrInvalidPath
	}
	return remotePath, nil
}

// withOperation serializes SFTP calls and closes the session if an operation context expires.
func (s *Session) withOperation(ctx context.Context, cancelResource func(), operation func(*sftp.Client) error) error {
	if s == nil || s.closed.Load() {
		return ErrSessionClosed
	}
	if ctx == nil {
		return errors.New("SFTP operation requires a context")
	}
	operationCtx, cancel := context.WithTimeout(ctx, maxOperationTime)
	stopSession := context.AfterFunc(s.sessionCtx, cancel)
	defer func() {
		stopSession()
		cancel()
	}()
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-operationCtx.Done():
		return operationCtx.Err()
	}
	if s.closed.Load() {
		return ErrSessionClosed
	}
	stop := context.AfterFunc(operationCtx, func() {
		s.interrupt()
		if cancelResource != nil {
			cancelResource()
		}
	})
	err := operation(s.sftpClient)
	contextErr := operationCtx.Err()
	callbackStopped := stop()
	if contextErr == nil && !callbackStopped {
		contextErr = operationCtx.Err()
	}
	if contextErr != nil {
		s.interrupt()
		if cancelResource != nil {
			cancelResource()
		}
		return contextErr
	}
	return err
}

// interrupt marks the session unusable and closes the SSH transport to unblock pending protocol work.
func (s *Session) interrupt() {
	if s == nil {
		return
	}
	s.closed.Store(true)
	if s.cancel != nil {
		s.cancel()
	}
	if s.sshClient != nil {
		_ = s.sshClient.Close()
	}
}

// validateRelativePath accepts one normalized relative path with bounded UTF-8 components.
func validateRelativePath(relativePath string, allowConfiguredRoot bool) error {
	if relativePath == "" && allowConfiguredRoot {
		return nil
	}
	if relativePath == "" || len(relativePath) > maxRemotePathBytes ||
		strings.HasPrefix(relativePath, "/") || strings.ContainsAny(relativePath, "\\\x00") ||
		path.Clean(relativePath) != relativePath || !utf8.ValidString(relativePath) {
		return ErrInvalidPath
	}
	for _, component := range strings.Split(relativePath, "/") {
		if component == "" || component == "." || component == ".." || len(component) > maxPathPartBytes {
			return ErrInvalidPath
		}
		for _, character := range component {
			if character < 0x20 || character == 0x7f {
				return ErrInvalidPath
			}
		}
	}
	return nil
}

// pathWithin reports whether a canonical configured path is at or below an account-root path.
func pathWithin(accountRoot, configuredPath string) bool {
	if accountRoot == "/" {
		return strings.HasPrefix(configuredPath, "/")
	}
	return configuredPath == accountRoot || strings.HasPrefix(configuredPath, accountRoot+"/")
}

// checkRemoteParents refuses observed symbolic links and non-directory parents beneath the configured path.
func checkRemoteParents(client *sftp.Client, root, relativePath string) error {
	parts := strings.Split(relativePath, "/")
	current := root
	for _, component := range parts[:len(parts)-1] {
		current = path.Join(current, component)
		info, err := client.Lstat(current)
		if err != nil {
			return fmt.Errorf("inspect SFTP parent directory: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrSymlink
		}
		if !info.IsDir() {
			return ErrUnsupportedEntry
		}
	}
	return nil
}

// inspectLeaf distinguishes a missing destination from an existing remote object.
func inspectLeaf(client *sftp.Client, remotePath string) (os.FileInfo, bool, error) {
	info, err := client.Lstat(remotePath)
	if err == nil {
		return info, true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("inspect SFTP destination: %w", err)
}

// supportedEntryKind refuses symbolic links and non-regular objects before returning metadata.
func supportedEntryKind(info os.FileInfo) (EntryKind, error) {
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, ErrSymlink
	}
	if info.IsDir() {
		return EntryDirectory, nil
	}
	if info.Mode().IsRegular() {
		return EntryFile, nil
	}
	return 0, ErrUnsupportedEntry
}

// supportedRegularFile requires the target to be a regular file, not a link or other remote object.
func supportedRegularFile(info os.FileInfo) (EntryKind, error) {
	kind, err := supportedEntryKind(info)
	if err != nil {
		return 0, err
	}
	if kind != EntryFile {
		return 0, ErrUnsupportedEntry
	}
	return kind, nil
}

// sameRemoteFileInfo checks the observable metadata used to detect ordinary changes on one open handle.
func sameRemoteFileInfo(left, right os.FileInfo) bool {
	return left.Size() == right.Size() && left.Mode() == right.Mode() && left.ModTime().Equal(right.ModTime())
}

// isSFTPStatusError reports whether the server returned a protocol-level failure response.
func isSFTPStatusError(err error) bool {
	var status *sftp.StatusError
	return errors.As(err, &status)
}

// validateApproval rejects zero-value or altered approvals before DNS or network access.
func validateApproval(approval EndpointApproval) error {
	host, err := canonicalHost(approval.host)
	if err != nil || host != approval.host || approval.port == 0 {
		return fmt.Errorf("%w: invalid endpoint approval", ErrEndpointDenied)
	}
	accountHost, err := canonicalHost(approval.serverRoot.host)
	if err != nil || accountHost != approval.host || approval.serverRoot.port != approval.port ||
		validateRemoteRoot(approval.serverRoot.accountRoot) != nil ||
		!pathWithin(approval.serverRoot.accountRoot, approval.configured) {
		return ErrServerRootUnconfirmed
	}
	if err := validateRemoteRoot(approval.configured); err != nil {
		return err
	}
	if err := validateFingerprint(approval.fingerprint); err != nil {
		return err
	}
	return nil
}

// Endpoint returns the approved host and port for non-secret diagnostics.
func (s *Session) Endpoint() string {
	if s == nil {
		return ""
	}
	return s.endpoint
}

// ConfiguredPath returns the canonical configured path, not the server-enforced account boundary.
func (s *Session) ConfiguredPath() string {
	if s == nil {
		return ""
	}
	return s.configuredPath
}

// Fingerprint returns the SHA-256 fingerprint that passed host-key verification.
func (s *Session) Fingerprint() string {
	if s == nil {
		return ""
	}
	return s.fingerprint
}

// Close closes the SFTP subsystem and its owning SSH connection.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.interrupt()
		if s.stopContext != nil {
			s.stopContext()
		}
		if s.operation != nil {
			s.operation <- struct{}{}
			defer func() { <-s.operation }()
		}
		if s.sftpClient != nil {
			s.closeErr = s.sftpClient.Close()
		}
	})
	return s.closeErr
}

// canonicalHost lowercases a valid ASCII DNS name or normalizes an IP literal.
func canonicalHost(host string) (string, error) {
	if strings.Contains(host, "%") {
		return "", fmt.Errorf("%w: scoped IP literals are unsupported", ErrEndpointDenied)
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	if len(host) == 0 || len(host) > 253 || strings.HasSuffix(host, ".") {
		return "", fmt.Errorf("%w: host must be an unqualified ASCII name", ErrEndpointDenied)
	}
	host = strings.ToLower(host)
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("%w: DNS host must have at least two labels", ErrEndpointDenied)
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("%w: invalid DNS label", ErrEndpointDenied)
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') &&
				(character < '0' || character > '9') &&
				character != '-' {
				return "", fmt.Errorf("%w: DNS host must use ASCII A-labels", ErrEndpointDenied)
			}
		}
	}
	last := labels[len(labels)-1]
	allNumeric := true
	for _, character := range last {
		if character < '0' || character > '9' {
			allNumeric = false
			break
		}
	}
	if allNumeric {
		return "", fmt.Errorf("%w: numeric final DNS label is unsupported", ErrEndpointDenied)
	}
	return host, nil
}

// validateFingerprint accepts only the unpadded SHA-256 fingerprint form used by x/crypto/ssh.
func validateFingerprint(fingerprint string) error {
	const prefix = "SHA256:"
	if !strings.HasPrefix(fingerprint, prefix) {
		return fmt.Errorf("SFTP host-key pin must use SHA256 fingerprint form")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(fingerprint, prefix))
	if err != nil || len(raw) != 32 {
		return fmt.Errorf("SFTP host-key pin is not a SHA-256 fingerprint")
	}
	return nil
}

// validateRemoteRoot accepts only an absolute, normalized POSIX path.
func validateRemoteRoot(root string) error {
	if len(root) == 0 || len(root) > maxRemotePathBytes || !strings.HasPrefix(root, "/") ||
		strings.ContainsAny(root, "\\\x00") || path.Clean(root) != root || !utf8.ValidString(root) {
		return fmt.Errorf("SFTP remote root must be a normalized absolute POSIX path")
	}
	for _, component := range strings.Split(strings.TrimPrefix(root, "/"), "/") {
		if component == "" {
			continue
		}
		if len(component) > maxPathPartBytes || component == "." || component == ".." {
			return fmt.Errorf("SFTP remote root contains an invalid component")
		}
		for _, character := range component {
			if character < 0x20 || character == 0x7f {
				return fmt.Errorf("SFTP remote root contains a control character")
			}
		}
	}
	return nil
}

// validateCredential bounds password-only authentication and rejects ambiguous identities.
func validateCredential(credential Credential) error {
	if credential.Username == "" || len(credential.Username) > maxUsernameBytes ||
		strings.ContainsAny(credential.Username, "\x00\r\n") {
		return errors.New("SFTP username is empty or invalid")
	}
	if len(credential.Password) == 0 || len(credential.Password) > maxPasswordBytes {
		return errors.New("SFTP password is empty or exceeds the size limit")
	}
	return nil
}

// resolveApproved resolves an approved hostname once and rejects the whole answer if any address is unsafe.
func resolveApproved(ctx context.Context, approval EndpointApproval) ([]net.IP, error) {
	return resolveHost(ctx, approval.host, approval.allowPrivate)
}

// resolveHost checks one canonical host or IP literal against the private-network choice before any dial.
func resolveHost(ctx context.Context, host string, allowPrivate bool) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if err := validateAddress(ip, allowPrivate); err != nil {
			return nil, err
		}
		return []net.IP{ip}, nil
	}
	answers, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve approved SFTP endpoint: %w", err)
	}
	return validateAddresses(answers, allowPrivate)
}

// dialAddresses connects to the first vetted address that accepts a TCP connection.
func dialAddresses(ctx context.Context, addresses []net.IP, port uint16) (net.Conn, error) {
	lastErr := errors.New("no vetted SFTP address")
	for _, ip := range addresses {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), strconv.Itoa(int(port))))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lastErr = err
	}
	return nil, fmt.Errorf("connect to approved SFTP endpoint: %w", lastErr)
}

// validateAddresses vets every DNS answer before any address can be dialed.
func validateAddresses(answers []net.IPAddr, allowPrivate bool) ([]net.IP, error) {
	if len(answers) == 0 || len(answers) > maxDNSAnswers {
		return nil, fmt.Errorf("%w: DNS returned an invalid number of addresses", ErrEndpointDenied)
	}
	addresses := make([]net.IP, 0, len(answers))
	seen := make(map[string]struct{}, len(answers))
	for _, answer := range answers {
		if answer.Zone != "" {
			return nil, fmt.Errorf("%w: scoped DNS addresses are unsupported", ErrEndpointDenied)
		}
		if err := validateAddress(answer.IP, allowPrivate); err != nil {
			return nil, err
		}
		ip := answer.IP
		if v4 := ip.To4(); v4 != nil {
			ip = append(net.IP(nil), v4...)
		} else {
			ip = append(net.IP(nil), ip.To16()...)
		}
		key := ip.String()
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			addresses = append(addresses, ip)
		}
	}
	return addresses, nil
}

// validateAddress applies the endpoint's private-network approval to a single DNS result or IP literal.
func validateAddress(ip net.IP, allowPrivate bool) error {
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return fmt.Errorf("%w: invalid, multicast, or link-local address", ErrEndpointDenied)
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if inAnyPrefix(ip, ipv4SpecialRanges) {
			if allowPrivate && (ip.IsPrivate() || ip.IsLoopback()) {
				return nil
			}
			return fmt.Errorf("%w: special-purpose IPv4 address", ErrEndpointDenied)
		}
		if !ip.IsGlobalUnicast() {
			return fmt.Errorf("%w: non-global IPv4 address", ErrEndpointDenied)
		}
		return nil
	}
	if !ip.IsGlobalUnicast() {
		if allowPrivate && ip.IsLoopback() {
			return nil
		}
		return fmt.Errorf("%w: non-global IPv6 address", ErrEndpointDenied)
	}
	if inAnyPrefix(ip, ipv6SpecialRanges) {
		if allowPrivate && (ip.IsPrivate() || ip.IsLoopback()) {
			return nil
		}
		return fmt.Errorf("%w: special-purpose IPv6 address", ErrEndpointDenied)
	}
	if !inPrefix(ip, globalIPv6Unicast) {
		return fmt.Errorf("%w: IPv6 address is outside global unicast space", ErrEndpointDenied)
	}
	return nil
}

// inAnyPrefix reports whether an address is in any prefix in the supplied fixed classification list.
func inAnyPrefix(ip net.IP, prefixes []*net.IPNet) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

// inPrefix reports whether an address belongs to one prefix.
func inPrefix(ip net.IP, prefix *net.IPNet) bool {
	return prefix != nil && prefix.Contains(ip)
}

// mustParsePrefix loads a constant address range that has been reviewed with the package.
func mustParsePrefix(cidr string) *net.IPNet {
	_, prefix, err := net.ParseCIDR(cidr)
	if err != nil {
		panic(err)
	}
	return prefix
}

var (
	globalIPv6Unicast = mustParsePrefix("2000::/3")
	ipv4SpecialRanges = []*net.IPNet{
		mustParsePrefix("0.0.0.0/8"),
		mustParsePrefix("10.0.0.0/8"),
		mustParsePrefix("100.64.0.0/10"),
		mustParsePrefix("127.0.0.0/8"),
		mustParsePrefix("169.254.0.0/16"),
		mustParsePrefix("172.16.0.0/12"),
		mustParsePrefix("192.0.0.0/24"),
		mustParsePrefix("192.0.2.0/24"),
		mustParsePrefix("192.88.99.0/24"),
		mustParsePrefix("192.168.0.0/16"),
		mustParsePrefix("198.18.0.0/15"),
		mustParsePrefix("198.51.100.0/24"),
		mustParsePrefix("203.0.113.0/24"),
		mustParsePrefix("224.0.0.0/4"),
		mustParsePrefix("240.0.0.0/4"),
	}
	ipv6SpecialRanges = []*net.IPNet{
		mustParsePrefix("64:ff9b::/96"),
		mustParsePrefix("64:ff9b:1::/48"),
		mustParsePrefix("100::/64"),
		mustParsePrefix("2001::/23"),
		mustParsePrefix("2001:db8::/32"),
		mustParsePrefix("2002::/16"),
		mustParsePrefix("3fff::/20"),
		mustParsePrefix("fc00::/7"),
		mustParsePrefix("fe80::/10"),
		mustParsePrefix("ff00::/8"),
	}
)
