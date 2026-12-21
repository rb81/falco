// This file reads an SFTP server's host-key fingerprint for owner review, without sending a login.
package filesftp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"falco/internal/files"

	"golang.org/x/crypto/ssh"
)

// errHostKeyObserved stops the key exchange as soon as the server's key is recorded, so no login is sent.
var errHostKeyObserved = errors.New("SFTP host key observed")

// FetchHostKey returns the server's SHA-256 fingerprint in OpenSSH form (SHA256:...). It uses the same
// DNS and private-network rules as Connect and the same 15-second ceiling. It stops after the host key
// arrives and never sends a password, so it cannot report an authentication failure. Errors are fixed
// categories; remote text is never returned.
func FetchHostKey(ctx context.Context, host string, port uint16, allowPrivate bool) (string, error) {
	if ctx == nil {
		return "", errors.New("SFTP host-key fetch requires a context")
	}
	fetchCtx, cancel := context.WithTimeout(ctx, maxConnectDuration)
	defer cancel()
	fingerprint, err := fetchHostKey(fetchCtx, host, port, allowPrivate)
	if err != nil {
		return "", classifyPeerError(fetchCtx, err)
	}
	return fingerprint, nil
}

// fetchHostKey performs the network steps of FetchHostKey and returns raw errors for classification.
func fetchHostKey(ctx context.Context, host string, port uint16, allowPrivate bool) (string, error) {
	canonical, err := canonicalHost(host)
	if err != nil {
		return "", err
	}
	if port == 0 {
		return "", fmt.Errorf("%w: port must be nonzero", ErrEndpointDenied)
	}
	addresses, err := resolveHost(ctx, canonical, allowPrivate)
	if err != nil {
		return "", err
	}
	conn, err := dialAddresses(ctx, addresses, port)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	deadline, ok := ctx.Deadline()
	if !ok {
		return "", errors.New("SFTP host-key deadline is missing")
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return "", fmt.Errorf("set SFTP host-key deadline: %w", err)
	}
	stopCancellation := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopCancellation()

	endpoint := net.JoinHostPort(canonical, strconv.Itoa(int(port)))
	var observed string
	config := &ssh.ClientConfig{
		User: "falco-host-key",
		HostKeyCallback: func(hostname string, _ net.Addr, key ssh.PublicKey) error {
			if hostname != endpoint {
				return fmt.Errorf("%w: SSH handshake target changed", ErrEndpointDenied)
			}
			observed = ssh.FingerprintSHA256(key)
			return errHostKeyObserved
		},
	}
	_, _, _, err = ssh.NewClientConn(conn, endpoint, config)
	if observed != "" {
		return observed, nil
	}
	if err == nil {
		return "", errors.New("SFTP server did not present a host key")
	}
	return "", err
}

// classifyPeerError maps a connection failure to a fixed owner-safe category. It never copies remote text.
// A caller-cancelled context is returned as is, so callers can tell cancellation from a server failure.
func classifyPeerError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || isNetTimeout(err) {
		return files.ErrPeerTimeout
	}
	if errors.Is(err, ErrEndpointDenied) {
		return files.ErrPeerNotAllowed
	}
	message := err.Error()
	switch {
	case strings.Contains(message, "unable to authenticate"):
		return files.ErrPeerAuthFailed
	case strings.Contains(message, "no common algorithm"):
		return files.ErrPeerUnsupported
	default:
		return files.ErrPeerUnreachable
	}
}

// isNetTimeout reports a timeout from the network layer without reading its text.
func isNetTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// safeConnectError keeps the fixed remote-server categories and hides every other connection detail.
func safeConnectError(ctx context.Context, err error) error {
	if files.IsPeerFailure(err) {
		return err
	}
	return safeBackendError(ctx)
}
