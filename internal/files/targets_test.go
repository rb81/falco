// This file tests approval freshness, explicit decisions, and backend capability filtering.
package files

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"falco/internal/plugins"
	"falco/internal/toolpolicy"
)

const remoteTestPlugin = `/*
---
id: test-remote-files
name: Test remote files
version: 1.0.0
adapter: files
backend: test-remote
purpose: Test explicit remote target approval.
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
---
*/
export default {};
`

type testTargetPolicy struct {
	requireServerRoot        bool
	nonAtomic                *bool
	supportsCreateOnlyWrites bool
}

func (p testTargetPolicy) InspectTarget(settings map[string]any) (TargetSpec, error) {
	endpoint, eok := settings["endpoint"].(string)
	root, rok := settings["root"].(string)
	if !eok || !rok || endpoint == "" || root == "" {
		return TargetSpec{}, ErrTargetUnapproved
	}
	serverRoot := ""
	pin := ""
	if p.requireServerRoot {
		serverRoot = "/account"
		pin = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	}
	nonAtomic := false
	if p.nonAtomic != nil {
		nonAtomic = *p.nonAtomic
	}
	return TargetSpec{
		Endpoint: endpoint, Root: root, ServerRoot: serverRoot,
		HostKeyPin: pin, NonAtomicMutations: nonAtomic,
		SupportsCreateOnlyWrites:            p.supportsCreateOnlyWrites,
		RequiresCreateOnlyWriteConfirmation: p.supportsCreateOnlyWrites,
	}, nil
}

func (p testTargetPolicy) RequiresServerRootConfirmation() bool   { return p.requireServerRoot }
func (p testTargetPolicy) RequiresPeerIdentityConfirmation() bool { return p.requireServerRoot }

