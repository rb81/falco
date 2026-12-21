// This file verifies app-level target approval wiring and remote operation limits.
package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/bundled"
	"falco/internal/files"
	"falco/internal/filesftp"
	"falco/internal/plugins"
	"falco/internal/toolpolicy"
	"falco/internal/web"
)

// TestRemoteTargetApprovalWiresWebDAVAndAcknowledgedSFTPMutations checks grants without connecting remotely.
// testSFTPPin is the host-key fingerprint the test SFTP account is saved with.
const testSFTPPin = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestRemoteTargetApprovalWiresWebDAVAndAcknowledgedSFTPMutations(t *testing.T) {
	ctx := context.Background()
	restoreObserver := observeSFTPPeer
	observeSFTPPeer = func(context.Context, string, bool) (string, error) { return testSFTPPin, nil }
	t.Cleanup(func() { observeSFTPPeer = restoreObserver })
	a, err := New(ctx, Options{DataDir: t.TempDir(), Origin: "http://127.0.0.1:8484"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	webDAV, err := a.Plugins.InstallBuiltIn(ctx, bundled.WebDAVFiles)
	if err != nil {
		t.Fatal(err)
	}
	davInstance, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "webdav-test", PluginID: webDAV.ID, PluginVersion: webDAV.Version,
		Name: "WebDAV test", Enabled: true, Deletable: true, ApprovePermissions: true,
		Access: "full", Settings: map[string]any{"root_url": "https://example.com/dav"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.files.Authorize(ctx, toolFor(t, davInstance, files.OpListFiles)); !errors.Is(err, files.ErrTargetUnapproved) {
		t.Fatalf("WebDAV without endpoint grant = %v", err)
	}
	if tools, err := a.FileAccountStatus.Tools(ctx, davInstance.ID); err != nil || len(tools) != 0 {
		t.Fatalf("WebDAV account tools without endpoint grant = %v, %v", tools, err)
	}
	if err := a.FileAccountStatus.Check(ctx, davInstance.ID); !errors.Is(err, files.ErrTargetUnapproved) {
		t.Fatalf("WebDAV connection check without endpoint grant = %v", err)
	}
	davReview, err := a.FileTargets.Review(ctx, davInstance.ID)
	if err != nil {
		t.Fatal(err)
	}
	if davReview.Host != "example.com" || davReview.Port != 443 || davReview.Root != "/dav" ||
		davReview.RequiresPeerIdentity || davReview.RequiresServerJail ||
		!davReview.SupportsCreateOnlyWrites || davReview.RequiresCreateOnlyWriteConfirmation {
		t.Fatalf("unexpected WebDAV review: %#v", davReview)
	}
	allowPrivate := false
	if err := a.FileTargets.Approve(ctx, davInstance.ID, webDecision(davReview.ReviewID, &allowPrivate, "", false)); err != nil {
		t.Fatal(err)
	}
	davPlugin, err := a.Plugins.GetPlugin(ctx, davInstance.PluginID, davInstance.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	davBackend, _, err := a.fileOwner.remoteBackend(ctx, davInstance, davPlugin)
	if err != nil {
		t.Fatalf("construct approved WebDAV backend: %v", err)
	}
	if _, ok := davBackend.(ownerBinaryDownloader); !ok {
		t.Fatal("approved WebDAV backend has no owner download hook")
	}
	if _, ok := davBackend.(ownerBinaryCreator); !ok {
		t.Fatal("approved WebDAV backend has no owner create-only upload hook")
	}
	if !a.fileOwner.OwnerUploadAvailable(ctx, davInstance.ID) {
		t.Fatal("approved WebDAV owner upload capability is not exposed")
	}
	if _, ok := davBackend.(ownerBinaryMover); !ok {
		t.Fatal("approved WebDAV backend has no conditional root-move hook")
	}
	closeOwnerBackend(davBackend)()
	for _, operation := range []string{
		files.OpListFiles, files.OpReadFile, files.OpSearchFiles,
		files.OpWriteFile, files.OpReplaceFile, files.OpMoveFile, files.OpDeleteFile,
	} {
		if _, err := a.files.Authorize(ctx, toolFor(t, davInstance, operation)); err != nil {
			t.Errorf("approved WebDAV operation %s denied: %v", operation, err)
		}
	}

	sftp, err := a.Plugins.InstallBuiltIn(ctx, bundled.SFTPFiles)
	if err != nil {
		t.Fatal(err)
	}
	sftpInstance, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "sftp-test", PluginID: sftp.ID, PluginVersion: sftp.Version,
		Name: "SFTP test", Enabled: true, Deletable: true, ApprovePermissions: true,
		Access: "full", Settings: map[string]any{
			"host": "files.example.com", "port": 22, "root": "/srv/account/docs",
			"server_root": "/srv/account",
			"username":    "falco", "password": "test-secret",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sftpReview, err := a.FileTargets.Review(ctx, sftpInstance.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sftpReview.Host != "files.example.com" || sftpReview.Port != 22 ||
		sftpReview.Root != "/srv/account/docs" || sftpReview.ServerRoot != "/srv/account" ||
		sftpReview.PeerIdentity == "" || !sftpReview.RequiresPeerIdentity || !sftpReview.RequiresServerJail ||
		!sftpReview.NonAtomicMutations || !sftpReview.SupportsCreateOnlyWrites ||
		!sftpReview.RequiresCreateOnlyWriteConfirmation ||
		sftpReview.CreateOnlyWritesAccepted {
		t.Fatalf("unexpected SFTP review: %#v", sftpReview)
	}
	if err := a.FileTargets.Approve(ctx, sftpInstance.ID, webDecision(sftpReview.ReviewID, &allowPrivate, testSFTPPin, true)); !errors.Is(err, files.ErrTargetDecisionRequired) {
		t.Fatalf("SFTP approval without mutation-risk acknowledgement = %v", err)
	}
	sftpDecision := webDecision(sftpReview.ReviewID, &allowPrivate, testSFTPPin, true)
	sftpDecision.AcceptNonAtomicMutations = true
	if err := a.FileTargets.Approve(ctx, sftpInstance.ID, sftpDecision); err != nil {
		t.Fatal(err)
	}
	approved, err := a.Plugins.GetInstance(ctx, sftpInstance.ID)
	if err != nil || approved.Settings["host_key_sha256"] != testSFTPPin {
		t.Fatalf("approval did not save the host-key pin: %v %v", approved.Settings, err)
	}
	sftpPlugin, err := a.Plugins.GetPlugin(ctx, sftpInstance.PluginID, sftpInstance.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	if tools, err := a.FileAccountStatus.Tools(ctx, sftpInstance.ID); err != nil || len(tools) != 6 {
		t.Fatalf("SFTP account tools without create-only consent = %v, %v", tools, err)
	}
	sftpBackend, _, err := a.fileOwner.remoteBackend(ctx, sftpInstance, sftpPlugin)
	if err != nil {
		t.Fatalf("construct approved SFTP backend: %v", err)
	}
	if _, ok := sftpBackend.(ownerBinaryDownloader); !ok {
		t.Fatal("approved SFTP backend has no owner binary download hook")
	}
	if _, ok := sftpBackend.(ownerBinaryCreator); ok {
		t.Fatal("SFTP unexpectedly exposes an owner upload hook")
	}
	if a.fileOwner.OwnerUploadAvailable(ctx, sftpInstance.ID) {
		t.Fatal("SFTP binary upload capability is advertised")
	}
	if _, ok := sftpBackend.(ownerBinaryMover); !ok {
		t.Fatal("risk-approved SFTP backend has no owner root-move hook")
	}
	_, err = sftpBackend.Execute(ctx, files.BackendRequest{
		InstanceID: sftpInstance.ID, Operation: files.OpWriteFile,
		Arguments: []byte(`{"parent_id":"abcdefghijklmnopqrstuv","name":"sample.txt","text":"text"}`),
	})
	if !errors.Is(err, filesftp.ErrMutationUnsupported) {
		t.Fatalf("SFTP create without exclusive-create confirmation = %v", err)
	}
	closeOwnerBackend(sftpBackend)()
	if _, err := a.OwnerFiles.Upload(ctx, sftpInstance.ID, "", "unsupported.bin", []byte("no")); !errors.Is(err, web.ErrOwnerUnsupported) {
		t.Fatalf("SFTP owner upload = %v, want explicit unsupported", err)
	}
	if err := a.OwnerFileMutations.Move(ctx, sftpInstance.ID, "owner-file", "owner-folder", "renamed.bin"); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("SFTP owner move with an unknown reference = %v, want not found", err)
	}
	if err := a.OwnerFileMutations.Delete(ctx, sftpInstance.ID, "owner-file"); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("SFTP owner delete with an unknown reference = %v, want not found", err)
	}
	for _, operation := range []string{files.OpListFiles, files.OpReadFile, files.OpSearchFiles} {
		if _, err := a.files.Authorize(ctx, toolFor(t, sftpInstance, operation)); err != nil {
			t.Errorf("approved SFTP read operation %s denied: %v", operation, err)
		}
	}
	if _, err := a.files.Authorize(ctx, toolFor(t, sftpInstance, files.OpWriteFile)); !errors.Is(err, files.ErrToolDenied) {
		t.Errorf("unsupported SFTP operation %s = %v, want denied", files.OpWriteFile, err)
	}
	for _, operation := range []string{files.OpReplaceFile, files.OpMoveFile, files.OpDeleteFile} {
		if _, err := a.files.Authorize(ctx, toolFor(t, sftpInstance, operation)); err != nil {
			t.Errorf("acknowledged SFTP mutation %s denied: %v", operation, err)
		}
	}
	if _, err := a.files.Authorize(ctx, toolFor(t, sftpInstance, files.OpWriteFile)); !errors.Is(err, files.ErrToolDenied) {
		t.Fatalf("SFTP creation without exclusive-create confirmation = %v", err)
	}

	createReview, err := a.FileTargets.Review(ctx, sftpInstance.ID)
	if err != nil {
		t.Fatal(err)
	}
	createDecision := webDecision(createReview.ReviewID, &allowPrivate, testSFTPPin, true)
	createDecision.AcceptNonAtomicMutations = true
	createDecision.AcceptCreateOnlyWrites = true
	if err := a.FileTargets.Approve(ctx, sftpInstance.ID, createDecision); err != nil {
		t.Fatalf("separately approve create-only writes: %v", err)
	}
	if _, err := a.files.Authorize(ctx, toolFor(t, sftpInstance, files.OpWriteFile)); err != nil {
		t.Fatalf("create-only SFTP operation after separate confirmation denied: %v", err)
	}
	createBackend, _, err := a.fileOwner.remoteBackend(ctx, sftpInstance, sftpPlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := createBackend.(ownerBinaryCreator); !ok {
		t.Fatal("exclusive-create-approved SFTP backend has no owner upload hook")
	}
	if !a.fileOwner.OwnerUploadAvailable(ctx, sftpInstance.ID) {
		t.Fatal("exclusive-create-approved SFTP owner upload capability is not exposed")
	}
	_, err = createBackend.Execute(ctx, files.BackendRequest{
		InstanceID: sftpInstance.ID, Operation: files.OpWriteFile,
		Arguments: []byte(`{"parent_id":"abcdefghijklmnopqrstuv","name":"sample.txt","text":"text"}`),
	})
	if !errors.Is(err, files.ErrBackendOperation) {
		t.Fatalf("create-only backend was not enabled after confirmation: %v", err)
	}
	closeOwnerBackend(createBackend)()

	pendingReview, err := a.FileTargets.Review(ctx, sftpInstance.ID)
	if err != nil {
		t.Fatal(err)
	}
	pendingDecision := webDecision(pendingReview.ReviewID, &allowPrivate, testSFTPPin, true)
	pendingDecision.AcceptNonAtomicMutations = true
	pendingDecision.AcceptCreateOnlyWrites = true
	cached, err := a.fileOwner.refs.Issue(ctx, sftpInstance.ID, sftp.ID, sftp.Version, []files.ReferenceInput{{
		Locator: "cached.bin", Name: "cached.bin", Kind: files.ReferenceFile,
	}})
	if err != nil || len(cached) != 1 {
		t.Fatalf("create cached reference before owner revoke: %v", err)
	}
	revoker, ok := a.FileTargets.(web.FileEndpointRevoker)
	if !ok {
		t.Fatal("owner endpoint revoke hook was not wired")
	}
	if err := revoker.RevokeTarget(ctx, sftpInstance.ID); err != nil {
		t.Fatal(err)
	}
	if a.fileOwner.OwnerUploadAvailable(ctx, sftpInstance.ID) {
		t.Fatal("revoked SFTP owner upload capability is still exposed")
	}
	if tools, err := a.FileAccountStatus.Tools(ctx, sftpInstance.ID); err != nil || len(tools) != 0 {
		t.Fatalf("SFTP account tools after owner revoke = %v, %v", tools, err)
	}
	if err := a.FileAccountStatus.Check(ctx, sftpInstance.ID); !errors.Is(err, files.ErrTargetUnapproved) {
		t.Fatalf("SFTP connection check after owner revoke = %v", err)
	}
	if _, err := a.fileOwner.refs.Resolve(ctx, sftpInstance.ID, cached[0].ID, files.ReferenceFile); !errors.Is(err, files.ErrReferenceNotFound) {
		t.Fatalf("cached file reference after owner revoke = %v", err)
	}
	if _, err := a.files.Authorize(ctx, toolFor(t, sftpInstance, files.OpReadFile)); !errors.Is(err, files.ErrTargetUnapproved) {
		t.Fatalf("SFTP read after revoke = %v", err)
	}
	storedTools, err := toolpolicy.NewStore(a.DB).List(ctx, sftpInstance.ID)
	if err != nil || len(storedTools) != 0 {
		t.Fatalf("worker tool sync after owner revoke = %d, %v", len(storedTools), err)
	}
	revokedReview, err := a.FileTargets.Review(ctx, sftpInstance.ID)
	if err != nil || revokedReview.Approved || revokedReview.CreateOnlyWritesAccepted ||
		revokedReview.ReviewID == pendingReview.ReviewID {
		t.Fatalf("owner revoke did not require a new review: %#v, %v", revokedReview, err)
	}
	if err := a.FileTargets.Approve(ctx, sftpInstance.ID, pendingDecision); !errors.Is(err, files.ErrTargetUnapproved) {
		t.Fatalf("pending approval decision after owner revoke = %v", err)
	}
	freshDecision := webDecision(revokedReview.ReviewID, &allowPrivate, testSFTPPin, true)
	freshDecision.AcceptNonAtomicMutations = true
	freshDecision.AcceptCreateOnlyWrites = true
	if err := a.FileTargets.Approve(ctx, sftpInstance.ID, freshDecision); err != nil {
		t.Fatalf("fresh owner reapproval: %v", err)
	}
	if _, err := a.files.Authorize(ctx, toolFor(t, sftpInstance, files.OpReadFile)); err != nil {
		t.Fatalf("SFTP read after fresh owner reapproval: %v", err)
	}
	if !a.fileOwner.OwnerUploadAvailable(ctx, sftpInstance.ID) {
		t.Fatal("fresh owner reapproval did not restore confirmed upload capability")
	}
	storedTools, err = toolpolicy.NewStore(a.DB).List(ctx, sftpInstance.ID)
	if err != nil || len(storedTools) != len(sftpFileOperations) {
		t.Fatalf("worker tool sync after fresh owner reapproval = %d, %v", len(storedTools), err)
	}
	if err := a.Plugins.SetHealth(ctx, sftpInstance.ID, "ok", "checked"); err != nil {
		t.Fatal(err)
	}
	rotated := make(map[string]any, len(sftpInstance.Settings)+1)
	for key, value := range sftpInstance.Settings {
		rotated[key] = value
	}
	rotated["password"] = "rotated-test-secret"
	if _, err := a.Plugins.UpdateSettings(ctx, sftpInstance.ID, rotated, nil, nil, nil); err != nil {
		t.Fatalf("rotate file-account secret: %v", err)
	}
	if kept, err := a.Plugins.GetInstance(ctx, sftpInstance.ID); err != nil || kept.Settings["host_key_sha256"] != testSFTPPin {
		t.Fatalf("settings update dropped the saved host-key pin: %v %v", kept.Settings, err)
	}
	if _, found, err := a.Plugins.GetHealth(ctx, sftpInstance.ID); err != nil || found {
		t.Fatalf("file health survived secret rotation: found=%v err=%v", found, err)
	}
}

// TestSFTPHostKeyPinIsSavedOnlyByApproval checks that a typed pin is refused, that an account has no
// backend before approval, that approval saves the pin, and that a changed server key fails closed.
func TestSFTPHostKeyPinIsSavedOnlyByApproval(t *testing.T) {
	ctx := context.Background()
	restoreObserver := observeSFTPPeer
	observeSFTPPeer = func(context.Context, string, bool) (string, error) { return testSFTPPin, nil }
	t.Cleanup(func() { observeSFTPPeer = restoreObserver })
	a, err := New(ctx, Options{DataDir: t.TempDir(), Origin: "http://127.0.0.1:8484"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	sftp, err := a.Plugins.InstallBuiltIn(ctx, bundled.SFTPFiles)
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{
		"host": "files.example.com", "port": 22, "root": "/srv/account/docs",
		"server_root": "/srv/account", "username": "falco", "password": "test-secret",
	}
	typed := map[string]any{"host_key_sha256": testSFTPPin}
	for key, value := range settings {
		typed[key] = value
	}
	if _, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "sftp-typed", PluginID: sftp.ID, PluginVersion: sftp.Version,
		Name: "Typed pin", Enabled: true, Deletable: true, ApprovePermissions: true,
		Access: "read", Settings: typed,
	}); !errors.Is(err, plugins.ErrInvalid) {
		t.Fatalf("typed host-key pin accepted on create: %v", err)
	}

	inst, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "sftp-pin", PluginID: sftp.ID, PluginVersion: sftp.Version,
		Name: "Pin test", Enabled: true, Deletable: true, ApprovePermissions: true,
		Access: "read", Settings: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.FileAccountStatus.Check(ctx, inst.ID); !errors.Is(err, files.ErrTargetUnapproved) {
		t.Fatalf("account without an approved pin checked = %v", err)
	}
	review, err := a.FileTargets.Review(ctx, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	allowPrivate := false
	decision := webDecision(review.ReviewID, &allowPrivate, testSFTPPin, true)
	decision.AcceptNonAtomicMutations = true
	if err := a.FileTargets.Approve(ctx, inst.ID, decision); err != nil {
		t.Fatal(err)
	}
	approved, err := a.Plugins.GetInstance(ctx, inst.ID)
	if err != nil || approved.Settings["host_key_sha256"] != testSFTPPin {
		t.Fatalf("approval did not save the pin: %v %v", approved.Settings, err)
	}

	changed := "SHA256:" + strings.Repeat("B", 42) + "E"
	observeSFTPPeer = func(context.Context, string, bool) (string, error) { return changed, nil }
	if _, err := a.FileTargets.Review(ctx, inst.ID); !errors.Is(err, files.ErrPeerIdentityMismatch) {
		t.Fatalf("review with a changed server key = %v, want identity mismatch", err)
	}
	if err := a.FileTargets.Approve(ctx, inst.ID, decision); err == nil {
		t.Fatal("approval accepted a changed server key")
	}
	after, err := a.Plugins.GetInstance(ctx, inst.ID)
	if err != nil || after.Settings["host_key_sha256"] != testSFTPPin {
		t.Fatalf("a changed server key replaced the saved pin: %v %v", after.Settings, err)
	}
}

// toolFor builds one exact tool definition for an already created files instance.
func toolFor(t *testing.T, instance plugins.Instance, operation string) toolpolicy.Tool {
	t.Helper()
	tools, err := files.Tools(instance.ID, instance.Name, "full")
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == operation {
			return tool
		}
	}
	t.Fatalf("tool %q is not in the fixed files contract", operation)
	return toolpolicy.Tool{}
}

// webDecision translates explicit test choices to the owner endpoint callback contract.
// An empty identity means the review showed no peer identity to confirm.
func webDecision(reviewID string, allowPrivate *bool, peerIdentity string, jail bool) web.FileEndpointDecision {
	return web.FileEndpointDecision{
		ReviewID: reviewID, AllowPrivateNetwork: allowPrivate,
		ConfirmPeerIdentity: peerIdentity != "", PeerIdentity: peerIdentity,
		ConfirmServerJail: jail, Approve: true,
	}
}

// TestFileConnectorSFTPIdentityFlow checks the add-account path: the fingerprint is asked for once, saved on
// connect, reused afterwards, and forgotten when the server address changes.
func TestFileConnectorSFTPIdentityFlow(t *testing.T) {
	ctx := context.Background()
	restoreObserver := observeSFTPPeer
	observeSFTPPeer = func(context.Context, string, bool) (string, error) { return testSFTPPin, nil }
	t.Cleanup(func() { observeSFTPPeer = restoreObserver })
	a, err := New(ctx, Options{DataDir: t.TempDir(), Origin: "http://127.0.0.1:8484"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	sftp, err := a.Plugins.InstallBuiltIn(ctx, bundled.SFTPFiles)
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{"host": "files.example.com", "port": 22, "root": "/", "username": "falco", "password": "secret"}
	var need *files.IdentityRequiredError
	err = a.FileConnector.Test(ctx, files.ConnectionTest{Plugin: sftp, Settings: settings})
	if !errors.As(err, &need) || need.Identity != testSFTPPin {
		t.Fatalf("test without a confirmed fingerprint = %v", err)
	}
	if host, port := need.HostPort(); host != "files.example.com" || port != 22 {
		t.Fatalf("fingerprint request names %s:%d", host, port)
	}
	inst, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "sftp-new", PluginID: sftp.ID, PluginVersion: sftp.Version, Name: "SFTP", Enabled: true,
		Deletable: true, ApprovePermissions: true, ApprovePrivateNet: true, Access: "read", Settings: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.FileConnector.Connect(ctx, inst.ID, testSFTPPin); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if tools, err := a.FileAccountStatus.Tools(ctx, inst.ID); err != nil || len(tools) == 0 {
		t.Fatalf("no tools after connect: %v %v", tools, err)
	}
	saved, _ := a.Plugins.GetInstance(ctx, inst.ID)
	if saved.Settings["host_key_sha256"] != testSFTPPin {
		t.Fatalf("fingerprint not saved: %v", saved.Settings)
	}
	if err := a.FileConnector.Connect(ctx, inst.ID, ""); err != nil {
		t.Fatalf("reconnect with the saved fingerprint: %v", err)
	}
	if err := a.FileConnector.ForgetIdentity(ctx, inst.ID); err != nil {
		t.Fatal(err)
	}
	cleared, _ := a.Plugins.GetInstance(ctx, inst.ID)
	if v, ok := cleared.Settings["host_key_sha256"]; ok && v != "" {
		t.Fatalf("fingerprint not forgotten: %v", cleared.Settings)
	}
}
