// This file exposes remote file target review to host settings code.
package app

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"falco/internal/files"
	"falco/internal/filesdav"
	"falco/internal/filesftp"
	"falco/internal/httpegress"
	"falco/internal/web"
)

var remoteFileOperations = []string{
	files.OpListFiles, files.OpReadFile, files.OpSearchFiles,
	files.OpWriteFile, files.OpReplaceFile, files.OpMoveFile, files.OpDeleteFile,
}

var sftpFileOperations = []string{
	files.OpListFiles, files.OpReadFile, files.OpSearchFiles, files.OpWriteFile,
	files.OpReplaceFile, files.OpMoveFile, files.OpDeleteFile,
}

// fileTargetManager reloads worker file tools after a host changes a target grant.
type fileTargetManager struct {
	targets *files.TargetApprovals
	reload  func(context.Context)
}

var _ web.FileEndpointRevoker = (*fileTargetManager)(nil)

// InspectTarget returns a canonical target proposal without reading credentials or contacting the server.
func (m *fileTargetManager) InspectTarget(ctx context.Context, instanceID string) (files.TargetProposal, error) {
	if m == nil || m.targets == nil {
		return files.TargetProposal{}, files.ErrTargetUnavailable
	}
	return m.targets.InspectTarget(ctx, instanceID)
}

// ApproveTarget saves an explicit decision for the current proposal and refreshes available worker tools.
func (m *fileTargetManager) ApproveTarget(ctx context.Context, instanceID string, decision files.TargetApprovalDecision) (files.TargetProposal, error) {
	if m == nil || m.targets == nil {
		return files.TargetProposal{}, files.ErrTargetUnavailable
	}
	proposal, err := m.targets.ApproveTarget(ctx, instanceID, decision)
	if err == nil && m.reload != nil {
		m.reload(ctx)
	}
	return proposal, err
}

// RevokeTarget removes the owner endpoint grant and synchronizes worker tools through the app reload.
func (m *fileTargetManager) RevokeTarget(ctx context.Context, instanceID string) error {
	if m == nil || m.targets == nil {
		return files.ErrTargetUnavailable
	}
	if err := m.targets.RevokeTarget(ctx, instanceID); err != nil {
		return err
	}
	if m.reload != nil {
		m.reload(ctx)
	}
	return nil
}

// Review adapts backend-neutral target state to the web owner's confirmation contract.
// A backend that can observe its peer identity reads it here; nothing is saved until approval.
func (m *fileTargetManager) Review(ctx context.Context, instanceID string) (web.FileEndpointReview, error) {
	proposal, err := m.InspectTarget(ctx, instanceID)
	if err != nil {
		return web.FileEndpointReview{}, err
	}
	host, port, err := displayEndpoint(proposal.Endpoint)
	if err != nil {
		return web.FileEndpointReview{}, err
	}
	peerIdentity, err := m.targets.ObservePeerIdentity(ctx, instanceID)
	if err != nil {
		return web.FileEndpointReview{}, err
	}
	return web.FileEndpointReview{
		ReviewID: proposal.ProposalID, Host: host, Port: port, Root: proposal.Root,
		ServerRoot: proposal.ServerRoot, PeerIdentity: peerIdentity,
		RequiresPeerIdentity:                proposal.RequiresPeerIdentityConfirmation,
		RequiresServerJail:                  proposal.RequiresServerRootConfirmation,
		NonAtomicMutations:                  proposal.NonAtomicMutations,
		SupportsCreateOnlyWrites:            proposal.SupportsCreateOnlyWrites,
		RequiresCreateOnlyWriteConfirmation: proposal.RequiresCreateOnlyWriteConfirmation,
		CreateOnlyWritesAccepted:            proposal.CreateOnlyWritesAccepted,
		Approved:                            proposal.Approved,
	}, nil
}

// Approve records only the exact reviewed endpoint and all policy-required explicit confirmations.
func (m *fileTargetManager) Approve(ctx context.Context, instanceID string, decision web.FileEndpointDecision) error {
	if m == nil || m.targets == nil || !decision.Approve || decision.AllowPrivateNetwork == nil {
		return files.ErrTargetDecisionRequired
	}
	proposal, err := m.InspectTarget(ctx, instanceID)
	if err != nil {
		return err
	}
	if proposal.ProposalID != decision.ReviewID {
		return files.ErrTargetUnapproved
	}
	confirmServerRoot := decision.ConfirmServerJail
	_, err = m.targets.ApproveTarget(ctx, instanceID, files.TargetApprovalDecision{
		ProposalID: decision.ReviewID, AllowPrivateNetwork: decision.AllowPrivateNetwork,
		ConfirmPeerIdentity: decision.ConfirmPeerIdentity, PeerIdentity: decision.PeerIdentity,
		ConfirmServerRoot:        &confirmServerRoot,
		AcceptNonAtomicMutations: decision.AcceptNonAtomicMutations,
		AcceptCreateOnlyWrites:   decision.AcceptCreateOnlyWrites,
	})
	if err == nil && m.reload != nil {
		m.reload(ctx)
	}
	return err
}

