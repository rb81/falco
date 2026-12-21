// This file tests trust-on-first-use peer identity: read for review, saved only on confirmation, and fail-closed.
package files

import (
	"context"
	"errors"
	"testing"

	"falco/internal/plugins"
)

const (
	peerFingerprintA = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	peerFingerprintB = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
)

const remotePeerPlugin = `/*
---
id: test-peer-files
name: Test peer files
version: 1.0.0
adapter: files
backend: test-peer
purpose: Test trust-on-first-use target approval.
permissions:
  helpers: []
settings:
  - name: endpoint
    label: Endpoint
    type: string
    required: true
  - name: root
    label: Root
    type: string
    required: true
  - name: peer_pin
    label: Saved identity
    type: string
    required: false
---
*/
export default {};
`

// peerTestPolicy observes a fixed identity and saves a confirmed one under the peer_pin setting.
type peerTestPolicy struct {
	observed   string
	observeErr error
	observes   *int
}

// InspectTarget reads the endpoint, root and optional saved identity without contacting anything.
func (p peerTestPolicy) InspectTarget(settings map[string]any) (TargetSpec, error) {
	endpoint, eok := settings["endpoint"].(string)
	root, rok := settings["root"].(string)
	if !eok || !rok || endpoint == "" || root == "" {
		return TargetSpec{}, ErrTargetUnapproved
	}
	pin, _ := settings["peer_pin"].(string)
	return TargetSpec{Endpoint: endpoint, Root: root, ServerRoot: "/account", HostKeyPin: pin}, nil
}

// RequiresServerRootConfirmation requires an explicit server-boundary choice.
func (peerTestPolicy) RequiresServerRootConfirmation() bool { return true }

// RequiresPeerIdentityConfirmation requires the owner to confirm the identity.
func (peerTestPolicy) RequiresPeerIdentityConfirmation() bool { return true }

// ObservePeerIdentity returns the configured identity and counts observations.
func (p peerTestPolicy) ObservePeerIdentity(context.Context, string, bool) (string, error) {
	if p.observes != nil {
		*p.observes++
	}
	return p.observed, p.observeErr
}

// PinPeerIdentity returns a copy of the settings with the confirmed identity saved.
func (peerTestPolicy) PinPeerIdentity(settings map[string]any, identity string) (map[string]any, error) {
	pinned := map[string]any{}
	for key, value := range settings {
		pinned[key] = value
	}
	pinned["peer_pin"] = identity
	return pinned, nil
}

// newPeerTestTargets installs an account with the given settings and a policy that observes a fixed identity.
func newPeerTestTargets(t *testing.T, policy peerTestPolicy, settings map[string]any) (*TargetApprovals, *plugins.Store, string) {
	t.Helper()
	ctx := context.Background()
	db, store, _ := newTestStores(t)
	plugin, err := store.InstallBuiltIn(ctx, remotePeerPlugin)
	if err != nil {
		t.Fatal(err)
	}
	instanceID := "peer-instance"
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: instanceID, PluginID: plugin.ID, PluginVersion: plugin.Version,
		Name: "Peer", Enabled: true, Deletable: true, ApprovePermissions: true,
		Access: "full", Settings: settings,
	}); err != nil {
		t.Fatal(err)
	}
	backends := NewBackendRegistry()
	if err := backends.RegisterOperations("test-peer", []string{OpListFiles}, policy,
		func(context.Context, BackendConfig) (Backend, error) { return targetTestBackend{}, nil }); err != nil {
		t.Fatal(err)
	}
	return NewTargetApprovals(db, store, backends), store, instanceID
}

// peerSettings returns an unpinned or pinned account with a reachable-looking endpoint.
func peerSettings(pin string) map[string]any {
	settings := map[string]any{"endpoint": "peer.example:22", "root": "/account/docs"}
	if pin != "" {
		settings["peer_pin"] = pin
	}
	return settings
}

// peerDecision confirms one identity for the current review.
func peerDecision(proposalID, identity string) TargetApprovalDecision {
	allow := false
	confirm := true
	return TargetApprovalDecision{
		ProposalID: proposalID, AllowPrivateNetwork: &allow, ConfirmPeerIdentity: true,
		PeerIdentity: identity, ConfirmServerRoot: &confirm,
	}
}

// savedPin reads the identity stored in the account settings.
func savedPin(t *testing.T, store *plugins.Store, instanceID string) any {
	t.Helper()
	inst, err := store.GetInstance(context.Background(), instanceID)
	if err != nil {
		t.Fatal(err)
	}
	return inst.Settings["peer_pin"]
}