func newTargetTestClient(t *testing.T, requireServerRoot bool, nonAtomic *bool, supportsCreateOnlyWrites bool) (*TargetApprovals, *Client, *plugins.Store, *toolpolicy.Store, string) {
	t.Helper()
	ctx := context.Background()
	db, store, policy := newTestStores(t)
	plugin, err := store.InstallBuiltIn(ctx, remoteTestPlugin)
	if err != nil {
		t.Fatal(err)
	}
	instanceID := "remote-instance"
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: instanceID, PluginID: plugin.ID, PluginVersion: plugin.Version,
		Name: "Remote", Enabled: true, Deletable: true, ApprovePermissions: true,
		Access: "full", Settings: map[string]any{
			"endpoint": "remote.example:22", "root": "/account/docs",
		},
	}); err != nil {
		t.Fatal(err)
	}
	backends := NewBackendRegistry()
	operations := []string{OpListFiles, OpReadFile, OpSearchFiles}
	if nonAtomic != nil {
		operations = append(operations, OpReplaceFile, OpMoveFile, OpDeleteFile)
	}
	if supportsCreateOnlyWrites {
		operations = append(operations, OpWriteFile)
	}
	if err := backends.RegisterOperations("test-remote", operations, testTargetPolicy{
		requireServerRoot: requireServerRoot, nonAtomic: nonAtomic,
		supportsCreateOnlyWrites: supportsCreateOnlyWrites,
	}, func(context.Context, BackendConfig) (Backend, error) {
		return targetTestBackend{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	targets := NewTargetApprovals(db, store, backends)
	client := NewRuntime(nil, store, policy, nil, backends, 0)
	client.SetTargetApprovals(targets)
	return targets, client, store, policy, instanceID
}

type targetTestBackend struct{}

func (targetTestBackend) Execute(context.Context, BackendRequest) (json.RawMessage, error) {
	return json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`), nil
}

func TestTargetApprovalRequiresExplicitChoicesAndTracksCurrentSettings(t *testing.T) {
	ctx := context.Background()
	targets, client, store, _, instanceID := newTargetTestClient(t, true, nil, false)
	proposal, err := targets.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Endpoint != "remote.example:22" || proposal.Root != "/account/docs" ||
		proposal.ServerRoot != "/account" || !proposal.RequiresPrivateNetworkChoice ||
		!proposal.RequiresServerRootConfirmation || len(proposal.SupportedOperations) != 3 {
		t.Fatalf("unexpected proposal: %#v", proposal)
	}
	repeated, err := targets.InspectTarget(ctx, instanceID)
	if err != nil || repeated.ProposalID != proposal.ProposalID || len(proposal.ProposalID) != 32 {
		t.Fatalf("unchanged review token = %q, %v; want stable random 32-character ID", repeated.ProposalID, err)
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{ProposalID: proposal.ProposalID}); !errors.Is(err, ErrTargetDecisionRequired) {
		t.Fatalf("missing explicit choices = %v", err)
	}
	private := false
	confirm := true
	decision := TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
		ConfirmPeerIdentity: true, PeerIdentity: proposal.HostKeyPin, ConfirmServerRoot: &confirm,
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, decision); err != nil {
		t.Fatal(err)
	}
	approvedReview, err := targets.InspectTarget(ctx, instanceID)
	if err != nil || !approvedReview.Approved || approvedReview.ProposalID == proposal.ProposalID {
		t.Fatalf("approved review did not rotate its one-shot token: %#v, %v", approvedReview, err)
	}
	inst, err := store.GetInstance(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := targets.ApprovedTarget(ctx, inst, plugin); err != nil {
		t.Fatalf("fresh target grant rejected: %v", err)
	}
	tools, err := client.toolsForInstance(ctx, inst)
	if err != nil || len(tools) != 3 {
		t.Fatalf("read-only backend tools = %d, %v", len(tools), err)
	}
	for _, tool := range tools {
		if tool.Name == OpWriteFile || tool.Name == OpReplaceFile || tool.Name == OpMoveFile || tool.Name == OpDeleteFile {
			t.Fatalf("unsupported SFTP-style mutation exposed: %s", tool.Name)
		}
	}
	if _, err := store.UpdateSettings(ctx, instanceID, map[string]any{
		"endpoint": "new.example:22", "root": "/account/docs",
	}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	inst, err = store.GetInstance(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err = store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := targets.ApprovedTarget(ctx, inst, plugin); !errors.Is(err, ErrTargetUnapproved) {
		t.Fatalf("changed endpoint retained target grant: %v", err)
	}
	changedReview, err := targets.InspectTarget(ctx, instanceID)
	if err != nil || changedReview.ProposalID == approvedReview.ProposalID {
		t.Fatalf("changed endpoint reused a review token: %#v, %v", changedReview, err)
	}
	if tools, err := client.toolsForInstance(ctx, inst); err != nil || len(tools) != 0 {
		t.Fatalf("tools after target change = %d, %v", len(tools), err)
	}
}

func TestTargetApprovalBindsDecisionToExactProposal(t *testing.T) {
	ctx := context.Background()
	targets, _, _, _, instanceID := newTargetTestClient(t, false, nil, false)
	proposal, err := targets.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	private := true
	stale := TargetApprovalDecision{ProposalID: "different", AllowPrivateNetwork: &private}
	if _, err := targets.ApproveTarget(ctx, instanceID, stale); !errors.Is(err, ErrTargetDecisionRequired) {
		t.Fatalf("stale proposal decision = %v", err)
	}
	confirm := true
	if _, err := targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
		ConfirmPeerIdentity: true, ConfirmServerRoot: &confirm,
	}); !errors.Is(err, ErrTargetUnapproved) {
		t.Fatalf("server-root assertion on backend without jail requirement = %v", err)
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
		AcceptCreateOnlyWrites: true,
	}); !errors.Is(err, ErrTargetUnapproved) {
		t.Fatalf("create-only write acceptance on unsupported backend = %v", err)
	}
}

// TestNonAtomicMutationsRequireAndBindExplicitAcceptance protects SFTP-style mutation exposure.
func TestNonAtomicMutationsRequireAndBindExplicitAcceptance(t *testing.T) {
	ctx := context.Background()
	required := true
	targets, client, store, _, instanceID := newTargetTestClient(t, false, &required, true)
	proposal, err := targets.InspectTarget(ctx, instanceID)
	if err != nil || !proposal.NonAtomicMutations {
		t.Fatalf("non-atomic risk proposal = %#v, %v", proposal, err)
	}
	private := false
	withoutAcceptance := TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, withoutAcceptance); !errors.Is(err, ErrTargetDecisionRequired) {
		t.Fatalf("approval without mutation-risk acceptance = %v", err)
	}

	required = false
	changed, err := targets.InspectTarget(ctx, instanceID)
	if err != nil || changed.NonAtomicMutations || changed.ProposalID == proposal.ProposalID {
		t.Fatalf("risk-policy change reused review token: %#v, %v", changed, err)
	}
	withoutAcceptance.AcceptNonAtomicMutations = true
	if _, err := targets.ApproveTarget(ctx, instanceID, withoutAcceptance); !errors.Is(err, ErrTargetDecisionRequired) {
		t.Fatalf("old review accepted after risk-policy change = %v", err)
	}

	required = true
	proposal, err = targets.InspectTarget(ctx, instanceID)
	if err != nil || !proposal.NonAtomicMutations {
		t.Fatalf("restored risk proposal = %#v, %v", proposal, err)
	}
	accepted := TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
		AcceptNonAtomicMutations: true,
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, accepted); err != nil {
		t.Fatalf("approve acknowledged target: %v", err)
	}
	inst, err := store.GetInstance(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := targets.ApprovedTarget(ctx, inst, plugin)
	if err != nil || !grant.NonAtomicMutationsAccepted {
		t.Fatalf("persisted mutation-risk grant = %#v, %v", grant, err)
	}
	tools, err := client.toolsForInstance(ctx, inst)
	if err != nil || len(tools) != 6 {
		t.Fatalf("tools after mutation-risk acceptance = %d, %v", len(tools), err)
	}
	for _, tool := range tools {
		if tool.Name == OpWriteFile {
			t.Fatal("create-only write exposed without its separate acceptance")
		}
	}

	allTools, err := Tools(instanceID, "Remote", "full")
	if err != nil {
		t.Fatal(err)
	}
	var writeTool toolpolicy.Tool
	for _, tool := range allTools {
		if tool.Name == OpWriteFile {
			writeTool = tool
			break
		}
	}
	if _, err := client.Authorize(ctx, writeTool); !errors.Is(err, ErrToolDenied) {
		t.Fatalf("create-only tool without separate acceptance = %v", err)
	}
	secondReview, err := targets.InspectTarget(ctx, instanceID)
	if err != nil || !secondReview.Approved || !secondReview.SupportsCreateOnlyWrites ||
		!secondReview.RequiresCreateOnlyWriteConfirmation {
		t.Fatalf("create-only review after target approval = %#v, %v", secondReview, err)
	}
	if _, err := targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{
		ProposalID: secondReview.ProposalID, AllowPrivateNetwork: &private,
		AcceptNonAtomicMutations: true, AcceptCreateOnlyWrites: true,
	}); err != nil {
		t.Fatalf("separately approve create-only writes: %v", err)
	}
	tools, err = client.toolsForInstance(ctx, inst)
	if err != nil || len(tools) != 7 {
		t.Fatalf("tools after create-only acceptance = %d, %v", len(tools), err)
	}
	if err := client.Sync(ctx, instanceID); err != nil {
		t.Fatalf("sync tools after create-only acceptance: %v", err)
	}
	if _, err := client.Authorize(ctx, writeTool); err != nil {
		t.Fatalf("create-only tool after explicit acceptance denied: %v", err)
	}

	required = false
	changed, err = targets.InspectTarget(ctx, instanceID)
	if err != nil || changed.ProposalID == secondReview.ProposalID || changed.Approved {
		t.Fatalf("grant survived risk requirement change: %#v, %v", changed, err)
	}
	if _, err := targets.ApprovedTarget(ctx, inst, plugin); !errors.Is(err, ErrTargetUnapproved) {
		t.Fatalf("grant with stale risk acknowledgement = %v", err)
	}
	if tools, err := client.toolsForInstance(ctx, inst); err != nil || len(tools) != 0 {
		t.Fatalf("tools after risk requirement change = %d, %v", len(tools), err)
	}
}

// TestCreateOnlyRevocationRejectsStaleBackendAndWaitsForActiveMutation covers both grant revalidation and revocation ordering.
func TestCreateOnlyRevocationRejectsStaleBackendAndWaitsForActiveMutation(t *testing.T) {
	ctx := context.Background()
	required := true
	targets, client, store, _, instanceID := newTargetTestClient(t, false, &required, true)
	private := false
	approve := func(acceptCreateOnly bool) {
		t.Helper()
		proposal, err := targets.InspectTarget(ctx, instanceID)
		if err != nil {
			t.Fatal(err)
		}
		_, err = targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{
			ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
			AcceptNonAtomicMutations: true, AcceptCreateOnlyWrites: acceptCreateOnly,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	approve(true)

	inst, err := store.GetInstance(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := client.toolsForInstance(ctx, inst)
	if err != nil {
		t.Fatal(err)
	}
	var writeTool toolpolicy.Tool
	for _, tool := range tools {
		if tool.Name == OpWriteFile {
			writeTool = tool
			break
		}
	}
	if writeTool.Name == "" {
		t.Fatal("create-only tool missing after explicit acceptance")
	}
	if err := client.Sync(ctx, instanceID); err != nil {
		t.Fatal(err)
	}
	args := []byte(`{"name":"new.txt","text":"hello"}`)
	if _, err := client.AuthorizeRequest(ctx, writeTool, args); err != nil {
		t.Fatalf("authorize write before revocation: %v", err)
	}
	stale, err := targets.CurrentApproval(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}

	approve(false)
	called := false
	err = targets.withCurrentApproval(ctx, instanceID, stale, func() error {
		called = true
		return nil
	})
	if !errors.Is(err, ErrTargetUnapproved) || called {
		t.Fatalf("stale create-only approval executed mutation: error=%v called=%v", err, called)
	}

	approve(true)
	current, err := targets.CurrentApproval(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Sync(ctx, instanceID); err != nil {
		t.Fatal(err)
	}
	review, err := targets.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	decision := TargetApprovalDecision{
		ProposalID: review.ProposalID, AllowPrivateNetwork: &private,
		AcceptNonAtomicMutations: true,
	}
	blocking := &blockingTargetBackend{entered: make(chan struct{}), release: make(chan struct{})}
	capability := &operationCapability{
		client: client, tool: writeTool, args: args, backend: blocking,
		instanceID: instanceID, target: &current, targets: targets,
	}
	operationDone := make(chan error, 1)
	go func() {
		_, err := capability.Execute(ctx)
		operationDone <- err
	}()
	select {
	case <-blocking.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("backend mutation did not start")
	}
	approvalDone := make(chan error, 1)
	go func() {
		_, err := targets.ApproveTarget(ctx, instanceID, decision)
		approvalDone <- err
	}()
	select {
	case err := <-approvalDone:
		t.Fatalf("create-only consent was revoked during an active mutation: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(blocking.release)
	if err := <-operationDone; err != nil {
		t.Fatalf("complete in-flight mutation: %v", err)
	}
	if err := <-approvalDone; err != nil {
		t.Fatalf("revoke create-only consent after mutation: %v", err)
	}
	current, err = targets.CurrentApproval(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if current.CreateOnlyWritesAccepted {
		t.Fatal("create-only consent remained enabled after revocation")
	}
}

// TestSameTargetApprovalComparesEveryConsentField protects future additions to target grants.
func TestSameTargetApprovalComparesEveryConsentField(t *testing.T) {
	base := TargetApproval{
		InstanceID: "instance", Backend: "sftp", Endpoint: "files.example:22",
		Root: "/docs", ServerRoot: "/account", HostKeyPin: "SHA256:pin",
		AllowPrivateNetwork: true, PeerIdentityConfirmed: true, ServerRootConfirmed: true,
		NonAtomicMutationsAccepted: true, SupportsCreateOnlyWrites: true,
		RequiresCreateOnlyWriteConfirmation: true, CreateOnlyWritesAccepted: true,
	}
	tests := map[string]func(*TargetApproval){
		"private network": func(a *TargetApproval) { a.AllowPrivateNetwork = false },
		"peer identity":   func(a *TargetApproval) { a.PeerIdentityConfirmed = false },
		"server root":     func(a *TargetApproval) { a.ServerRootConfirmed = false },
		"non-atomic risk": func(a *TargetApproval) { a.NonAtomicMutationsAccepted = false },
		"create-only":     func(a *TargetApproval) { a.CreateOnlyWritesAccepted = false },
		"create support":  func(a *TargetApproval) { a.SupportsCreateOnlyWrites = false },
		"create warning":  func(a *TargetApproval) { a.RequiresCreateOnlyWriteConfirmation = false },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			changed := base
			change(&changed)
			if sameTargetApproval(base, changed) {
				t.Fatal("changed target consent or capability compared equal")
			}
		})
	}
}

type blockingTargetBackend struct {
	entered chan struct{}
	release chan struct{}
}

// Execute blocks until the test releases an in-flight create-only mutation.
func (b *blockingTargetBackend) Execute(context.Context, BackendRequest) (json.RawMessage, error) {
	close(b.entered)
	<-b.release
	return json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`), nil
}

// TestTargetLeaseCoordinatesInstanceChanges covers every store path that can invalidate a remote grant.
func TestTargetLeaseCoordinatesInstanceChanges(t *testing.T) {
	for _, change := range []string{"settings", "enabled", "network", "upgrade", "apply-upgrade", "delete", "uninstall"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			targets, _, store, _, instanceID := newTargetTestClient(t, false, nil, false)
			proposal, err := targets.InspectTarget(ctx, instanceID)
			if err != nil {
				t.Fatal(err)
			}
			private := false
			if _, err := targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{
				ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
			}); err != nil {
				t.Fatal(err)
			}
			current, err := targets.CurrentApproval(ctx, instanceID)
			if err != nil {
				t.Fatal(err)
			}
			if change == "upgrade" || change == "apply-upgrade" {
				if _, err := store.InstallBuiltIn(ctx, strings.Replace(remoteTestPlugin, "version: 1.0.0", "version: 1.1.0", 1)); err != nil {
					t.Fatal(err)
				}
			}
			release, err := targets.AcquireCurrentApproval(ctx, instanceID, current)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				var err error
				switch change {
				case "settings":
					_, err = store.UpdateSettings(ctx, instanceID, map[string]any{
						"endpoint": "other.example:22", "root": "/account/docs",
					}, nil, nil, nil)
				case "enabled":
					err = store.SetEnabled(ctx, instanceID, false)
				case "network":
					err = store.ApproveInstance(ctx, instanceID, false, true)
				case "upgrade":
					err = store.UpgradeInstances(ctx, "test-remote-files", "1.1.0")
				case "apply-upgrade":
					err = store.ApplyUpgrade(ctx, instanceID, "")
				case "delete":
					err = store.DeleteInstance(ctx, instanceID)
				case "uninstall":
					err = store.Uninstall(ctx, "test-remote-files")
				}
				done <- err
			}()
			select {
			case err := <-done:
				release()
				t.Fatalf("instance changed while grant lease held: %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			release()
			if err := <-done; err != nil {
				t.Fatalf("change instance after lease release: %v", err)
			}
			if release, err := targets.AcquireCurrentApproval(ctx, instanceID, current); !errors.Is(err, ErrTargetUnapproved) {
				if release != nil {
					release()
				}
				t.Fatalf("stale grant usable after %s: %v", change, err)
			}
		})
	}
}

