// These tests cover owner confirmation of server-derived remote endpoint facts.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"falco/internal/files"
	"falco/internal/plugins"
)

// endpointFake records a reviewed target and accepted decisions.
type endpointFake struct {
	review     FileEndpointReview
	accepted   []FileEndpointDecision
	err        error
	approveErr error
	onApprove  func()
}

// Review returns the current server-derived target.
func (f *endpointFake) Review(context.Context, string) (FileEndpointReview, error) {
	return f.review, f.err
}

// Approve records one reviewed decision.
func (f *endpointFake) Approve(_ context.Context, _ string, decision FileEndpointDecision) error {
	if f.onApprove != nil {
		f.onApprove()
	}
	if f.approveErr != nil {
		return f.approveErr
	}
	f.accepted = append(f.accepted, decision)
	return f.err
}

// endpointRevokerFake records revocation without changing the approval interface.
type endpointRevokerFake struct {
	endpointFake
	revoked []string
	failure error
}

// RevokeTarget records the requested account or returns its configured failure.
func (f *endpointRevokerFake) RevokeTarget(_ context.Context, id string) error {
	f.revoked = append(f.revoked, id)
	return f.failure
}

// TestFileEndpointRevoke requires owner confirmation and supports disabled accounts.
func TestFileEndpointRevoke(t *testing.T) {
	s, store, handler, token := ownerFilesFixture(t, nil)
	path := "/api/file-accounts/one/endpoint-revoke"
	call := func(tok, body string, csrf bool) *httptest.ResponseRecorder {
		return ownerRequest(s, handler, tok, "POST", path, body, "application/json", csrf)
	}
	f := &endpointRevokerFake{}
	s.d.FileEndpoints = f
	requireOwnerStatus(t, call("", `{"confirm":true}`, false), http.StatusUnauthorized)
	requireOwnerStatus(t, call(token, `{"confirm":true}`, false), http.StatusForbidden)
	for _, body := range []string{`{}`, `{"confirm":false}`, `{"confirm":true,"other":true}`, `null`, `{`} {
		requireOwnerStatus(t, call(token, body, true), http.StatusBadRequest)
	}
	requireOwnerStatus(t, ownerRequest(s, handler, token, "POST", "/api/file-accounts/missing/endpoint-revoke", `{"confirm":true}`, "application/json", true), http.StatusNotFound)
	if len(f.revoked) != 0 {
		t.Fatal("invalid request reached revoker")
	}
	s.d.FileEndpoints = &endpointFake{}
	requireOwnerStatus(t, call(token, `{"confirm":true}`, true), http.StatusNotImplemented)
	s.d.FileEndpoints = f
	f.failure = fmt.Errorf("private backend detail: %w", files.ErrTargetUnavailable)
	requireOwnerStatus(t, call(token, `{"confirm":true}`, true), http.StatusNotImplemented)
	f.failure = errors.New("private backend detail")
	rec := call(token, `{"confirm":true}`, true)
	requireOwnerStatus(t, rec, http.StatusBadGateway)
	if strings.Contains(rec.Body.String(), "private backend detail") {
		t.Fatal("backend error was exposed")
	}
	f.failure = nil
	if err := store.SetEnabled(t.Context(), "one", false); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call(token, `{"confirm":true}`, true), http.StatusNoContent)
	if f.revoked[len(f.revoked)-1] != "one" {
		t.Fatal("wrong account reached revoker")
	}
	_, err := store.CreateInstance(t.Context(), plugins.CreateInstanceInput{ID: "unapproved", PluginID: "sample-files", PluginVersion: "1.0.0",
		Name: "Unapproved", Enabled: true, Deletable: true, Access: "read"})
	if err != nil {
		t.Fatal(err)
	}
	rec = ownerRequest(s, handler, token, "POST", "/api/file-accounts/unapproved/endpoint-revoke", `{"confirm":true}`, "application/json", true)
	requireOwnerStatus(t, rec, http.StatusNoContent)
	if f.revoked[len(f.revoked)-1] != "unapproved" {
		t.Fatal("unapproved account did not reach revoker")
	}
}

