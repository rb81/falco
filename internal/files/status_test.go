// This file tests live tool reporting and non-mutating, authorized connection checks.
package files

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/plugins"
	"falco/internal/toolpolicy"
)

type statusTestBackend struct {
	mu       sync.Mutex
	reply    json.RawMessage
	err      error
	requests []BackendRequest
	before   func(context.Context)
	closed   int
}

// Execute records the fixed operation and returns one configured test listing.
func (b *statusTestBackend) Execute(ctx context.Context, request BackendRequest) (json.RawMessage, error) {
	b.mu.Lock()
	b.requests = append(b.requests, request)
	b.mu.Unlock()
	if b.before != nil {
		b.before(ctx)
	}
	return b.reply, b.err
}

// Close records cleanup of each call-scoped connection.
func (b *statusTestBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed++
	return nil
}

// CallScoped marks this backend as an individually closed connection.
func (*statusTestBackend) CallScoped() {}

// newStatusTestClient creates an approved plugin account whose remote endpoint still needs approval.
func newStatusTestClient(t *testing.T, backend *statusTestBackend) (*Client, *TargetApprovals, *plugins.Store, *sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	db, store, policy := newTestStores(t)
	plugin, err := store.InstallBuiltIn(ctx, remoteTestPlugin)
	if err != nil {
		t.Fatal(err)
	}
	id := "status-test"
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: id, PluginID: plugin.ID, PluginVersion: plugin.Version, Name: "Status",
		Enabled: true, Deletable: true, ApprovePermissions: true, Access: "full",
		Settings: map[string]any{"endpoint": "files.example:22", "root": "/docs"},
	}); err != nil {
		t.Fatal(err)
	}
	registry := NewBackendRegistry()
	if err := registry.RegisterOperations("test-remote", allOperationNames(), testTargetPolicy{},
		func(context.Context, BackendConfig) (Backend, error) { return backend, nil }); err != nil {
		t.Fatal(err)
	}
	targets := NewTargetApprovals(db, store, registry)
	client := NewRuntime(nil, store, policy, NewReferenceStore(db), registry, time.Second)
	client.SetTargetApprovals(targets)
	return client, targets, store, db, id
}

// approveStatusTarget saves the explicit endpoint choice and synchronizes exact tool approvals.
func approveStatusTarget(t *testing.T, client *Client, targets *TargetApprovals, id string) {
	t.Helper()
	ctx := context.Background()
	proposal, err := targets.InspectTarget(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	private := false
	if _, err := targets.ApproveTarget(ctx, id, TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
	}); err != nil {
		t.Fatal(err)
	}
	if err := client.Sync(ctx, id); err != nil {
		t.Fatal(err)
	}
}