// sftpFilesTargetPolicy adds the app's separate exclusive-create opt-in to the transport target facts.
type sftpFilesTargetPolicy struct{}

// webDAVFilesTargetPolicy declares the backend's conditional create-only write support.
type webDAVFilesTargetPolicy struct{}

// InspectTarget returns WebDAV's approved target and its conditional create-only capability.
func (webDAVFilesTargetPolicy) InspectTarget(settings map[string]any) (files.TargetSpec, error) {
	spec, err := (filesdav.TargetPolicy{}).InspectTarget(settings)
	if err != nil {
		return files.TargetSpec{}, err
	}
	spec.SupportsCreateOnlyWrites = true
	return spec, nil
}

// RequiresPeerIdentityConfirmation preserves WebDAV's absence of a separately pinned peer key.
func (webDAVFilesTargetPolicy) RequiresPeerIdentityConfirmation() bool {
	return (filesdav.TargetPolicy{}).RequiresPeerIdentityConfirmation()
}

// RequiresServerRootConfirmation preserves WebDAV's application-enforced collection boundary.
func (webDAVFilesTargetPolicy) RequiresServerRootConfirmation() bool {
	return (filesdav.TargetPolicy{}).RequiresServerRootConfirmation()
}

// InspectTarget returns SFTP target facts and declares the separately gated create-only capability.
func (sftpFilesTargetPolicy) InspectTarget(settings map[string]any) (files.TargetSpec, error) {
	spec, err := (filesftp.TargetPolicy{}).InspectTarget(settings)
	if err != nil {
		return files.TargetSpec{}, err
	}
	spec.SupportsCreateOnlyWrites = true
	spec.RequiresCreateOnlyWriteConfirmation = true
	return spec, nil
}

// RequiresPeerIdentityConfirmation preserves the transport's host-key confirmation requirement.
func (sftpFilesTargetPolicy) RequiresPeerIdentityConfirmation() bool {
	return (filesftp.TargetPolicy{}).RequiresPeerIdentityConfirmation()
}

// RequiresServerRootConfirmation preserves the transport's jail confirmation requirement.
func (sftpFilesTargetPolicy) RequiresServerRootConfirmation() bool {
	return (filesftp.TargetPolicy{}).RequiresServerRootConfirmation()
}

// observeSFTPPeer reads an SFTP server's current host-key fingerprint. Tests replace it to avoid network access.
var observeSFTPPeer = func(ctx context.Context, endpoint string, allowPrivate bool) (string, error) {
	return (filesftp.TargetPolicy{}).ObservePeerIdentity(ctx, endpoint, allowPrivate)
}

// ObservePeerIdentity reads the current SFTP host key for the owner's review. It saves nothing.
func (sftpFilesTargetPolicy) ObservePeerIdentity(ctx context.Context, endpoint string, allowPrivate bool) (string, error) {
	return observeSFTPPeer(ctx, endpoint, allowPrivate)
}

// PinPeerIdentity saves one owner-confirmed SFTP host-key fingerprint in the account settings.
func (sftpFilesTargetPolicy) PinPeerIdentity(settings map[string]any, identity string) (map[string]any, error) {
	return (filesftp.TargetPolicy{}).PinPeerIdentity(settings, identity)
}

// registerRemoteFileBackends adds the host-owned wrappers and their fixed operation sets.
func registerRemoteFileBackends(registry *files.BackendRegistry) error {
	if err := registry.RegisterOperations("webdav", remoteFileOperations, webDAVFilesTargetPolicy{}, newWebDAVFilesBackend); err != nil {
		return err
	}
	if err := registry.RegisterOperations("sftp", sftpFileOperations, sftpFilesTargetPolicy{}, newSFTPFilesBackend); err != nil {
		return err
	}
	return nil
}