// TestTargetLeasesDoNotBlockUnrelatedAccounts checks instance changes, endpoint grants and other-plugin lifecycle work during a blocked backend call.
func TestTargetLeasesDoNotBlockUnrelatedAccounts(t *testing.T) {
	for _, change := range []string{"same-plugin-settings", "same-plugin-revoke", "same-plugin-approve", "other-plugin-upgrade", "other-plugin-uninstall"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			targets, _, store, _, activeID := newTargetTestClient(t, false, nil, false)
			otherPluginID := "test-remote-files"
			if strings.HasPrefix(change, "other-plugin") {
				otherPluginID = "other-remote-files"
				source := strings.ReplaceAll(remoteTestPlugin, "test-remote-files", otherPluginID)
				if _, err := store.InstallBuiltIn(ctx, source); err != nil {
					t.Fatal(err)
				}
				if _, err := store.InstallBuiltIn(ctx, strings.Replace(source, "version: 1.0.0", "version: 1.1.0", 1)); err != nil {
					t.Fatal(err)
				}
			}
			otherID := "other-account"
			if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
				ID: otherID, PluginID: otherPluginID, PluginVersion: "1.0.0",
				Name: "Other", Enabled: true, Deletable: true, ApprovePermissions: true, Access: "full",
				Settings: map[string]any{"endpoint": "other.example:22", "root": "/account/docs"},
			}); err != nil {
				t.Fatal(err)
			}
			private := false
			for _, id := range []string{activeID, otherID} {
				proposal, err := targets.InspectTarget(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := targets.ApproveTarget(ctx, id, TargetApprovalDecision{
					ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
				}); err != nil {
					t.Fatal(err)
				}
			}
			pending, err := targets.InspectTarget(ctx, otherID)
			if err != nil {
				t.Fatal(err)
			}
			current, err := targets.CurrentApproval(ctx, activeID)
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			activeDone := make(chan error, 1)
			go func() {
				activeDone <- targets.withCurrentApproval(ctx, activeID, current, func() error {
					close(entered)
					<-release
					return nil
				})
			}()
			select {
			case <-entered:
			case err := <-activeDone:
				t.Fatalf("active backend lease failed: %v", err)
			case <-time.After(2 * time.Second):
				t.Fatal("active backend lease did not start")
			}
			defer func() {
				close(release)
				if err := <-activeDone; err != nil {
					t.Errorf("active backend lease failed: %v", err)
				}
			}()
			done := make(chan error, 1)
			go func() {
				var err error
				switch change {
				case "same-plugin-settings":
					_, err = store.UpdateSettings(ctx, otherID, map[string]any{
						"endpoint": "changed.example:22", "root": "/account/docs",
					}, nil, nil, nil)
				case "same-plugin-revoke":
					err = targets.RevokeTarget(ctx, otherID)
				case "same-plugin-approve":
					_, err = targets.ApproveTarget(ctx, otherID, TargetApprovalDecision{
						ProposalID: pending.ProposalID, AllowPrivateNetwork: &private,
					})
				case "other-plugin-upgrade":
					err = store.UpgradeInstances(ctx, otherPluginID, "1.1.0")
				case "other-plugin-uninstall":
					err = store.Uninstall(ctx, otherPluginID)
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("unrelated account change failed: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("unrelated account change waited for the active backend operation")
			}
		})
	}
}