// TestFileEndpointApproval requires each explicit choice and rejects stale reviews.
func TestFileEndpointApproval(t *testing.T) {
	s, _, handler, token := ownerFilesFixture(t, nil)
	f := &endpointFake{review: FileEndpointReview{
		ReviewID: "revision1", Host: "files.example", Port: 2222, Root: "/documents", ServerRoot: "/account",
		PeerIdentity: "SHA256:example", RequiresPeerIdentity: true, RequiresServerJail: true,
	}}
	s.d.FileEndpoints = f
	call := func(method, path, body string, csrf bool) *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, method, path, body, "application/json", csrf)
	}
	path := "/api/file-accounts/one/endpoint-approval"
	preview := call("GET", "/api/file-accounts/one/endpoint-review", "", false)
	requireOwnerStatus(t, preview, 200)
	if !strings.Contains(preview.Body.String(), `"host":"files.example"`) ||
		!strings.Contains(preview.Body.String(), `"port":2222`) ||
		!strings.Contains(preview.Body.String(), `"server_root":"/account"`) ||
		!strings.Contains(preview.Body.String(), `"peer_identity":"SHA256:example"`) {
		t.Fatalf("missing reviewed facts: %s", preview.Body)
	}
	body := `{"review_id":"revision1","allow_private_network":false,"confirm_peer_identity":true,"peer_identity":"SHA256:example","confirm_server_jail":true,"approve":true}`
	requireOwnerStatus(t, call("POST", path, body, false), 403)
	requireOwnerStatus(t, call("POST", path, `{"review_id":"revision1","confirm_peer_identity":true,"confirm_server_jail":true,"approve":true}`, true), 400)
	requireOwnerStatus(t, call("POST", path, `{"review_id":"revision1","allow_private_network":false,"confirm_server_jail":true,"approve":true}`, true), 400)
	requireOwnerStatus(t, call("POST", path, `{"review_id":"revision1","allow_private_network":false,"confirm_peer_identity":true,"approve":true}`, true), 400)
	requireOwnerStatus(t, call("POST", path, `{"review_id":"revision1","allow_private_network":true,"confirm_peer_identity":true,"confirm_server_jail":true,"approve":false}`, true), 400)
	requireOwnerStatus(t, call("POST", path, `{"review_id":"revision1","host":"other.example","allow_private_network":true,"confirm_peer_identity":true,"confirm_server_jail":true,"approve":true}`, true), 400)
	if len(f.accepted) != 0 {
		t.Fatalf("incomplete approval reached backend: %v", f.accepted)
	}
	requireOwnerStatus(t, call("POST", path, body, true), 204)
	if len(f.accepted) != 1 || f.accepted[0].AllowPrivateNetwork == nil || *f.accepted[0].AllowPrivateNetwork {
		t.Fatalf("private-network decision was lost: %+v", f.accepted)
	}
	privateBody := strings.Replace(body, `"allow_private_network":false`, `"allow_private_network":true`, 1)
	requireOwnerStatus(t, call("POST", path, privateBody, true), 204)
	if len(f.accepted) != 2 || !*f.accepted[1].AllowPrivateNetwork {
		t.Fatal("explicit private-network permission was lost")
	}
	f.review.ReviewID = "revision2"
	f.review.Root = "/different"
	requireOwnerStatus(t, call("POST", path, body, true), 409)
	if len(f.accepted) != 2 {
		t.Fatal("stale approval reached backend")
	}
}

// TestFileEndpointRootLimits preserves valid long roots and rejects oversized values.
func TestFileEndpointRootLimits(t *testing.T) {
	s, _, handler, token := ownerFilesFixture(t, nil)
	f := &endpointFake{review: FileEndpointReview{
		ReviewID: "revision", Host: "files.example", Port: 22,
		Root: "/" + strings.Repeat("x", 4095), ServerRoot: "/" + strings.Repeat("y", 4095),
		RequiresServerJail: true,
	}}
	s.d.FileEndpoints = f
	call := func() *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "GET", "/api/file-accounts/one/endpoint-review", "", "", false)
	}
	rec := call()
	requireOwnerStatus(t, rec, http.StatusOK)
	var got FileEndpointReview
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Root != f.review.Root || got.ServerRoot != f.review.ServerRoot {
		t.Fatalf("long roots were not preserved: %v", err)
	}
	f.review.Root += "x"
	requireOwnerStatus(t, call(), http.StatusBadGateway)
	f.review.Root = "/"
	f.review.ServerRoot += "y"
	requireOwnerStatus(t, call(), http.StatusBadGateway)
	f.review.ServerRoot = "/\ninvalid"
	requireOwnerStatus(t, call(), http.StatusBadGateway)
}