// TestAccountStatusUsesLiveAccessAndEndpointApproval rejects stale tool caches and unauthorized connections.
func TestAccountStatusUsesLiveAccessAndEndpointApproval(t *testing.T) {
	ctx := context.Background()
	backend := &statusTestBackend{reply: json.RawMessage(`{"protocol_version":1,"items":[{"locator":"sample.bin","name":"sample.bin","kind":"file","size":3}],"truncated":false}`)}
	client, targets, store, db, id := newStatusTestClient(t, backend)
	if tools, err := client.AuthorizedTools(ctx, id); err != nil || len(tools) != 0 {
		t.Fatalf("tools without endpoint approval = %v, %v", tools, err)
	}
	if err := client.Check(ctx, id); !errors.Is(err, ErrTargetUnapproved) || len(backend.requests) != 0 {
		t.Fatalf("unapproved endpoint check = %v; requests=%d", err, len(backend.requests))
	}
	approveStatusTarget(t, client, targets, id)
	if tools, err := client.AuthorizedTools(ctx, id); err != nil || len(tools) != 7 {
		t.Fatalf("approved tools = %v, %v", tools, err)
	}
	if err := client.Check(ctx, id); err != nil {
		t.Fatal(err)
	}
	if health, found, err := store.GetHealth(ctx, id); err != nil || !found || health.State != "ok" {
		t.Fatalf("successful check health = %#v, found=%v err=%v", health, found, err)
	}
	if len(backend.requests) != 1 || backend.requests[0].Operation != OpListFiles ||
		string(backend.requests[0].Arguments) != `{"limit":1}` || len(backend.requests[0].References) != 0 ||
		backend.closed != 1 {
		t.Fatalf("connection check was not one bounded, cleaned-up root listing: %#v", backend)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM file_references`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("connection check created references: count=%d err=%v", count, err)
	}
	if err := store.SetAccess(ctx, id, "read"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.GetHealth(ctx, id); err != nil || found {
		t.Fatalf("health after access change = found=%v err=%v", found, err)
	}
	tools, err := client.AuthorizedTools(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	if !reflect.DeepEqual(names, []string{OpListFiles, OpReadFile, OpSearchFiles}) {
		t.Fatalf("live read-only tool names = %v", names)
	}
	if err := targets.RevokeTarget(ctx, id); err != nil {
		t.Fatal(err)
	}
	if tools, err := client.AuthorizedTools(ctx, id); err != nil || len(tools) != 0 {
		t.Fatalf("tools after endpoint revoke with stale policy = %v, %v", tools, err)
	}
	if err := client.Check(ctx, id); !errors.Is(err, ErrTargetUnapproved) || len(backend.requests) != 1 {
		t.Fatalf("revoked endpoint check = %v; requests=%d", err, len(backend.requests))
	}
	approveStatusTarget(t, client, targets, id)
	if _, err := toolpolicy.NewStore(db).RevokeServer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if tools, err := client.AuthorizedTools(ctx, id); err != nil || len(tools) != 0 {
		t.Fatalf("tools without exact policy approval = %v, %v", tools, err)
	}
	if err := client.Check(ctx, id); !errors.Is(err, ErrToolDenied) || len(backend.requests) != 1 {
		t.Fatalf("connection check without exact tool approval = %v; requests=%d", err, len(backend.requests))
	}
	if err := client.Sync(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnabled(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if tools, err := client.AuthorizedTools(ctx, id); err != nil || len(tools) != 0 {
		t.Fatalf("disabled account tools = %v, %v", tools, err)
	}
	if err := client.Check(ctx, id); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled account check = %v", err)
	}
}

// TestConnectionCheckRejectsMalformedRepliesAndHidesBackendDetails validates the check without exposing remote output.
func TestConnectionCheckRejectsMalformedRepliesAndHidesBackendDetails(t *testing.T) {
	for _, reply := range []string{
		`{"protocol_version":1,"items":[],"truncated":false,"extra":true}`,
		`{"protocol_version":1,"items":[],"truncated":true}`,
		`{"protocol_version":1,"items":[{"locator":"a","name":"a","kind":"file"},{"locator":"b","name":"b","kind":"file"}],"truncated":false}`,
	} {
		t.Run(reply, func(t *testing.T) {
			backend := &statusTestBackend{reply: json.RawMessage(reply)}
			client, targets, _, _, id := newStatusTestClient(t, backend)
			approveStatusTarget(t, client, targets, id)
			if err := client.Check(context.Background(), id); !errors.Is(err, ErrMalformedOutput) {
				t.Fatalf("malformed check reply = %v", err)
			}
		})
	}
	backend := &statusTestBackend{err: errors.New("remote private failure details")}
	client, targets, _, _, id := newStatusTestClient(t, backend)
	approveStatusTarget(t, client, targets, id)
	if err := client.Check(context.Background(), id); err != ErrBackendOperation {
		t.Fatalf("backend details escaped check: %v", err)
	}
	if health, found, err := client.plugins.GetHealth(context.Background(), id); err != nil || !found ||
		health.State != "error" || health.Detail != "The basic file check failed." {
		t.Fatalf("failed check stored unsafe or missing health: %#v, found=%v err=%v", health, found, err)
	}
}

// TestConnectionCheckHoldsLeaseWhileBackendRuns protects grant revocation during an in-flight check.
func TestConnectionCheckHoldsLeaseWhileBackendRuns(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	backend := &statusTestBackend{
		reply:  json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`),
		before: func(context.Context) { close(entered); <-release },
	}
	client, targets, _, _, id := newStatusTestClient(t, backend)
	approveStatusTarget(t, client, targets, id)
	done := make(chan error, 1)
	go func() { done <- client.Check(context.Background(), id) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("check failed before backend: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("check did not start")
	}
	revoked := make(chan error, 1)
	go func() { revoked <- targets.RevokeTarget(context.Background(), id) }()
	select {
	case err := <-revoked:
		close(release)
		<-done
		t.Fatalf("revocation returned during backend check: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-revoked; err != nil {
		t.Fatal(err)
	}
	if _, found, err := client.plugins.GetHealth(context.Background(), id); err != nil || found {
		t.Fatalf("completed check resurrected health after revocation: found=%v err=%v", found, err)
	}
}

// TestConnectionCheckTimesOutAndRejectsMissingCapabilities covers bounded checks and unsupported backend setup.
func TestConnectionCheckTimesOutAndRejectsMissingCapabilities(t *testing.T) {
	backend := &statusTestBackend{
		reply:  json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`),
		before: func(ctx context.Context) { <-ctx.Done() },
	}
	client, targets, _, _, id := newStatusTestClient(t, backend)
	approveStatusTarget(t, client, targets, id)
	// The deadline must be long enough for authorization under the race detector, so the backend is reached and blocks until the deadline.
	client.timeout = time.Second
	if err := client.Check(context.Background(), id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("connection check after its deadline = %v", err)
	}
	if _, found, err := client.plugins.GetHealth(context.Background(), id); err != nil || found {
		t.Fatalf("canceled check stored health: found=%v err=%v", found, err)
	}
	if len(backend.requests) != 1 || backend.requests[0].Operation != OpListFiles || backend.closed != 1 {
		t.Fatalf("timed-out check did not stay non-mutating and release resources: %#v", backend)
	}
	client.backends = NewBackendRegistry()
	if err := client.plugins.SetHealth(context.Background(), id, "ok", "old check"); err != nil {
		t.Fatal(err)
	}
	if err := client.Check(context.Background(), id); !errors.Is(err, ErrUnsupported) || len(backend.requests) != 1 {
		t.Fatalf("unregistered backend check = %v; requests=%d", err, len(backend.requests))
	}
	if _, found, err := client.plugins.GetHealth(context.Background(), id); err != nil || found {
		t.Fatalf("unavailable check kept prior success: found=%v err=%v", found, err)
	}
}

// TestAccountStatusReportsGrantStorageFailures avoids presenting a broken grant store as merely unapproved.
func TestAccountStatusReportsGrantStorageFailures(t *testing.T) {
	client, targets, _, db, id := newStatusTestClient(t, &statusTestBackend{})
	approveStatusTarget(t, client, targets, id)
	if _, err := db.ExecContext(context.Background(), `DROP TABLE file_target_approvals`); err != nil {
		t.Fatal(err)
	}
	if tools, err := client.AuthorizedTools(context.Background(), id); err == nil || len(tools) != 0 {
		t.Fatalf("grant storage failure returned account tools without an error: %v, %v", tools, err)
	}
}

// TestNewerTimedOutCheckCannotKeepOlderSuccess covers both orders of concurrent check completion.
func TestNewerTimedOutCheckCannotKeepOlderSuccess(t *testing.T) {
	for _, order := range []string{"newer-timeout-first", "older-success-first"} {
		t.Run(order, func(t *testing.T) {
			firstEntered, secondEntered, releaseFirst := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			backend := &statusTestBackend{
				reply: json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`),
				before: func(ctx context.Context) {
					if calls.Add(1) == 1 {
						close(firstEntered)
						<-releaseFirst
					} else {
						close(secondEntered)
						<-ctx.Done()
					}
				},
			}
			client, targets, _, _, id := newStatusTestClient(t, backend)
			approveStatusTarget(t, client, targets, id)
			firstDone := make(chan error, 1)
			go func() { firstDone <- client.Check(context.Background(), id) }()
			<-firstEntered
			secondCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			secondDone := make(chan error, 1)
			go func() { secondDone <- client.Check(secondCtx, id) }()
			<-secondEntered
			if order == "older-success-first" {
				close(releaseFirst)
				if err := <-firstDone; !errors.Is(err, ErrCheckSuperseded) {
					t.Fatalf("older check result = %v", err)
				}
			}
			if err := <-secondDone; !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("newer check result = %v", err)
			}
			if order == "newer-timeout-first" {
				close(releaseFirst)
				if err := <-firstDone; !errors.Is(err, ErrCheckSuperseded) {
					t.Fatalf("older check result = %v", err)
				}
			}
			if health, found, err := client.plugins.GetHealth(context.Background(), id); err != nil || found {
				t.Fatalf("older success survived newer timeout: %#v, found=%v err=%v", health, found, err)
			}
		})
	}
}

