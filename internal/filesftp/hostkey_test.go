// This file tests trust-on-first-use host-key fetching and its fixed, owner-safe error categories.
package filesftp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"falco/internal/files"

	"golang.org/x/crypto/ssh"
)

// TestFetchHostKeyReturnsFingerprintWithoutSendingLogin checks the fetch reads the key and stops before authentication.
func TestFetchHostKeyReturnsFingerprintWithoutSendingLogin(t *testing.T) {
	listener, fingerprint, passwordAttempts, _ := startTestServer(t)
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	got, err := FetchHostKey(context.Background(), "127.0.0.1", port, true)
	if err != nil {
		t.Fatalf("FetchHostKey() error = %v", err)
	}
	if got != fingerprint {
		t.Fatalf("FetchHostKey() = %q, want %q", got, fingerprint)
	}
	if !strings.HasPrefix(got, "SHA256:") {
		t.Fatalf("fingerprint %q is not in OpenSSH SHA256 form", got)
	}
	if attempts := passwordAttempts.Load(); attempts != 0 {
		t.Fatalf("password attempts during fetch = %d, want 0", attempts)
	}
}

// TestFetchHostKeyRequiresApprovalForPrivateAddresses refuses loopback without the owner's private-network choice.
func TestFetchHostKeyRequiresApprovalForPrivateAddresses(t *testing.T) {
	listener, _, _, _ := startTestServer(t)
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	_, err := FetchHostKey(context.Background(), "127.0.0.1", port, false)
	if !errors.Is(err, files.ErrPeerNotAllowed) {
		t.Fatalf("FetchHostKey() error = %v, want ErrPeerNotAllowed", err)
	}
}

// TestFetchHostKeyMapsUnreachableHosts reports a closed port as unreachable without naming the address.
func TestFetchHostKeyMapsUnreachableHosts(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = FetchHostKey(context.Background(), "127.0.0.1", port, true)
	if !errors.Is(err, files.ErrPeerUnreachable) {
		t.Fatalf("FetchHostKey() error = %v, want ErrPeerUnreachable", err)
	}
	if strings.Contains(err.Error(), strconv.Itoa(int(port))) {
		t.Fatalf("error exposes the endpoint port: %v", err)
	}
}

// TestFetchHostKeyMapsSilentServersToTimeout stops a server that accepts TCP but never speaks SSH.
func TestFetchHostKeyMapsSilentServersToTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
		}
	}()
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = FetchHostKey(ctx, "127.0.0.1", port, true)
	if !errors.Is(err, files.ErrPeerTimeout) {
		t.Fatalf("FetchHostKey() error = %v, want ErrPeerTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("FetchHostKey() took %v, want a bounded timeout", elapsed)
	}
}

// TestFetchHostKeyStopsOnCancellation returns the caller's cancellation rather than a server category.
func TestFetchHostKeyStopsOnCancellation(t *testing.T) {
	listener, _, _, _ := startTestServer(t)
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := FetchHostKey(ctx, "127.0.0.1", port, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("FetchHostKey() error = %v, want context.Canceled", err)
	}
}

// TestConnectReportsWrongLoginAsAuthFailureWithoutThePassword checks login failures stay fixed and secret-free.
func TestConnectReportsWrongLoginAsAuthFailureWithoutThePassword(t *testing.T) {
	listener, fingerprint, _, _ := startTestServer(t)
	approval := testApproval(t, listener, "/", fingerprint)
	_, err := Connect(context.Background(), approval, Credential{Username: "test-user", Password: []byte("wrong-login-secret")})
	if !errors.Is(err, files.ErrPeerAuthFailed) {
		t.Fatalf("Connect() error = %v, want ErrPeerAuthFailed", err)
	}
	if strings.Contains(err.Error(), "wrong-login-secret") {
		t.Fatal("connection error exposed the password")
	}
}

// TestConnectMismatchCarriesTheSharedPeerCategory lets callers classify a changed key without matching text.
func TestConnectMismatchCarriesTheSharedPeerCategory(t *testing.T) {
	listener, _, _, _ := startTestServer(t)
	_, otherPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherSigner, err := ssh.NewSignerFromKey(otherPrivate)
	if err != nil {
		t.Fatal(err)
	}
	approval := testApproval(t, listener, "/", ssh.FingerprintSHA256(otherSigner.PublicKey()))
	_, err = Connect(context.Background(), approval, Credential{Username: "test-user", Password: []byte("test-password")})
	if !errors.Is(err, files.ErrPeerIdentityMismatch) || !files.IsPeerFailure(err) {
		t.Fatalf("Connect() error = %v, want the shared identity-mismatch category", err)
	}
}