// TestFileEndpointBackendErrors distinguishes changed targets from invalid decisions.
func TestFileEndpointBackendErrors(t *testing.T) {
	s, _, handler, token := ownerFilesFixture(t, nil)
	f := &endpointFake{review: FileEndpointReview{
		ReviewID: "revision", Host: "files.example", Port: 443, Root: "/",
	}}
	s.d.FileEndpoints = f
	path := "/api/file-accounts/one/endpoint-approval"
	body := `{"review_id":"revision","allow_private_network":false,"approve":true}`
	call := func() *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "POST", path, body, "application/json", true)
	}
	for _, invalid := range []string{
		`{"review_id":"revision","allow_private_network":false,"approve":true,"confirm_peer_identity":true}`,
		`{"review_id":"revision","allow_private_network":false,"approve":true,"confirm_server_jail":true}`,
	} {
		rec := ownerRequest(s, handler, token, "POST", path, invalid, "application/json", true)
		requireOwnerStatus(t, rec, http.StatusBadRequest)
	}
	if len(f.accepted) != 0 {
		t.Fatal("invalid confirmation reached backend")
	}
	f.approveErr = fmt.Errorf("private backend detail: %w", files.ErrTargetUnapproved)
	rec := call()
	requireOwnerStatus(t, rec, http.StatusConflict)
	if strings.Contains(rec.Body.String(), "private backend detail") {
		t.Fatal("backend error was exposed")
	}
	f.approveErr = fmt.Errorf("bad decision: %w", files.ErrTargetDecisionRequired)
	requireOwnerStatus(t, call(), http.StatusBadRequest)
	f.onApprove = func() { f.review.ReviewID = "changed" }
	requireOwnerStatus(t, call(), http.StatusConflict)
	f.onApprove = nil
	f.review.ReviewID = "revision"
	f.approveErr = errors.New("private backend error")
	requireOwnerStatus(t, call(), http.StatusBadGateway)
	f.err = fmt.Errorf("stale: %w", files.ErrTargetUnapproved)
	requireOwnerStatus(t, call(), http.StatusConflict)
}

// TestFileEndpointReviewFailsClosed rejects missing callbacks and unsafe previews.
func TestFileEndpointReviewFailsClosed(t *testing.T) {
	s, store, handler, token := ownerFilesFixture(t, nil)
	call := func() *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "GET", "/api/file-accounts/one/endpoint-review", "", "", false)
	}
	requireOwnerStatus(t, call(), 501)
	f := &endpointFake{review: FileEndpointReview{
		ReviewID: "revision", Host: "user:secret@example.com", Port: 443, Root: "/",
	}}
	s.d.FileEndpoints = f
	rec := call()
	requireOwnerStatus(t, rec, 502)
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatal("unsafe endpoint was exposed")
	}
	f.review.Host = "files.example"
	f.review.RequiresPeerIdentity = true
	requireOwnerStatus(t, call(), 502)
	f.review.RequiresPeerIdentity = false
	f.review.RequiresServerJail = true
	requireOwnerStatus(t, call(), 502)
	if err := store.SetEnabled(t.Context(), "one", false); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call(), http.StatusConflict)
}

