// This file checks SFTP endpoint approval, pin ordering, and bounded connection setup.
package filesftp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// TestConnectVerifiesThePinBeforeOpeningSFTP checks a pinned connection opens only its SFTP subsystem.
func TestConnectVerifiesThePinBeforeOpeningSFTP(t *testing.T) {
	listener, fingerprint, passwordAttempts, sftpClosed := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	ctx, cancel := context.WithCancel(context.Background())
	session, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		cancel()
		t.Fatalf("Connect() error = %v", err)
	}
	defer func() {
		cancel()
		_ = session.Close()
	}()
	if got := session.Fingerprint(); got != fingerprint {
		t.Fatalf("Fingerprint() = %q, want %q", got, fingerprint)
	}
	if got := session.ConfiguredPath(); got != "/" {
		t.Fatalf("ConfiguredPath() = %q, want /", got)
	}
	if got := session.Endpoint(); got != listener.Addr().String() {
		t.Fatalf("Endpoint() = %q, want %q", got, listener.Addr())
	}
	if got := passwordAttempts.Load(); got != 1 {
		t.Fatalf("password authentication attempts = %d, want 1", got)
	}
	cancel()
	select {
	case <-sftpClosed:
	case <-time.After(time.Second):
		t.Fatal("canceled context did not close the SFTP subsystem")
	}
}

// TestPinMismatchStopsBeforeAuthentication verifies a changed host key cannot reach password authentication.
func TestPinMismatchStopsBeforeAuthentication(t *testing.T) {
	listener, _, passwordAttempts, _ := startTestServer(t)
	_, otherPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherSigner, err := ssh.NewSignerFromKey(otherPrivate)
	if err != nil {
		t.Fatal(err)
	}
	otherPin := ssh.FingerprintSHA256(otherSigner.PublicKey())
	approval := testApproval(t, listener, "/", otherPin)
	_, err = Connect(context.Background(), approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if !errors.Is(err, ErrHostKeyMismatch) {
		t.Fatalf("Connect() error = %v, want ErrHostKeyMismatch", err)
	}
	if got := passwordAttempts.Load(); got != 0 {
		t.Fatalf("password authentication attempts = %d, want 0", got)
	}
}

// TestAccountRootApprovalIsBoundToTheApprovedEndpointAndPath rejects mismatched server-boundary attestations.
func TestAccountRootApprovalIsBoundToTheApprovedEndpointAndPath(t *testing.T) {
	listener, fingerprint, _, _ := startTestServer(t)
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	contract, err := ConfirmServerEnforcedAccountRoot("127.0.0.1", port, "/account")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApproveEndpoint("127.0.0.1", port+1, "/", fingerprint, true, contract); !errors.Is(err, ErrServerRootUnconfirmed) {
		t.Fatalf("mismatched endpoint approval error = %v, want ErrServerRootUnconfirmed", err)
	}
	if _, err := ApproveEndpoint("127.0.0.1", port, "/outside", fingerprint, true, contract); !errors.Is(err, ErrServerRootUnconfirmed) {
		t.Fatalf("path outside account-root approval error = %v, want ErrServerRootUnconfirmed", err)
	}
	if _, err := ApproveEndpoint("127.0.0.1", port, "/accounting/files", fingerprint, true, contract); !errors.Is(err, ErrServerRootUnconfirmed) {
		t.Fatalf("path with a misleading account-root prefix error = %v, want ErrServerRootUnconfirmed", err)
	}
	if _, err := ApproveEndpoint("127.0.0.1", port, "/account/files", fingerprint, true, contract); err != nil {
		t.Fatalf("path below confirmed account root was rejected: %v", err)
	}
	if _, err := ApproveEndpoint("127.0.0.1", port, "/", fingerprint, true, ServerRootApproval{}); !errors.Is(err, ErrServerRootUnconfirmed) {
		t.Fatalf("missing account-root confirmation error = %v, want ErrServerRootUnconfirmed", err)
	}
}

// TestEndpointResolutionRejectsAnyUnapprovedAddress prevents mixed DNS answers from bypassing endpoint approval.
func TestEndpointResolutionRejectsAnyUnapprovedAddress(t *testing.T) {
	tests := []struct {
		name         string
		addresses    []net.IPAddr
		allowPrivate bool
		wantErr      bool
	}{
		{name: "public address", addresses: []net.IPAddr{{IP: net.ParseIP("203.0.114.1")}}},
		{name: "private without approval", addresses: []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}, wantErr: true},
		{name: "private with approval", addresses: []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}, allowPrivate: true},
		{name: "mixed answer", addresses: []net.IPAddr{{IP: net.ParseIP("203.0.114.1")}, {IP: net.ParseIP("127.0.0.1")}}, wantErr: true},
		{name: "too many answers", addresses: repeatedAddress(maxDNSAnswers + 1), wantErr: true},
		{name: "scoped address", addresses: []net.IPAddr{{IP: net.ParseIP("fe80::1"), Zone: "eth0"}}, allowPrivate: true, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := validateAddresses(test.addresses, test.allowPrivate)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateAddresses() error = %v, want error %t", err, test.wantErr)
			}
		})
	}
}

