// This file stores host-approved remote file targets and rechecks them before use.
package files

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"falco/internal/plugins"
)

const (
	targetReviewTTL  = 5 * time.Minute
	maxTargetReviews = 1024
)

var (
	// ErrTargetUnavailable means a files backend has no registered host target policy.
	ErrTargetUnavailable = errors.New("files: target approval is unavailable")
	// ErrTargetUnapproved means no current target grant matches this instance configuration.
	ErrTargetUnapproved = errors.New("files: remote target is not approved")
	// ErrTargetDecisionRequired means an explicit network or server-root choice is missing.
	ErrTargetDecisionRequired = errors.New("files: explicit target approval choice is required")
	// ErrPeerUnreachable means the remote server could not be reached or did not complete setup.
	ErrPeerUnreachable = errors.New("files: remote server could not be reached")
	// ErrPeerTimeout means the remote server did not answer within the fixed time limit.
	ErrPeerTimeout = errors.New("files: remote server did not answer in time")
	// ErrPeerAuthFailed means the remote server rejected the account login.
	ErrPeerAuthFailed = errors.New("files: remote server rejected the login")
	// ErrPeerUnsupported means the remote server requires settings this backend does not support.
	ErrPeerUnsupported = errors.New("files: remote server uses unsupported settings")
	// ErrPeerNotAllowed means the remote address is not approved for this account.
	ErrPeerNotAllowed = errors.New("files: remote server address is not allowed")
	// ErrPeerIdentityMismatch means the server's identity differs from the saved fingerprint.
	ErrPeerIdentityMismatch = errors.New("files: remote server identity does not match the saved fingerprint")
	// ErrPeerNotFound means the server answered but the configured folder does not exist there.
	ErrPeerNotFound = errors.New("files: remote folder was not found")
	// ErrPeerBadResponse means the server answered in a way this backend cannot use.
	ErrPeerBadResponse = errors.New("files: remote server gave an unusable answer")
)

// PeerStatusError is a bad-response failure that carries the server's numeric HTTP status and nothing else.
type PeerStatusError struct{ Code int }

// Error returns a bounded message holding only the status code.
func (e *PeerStatusError) Error() string {
	return fmt.Sprintf("%s: HTTP %d", ErrPeerBadResponse, e.Code)
}

// Is makes a PeerStatusError match ErrPeerBadResponse.
func (e *PeerStatusError) Is(target error) bool { return target == ErrPeerBadResponse }

// IsPeerFailure reports whether err is one of the fixed remote-server categories that are safe to show the owner.
func IsPeerFailure(err error) bool {
	for _, category := range []error{
		ErrPeerUnreachable, ErrPeerTimeout, ErrPeerAuthFailed,
		ErrPeerUnsupported, ErrPeerNotAllowed, ErrPeerIdentityMismatch,
		ErrPeerNotFound, ErrPeerBadResponse,
	} {
		if errors.Is(err, category) {
			return true
		}
	}
	return false
}

// TargetSpec is the canonical, non-secret target supplied by one registered backend policy.
type TargetSpec struct {
	Endpoint                            string
	Root                                string
	ServerRoot                          string
	HostKeyPin                          string
	NonAtomicMutations                  bool
	SupportsCreateOnlyWrites            bool
	RequiresCreateOnlyWriteConfirmation bool
}

// TargetPolicy interprets only the selected backend's declared non-secret settings.
type TargetPolicy interface {
	InspectTarget(settings map[string]any) (TargetSpec, error)
	RequiresPeerIdentityConfirmation() bool
	RequiresServerRootConfirmation() bool
}

// TargetApproval is the persisted host approval bound to an instance and plugin digest.
type TargetApproval struct {
	InstanceID                          string
	Backend                             string
	PluginDigest                        [sha256.Size]byte
	Endpoint                            string
	Root                                string
	ServerRoot                          string
	HostKeyPin                          string
	AllowPrivateNetwork                 bool
	PeerIdentityConfirmed               bool
	ServerRootConfirmed                 bool
	NonAtomicMutationsAccepted          bool
	SupportsCreateOnlyWrites            bool
	RequiresCreateOnlyWriteConfirmation bool
	CreateOnlyWritesAccepted            bool
}