// TestPeerIdentityIsReadForReviewButSavedOnlyOnConfirmation checks a first review saves nothing and confirmation pins.
func TestPeerIdentityIsReadForReviewButSavedOnlyOnConfirmation(t *testing.T) {
	ctx := context.Background()
	observes := 0
	targets, store, instanceID := newPeerTestTargets(t, peerTestPolicy{observed: peerFingerprintA, observes: &observes}, peerSettings(""))
	proposal, err := targets.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := targets.ObservePeerIdentity(ctx, instanceID)
	if err != nil || identity != peerFingerprintA {
		t.Fatalf("ObservePeerIdentity() = %q, %v; want %q", identity, err, peerFingerprintA)
	}
	if savedPin(t, store, instanceID) != nil {
		t.Fatal("reviewing an endpoint saved a host identity")
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{ProposalID: proposal.ProposalID}); !errors.Is(err, ErrTargetDecisionRequired) {
		t.Fatalf("approval without a confirmed identity = %v", err)
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, peerDecision(proposal.ProposalID, peerFingerprintB)); !errors.Is(err, ErrTargetUnapproved) {
		t.Fatalf("approval with a different typed identity = %v", err)
	}
	if savedPin(t, store, instanceID) != nil {
		t.Fatal("rejected approval saved a host identity")
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, peerDecision(proposal.ProposalID, peerFingerprintA)); err != nil {
		t.Fatalf("confirmed approval = %v", err)
	}
	if savedPin(t, store, instanceID) != peerFingerprintA {
		t.Fatalf("confirmed identity saved as %v", savedPin(t, store, instanceID))
	}
	inst, err := store.GetInstance(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := targets.ApprovedTarget(ctx, inst, plugin)
	if err != nil || approval.HostKeyPin != peerFingerprintA {
		t.Fatalf("approved target = %#v, %v; want the confirmed identity", approval, err)
	}
	if observes < 3 {
		t.Fatalf("approval did not read the live identity, observations = %d", observes)
	}
}

// TestChangedPeerIdentityFailsClosedAgainstSavedPin refuses a changed server key and a manual value that differs.
func TestChangedPeerIdentityFailsClosedAgainstSavedPin(t *testing.T) {
	ctx := context.Background()
	targets, store, instanceID := newPeerTestTargets(t, peerTestPolicy{observed: peerFingerprintB}, peerSettings(peerFingerprintA))
	proposal, err := targets.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := targets.ObservePeerIdentity(ctx, instanceID); !errors.Is(err, ErrPeerIdentityMismatch) {
		t.Fatalf("changed key review = %v, want ErrPeerIdentityMismatch", err)
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, peerDecision(proposal.ProposalID, peerFingerprintB)); !errors.Is(err, ErrPeerIdentityMismatch) {
		t.Fatalf("changed key approval = %v, want ErrPeerIdentityMismatch", err)
	}
	if savedPin(t, store, instanceID) != peerFingerprintA {
		t.Fatalf("changed key replaced the saved pin: %v", savedPin(t, store, instanceID))
	}

	matching, store, instanceID := newPeerTestTargets(t, peerTestPolicy{observed: peerFingerprintA}, peerSettings(peerFingerprintA))
	proposal, err = matching.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := matching.ApproveTarget(ctx, instanceID, peerDecision(proposal.ProposalID, peerFingerprintB)); !errors.Is(err, ErrTargetUnapproved) {
		t.Fatalf("manual identity that differs from the live key = %v, want ErrTargetUnapproved", err)
	}
	if _, err := matching.ApproveTarget(ctx, instanceID, peerDecision(proposal.ProposalID, peerFingerprintA)); err != nil {
		t.Fatalf("matching saved pin approval = %v", err)
	}
	if savedPin(t, store, instanceID) != peerFingerprintA {
		t.Fatal("matching approval changed the saved pin")
	}
}

// TestPeerObservationFailuresSaveNothing keeps the account unpinned when the server cannot be read.
func TestPeerObservationFailuresSaveNothing(t *testing.T) {
	ctx := context.Background()
	targets, store, instanceID := newPeerTestTargets(t, peerTestPolicy{observeErr: ErrPeerTimeout}, peerSettings(""))
	proposal, err := targets.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := targets.ObservePeerIdentity(ctx, instanceID); !errors.Is(err, ErrPeerTimeout) || !IsPeerFailure(err) {
		t.Fatalf("review with a timed-out server = %v", err)
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, peerDecision(proposal.ProposalID, peerFingerprintA)); !errors.Is(err, ErrPeerTimeout) {
		t.Fatalf("approval with a timed-out server = %v", err)
	}
	if savedPin(t, store, instanceID) != nil {
		t.Fatal("a failed observation saved a host identity")
	}
}

// TestPeerIdentityIsRejectedWithoutAnObservingPolicy refuses an identity for a backend that cannot read one.
func TestPeerIdentityIsRejectedWithoutAnObservingPolicy(t *testing.T) {
	ctx := context.Background()
	targets, _, _, _, instanceID := newTargetTestClient(t, false, nil, false)
	proposal, err := targets.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	allow := false
	_, err = targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &allow, PeerIdentity: peerFingerprintA,
	})
	if !errors.Is(err, ErrTargetUnapproved) {
		t.Fatalf("identity without an observing backend = %v, want ErrTargetUnapproved", err)
	}
}