// TestClassifyPeerErrorNeverCopiesRemoteText maps every synthetic failure to a fixed category.
func TestClassifyPeerErrorNeverCopiesRemoteText(t *testing.T) {
	const banner = "remote-banner-text /private/path"
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"algorithm", errors.New("ssh: no common algorithm for key exchange; " + banner), files.ErrPeerUnsupported},
		{"login", errors.New("ssh: unable to authenticate, " + banner), files.ErrPeerAuthFailed},
		{"not allowed", errors.Join(ErrEndpointDenied, errors.New(banner)), files.ErrPeerNotAllowed},
		{"other", errors.New(banner), files.ErrPeerUnreachable},
		{"deadline", context.DeadlineExceeded, files.ErrPeerTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyPeerError(context.Background(), tc.err)
			if !errors.Is(got, tc.want) {
				t.Fatalf("classifyPeerError() = %v, want %v", got, tc.want)
			}
			if strings.Contains(got.Error(), "remote-banner-text") || strings.Contains(got.Error(), "/private/path") {
				t.Fatalf("classified error copied remote text: %v", got)
			}
		})
	}
	if got := classifyPeerError(context.Background(), nil); got != nil {
		t.Fatalf("classifyPeerError(nil) = %v, want nil", got)
	}
}

// TestTargetPolicyAllowsAnUnpinnedAccountAndSavesOnlyAConfirmedFingerprint checks the optional pin and its validation.
func TestTargetPolicyAllowsAnUnpinnedAccountAndSavesOnlyAConfirmedFingerprint(t *testing.T) {
	settings := map[string]any{
		"host": "files.example.com", "port": 22, "root": "/account/docs", "server_root": "/account",
		"username": "falco", "password": "unchanged",
	}
	spec, err := TargetPolicy{}.InspectTarget(settings)
	if err != nil {
		t.Fatalf("InspectTarget() without a pin error = %v", err)
	}
	if spec.HostKeyPin != "" || spec.Endpoint != "files.example.com:22" {
		t.Fatalf("unpinned spec = %#v", spec)
	}
	const fingerprint = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if _, err := (TargetPolicy{}).PinPeerIdentity(settings, "SHA256:bad"); err == nil {
		t.Fatal("PinPeerIdentity accepted a malformed fingerprint")
	}
	pinned, err := TargetPolicy{}.PinPeerIdentity(settings, fingerprint)
	if err != nil {
		t.Fatalf("PinPeerIdentity() error = %v", err)
	}
	if pinned["host_key_sha256"] != fingerprint || settings["host_key_sha256"] != nil {
		t.Fatalf("PinPeerIdentity() changed the wrong map: pinned=%v original=%v", pinned, settings)
	}
	settings["host_key_sha256"] = "SHA256:bad"
	_, err = TargetPolicy{}.InspectTarget(settings)
	if err == nil {
		t.Fatal("InspectTarget accepted a malformed saved fingerprint")
	}
}

// TestTargetPolicyObservesTheEndpointWithoutSavingIt reads the live key through the policy interface.
func TestTargetPolicyObservesTheEndpointWithoutSavingIt(t *testing.T) {
	listener, fingerprint, passwordAttempts, _ := startTestServer(t)
	endpoint := listener.Addr().String()
	got, err := TargetPolicy{}.ObservePeerIdentity(context.Background(), endpoint, true)
	if err != nil || got != fingerprint {
		t.Fatalf("ObservePeerIdentity() = %q, %v; want %q", got, err, fingerprint)
	}
	if passwordAttempts.Load() != 0 {
		t.Fatal("observation sent a login")
	}
	_, err = (TargetPolicy{}).ObservePeerIdentity(context.Background(), "no-port", true)
	if !errors.Is(err, ErrEndpointDenied) {
		t.Fatalf("ObservePeerIdentity(no port) = %v, want ErrEndpointDenied", err)
	}
}