// TestApprovalRejectsUnconfinedInputs checks ports, host forms, pins, and remote roots before any network access.
func TestApprovalRejectsUnconfinedInputs(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := ssh.FingerprintSHA256(signer.PublicKey())
	for _, test := range []struct {
		host string
		port uint16
		root string
		pin  string
	}{
		{host: "files.example.org", port: 0, root: "/", pin: fingerprint},
		{host: "files.example.org", port: 22, root: "/safe/../outside", pin: fingerprint},
		{host: "files.example.org.", port: 22, root: "/", pin: fingerprint},
		{host: "files.example.org", port: 22, root: "/", pin: "SHA256:not-a-pin"},
		// No approved pin means no approval, so Connect can never run unchecked.
		{host: "files.example.org", port: 22, root: "/", pin: ""},
	} {
		serverRoot, rootErr := ConfirmServerEnforcedAccountRoot(test.host, test.port, "/")
		if rootErr != nil {
			continue
		}
		if _, err := ApproveEndpoint(test.host, test.port, test.root, test.pin, false, serverRoot); err == nil {
			t.Errorf("ApproveEndpoint(%q, %d, %q, %q) unexpectedly succeeded", test.host, test.port, test.root, test.pin)
		}
	}
}

// TestFileOperationsStayBounded checks configured-path operations, byte limits, and cleanup behavior.
func TestFileOperationsStayBounded(t *testing.T) {
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	session, err := Connect(ctx, approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer session.Close()

	var randomName [8]byte
	if _, err := rand.Read(randomName[:]); err != nil {
		t.Fatal(err)
	}
	directory := "ops-" + hex.EncodeToString(randomName[:])
	filePath := directory + "/payload"
	if err := session.Mkdir(ctx, directory); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}
	defer func() {
		_ = session.RemoveFile(ctx, filePath)
		_ = session.RemoveEmptyDirectory(ctx, directory)
	}()

	payload := []byte("0123456789")
	if err := session.WriteFile(ctx, filePath, payload); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	result, err := session.ReadRange(ctx, filePath, 2, 3)
	if err != nil {
		t.Fatalf("ReadRange() error = %v", err)
	}
	if string(result.Data) != "234" || cap(result.Data) != len(result.Data) || result.NextOffset != 5 || result.EOF {
		t.Fatalf("ReadRange() = %+v, want data 234, offset 5, and more data", result)
	}
	result, err = session.ReadRange(ctx, filePath, result.NextOffset, MaxRangeBytes)
	if err != nil {
		t.Fatalf("ReadRange() final page error = %v", err)
	}
	if string(result.Data) != "56789" || !result.EOF {
		t.Fatalf("ReadRange() final page = %+v, want data 56789 and EOF", result)
	}
	entry, err := session.Stat(ctx, filePath)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if entry.Kind != EntryFile || entry.Size != int64(len(payload)) || entry.Name != "payload" {
		t.Fatalf("Stat() = %+v, want regular payload of %d bytes", entry, len(payload))
	}

	if _, err := session.ReadRange(ctx, filePath, 0, MaxRangeBytes+1); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized ReadRange() error = %v, want ErrTooLarge", err)
	}
	if err := session.WriteFile(ctx, directory+"/large", make([]byte, MaxTransferBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized WriteFile() error = %v, want ErrTooLarge", err)
	}
	if _, err := session.Stat(ctx, "../outside"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("traversal Stat() error = %v, want ErrInvalidPath", err)
	}
	if err := session.RemoveFile(ctx, filePath); err != nil {
		t.Fatalf("RemoveFile() error = %v", err)
	}
	if err := session.RemoveEmptyDirectory(ctx, directory); err != nil {
		t.Fatalf("RemoveEmptyDirectory() error = %v", err)
	}

	session.operation <- struct{}{}
	cancelled, cancelOperation := context.WithCancel(ctx)
	cancelOperation()
	if _, err := session.ReadRange(cancelled, "missing", 0, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled queued ReadRange() error = %v, want context.Canceled", err)
	}
	<-session.operation
	if _, err := session.Stat(ctx, ""); err != nil {
		t.Fatalf("session did not remain usable after a queued operation was canceled: %v", err)
	}
}