// TargetProposal is safe for a host settings interface to display before approval.
type TargetProposal struct {
	InstanceID                          string
	Backend                             string
	PluginDigest                        string
	Endpoint                            string
	Root                                string
	ServerRoot                          string
	HostKeyPin                          string
	ProposalID                          string
	SupportedOperations                 []string
	Approved                            bool
	RequiresPrivateNetworkChoice        bool
	RequiresPeerIdentityConfirmation    bool
	RequiresServerRootConfirmation      bool
	NonAtomicMutations                  bool
	SupportsCreateOnlyWrites            bool
	RequiresCreateOnlyWriteConfirmation bool
	CreateOnlyWritesAccepted            bool
}

// TargetApprovalDecision contains explicit choices for one inspected proposal.
type TargetApprovalDecision struct {
	ProposalID               string
	AllowPrivateNetwork      *bool
	ConfirmPeerIdentity      bool
	PeerIdentity             string
	ConfirmServerRoot        *bool
	AcceptNonAtomicMutations bool
	AcceptCreateOnlyWrites   bool
}

// PeerIdentityObserver is an optional TargetPolicy extension. It reads the server's current identity
// without saving anything. The endpoint is the canonical host:port from TargetSpec.
type PeerIdentityObserver interface {
	ObservePeerIdentity(ctx context.Context, endpoint string, allowPrivate bool) (string, error)
}

// PeerIdentityPinner is an optional TargetPolicy extension. It returns a copy of the
// instance settings with a confirmed peer identity saved, so the approval can store it.
type PeerIdentityPinner interface {
	PinPeerIdentity(settings map[string]any, identity string) (map[string]any, error)
}

// TargetApprovalManager is the backend-neutral interface for host settings code.
type TargetApprovalManager interface {
	InspectTarget(context.Context, string) (TargetProposal, error)
	ApproveTarget(context.Context, string, TargetApprovalDecision) (TargetProposal, error)
	RevokeTarget(context.Context, string) error
}

// TargetApprovals validates and stores endpoint grants for registered target backends.
type TargetApprovals struct {
	db         *sql.DB
	plugins    *plugins.Store
	backends   *BackendRegistry
	mu         sync.Mutex
	reviews    map[string]targetReview
	byInstance map[string]string
}

type targetReview struct {
	fingerprint string
	expires     time.Time
}

// NewTargetApprovals creates the host target-approval service.
func NewTargetApprovals(db *sql.DB, store *plugins.Store, backends *BackendRegistry) *TargetApprovals {
	return &TargetApprovals{
		db: db, plugins: store, backends: backends,
		reviews: make(map[string]targetReview), byInstance: make(map[string]string),
	}
}

// InspectTarget returns the canonical proposal for an instance without reading secrets or making a request.
func (s *TargetApprovals) InspectTarget(ctx context.Context, instanceID string) (TargetProposal, error) {
	inst, plugin, policy, spec, err := s.inspect(ctx, instanceID)
	if err != nil {
		return TargetProposal{}, err
	}
	proposal, err := s.proposal(inst, plugin, policy, spec)
	if err != nil {
		return TargetProposal{}, err
	}
	if approval, err := s.ApprovedTarget(ctx, inst, plugin); err == nil {
		proposal.Approved = true
		proposal.CreateOnlyWritesAccepted = approval.CreateOnlyWritesAccepted
	}
	return proposal, nil
}