// TestFileToolPolicyChangesInvalidateHealthButNoOpSyncPreservesIt checks effective approvals rather than routine timestamps.
func TestFileToolPolicyChangesInvalidateHealthButNoOpSyncPreservesIt(t *testing.T) {
	for _, change := range []string{"revoke", "definition", "no-op-sync"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			backend := &statusTestBackend{reply: json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`)}
			client, targets, _, _, id := newStatusTestClient(t, backend)
			approveStatusTarget(t, client, targets, id)
			if err := client.Check(ctx, id); err != nil {
				t.Fatal(err)
			}
			before, found, err := client.plugins.GetHealth(ctx, id)
			if err != nil || !found {
				t.Fatalf("initial check health missing: %v", err)
			}
			switch change {
			case "revoke":
				if _, err := client.policy.RevokeServer(ctx, id); err != nil {
					t.Fatal(err)
				}
			case "definition":
				tools, err := client.AuthorizedTools(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				tools[0].Version += "-changed"
				if err := client.policy.RecordDiscovered(ctx, id, tools); err != nil {
					t.Fatal(err)
				}
			case "no-op-sync":
				if err := client.Sync(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			after, found, err := client.plugins.GetHealth(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if change == "no-op-sync" {
				if !found || !reflect.DeepEqual(before, after) {
					t.Fatalf("no-op sync changed health: before=%#v after=%#v found=%v", before, after, found)
				}
			} else if found {
				t.Fatalf("effective tool-policy change retained health: %#v", after)
			}
		})
	}
}

// TestToolRevocationDuringCheckCannotPublishSuccess uses generation invalidation to coordinate policy revocation with execution.
func TestToolRevocationDuringCheckCannotPublishSuccess(t *testing.T) {
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	backend := &statusTestBackend{
		reply:  json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`),
		before: func(context.Context) { close(entered); <-release },
	}
	client, targets, _, _, id := newStatusTestClient(t, backend)
	approveStatusTarget(t, client, targets, id)
	done := make(chan error, 1)
	go func() { done <- client.Check(ctx, id) }()
	<-entered
	if _, err := client.policy.RevokeServer(ctx, id); err != nil {
		close(release)
		<-done
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrToolDenied) || !errors.Is(err, ErrCheckSuperseded) {
		t.Fatalf("check after in-flight tool revocation = %v", err)
	}
	if _, found, err := client.plugins.GetHealth(ctx, id); err != nil || found {
		t.Fatalf("revoked tool approval left successful health: found=%v err=%v", found, err)
	}
}

