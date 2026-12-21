// This file reviews and approves host-owned file endpoints without plugin-specific rules.
package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"falco/internal/files"
	"falco/internal/pluginmeta"
)

const maxEndpointRootBytes = 4096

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

// endpointText rejects invalid or control-bearing endpoint display values.
func endpointText(value string, max int) bool {
	if len(value) > max || !utf8.ValidString(value) {
		return false
	}
	for _, c := range value {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// endpointHost accepts an IP address or a bounded hostname, never a URL.
func endpointHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// endpointReview obtains a safe preview and refuses to conceal approval facts.
func (s *Server) endpointReview(w http.ResponseWriter, r *http.Request) (FileEndpointReview, bool) {
	if !s.ownerAccount(w, r, r.PathValue("id"), pluginmeta.ClassRead) {
		return FileEndpointReview{}, false
	}
	if s.d.FileEndpoints == nil {
		s.fail(w, http.StatusNotImplemented, "endpoint approval is not available yet")
		return FileEndpointReview{}, false
	}
	review, err := s.d.FileEndpoints.Review(r.Context(), r.PathValue("id"))
	if err != nil {
		s.endpointFailure(w, err)
		return FileEndpointReview{}, false
	}
	if !ownerID(review.ReviewID, false) || !endpointHost(review.Host) || review.Port < 1 || review.Port > 65535 ||
		review.Root == "" || !endpointText(review.Root, maxEndpointRootBytes) || !endpointText(review.ServerRoot, maxEndpointRootBytes) || !endpointText(review.PeerIdentity, 256) ||
		(review.RequiresPeerIdentity && review.PeerIdentity == "") ||
		(review.RequiresServerJail && review.ServerRoot == "") ||
		(review.RequiresCreateOnlyWriteConfirmation && !review.SupportsCreateOnlyWrites) ||
		(review.CreateOnlyWritesAccepted &&
			(!review.SupportsCreateOnlyWrites || !review.RequiresCreateOnlyWriteConfirmation)) ||
		s.redact(review.Host) != review.Host || s.redact(review.Root) != review.Root ||
		(review.ServerRoot != "" && s.redact(review.ServerRoot) != review.ServerRoot) ||
		(review.PeerIdentity != "" && s.redact(review.PeerIdentity) != review.PeerIdentity) {
		s.fail(w, http.StatusBadGateway, "endpoint details are unavailable")
		return FileEndpointReview{}, false
	}
	return review, true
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

// endpointFailure maps target decisions without exposing backend details.
func (s *Server) endpointFailure(w http.ResponseWriter, err error) {
	if status, msg, ok := peerFailure(err); ok {
		s.fail(w, status, msg)
		return
	}
	switch {
	case errors.Is(err, files.ErrTargetUnapproved):
		s.fail(w, http.StatusConflict, "the endpoint changed or needs approval; review it again")
	case errors.Is(err, files.ErrTargetDecisionRequired):
		s.fail(w, http.StatusBadRequest, "explicit endpoint confirmation is required")
	default:
		s.ownerFailure(w, err)
	}
}

// fileEndpointReview returns the current target without granting access.
func (s *Server) fileEndpointReview(w http.ResponseWriter, r *http.Request) {
	review, ok := s.endpointReview(w, r)
	if ok {
		s.json(w, http.StatusOK, review)
	}
}

// fileEndpointRevoke clears an endpoint grant even when its account is off.
func (s *Server) fileEndpointRevoke(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	if !body.Confirm {
		s.fail(w, http.StatusBadRequest, "explicit confirmation is required")
		return
	}
	id := r.PathValue("id")
	if !slug(id) {
		s.fail(w, http.StatusNotFound, "file account not found")
		return
	}
	if _, err := s.instanceOf(r.Context(), id, files.Adapter); err != nil {
		s.fail(w, http.StatusNotFound, "file account not found")
		return
	}
	revoker, ok := s.d.FileEndpoints.(FileEndpointRevoker)
	if !ok {
		s.fail(w, http.StatusNotImplemented, "endpoint approval revocation is not available")
		return
	}
	if err := revoker.RevokeTarget(r.Context(), id); err != nil {
		if errors.Is(err, files.ErrTargetUnavailable) {
			s.fail(w, http.StatusNotImplemented, "endpoint approval revocation is not available")
		} else {
			s.endpointFailure(w, err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fileEndpointApproval checks every explicit choice before calling the backend.
func (s *Server) fileEndpointApproval(w http.ResponseWriter, r *http.Request) {
	var decision FileEndpointDecision
	if !s.readJSON(w, r, &decision) {
		return
	}
	if !ownerID(decision.ReviewID, false) || decision.AllowPrivateNetwork == nil || !decision.Approve {
		s.fail(w, http.StatusBadRequest, "explicit endpoint and private-network choices are required")
		return
	}
	review, ok := s.endpointReview(w, r)
	if !ok {
		return
	}
	if decision.ReviewID != review.ReviewID {
		s.fail(w, http.StatusConflict, "the endpoint changed; review it again")
		return
	}
	if (review.RequiresPeerIdentity || review.PeerIdentity != "") && !decision.ConfirmPeerIdentity {
		s.fail(w, http.StatusBadRequest, "confirm the displayed peer identity")
		return
	}
	if !review.RequiresPeerIdentity && review.PeerIdentity == "" && decision.ConfirmPeerIdentity {
		s.fail(w, http.StatusBadRequest, "no peer identity was presented for confirmation")
		return
	}
	if review.RequiresServerJail && !decision.ConfirmServerJail {
		s.fail(w, http.StatusBadRequest, "confirm the server-enforced file boundary")
		return
	}
	if !review.RequiresServerJail && decision.ConfirmServerJail {
		s.fail(w, http.StatusBadRequest, "no server-enforced file boundary was presented for confirmation")
		return
	}
	if review.NonAtomicMutations && !decision.AcceptNonAtomicMutations {
		s.fail(w, http.StatusBadRequest, "confirm the risk of changes from another device")
		return
	}
	if !review.NonAtomicMutations && decision.AcceptNonAtomicMutations {
		s.fail(w, http.StatusBadRequest, "no external-change risk was presented for confirmation")
		return
	}
	if !review.SupportsCreateOnlyWrites && decision.AcceptCreateOnlyWrites {
		s.fail(w, http.StatusBadRequest, "create-only writes are not available for this endpoint")
		return
	}
	if !review.RequiresCreateOnlyWriteConfirmation && decision.AcceptCreateOnlyWrites {
		s.fail(w, http.StatusBadRequest, "this endpoint does not require separate create-only confirmation")
		return
	}
	// The owner must confirm the exact identity shown in this review, not one typed or replayed later.
	if decision.PeerIdentity != review.PeerIdentity {
		s.fail(w, http.StatusConflict, "the endpoint changed; review it again")
		return
	}
	if err := s.d.FileEndpoints.Approve(r.Context(), r.PathValue("id"), decision); err != nil {
		if errors.Is(err, files.ErrTargetDecisionRequired) {
			// A target can change after the earlier review but before approval.
			current, ok := s.endpointReview(w, r)
			if !ok {
				return
			}
			if current.ReviewID != decision.ReviewID {
				s.fail(w, http.StatusConflict, "the endpoint changed; review it again")
				return
			}
		}
		s.endpointFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