// ApproveTarget records explicit target and mutation-risk decisions for the exact current proposal.
func (s *TargetApprovals) ApproveTarget(ctx context.Context, instanceID string, decision TargetApprovalDecision) (TargetProposal, error) {
	inst, plugin, policy, spec, err := s.inspect(ctx, instanceID)
	if err != nil {
		return TargetProposal{}, err
	}
	if !inst.Enabled || inst.ApprovedDigest != plugin.Digest {
		return TargetProposal{}, ErrTargetUnapproved
	}
	proposal, err := s.proposal(inst, plugin, policy, spec)
	if err != nil {
		return TargetProposal{}, err
	}
	if decision.ProposalID == "" || decision.ProposalID != proposal.ProposalID ||
		decision.AllowPrivateNetwork == nil {
		return TargetProposal{}, ErrTargetDecisionRequired
	}
	if spec.NonAtomicMutations && !decision.AcceptNonAtomicMutations {
		return TargetProposal{}, ErrTargetDecisionRequired
	}
	if !spec.NonAtomicMutations && decision.AcceptNonAtomicMutations {
		return TargetProposal{}, ErrTargetUnapproved
	}
	if decision.AcceptCreateOnlyWrites &&
		(!spec.SupportsCreateOnlyWrites || !spec.RequiresCreateOnlyWriteConfirmation) {
		return TargetProposal{}, ErrTargetUnapproved
	}
	if policy.RequiresPeerIdentityConfirmation() && !decision.ConfirmPeerIdentity {
		return TargetProposal{}, ErrTargetDecisionRequired
	}
	if !policy.RequiresPeerIdentityConfirmation() && decision.ConfirmPeerIdentity {
		return TargetProposal{}, ErrTargetUnapproved
	}
	confirmed := false
	if policy.RequiresServerRootConfirmation() {
		if decision.ConfirmServerRoot == nil || !*decision.ConfirmServerRoot {
			return TargetProposal{}, ErrTargetDecisionRequired
		}
		confirmed = true
	} else if decision.ConfirmServerRoot != nil && *decision.ConfirmServerRoot {
		return TargetProposal{}, ErrTargetUnapproved
	}
	// The identity is read live and must equal the owner's confirmed value. A saved pin must also match.
	identity, err := observePeerIdentity(ctx, policy, spec, *decision.AllowPrivateNetwork)
	if err != nil {
		return TargetProposal{}, err
	}
	if policy.RequiresPeerIdentityConfirmation() && decision.PeerIdentity == "" {
		return TargetProposal{}, ErrTargetDecisionRequired
	}
	if decision.PeerIdentity != identity {
		return TargetProposal{}, ErrTargetUnapproved
	}
	approval := TargetApproval{
		InstanceID: inst.ID, Backend: plugin.Meta.Backend, PluginDigest: plugin.Digest,
		Endpoint: spec.Endpoint, Root: spec.Root, ServerRoot: spec.ServerRoot,
		HostKeyPin: identity, AllowPrivateNetwork: *decision.AllowPrivateNetwork,
		PeerIdentityConfirmed: decision.ConfirmPeerIdentity, ServerRootConfirmed: confirmed,
		NonAtomicMutationsAccepted:          decision.AcceptNonAtomicMutations,
		SupportsCreateOnlyWrites:            spec.SupportsCreateOnlyWrites,
		RequiresCreateOnlyWriteConfirmation: spec.RequiresCreateOnlyWriteConfirmation,
		CreateOnlyWritesAccepted:            decision.AcceptCreateOnlyWrites,
	}
	if err := validateTargetApproval(approval, policy, spec.NonAtomicMutations,
		spec.SupportsCreateOnlyWrites, spec.RequiresCreateOnlyWriteConfirmation); err != nil {
		return TargetProposal{}, err
	}
	releaseInstance, err := s.plugins.AcquireAuthorizationChange(ctx, instanceID)
	if err != nil {
		return TargetProposal{}, ErrTargetUnapproved
	}
	defer releaseInstance()
	s.mu.Lock()
	defer s.mu.Unlock()
	reviewID := s.byInstance[instanceID]
	review, reviewExists := s.reviews[reviewID]
	if !reviewExists || reviewID != decision.ProposalID ||
		review.fingerprint != targetFingerprint(inst, plugin, spec) ||
		!time.Now().Before(review.expires) {
		return TargetProposal{}, ErrTargetUnapproved
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TargetProposal{}, fmt.Errorf("begin files target approval: %w", err)
	}
	defer tx.Rollback()
	var currentPluginID, currentPluginVersion, settingsJSON string
	var enabled bool
	var currentApproval, currentDigest []byte
	var currentPrivateApproval, currentHTTPApproval bool
	err = tx.QueryRowContext(ctx, `SELECT i.plugin_id, i.plugin_version, i.enabled, i.settings_json,
		i.approved_digest, p.digest, i.approved_private_net, i.approved_http_insecure
		FROM plugin_instances i
		JOIN plugins p ON p.id = i.plugin_id AND p.version = i.plugin_version
		WHERE i.id = ?`, instanceID).Scan(
		&currentPluginID, &currentPluginVersion, &enabled, &settingsJSON,
		&currentApproval, &currentDigest, &currentPrivateApproval, &currentHTTPApproval)
	if err != nil || currentPluginID != plugin.ID || currentPluginVersion != plugin.Version ||
		!enabled || len(currentApproval) != sha256.Size || len(currentDigest) != sha256.Size ||
		string(currentDigest) != string(plugin.Digest[:]) || string(currentApproval) != string(plugin.Digest[:]) ||
		currentPrivateApproval != inst.ApprovedPrivateNet || currentHTTPApproval != inst.ApprovedHTTPInsecure {
		return TargetProposal{}, ErrTargetUnapproved
	}
	var currentSettings map[string]any
	if json.Unmarshal([]byte(settingsJSON), &currentSettings) != nil {
		return TargetProposal{}, ErrTargetUnapproved
	}
	currentSpec, err := policy.InspectTarget(currentSettings)
	if err != nil || currentSpec != spec {
		return TargetProposal{}, ErrTargetUnapproved
	}
	if spec.HostKeyPin == "" && identity != "" {
		if err := savePeerIdentity(ctx, tx, instanceID, policy, currentSettings, identity); err != nil {
			return TargetProposal{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO file_target_approvals
		(instance_id, backend, plugin_digest, endpoint, root, server_root, host_key_pin,
		 allow_private_network, peer_identity_confirmed, server_root_confirmed,
		 non_atomic_mutations_accepted, create_only_writes_accepted, approved_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instance_id) DO UPDATE SET
		 backend = excluded.backend, plugin_digest = excluded.plugin_digest,
		 endpoint = excluded.endpoint, root = excluded.root, server_root = excluded.server_root,
		 host_key_pin = excluded.host_key_pin, allow_private_network = excluded.allow_private_network,
		 peer_identity_confirmed = excluded.peer_identity_confirmed,
		 server_root_confirmed = excluded.server_root_confirmed,
		 non_atomic_mutations_accepted = excluded.non_atomic_mutations_accepted,
		 create_only_writes_accepted = excluded.create_only_writes_accepted,
		 approved_at = excluded.approved_at`,
		approval.InstanceID, approval.Backend, approval.PluginDigest[:], approval.Endpoint,
		approval.Root, approval.ServerRoot, approval.HostKeyPin, approval.AllowPrivateNetwork,
		approval.PeerIdentityConfirmed, approval.ServerRootConfirmed,
		approval.NonAtomicMutationsAccepted, approval.CreateOnlyWritesAccepted,
		time.Now().UTC().Unix())
	if err != nil {
		return TargetProposal{}, fmt.Errorf("save files target approval: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return TargetProposal{}, fmt.Errorf("commit files target approval: %w", err)
	}
	delete(s.reviews, decision.ProposalID)
	delete(s.byInstance, instanceID)
	proposal.Approved = true
	proposal.CreateOnlyWritesAccepted = decision.AcceptCreateOnlyWrites
	return proposal, nil
}

// RevokeTarget removes a target grant; the storage trigger also invalidates cached file references.
func (s *TargetApprovals) RevokeTarget(ctx context.Context, instanceID string) error {
	if s == nil || s.db == nil || s.plugins == nil || instanceID == "" {
		return ErrTargetUnavailable
	}
	releaseInstance, err := s.plugins.AcquireAuthorizationChange(ctx, instanceID)
	if err != nil {
		return err
	}
	defer releaseInstance()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM file_target_approvals WHERE instance_id = ?`, instanceID); err != nil {
		return fmt.Errorf("revoke files target approval: %w", err)
	}
	if reviewID := s.byInstance[instanceID]; reviewID != "" {
		delete(s.reviews, reviewID)
		delete(s.byInstance, instanceID)
	}
	return nil
}

// ObservePeerIdentity reads the server's current identity for a review. It saves nothing and grants nothing.
// The owner's private-network setting decides whether private addresses may be read.
func (s *TargetApprovals) ObservePeerIdentity(ctx context.Context, instanceID string) (string, error) {
	inst, _, policy, spec, err := s.inspect(ctx, instanceID)
	if err != nil {
		return "", err
	}
	return observePeerIdentity(ctx, policy, spec, inst.ApprovedPrivateNet)
}

// observePeerIdentity asks an observing policy for the live identity. A saved pin must match it, or the
// check fails closed. A policy without an observer keeps its settings identity (none for WebDAV).
func observePeerIdentity(ctx context.Context, policy TargetPolicy, spec TargetSpec, allowPrivate bool) (string, error) {
	observer, ok := policy.(PeerIdentityObserver)
	if !ok {
		return spec.HostKeyPin, nil
	}
	identity, err := observer.ObservePeerIdentity(ctx, spec.Endpoint, allowPrivate)
	if err != nil {
		return "", err
	}
	if spec.HostKeyPin != "" && identity != spec.HostKeyPin {
		return "", ErrPeerIdentityMismatch
	}
	return identity, nil
}

// savePeerIdentity stores a newly confirmed identity in the instance settings inside the approval transaction.
// The settings trigger removes older grants, so the new grant is inserted after this update.
func savePeerIdentity(ctx context.Context, tx *sql.Tx, instanceID string, policy TargetPolicy, settings map[string]any, identity string) error {
	pinner, ok := policy.(PeerIdentityPinner)
	if !ok {
		return ErrTargetUnapproved
	}
	pinned, err := pinner.PinPeerIdentity(settings, identity)
	if err != nil {
		return ErrTargetUnapproved
	}
	raw, err := json.Marshal(pinned)
	if err != nil {
		return fmt.Errorf("encode pinned file settings: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_instances SET settings_json = ?, updated_at = ? WHERE id = ?`,
		string(raw), time.Now().UTC().Format(time.RFC3339Nano), instanceID); err != nil {
		return fmt.Errorf("save files peer identity: %w", err)
	}
	return nil
}

// ApprovedTarget returns a grant only when plugin digest and current settings still match it.
func (s *TargetApprovals) ApprovedTarget(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin) (TargetApproval, error) {
	if s == nil || s.db == nil || s.backends == nil ||
		plugin.Adapter != Adapter || plugin.Meta.Backend == "" ||
		!inst.Enabled || inst.ApprovedDigest != plugin.Digest {
		return TargetApproval{}, ErrTargetUnapproved
	}
	policy, ok := s.backends.TargetPolicy(plugin.Meta.Backend)
	if !ok {
		return TargetApproval{}, ErrTargetUnavailable
	}
	spec, err := policy.InspectTarget(cloneAnyMap(inst.Settings))
	if err != nil {
		return TargetApproval{}, ErrTargetUnapproved
	}
	var approval TargetApproval
	var digest []byte
	err = s.db.QueryRowContext(ctx, `SELECT instance_id, backend, plugin_digest, endpoint, root,
		server_root, host_key_pin, allow_private_network, peer_identity_confirmed, server_root_confirmed,
		non_atomic_mutations_accepted, create_only_writes_accepted
		FROM file_target_approvals WHERE instance_id = ?`, inst.ID).Scan(
		&approval.InstanceID, &approval.Backend, &digest, &approval.Endpoint, &approval.Root,
		&approval.ServerRoot, &approval.HostKeyPin, &approval.AllowPrivateNetwork,
		&approval.PeerIdentityConfirmed, &approval.ServerRootConfirmed,
		&approval.NonAtomicMutationsAccepted, &approval.CreateOnlyWritesAccepted)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TargetApproval{}, ErrTargetUnapproved
		}
		return TargetApproval{}, fmt.Errorf("read files target approval: %w", err)
	}
	if len(digest) != sha256.Size {
		return TargetApproval{}, ErrTargetUnapproved
	}
	copy(approval.PluginDigest[:], digest)
	// The plugin moved to a newer version that the instance's own approval already covers
	// (inst.ApprovedDigest == plugin.Digest, checked above). The saved server approval is still
	// for the same account, server, folder and fingerprint, so it follows the plugin instead of
	// silently disconnecting the account after every plugin update.
	if approval.PluginDigest != plugin.Digest && approval.InstanceID == inst.ID && approval.Backend == plugin.Meta.Backend &&
		approval.Endpoint == spec.Endpoint && approval.Root == spec.Root && approval.ServerRoot == spec.ServerRoot &&
		approval.HostKeyPin == spec.HostKeyPin {
		if _, err := s.db.ExecContext(ctx, `UPDATE file_target_approvals SET plugin_digest = ? WHERE instance_id = ? AND plugin_digest = ?`,
			plugin.Digest[:], inst.ID, digest); err != nil {
			return TargetApproval{}, fmt.Errorf("renew files target approval: %w", err)
		}
		approval.PluginDigest = plugin.Digest
	}
	approvalMatches := approval.InstanceID == inst.ID && approval.Backend == plugin.Meta.Backend &&
		approval.PluginDigest == plugin.Digest && approval.Endpoint == spec.Endpoint &&
		approval.Root == spec.Root && approval.ServerRoot == spec.ServerRoot &&
		approval.HostKeyPin == spec.HostKeyPin
	if !approvalMatches || validateTargetApproval(approval, policy, spec.NonAtomicMutations,
		spec.SupportsCreateOnlyWrites, spec.RequiresCreateOnlyWriteConfirmation) != nil {
		return TargetApproval{}, ErrTargetUnapproved
	}
	approval.SupportsCreateOnlyWrites = spec.SupportsCreateOnlyWrites
	approval.RequiresCreateOnlyWriteConfirmation = spec.RequiresCreateOnlyWriteConfirmation
	return approval, nil
}

// CurrentApproval reloads the instance and plugin before validating its target grant.
func (s *TargetApprovals) CurrentApproval(ctx context.Context, instanceID string) (TargetApproval, error) {
	if s == nil || s.plugins == nil {
		return TargetApproval{}, ErrTargetUnapproved
	}
	inst, err := s.plugins.GetInstance(ctx, instanceID)
	if err != nil {
		return TargetApproval{}, ErrTargetUnapproved
	}
	plugin, err := s.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return TargetApproval{}, ErrTargetUnapproved
	}
	return s.ApprovedTarget(ctx, inst, plugin)
}