// TestRenameUsesOneStandardRequestAfterConservativeChecks verifies move behavior and its overwrite refusal.
func TestRenameUsesOneStandardRequestAfterConservativeChecks(t *testing.T) {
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
	const root = "rename-test"
	if err := session.Mkdir(ctx, root); err != nil {
		t.Fatalf("Mkdir(%q) error = %v", root, err)
	}
	defer func() {
		_ = session.RemoveFile(ctx, root+"/source")
		_ = session.RemoveFile(ctx, root+"/moved")
		_ = session.RemoveFile(ctx, root+"/existing")
		_ = session.RemoveEmptyDirectory(ctx, root+"/child")
		_ = session.RemoveEmptyDirectory(ctx, root)
	}()
	if err := session.Mkdir(ctx, root+"/child"); err != nil {
		t.Fatalf("Mkdir(%q) error = %v", root+"/child", err)
	}
	if err := session.WriteFile(ctx, root+"/source", []byte("move me")); err != nil {
		t.Fatalf("WriteFile(source) error = %v", err)
	}
	if err := session.WriteFile(ctx, root+"/existing", []byte("keep me")); err != nil {
		t.Fatalf("WriteFile(existing) error = %v", err)
	}

	if err := session.Rename(ctx, root+"/source", root+"/moved"); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}
	if _, err := session.Stat(ctx, root+"/source"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stat(source) after rename error = %v, want os.ErrNotExist", err)
	}
	moved, err := session.ReadRange(ctx, root+"/moved", 0, 7)
	if err != nil || string(moved.Data) != "move me" {
		t.Fatalf("renamed file = %q, %v; want move me", moved.Data, err)
	}
	if err := session.Rename(ctx, root+"/moved", root+"/existing"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("Rename() to an existing destination error = %v, want os.ErrExist", err)
	}
	preserved, err := session.ReadRange(ctx, root+"/existing", 0, 7)
	if err != nil || string(preserved.Data) != "keep me" {
		t.Fatalf("existing destination after refused rename = %q, %v; want keep me", preserved.Data, err)
	}
	if err := session.Rename(ctx, root+"/child", root+"/moved-dir"); !errors.Is(err, ErrUnsupportedEntry) {
		t.Fatalf("Rename() directory error = %v, want ErrUnsupportedEntry", err)
	}
	if _, err := session.Stat(ctx, root+"/child"); err != nil {
		t.Fatalf("source directory after rejected rename: %v", err)
	}
	if _, err := session.Stat(ctx, root+"/moved-dir"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stat(moved directory) error = %v, want os.ErrNotExist", err)
	}
	if err := session.Rename(ctx, root+"/moved", "../outside"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Rename() with traversal destination error = %v, want ErrInvalidPath", err)
	}
	if err := session.Rename(ctx, root+"/moved", root+"/moved"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Rename() to the same path error = %v, want ErrInvalidPath", err)
	}
}

// TestSFTPClientStandardRenameDoesNotReplaceInMemoryServerFile documents the selected test server's behavior.
func TestSFTPClientStandardRenameDoesNotReplaceInMemoryServerFile(t *testing.T) {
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
	if err := session.WriteFile(ctx, "rename-source", []byte("source")); err != nil {
		t.Fatalf("WriteFile(source) error = %v", err)
	}
	if err := session.WriteFile(ctx, "rename-destination", []byte("destination")); err != nil {
		t.Fatalf("WriteFile(destination) error = %v", err)
	}
	if err := session.sftpClient.Rename("rename-source", "rename-destination"); err == nil {
		t.Fatal("standard SSH_FXP_RENAME replaced an existing destination")
	}
	for name, want := range map[string]string{
		"rename-source":      "source",
		"rename-destination": "destination",
	} {
		got, err := session.ReadRange(ctx, name, 0, len(want))
		if err != nil || string(got.Data) != want {
			t.Errorf("file %q after rejected rename = %q, %v; want %q", name, got.Data, err, want)
		}
	}
}