// TestFileEndpointExternalChangeRiskRequiresAcknowledgement checks target-bound consent.
func TestFileEndpointExternalChangeRiskRequiresAcknowledgement(t *testing.T) {
	s, _, handler, token := ownerFilesFixture(t, nil)
	f := &endpointFake{review: FileEndpointReview{
		ReviewID: "revision", Host: "files.example", Port: 22, Root: "/",
		NonAtomicMutations: true,
	}}
	s.d.FileEndpoints = f
	reviewPath := "/api/file-accounts/one/endpoint-review"
	approvalPath := "/api/file-accounts/one/endpoint-approval"
	preview := ownerRequest(s, handler, token, "GET", reviewPath, "", "", false)
	requireOwnerStatus(t, preview, http.StatusOK)
	if !strings.Contains(preview.Body.String(), `"non_atomic_mutations":true`) {
		t.Fatal("review did not expose required acknowledgement")
	}
	call := func(body string) *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "POST", approvalPath, body, "application/json", true)
	}
	without := `{"review_id":"revision","allow_private_network":false,"approve":true}`
	falseChoice := `{"review_id":"revision","allow_private_network":false,"approve":true,"accept_non_atomic_mutations":false}`
	accepted := `{"review_id":"revision","allow_private_network":false,"approve":true,"accept_non_atomic_mutations":true}`
	requireOwnerStatus(t, call(without), http.StatusBadRequest)
	requireOwnerStatus(t, call(falseChoice), http.StatusBadRequest)
	if len(f.accepted) != 0 {
		t.Fatal("unacknowledged risk reached backend")
	}
	requireOwnerStatus(t, call(accepted), http.StatusNoContent)
	if len(f.accepted) != 1 || !f.accepted[0].AcceptNonAtomicMutations {
		t.Fatal("acknowledgement was not passed to backend")
	}
	f.review.NonAtomicMutations = false
	f.review.ReviewID = "changed"
	requireOwnerStatus(t, call(accepted), http.StatusConflict)
	requireOwnerStatus(t, call(strings.Replace(accepted, `"revision"`, `"changed"`, 1)), http.StatusBadRequest)
	requireOwnerStatus(t, call(strings.Replace(without, `"revision"`, `"changed"`, 1)), http.StatusNoContent)
}

// TestFileEndpointCreateOnlyWriteOptInIsSeparateFromMutationRisk protects the exclusive-create confirmation.
func TestFileEndpointCreateOnlyWriteOptInIsSeparateFromMutationRisk(t *testing.T) {
	s, _, handler, token := ownerFilesFixture(t, nil)
	f := &endpointFake{review: FileEndpointReview{
		ReviewID: "revision", Host: "files.example", Port: 22, Root: "/",
		NonAtomicMutations: true, SupportsCreateOnlyWrites: true,
		RequiresCreateOnlyWriteConfirmation: true,
	}}
	s.d.FileEndpoints = f
	reviewPath := "/api/file-accounts/one/endpoint-review"
	approvalPath := "/api/file-accounts/one/endpoint-approval"
	preview := ownerRequest(s, handler, token, "GET", reviewPath, "", "", false)
	requireOwnerStatus(t, preview, http.StatusOK)
	if !strings.Contains(preview.Body.String(), `"supports_create_only_writes":true`) ||
		!strings.Contains(preview.Body.String(), `"requires_create_only_write_confirmation":true`) ||
		!strings.Contains(preview.Body.String(), `"create_only_writes_accepted":false`) {
		t.Fatalf("review omitted the separate create-only choice: %s", preview.Body)
	}
	call := func(body string) *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "POST", approvalPath, body, "application/json", true)
	}
	withoutCreate := `{"review_id":"revision","allow_private_network":false,"approve":true,"accept_non_atomic_mutations":true}`
	withCreate := `{"review_id":"revision","allow_private_network":false,"approve":true,"accept_non_atomic_mutations":true,"accept_create_only_writes":true}`
	requireOwnerStatus(t, call(withoutCreate), http.StatusNoContent)
	if len(f.accepted) != 1 || f.accepted[0].AcceptCreateOnlyWrites {
		t.Fatal("create-only writes were enabled without separate confirmation")
	}
	requireOwnerStatus(t, call(withCreate), http.StatusNoContent)
	if len(f.accepted) != 2 || !f.accepted[1].AcceptCreateOnlyWrites {
		t.Fatal("create-only confirmation was not passed to the backend")
	}
	f.review.SupportsCreateOnlyWrites = false
	f.review.RequiresCreateOnlyWriteConfirmation = false
	f.review.ReviewID = "changed"
	requireOwnerStatus(t, call(strings.Replace(withCreate, `"revision"`, `"changed"`, 1)), http.StatusBadRequest)
	if len(f.accepted) != 2 {
		t.Fatal("unsupported create-only choice reached backend")
	}
}