// withCurrentApproval keeps a fresh grant stable for the duration of a backend operation.
func (s *TargetApprovals) withCurrentApproval(
	ctx context.Context,
	instanceID string,
	expected TargetApproval,
	operation func() error,
) error {
	if operation == nil {
		return ErrTargetUnapproved
	}
	release, err := s.AcquireCurrentApproval(ctx, instanceID, expected)
	if err != nil {
		return err
	}
	defer release()
	return operation()
}

// AcquireCurrentApproval validates an exact grant and holds it stable until release.
// The caller must release it after backend work and must not update instances or grants while holding it.
func (s *TargetApprovals) AcquireCurrentApproval(ctx context.Context, instanceID string, expected TargetApproval) (func(), error) {
	if s == nil || s.plugins == nil {
		return nil, ErrTargetUnapproved
	}
	releaseInstance, err := s.plugins.AcquireAuthorizationLease(ctx, instanceID)
	if err != nil {
		return nil, ErrTargetUnapproved
	}
	release := releaseInstance
	current, err := s.CurrentApproval(ctx, instanceID)
	if err != nil || !sameTargetApproval(current, expected) {
		release()
		return nil, ErrTargetUnapproved
	}
	return release, nil
}

// inspect loads current plugin settings and computes a canonical, secret-free target proposal.
func (s *TargetApprovals) inspect(ctx context.Context, instanceID string) (plugins.Instance, plugins.Plugin, TargetPolicy, TargetSpec, error) {
	if s == nil || s.db == nil || s.plugins == nil || s.backends == nil || instanceID == "" {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnavailable
	}
	inst, err := s.plugins.GetInstance(ctx, instanceID)
	if err != nil {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnavailable
	}
	plugin, err := s.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil || plugin.Adapter != Adapter || plugin.Meta.Backend == "" {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnavailable
	}
	policy, ok := s.backends.TargetPolicy(plugin.Meta.Backend)
	if !ok {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnavailable
	}
	spec, err := policy.InspectTarget(cloneAnyMap(inst.Settings))
	if err != nil || !validTargetSpec(spec) {
		return plugins.Instance{}, plugins.Plugin{}, nil, TargetSpec{}, ErrTargetUnapproved
	}
	return inst, plugin, policy, spec, nil
}

