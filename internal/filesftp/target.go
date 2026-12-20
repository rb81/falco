// This file inspects SFTP settings as a canonical, secret-free target proposal.
package filesftp

import (
	"encoding/base64"
	"fmt"
	"net"
	"strconv"
	"strings"

	"falco/internal/files"
)

// TargetPolicy reads the endpoint, root and host-key pin without contacting the server.
type TargetPolicy struct{}

// InspectTarget marks SFTP mutations as non-atomic and canonicalizes the configured endpoint and jail.
func (TargetPolicy) InspectTarget(settings map[string]any) (files.TargetSpec, error) {
	rawHost, hostOK := settings["host"].(string)
	rawPort, portOK := targetPort(settings["port"])
	root, rootOK := settings["root"].(string)
	serverRoot, serverRootOK := settings["server_root"].(string)
	pin, pinOK := settings["host_key_sha256"].(string)
	host, err := canonicalHost(rawHost)
	if !hostOK || !portOK || err != nil || rawPort == 0 || !rootOK ||
		!serverRootOK || !pinOK || validateRemoteRoot(root) != nil ||
		validateRemoteRoot(serverRoot) != nil || !pathWithin(serverRoot, root) ||
		canonicalFingerprint(pin) != nil {
		return files.TargetSpec{}, ErrEndpointDenied
	}
	return files.TargetSpec{
		Endpoint: net.JoinHostPort(host, strconv.Itoa(int(rawPort))),
		Root:     root, ServerRoot: serverRoot, HostKeyPin: pin,
		NonAtomicMutations: true,
	}, nil
}

// RequiresServerRootConfirmation reports that SFTP needs an explicit account-jail assertion.
func (TargetPolicy) RequiresServerRootConfirmation() bool { return true }

// RequiresPeerIdentityConfirmation reports that the approved host-key fingerprint must be acknowledged.
func (TargetPolicy) RequiresPeerIdentityConfirmation() bool { return true }

// targetPort accepts only exact integer values in the TCP port range.
func targetPort(value any) (uint16, bool) {
	switch port := value.(type) {
	case int:
		if port > 0 && port <= 65535 {
			return uint16(port), true
		}
	case int64:
		if port > 0 && port <= 65535 {
			return uint16(port), true
		}
	case float64:
		if port > 0 && port <= 65535 && port == float64(int(port)) {
			return uint16(port), true
		}
	}
	return 0, false
}

// canonicalFingerprint accepts only the canonical SHA-256 host-key fingerprint spelling.
func canonicalFingerprint(value string) error {
	const prefix = "SHA256:"
	if !strings.HasPrefix(value, prefix) {
		return fmt.Errorf("%w: invalid host-key fingerprint", ErrEndpointDenied)
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, prefix))
	if err != nil || len(raw) != 32 || prefix+base64.RawStdEncoding.EncodeToString(raw) != value {
		return fmt.Errorf("%w: invalid host-key fingerprint", ErrEndpointDenied)
	}
	return nil
}