// TestFileEndpointPeerFailuresUseFixedMessages maps remote-server failures without showing server text.
func TestFileEndpointPeerFailuresUseFixedMessages(t *testing.T) {
	s, _, handler, token := ownerFilesFixture(t, nil)
	f := &endpointFake{review: FileEndpointReview{ReviewID: "revision", Host: "files.example", Port: 22, Root: "/"}}
	s.d.FileEndpoints = f
	review := func() *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "GET", "/api/file-accounts/one/endpoint-review", "", "", false)
	}
	cases := []struct {
		err    error
		status int
		text   string
	}{
		{files.ErrPeerIdentityMismatch, http.StatusConflict, "remove this account and add it again"},
		{files.ErrPeerTimeout, http.StatusGatewayTimeout, "did not answer in time"},
		{files.ErrPeerUnreachable, http.StatusBadGateway, "could not be reached"},
		{files.ErrPeerAuthFailed, http.StatusBadGateway, "rejected the login"},
		{files.ErrPeerUnsupported, http.StatusNotImplemented, "does not support"},
		{files.ErrPeerNotAllowed, http.StatusConflict, "is not allowed"},
	}
	for _, tc := range cases {
		f.err = fmt.Errorf("raw remote detail /private/path: %w", tc.err)
		rec := review()
		requireOwnerStatus(t, rec, tc.status)
		if !strings.Contains(rec.Body.String(), tc.text) || strings.Contains(rec.Body.String(), "raw remote detail") ||
			strings.Contains(rec.Body.String(), "/private/path") {
			t.Fatalf("%v: unsafe or unexpected message: %s", tc.err, rec.Body)
		}
	}
}

// TestFileEndpointApprovalRequiresTheReviewedIdentity refuses an identity other than the one the owner saw.
func TestFileEndpointApprovalRequiresTheReviewedIdentity(t *testing.T) {
	s, _, handler, token := ownerFilesFixture(t, nil)
	f := &endpointFake{review: FileEndpointReview{
		ReviewID: "revision", Host: "files.example", Port: 22, Root: "/",
		PeerIdentity: "SHA256:example", RequiresPeerIdentity: true,
	}}
	s.d.FileEndpoints = f
	path := "/api/file-accounts/one/endpoint-approval"
	call := func(identity string) *httptest.ResponseRecorder {
		body := `{"review_id":"revision","allow_private_network":false,"confirm_peer_identity":true,"peer_identity":"` + identity + `","approve":true}`
		return ownerRequest(s, handler, token, "POST", path, body, "application/json", true)
	}
	requireOwnerStatus(t, call("SHA256:typed"), http.StatusConflict)
	if len(f.accepted) != 0 {
		t.Fatal("a different identity reached the backend")
	}
	requireOwnerStatus(t, call("SHA256:example"), http.StatusNoContent)
	if len(f.accepted) != 1 || f.accepted[0].PeerIdentity != "SHA256:example" {
		t.Fatalf("confirmed identity was not passed on: %+v", f.accepted)
	}
}

// TestFileAccountCheckAsksForReviewWhenApprovalIsNeeded marks unapproved checks so the browser can open the review.
func TestFileAccountCheckAsksForReviewWhenApprovalIsNeeded(t *testing.T) {
	s, store, _, token := ownerFilesFixture(t, nil)
	mux := http.NewServeMux()
	s.fileAccountRoutes(mux)
	handler := s.requireSession(mux)
	call := func() *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, "POST", "/api/file-accounts/one/test", "", "application/json", true)
	}
	f := &fileAccountStatusFake{store: store, checkErr: fmt.Errorf("raw detail: %w", files.ErrTargetUnapproved)}
	s.d.FileAccountStatus = f
	rec := call()
	requireOwnerStatus(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), `"review_required":true`) || strings.Contains(rec.Body.String(), "raw detail") {
		t.Fatalf("approval prompt missing or unsafe: %s", rec.Body)
	}
	f.checkErr = fmt.Errorf("raw remote detail: %w", files.ErrPeerIdentityMismatch)
	rec = call()
	requireOwnerStatus(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "remove this account and add it again") || strings.Contains(rec.Body.String(), "review_required") ||
		strings.Contains(rec.Body.String(), "raw remote detail") {
		t.Fatalf("changed-key message missing or unsafe: %s", rec.Body)
	}
}
