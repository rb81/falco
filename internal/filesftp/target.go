// This file inspects SFTP settings as a canonical, secret-free target proposal.
package filesftp

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"strconv"
	"strings"

	"falco/internal/files"
)

// hostKeySetting is the stored setting that holds the SHA-256 host-key fingerprint an owner approval saved.
// It is not a schema setting, so user input cannot set it; only PinPeerIdentity writes it.
const hostKeySetting = "host_key_sha256"

// TargetPolicy reads the endpoint, root and host-key pin without contacting the server.
type TargetPolicy struct{}

// InspectTarget marks SFTP mutations as non-atomic and canonicalizes the configured endpoint and jail.
// The host-key pin is optional: without one, the owner must confirm a fingerprint read from the server.
func (TargetPolicy) InspectTarget(settings map[string]any) (files.TargetSpec, error) {
	rawHost, hostOK := settings["host"].(string)
	rawPort, portOK := targetPort(settings["port"])
	root, rootOK := settings["root"].(string)
	serverRoot, serverRootOK := settings["server_root"].(string)
	if raw, present := settings["server_root"]; !present || raw == nil || raw == "" {
		// An empty account root means the login is not confined to a folder, so the whole server is the boundary.
		serverRoot, serverRootOK = "/", true
	}
	pin, pinOK := "", true
	if raw, present := settings[hostKeySetting]; present {
		pin, pinOK = raw.(string)
	}
	host, err := canonicalHost(rawHost)
	if !hostOK || !portOK || err != nil || rawPort == 0 || !rootOK ||
		!serverRootOK || !pinOK || validateRemoteRoot(root) != nil ||
		validateRemoteRoot(serverRoot) != nil || !pathWithin(serverRoot, root) ||
		(pin != "" && canonicalFingerprint(pin) != nil) {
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

// ObservePeerIdentity reads the endpoint's current host-key fingerprint for review. It saves nothing.
func (TargetPolicy) ObservePeerIdentity(ctx context.Context, endpoint string, allowPrivate bool) (string, error) {
	host, portText, err := net.SplitHostPort(endpoint)
	if err != nil {
		return "", ErrEndpointDenied
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return "", ErrEndpointDenied
	}
	return FetchHostKey(ctx, host, uint16(port), allowPrivate)
}

// PinPeerIdentity returns a copy of the settings with one confirmed fingerprint saved as the host-key pin.
// An empty identity removes the saved pin, which is how a changed server address forgets the old fingerprint.
func (TargetPolicy) PinPeerIdentity(settings map[string]any, identity string) (map[string]any, error) {
	if identity == "" {
		cleared := make(map[string]any, len(settings))
		for key, value := range settings {
			if key != hostKeySetting {
				cleared[key] = value
			}
		}
		return cleared, nil
	}
	if err := canonicalFingerprint(identity); err != nil {
		return nil, err
	}
	pinned := make(map[string]any, len(settings)+1)
	for key, value := range settings {
		pinned[key] = value
	}
	pinned[hostKeySetting] = identity
	return pinned, nil
}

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