// newWebDAVFilesBackend builds a one-call client solely from the stored target grant.
func newWebDAVFilesBackend(_ context.Context, config files.BackendConfig) (files.Backend, error) {
	target := config.TargetApproval
	if target == nil {
		return nil, files.ErrTargetUnapproved
	}
	parsed, err := url.Parse(target.Endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, files.ErrTargetUnapproved
	}
	port, err := strconv.ParseUint(parsed.Port(), 10, 16)
	if err != nil || port == 0 {
		return nil, files.ErrTargetUnapproved
	}
	client, err := httpegress.NewWithOptions([]httpegress.Destination{{
		Hostname: parsed.Hostname(), Port: uint16(port),
	}}, httpegress.Options{AllowPrivate: target.AllowPrivateNetwork})
	if err != nil {
		return nil, files.ErrTargetUnapproved
	}
	password := []byte(config.Secrets["password"])
	backend, err := filesdav.New(client, target.Endpoint+target.Root, filesdav.Credentials{
		Username: settingString(config.Settings, "username"), Password: password,
	})
	clear(password)
	if err != nil {
		return nil, files.ErrBackendUnavailable
	}
	wrapped, err := filesdav.NewFilesBackend(config.InstanceID, backend)
	if err != nil {
		_ = backend.Close()
		return nil, files.ErrBackendUnavailable
	}
	return wrapped, nil
}

// newSFTPFilesBackend builds a wrapper with only the mutation capabilities in the stored target grant.
func newSFTPFilesBackend(ctx context.Context, config files.BackendConfig) (files.Backend, error) {
	target := config.TargetApproval
	if target == nil || !target.ServerRootConfirmed {
		return nil, files.ErrTargetUnapproved
	}
	host, portText, err := net.SplitHostPort(target.Endpoint)
	if err != nil {
		return nil, files.ErrTargetUnapproved
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return nil, files.ErrTargetUnapproved
	}
	serverRoot, err := filesftp.ConfirmServerEnforcedAccountRoot(host, uint16(port), target.ServerRoot)
	if err != nil {
		return nil, files.ErrTargetUnapproved
	}
	approval, err := filesftp.ApproveEndpoint(host, uint16(port), target.Root,
		target.HostKeyPin, target.AllowPrivateNetwork, serverRoot)
	if err != nil {
		return nil, files.ErrTargetUnapproved
	}
	username := settingString(config.Settings, "username")
	password := []byte(config.Secrets["password"])
	var passwordMu sync.Mutex
	credentialProvider := func(ctx context.Context) (filesftp.Credential, error) {
		if ctx == nil || ctx.Err() != nil {
			return filesftp.Credential{}, errors.New("SFTP credential request canceled")
		}
		passwordMu.Lock()
		defer passwordMu.Unlock()
		if len(password) == 0 {
			return filesftp.Credential{}, files.ErrBackendUnavailable
		}
		return filesftp.Credential{Username: username, Password: append([]byte(nil), password...)}, nil
	}
	cleanup := func() {
		passwordMu.Lock()
		clear(password)
		password = nil
		passwordMu.Unlock()
	}
	var approved filesftp.ApprovedEndpoint
	if target.CreateOnlyWritesAccepted {
		createApproval, err := filesftp.ConfirmServerExclusiveCreate(approval)
		if err != nil {
			cleanup()
			return nil, files.ErrTargetUnapproved
		}
		approved, err = filesftp.NewApprovedEndpointWithExclusiveCreateAndCleanup(
			approval, createApproval, credentialProvider, cleanup,
		)
	} else {
		approved, err = filesftp.NewApprovedEndpointWithCleanup(approval, credentialProvider, cleanup)
	}
	if err != nil {
		cleanup()
		return nil, files.ErrTargetUnapproved
	}
	factory, err := filesftp.NewBackendFactory(map[string]filesftp.ApprovedEndpoint{
		config.InstanceID: approved,
	})
	if err != nil {
		return nil, files.ErrTargetUnapproved
	}
	backend, err := factory(ctx, config)
	if err != nil {
		return nil, files.ErrTargetUnapproved
	}
	return backend, nil
}

// settingString reads a non-secret host-owned plugin setting without coercion.
func settingString(settings map[string]any, name string) string {
	value, _ := settings[name].(string)
	return value
}

// displayEndpoint splits the canonical target into the safe host and port shown by the owner UI.
func displayEndpoint(endpoint string) (string, int, error) {
	if strings.Contains(endpoint, "://") {
		parsed, err := url.Parse(endpoint)
		if err != nil || parsed.Scheme != "https" {
			return "", 0, files.ErrTargetUnapproved
		}
		port, err := strconv.Atoi(parsed.Port())
		if err != nil || port < 1 || port > 65535 {
			return "", 0, files.ErrTargetUnapproved
		}
		return parsed.Hostname(), port, nil
	}
	host, portText, err := net.SplitHostPort(endpoint)
	if err != nil {
		return "", 0, files.ErrTargetUnapproved
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, files.ErrTargetUnapproved
	}
	return host, port, nil
}
