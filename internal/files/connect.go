// This file lets the owner try file-account settings before saving them, and turns a saved account into a usable connection.
package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"unicode/utf8"

	"falco/internal/plugins"
)

// connectionTestInstanceID names the throwaway backend used to try settings. It is never stored.
const connectionTestInstanceID = "connection-test"

// ErrInvalidSettings means the typed settings do not satisfy the plugin's declared schema.
var ErrInvalidSettings = errors.New("files: invalid account settings")

// SettingError is a plain-language reason one typed setting was refused. Backends return it from
// InspectTarget so the owner is told what to fix. It never carries secrets or server text.
type SettingError struct{ Msg string }

// Error returns the owner-facing reason.
func (e *SettingError) Error() string { return e.Msg }

// IdentityRequiredError means the server presented an identity (an SFTP host-key fingerprint) that the owner
// has not confirmed yet. Nothing was saved. The owner confirms Identity, then repeats the request with it.
type IdentityRequiredError struct {
	Endpoint           string
	Identity           string
	NonAtomicMutations bool
}

// Error returns a fixed message.
func (e *IdentityRequiredError) Error() string {
	return "files: the server's identity needs confirmation"
}

// HostPort splits the canonical endpoint into the host and port shown to the owner.
func (e *IdentityRequiredError) HostPort() (string, int) {
	endpoint := e.Endpoint
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		endpoint = u.Host
	}
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		return endpoint, 0
	}
	n, _ := strconv.Atoi(port)
	return host, n
}

// ConnectionTest is one set of settings the owner typed. Nothing in it is saved by testing.
type ConnectionTest struct {
	Plugin plugins.Plugin
	// AccountID names an existing account being edited. Its stored secrets fill any secret left empty,
	// and its saved host-key pin is kept only while the server address is unchanged.
	AccountID string
	// Settings holds every declared setting, secrets included.
	Settings map[string]any
	// Identity is the server identity the owner confirmed, if one was asked for.
	Identity string
}

// TestConnection tries typed settings against the server without saving anything. It validates the settings,
// reads the server's identity, requires the owner's confirmation of a new identity, connects with a throwaway
// backend and lists the root once. Private-network addresses are allowed because the owner typed the address.
func (c *Client) TestConnection(ctx context.Context, in ConnectionTest) error {
	if c == nil || c.plugins == nil || c.backends == nil || ctx == nil {
		return ErrUnsupported
	}
	plugin := in.Plugin
	backendName := plugin.Meta.Backend
	policy, ok := c.backends.TargetPolicy(backendName)
	if plugin.Adapter != Adapter || !ok || !c.backends.supports(backendName, OpListFiles) {
		return ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	nonSecret, secrets := map[string]any{}, map[string]string{}
	stored := map[string]string{}
	var storedSettings map[string]any
	if in.AccountID != "" {
		inst, err := c.instance(ctx, in.AccountID)
		if err != nil || inst.PluginID != plugin.ID {
			return ErrUnsupported
		}
		storedSettings = inst.Settings
		if call, _, err := c.plugins.RuntimeConfig(ctx, in.AccountID); err == nil {
			stored = call.Secrets
		}
	}
	merged := map[string]any{}
	for _, setting := range plugin.Meta.Settings {
		value, present := in.Settings[setting.Name]
		if setting.Type == "secret" {
			text, _ := value.(string)
			if !present || text == "" {
				text = stored[setting.Name]
			}
			if text != "" {
				secrets[setting.Name] = text
				merged[setting.Name] = text
			}
			continue
		}
		if present {
			nonSecret[setting.Name] = value
			merged[setting.Name] = value
		}
	}
	if err := plugin.Meta.ValidateSettings(merged); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidSettings, err)
	}

	spec, err := policy.InspectTarget(cloneAnyMap(nonSecret))
	var reason *SettingError
	if errors.As(err, &reason) {
		return fmt.Errorf("%w: %w", ErrInvalidSettings, reason)
	}
	if err != nil || !validTargetSpec(spec) {
		return fmt.Errorf("%w: the address or folder is not valid", ErrInvalidSettings)
	}
	pinner, _ := policy.(PeerIdentityPinner)
	// A saved pin applies only while the server address is the same one it was confirmed for.
	if pinner != nil && storedSettings != nil {
		if old, err := policy.InspectTarget(cloneAnyMap(storedSettings)); err == nil &&
			old.Endpoint == spec.Endpoint && old.HostKeyPin != "" {
			if nonSecret, err = pinner.PinPeerIdentity(nonSecret, old.HostKeyPin); err != nil {
				return ErrTargetUnapproved
			}
			spec.HostKeyPin = old.HostKeyPin
		}
	}
	identity, err := observePeerIdentity(ctx, policy, spec, true)
	if err != nil {
		return err
	}
	if policy.RequiresPeerIdentityConfirmation() && spec.HostKeyPin == "" {
		if identity == "" || in.Identity != identity {
			return &IdentityRequiredError{Endpoint: spec.Endpoint, Identity: identity, NonAtomicMutations: spec.NonAtomicMutations}
		}
		if pinner == nil {
			return ErrTargetUnapproved
		}
		if nonSecret, err = pinner.PinPeerIdentity(nonSecret, identity); err != nil {
			return ErrTargetUnapproved
		}
		spec.HostKeyPin = identity
	}

	approval := TargetApproval{
		InstanceID: connectionTestInstanceID, Backend: backendName, PluginDigest: plugin.Digest,
		Endpoint: spec.Endpoint, Root: spec.Root, ServerRoot: spec.ServerRoot, HostKeyPin: spec.HostKeyPin,
		AllowPrivateNetwork:                 true,
		PeerIdentityConfirmed:               policy.RequiresPeerIdentityConfirmation(),
		ServerRootConfirmed:                 policy.RequiresServerRootConfirmation(),
		NonAtomicMutationsAccepted:          spec.NonAtomicMutations,
		SupportsCreateOnlyWrites:            spec.SupportsCreateOnlyWrites,
		RequiresCreateOnlyWriteConfirmation: spec.RequiresCreateOnlyWriteConfirmation,
	}
	backend, err := c.backends.Resolve(ctx, backendName, BackendConfig{
		InstanceID: connectionTestInstanceID, PluginDigest: plugin.Digest,
		Settings: nonSecret, Secrets: secrets, TargetApproval: &approval,
	})
	if err != nil {
		return ErrBackendUnavailable
	}
	if scoped, ok := backend.(CallScopedBackend); ok {
		defer scoped.Close()
	}
	return c.listRoot(ctx, backend, connectionTestInstanceID)
}