// proposal binds a review token to the instance, backend, digest, and canonical target.
func (s *TargetApprovals) proposal(inst plugins.Instance, plugin plugins.Plugin, policy TargetPolicy, spec TargetSpec) (TargetProposal, error) {
	operations := s.backends.SupportedOperations(plugin.Meta.Backend)
	proposal := TargetProposal{
		InstanceID: inst.ID, Backend: plugin.Meta.Backend, PluginDigest: hex.EncodeToString(plugin.Digest[:]),
		Endpoint: spec.Endpoint, Root: spec.Root, ServerRoot: spec.ServerRoot,
		HostKeyPin: spec.HostKeyPin, SupportedOperations: operations,
		RequiresPrivateNetworkChoice:        true,
		RequiresPeerIdentityConfirmation:    policy.RequiresPeerIdentityConfirmation(),
		RequiresServerRootConfirmation:      policy.RequiresServerRootConfirmation(),
		NonAtomicMutations:                  spec.NonAtomicMutations,
		SupportsCreateOnlyWrites:            spec.SupportsCreateOnlyWrites,
		RequiresCreateOnlyWriteConfirmation: spec.RequiresCreateOnlyWriteConfirmation,
	}
	fingerprint := targetFingerprint(inst, plugin, spec)
	id, err := s.reviewID(inst.ID, fingerprint)
	if err != nil {
		return TargetProposal{}, err
	}
	proposal.ProposalID = id
	return proposal, nil
}

