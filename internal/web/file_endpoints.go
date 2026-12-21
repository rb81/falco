// This file defines the host-side file endpoint review contract and the owner messages for remote-server failures.
package web

import (
	"context"
	"errors"
	"net/http"

	"falco/internal/files"
)

// FileEndpointApprovals provides server-derived, target-bound endpoint reviews.
// Review must return an unpredictable, expiring review ID and keep that ID
// stable for the same target while it remains valid. It must
// invalidate it on any host, port, root, server root, peer identity or relevant
// policy change, including external-change risk and create-only capability.
// Approve must atomically recheck that binding, account state and all required
// confirmations, persist the risk acknowledgement when required, and reject
// grants without it. Create-only writes require a distinct opt-in when offered.
// The backend must enforce the grant on every connection and require renewed
// approval after a target change. Review must not connect to an unapproved
// target or return local paths, credentials or private keys.
type FileEndpointApprovals interface {
	Review(context.Context, string) (FileEndpointReview, error)
	Approve(context.Context, string, FileEndpointDecision) error
}

// FileEndpointRevoker optionally removes a target grant and invalidates pending
// reviews. Implementations must coordinate revocation with concurrent approval
// and execution so a fresh approval is required before further connections.
type FileEndpointRevoker interface {
	RevokeTarget(context.Context, string) error
}

// FileEndpointReview is a bounded server-derived remote endpoint and challenge.
type FileEndpointReview struct {
	ReviewID                            string `json:"review_id"`
	Host                                string `json:"host"`
	Port                                int    `json:"port"`
	Root                                string `json:"root"`
	ServerRoot                          string `json:"server_root,omitempty"`
	PeerIdentity                        string `json:"peer_identity,omitempty"`
	RequiresPeerIdentity                bool   `json:"requires_peer_confirmation"`
	RequiresServerJail                  bool   `json:"requires_server_jail"`
	NonAtomicMutations                  bool   `json:"non_atomic_mutations"`
	SupportsCreateOnlyWrites            bool   `json:"supports_create_only_writes"`
	RequiresCreateOnlyWriteConfirmation bool   `json:"requires_create_only_write_confirmation"`
	CreateOnlyWritesAccepted            bool   `json:"create_only_writes_accepted"`
	Approved                            bool   `json:"approved"`
}

// FileEndpointDecision records explicit approval of the reviewed target.
type FileEndpointDecision struct {
	ReviewID                 string `json:"review_id"`
	AllowPrivateNetwork      *bool  `json:"allow_private_network"`
	ConfirmPeerIdentity      bool   `json:"confirm_peer_identity"`
	PeerIdentity             string `json:"peer_identity"`
	ConfirmServerJail        bool   `json:"confirm_server_jail"`
	AcceptNonAtomicMutations bool   `json:"accept_non_atomic_mutations"`
	AcceptCreateOnlyWrites   bool   `json:"accept_create_only_writes"`
	Approve                  bool   `json:"approve"`
}

// peerFailure maps remote-server failures to fixed owner messages. It never shows server text.
func peerFailure(err error) (int, string, bool) {
	switch {
	case errors.Is(err, files.ErrPeerIdentityMismatch):
		return http.StatusConflict, "The server's key does not match the saved fingerprint, so Falco stopped. Check the server first. If the key changed, remove this account and add it again.", true
	case errors.Is(err, files.ErrPeerTimeout):
		return http.StatusGatewayTimeout, "The server did not answer in time. Try again later.", true
	case errors.Is(err, files.ErrPeerUnreachable):
		return http.StatusBadGateway, "The server could not be reached. Check the host and port.", true
	case errors.Is(err, files.ErrPeerAuthFailed):
		return http.StatusBadGateway, "The server rejected the login. Check the username and password.", true
	case errors.Is(err, files.ErrPeerUnsupported):
		return http.StatusNotImplemented, "The server needs a connection setting that Falco does not support.", true
	case errors.Is(err, files.ErrPeerNotAllowed):
		return http.StatusConflict, "The server address is not allowed. Check the host and the private-network choice.", true
	}
	return 0, "", false
}