// listRoot runs the backend's own connection check, or one root listing with a one-entry limit.
func (c *Client) listRoot(ctx context.Context, backend Backend, instanceID string) error {
	if checker, ok := backend.(ConnectionChecker); ok {
		if err := checker.Check(ctx, instanceID); err != nil {
			return err
		}
		return ctx.Err()
	}
	raw, err := backend.Execute(ctx, BackendRequest{
		InstanceID: instanceID, Operation: OpListFiles, Arguments: json.RawMessage(`{"limit":1}`),
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if IsPeerFailure(err) {
			return err
		}
		return ErrBackendOperation
	}
	if len(raw) == 0 || len(raw) > MaxPluginReplyBytes || !utf8.Valid(raw) {
		return ErrMalformedOutput
	}
	_, _, err = decodeListOutput(raw, 1)
	return err
}

// ConnectTarget records the owner's approval of a saved account's server. The owner chose these settings
// and (for a server that presents an identity) confirmed it, so every choice the older review asked for is
// made here: private addresses are allowed, the account-root and non-atomic-edit facts are acknowledged,
// and create-only writes stay off. The identity is read again and must match the confirmed one.
func (s *TargetApprovals) ConnectTarget(ctx context.Context, instanceID, confirmedIdentity string) error {
	inst, plugin, policy, spec, err := s.inspect(ctx, instanceID)
	if err != nil {
		return err
	}
	proposal, err := s.proposal(inst, plugin, policy, spec)
	if err != nil {
		return err
	}
	allowPrivate, serverRoot := true, policy.RequiresServerRootConfirmation()
	if confirmedIdentity == "" {
		// An unchanged account keeps its saved fingerprint, so there is nothing new to confirm.
		confirmedIdentity = spec.HostKeyPin
	}
	_, err = s.ApproveTarget(ctx, instanceID, TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &allowPrivate,
		ConfirmPeerIdentity: policy.RequiresPeerIdentityConfirmation(), PeerIdentity: confirmedIdentity,
		ConfirmServerRoot: &serverRoot, AcceptNonAtomicMutations: spec.NonAtomicMutations,
	})
	return err
}

// ClearPeerIdentity forgets a saved server identity so the next test asks the owner to confirm one again.
// It is used when the owner changes the server address. Backends without a saved identity do nothing.
func (s *TargetApprovals) ClearPeerIdentity(ctx context.Context, instanceID string) error {
	inst, _, policy, _, err := s.inspectLoose(ctx, instanceID)
	if err != nil {
		return err
	}
	pinner, ok := policy.(PeerIdentityPinner)
	if !ok {
		return nil
	}
	cleared, err := pinner.PinPeerIdentity(cloneAnyMap(inst.Settings), "")
	if err != nil {
		return err
	}
	raw, err := json.Marshal(cleared)
	if err != nil {
		return fmt.Errorf("encode file settings: %w", err)
	}
	release, err := s.plugins.AcquireAuthorizationChange(ctx, instanceID)
	if err != nil {
		return err
	}
	defer release()
	_, err = s.db.ExecContext(ctx, `UPDATE plugin_instances SET settings_json = ? WHERE id = ?`, string(raw), instanceID)
	return err
}

// inspectLoose loads an instance and its backend policy without requiring the saved target to be valid.
func (s *TargetApprovals) inspectLoose(ctx context.Context, instanceID string) (plugins.Instance, plugins.Plugin, TargetPolicy, TargetSpec, error) {
	if s == nil || s.db == nil || s.plugins == nil || s.backends == nil || instanceID == "" {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnavailable
	}
	inst, err := s.plugins.GetInstance(ctx, instanceID)
	if err != nil {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnavailable
	}
	plugin, err := s.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil || plugin.Adapter != Adapter {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnavailable
	}
	policy, ok := s.backends.TargetPolicy(plugin.Meta.Backend)
	if !ok {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnavailable
	}
	return inst, plugin, policy, TargetSpec{}, nil
}