// startTestServer starts a minimal SSH server that accepts only the SFTP subsystem.
func startTestServer(t *testing.T) (net.Listener, string, *atomic.Int32, <-chan struct{}) {
	t.Helper()
	return startTestServerWithHandlers(t, sftp.InMemHandler())
}

// startTestServerWithHandlers starts the minimal SSH server with caller-provided SFTP handlers.
func startTestServerWithHandlers(t *testing.T, handlers sftp.Handlers) (net.Listener, string, *atomic.Int32, <-chan struct{}) {
	t.Helper()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	passwordAttempts := &atomic.Int32{}
	sftpClosed := make(chan struct{})
	var closeOnce sync.Once
	serverConfig := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			passwordAttempts.Add(1)
			if string(password) != "test-password" {
				return nil, errors.New("invalid test password")
			}
			return nil, nil
		},
	}
	serverConfig.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go acceptTestConnections(listener, serverConfig, handlers, sftpClosed, &closeOnce)
	t.Cleanup(func() {
		_ = listener.Close()
	})
	return listener, ssh.FingerprintSHA256(signer.PublicKey()), passwordAttempts, sftpClosed
}

// testApproval creates an endpoint approval for the test SFTP account's in-memory root.
func testApproval(t *testing.T, listener net.Listener, configuredPath, fingerprint string) EndpointApproval {
	t.Helper()
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	serverRoot, err := ConfirmServerEnforcedAccountRoot("127.0.0.1", port, "/")
	if err != nil {
		t.Fatal(err)
	}
	approval, err := ApproveEndpoint("127.0.0.1", port, configuredPath, fingerprint, true, serverRoot)
	if err != nil {
		t.Fatal(err)
	}
	return approval
}

// acceptTestConnections serves test handshakes until the test listener closes.
func acceptTestConnections(listener net.Listener, config *ssh.ServerConfig, handlers sftp.Handlers, sftpClosed chan struct{}, closeOnce *sync.Once) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go serveTestConnection(conn, config, handlers, sftpClosed, closeOnce)
	}
}

// serveTestConnection completes SSH handshakes and rejects every channel except SFTP.
func serveTestConnection(conn net.Conn, config *ssh.ServerConfig, handlers sftp.Handlers, sftpClosed chan struct{}, closeOnce *sync.Once) {
	serverConn, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer serverConn.Close()
	go ssh.DiscardRequests(requests)
	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "SFTP only")
			continue
		}
		channel, channelRequests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go serveTestSession(channel, channelRequests, handlers, sftpClosed, closeOnce)
	}
}

// serveTestSession accepts only the SFTP subsystem and closes the test server after the client disconnects.
func serveTestSession(channel ssh.Channel, requests <-chan *ssh.Request, handlers sftp.Handlers, sftpClosed chan struct{}, closeOnce *sync.Once) {
	for request := range requests {
		if request.Type != "subsystem" {
			_ = request.Reply(false, nil)
			continue
		}
		var payload struct {
			Name string
		}
		if err := ssh.Unmarshal(request.Payload, &payload); err != nil || payload.Name != "sftp" {
			_ = request.Reply(false, nil)
			continue
		}
		_ = request.Reply(true, nil)
		server := sftp.NewRequestServer(channel, handlers)
		_ = server.Serve()
		_ = server.Close()
		closeOnce.Do(func() { close(sftpClosed) })
		return
	}
	_ = channel.Close()
}

// repeatedAddress returns a fixed count of identical addresses for DNS-size tests.
func repeatedAddress(count int) []net.IPAddr {
	addresses := make([]net.IPAddr, count)
	for index := range addresses {
		addresses[index] = net.IPAddr{IP: net.ParseIP("203.0.114.1")}
	}
	return addresses
}