// TestConnectionCheckDeadlineWhileWaitingForAuthorization prevents a writer from extending the check's deadline.
func TestConnectionCheckDeadlineWhileWaitingForAuthorization(t *testing.T) {
	ctx := context.Background()
	backend := &statusTestBackend{reply: json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`)}
	client, targets, store, _, id := newStatusTestClient(t, backend)
	approveStatusTarget(t, client, targets, id)
	if err := store.SetHealth(ctx, id, "ok", "old check"); err != nil {
		t.Fatal(err)
	}
	release, err := store.AcquireAuthorizationChange(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.Check(checkCtx, id) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting check result = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("check waited for writer beyond its deadline")
	}
	if len(backend.requests) != 0 {
		t.Fatal("timed-out authorization wait contacted backend")
	}
	if _, found, err := store.GetHealth(ctx, id); err != nil || found {
		t.Fatalf("timed-out waiting check retained old success: found=%v err=%v", found, err)
	}
}

// TestNoOpSyncDuringCheckPreservesGeneration prevents routine discovery from canceling an active check.
func TestNoOpSyncDuringCheckPreservesGeneration(t *testing.T) {
	ctx := context.Background()
	backend := &statusTestBackend{reply: json.RawMessage(`{"protocol_version":1,"items":[],"truncated":false}`)}
	client, targets, _, db, id := newStatusTestClient(t, backend)
	approveStatusTarget(t, client, targets, id)
	var syncErr error
	backend.before = func(ctx context.Context) { syncErr = client.Sync(ctx, id) }
	if err := client.Check(ctx, id); err != nil {
		t.Fatalf("no-op sync superseded an active check: %v", err)
	}
	if syncErr != nil {
		t.Fatal(syncErr)
	}
	if health, found, err := client.plugins.GetHealth(ctx, id); err != nil || !found || health.State != "ok" {
		t.Fatalf("active no-op sync lost health: %#v, found=%v err=%v", health, found, err)
	}
	var pending int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM instance_health_checks WHERE instance_id = ?`, id).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("completed check retained tokens: %d, %v", pending, err)
	}
}