// validateTargetApproval checks the required fields shared by all target backends.
func validateTargetApproval(approval TargetApproval, policy TargetPolicy, requiresNonAtomicMutations,
	supportsCreateOnlyWrites, requiresCreateOnlyWriteConfirmation bool) error {
	if !validTargetInstanceID(approval.InstanceID) || !backendNamePattern.MatchString(approval.Backend) ||
		!validTargetSpec(TargetSpec{Endpoint: approval.Endpoint, Root: approval.Root,
			ServerRoot: approval.ServerRoot, HostKeyPin: approval.HostKeyPin}) ||
		policy == nil ||
		policy.RequiresPeerIdentityConfirmation() && !approval.PeerIdentityConfirmed ||
		!policy.RequiresPeerIdentityConfirmation() && approval.PeerIdentityConfirmed ||
		policy.RequiresServerRootConfirmation() && !approval.ServerRootConfirmed ||
		!policy.RequiresServerRootConfirmation() && approval.ServerRootConfirmed ||
		approval.NonAtomicMutationsAccepted != requiresNonAtomicMutations ||
		approval.CreateOnlyWritesAccepted &&
			(!supportsCreateOnlyWrites || !requiresCreateOnlyWriteConfirmation) {
		return ErrTargetUnapproved
	}
	return nil
}