// TestTargetApprovalFollowsPluginUpgrade checks a saved server approval survives a plugin update: when
// only the plugin digest differs (the instance's own approval already moved to the new version) the
// approval is renewed instead of silently disconnecting the account.
func TestTargetApprovalFollowsPluginUpgrade(t *testing.T) {
	ctx := context.Background()
	targets, _, store, _, instanceID := newTargetTestClient(t, true, nil, false)
	proposal, err := targets.InspectTarget(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	private, confirm := false, true
	if _, err := targets.ApproveTarget(ctx, instanceID, TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
		ConfirmPeerIdentity: true, PeerIdentity: proposal.HostKeyPin, ConfirmServerRoot: &confirm,
	}); err != nil {
		t.Fatal(err)
	}
	// An older plugin version's digest, as left behind by an upgrade.
	if _, err := targets.db.ExecContext(ctx, `UPDATE file_target_approvals SET plugin_digest = ? WHERE instance_id = ?`,
		make([]byte, 32), instanceID); err != nil {
		t.Fatal(err)
	}
	inst, err := store.GetInstance(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := targets.ApprovedTarget(ctx, inst, plugin); err != nil {
		t.Fatalf("approval did not follow the plugin upgrade: %v", err)
	}
	var digest []byte
	if err := targets.db.QueryRowContext(ctx, `SELECT plugin_digest FROM file_target_approvals WHERE instance_id = ?`, instanceID).Scan(&digest); err != nil ||
		string(digest) != string(plugin.Digest[:]) {
		t.Fatalf("approval digest not renewed: %v", err)
	}
}