// reviewID returns the same short-lived random challenge while the target remains unchanged.
func (s *TargetApprovals) reviewID(instanceID, fingerprint string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, review := range s.reviews {
		if !now.Before(review.expires) {
			delete(s.reviews, id)
			for owner, current := range s.byInstance {
				if current == id {
					delete(s.byInstance, owner)
				}
			}
		}
	}
	if oldID := s.byInstance[instanceID]; oldID != "" {
		if old, ok := s.reviews[oldID]; ok && old.fingerprint == fingerprint && now.Before(old.expires) {
			return oldID, nil
		}
		delete(s.reviews, oldID)
		delete(s.byInstance, instanceID)
	}
	if len(s.reviews) >= maxTargetReviews {
		return "", ErrTargetUnavailable
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("create target review: %w", err)
	}
	id := hex.EncodeToString(raw)
	s.reviews[id] = targetReview{fingerprint: fingerprint, expires: now.Add(targetReviewTTL)}
	s.byInstance[instanceID] = id
	return id, nil
}

// targetFingerprint binds a review to all target coordinates and instance policy state.
func targetFingerprint(inst plugins.Instance, plugin plugins.Plugin, spec TargetSpec) string {
	sum := sha256.Sum256([]byte(inst.ID + "\x00" + plugin.Meta.Backend + "\x00" +
		hex.EncodeToString(plugin.Digest[:]) + "\x00" + spec.Endpoint + "\x00" + spec.Root + "\x00" +
		spec.ServerRoot + "\x00" + spec.HostKeyPin + "\x00" +
		strconv.FormatBool(spec.NonAtomicMutations) + "\x00" +
		strconv.FormatBool(spec.SupportsCreateOnlyWrites) + "\x00" +
		strconv.FormatBool(spec.RequiresCreateOnlyWriteConfirmation) + "\x00" +
		inst.CreatedAt.UTC().Format(time.RFC3339Nano) + "\x00" +
		hex.EncodeToString(inst.ApprovedDigest[:]) + "\x00" +
		strconv.FormatBool(inst.Enabled) + "\x00" +
		strconv.FormatBool(inst.ApprovedPrivateNet) + "\x00" +
		strconv.FormatBool(inst.ApprovedHTTPInsecure)))
	return hex.EncodeToString(sum[:])
}

// validTargetInstanceID checks the bounded identifier format used by plugin instances.
func validTargetInstanceID(value string) bool {
	return value != "" && len(value) <= 128 && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "\x00\r\n")
}

// validTargetSpec applies backend-neutral bounds before target data reaches storage.
func validTargetSpec(spec TargetSpec) bool {
	return boundedTargetPart(spec.Endpoint, 2048) && boundedTargetPart(spec.Root, 4096) &&
		boundedTargetPart(spec.ServerRoot, 4096) && boundedTargetPart(spec.HostKeyPin, 256) &&
		(!spec.RequiresCreateOnlyWriteConfirmation || spec.SupportsCreateOnlyWrites)
}

// boundedTargetPart requires valid bounded text without control characters.
func boundedTargetPart(value string, limit int) bool {
	if len(value) > limit {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
