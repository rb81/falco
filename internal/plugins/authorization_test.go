// This file tests cancellation while waiting for scoped instance and plugin authorization locks.
package plugins

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestAuthorizationWaitsHonorContext checks cancellation and verifies canceled writers do not block later readers.
func TestAuthorizationWaitsHonorContext(t *testing.T) {
	for _, exclusive := range []bool{false, true} {
		t.Run(map[bool]string{false: "reader", true: "writer"}[exclusive], func(t *testing.T) {
			ctx := context.Background()
			store, _ := newPluginFixture(t)
			plugin, err := store.InstallBuiltIn(ctx, testInferencePlugin)
			if err != nil {
				t.Fatal(err)
			}
			id := "lease-test"
			if _, err := store.CreateInstance(ctx, CreateInstanceInput{
				ID: id, PluginID: plugin.ID, PluginVersion: plugin.Version,
				Name: "Lease", Enabled: true, Deletable: true, ApprovePermissions: true,
				Settings: map[string]any{"base_url": "https://example.com/api"},
			}); err != nil {
				t.Fatal(err)
			}
			var release func()
			if exclusive {
				release, err = store.AcquireAuthorizationLease(ctx, id)
			} else {
				release, err = store.AcquireAuthorizationChange(ctx, id)
			}
			if err != nil {
				t.Fatal(err)
			}
			waitCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				var unlock func()
				var err error
				if exclusive {
					unlock, err = store.AcquireAuthorizationChange(waitCtx, id)
				} else {
					unlock, err = store.AcquireAuthorizationLease(waitCtx, id)
				}
				if unlock != nil {
					unlock()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					release()
					t.Fatalf("blocked authorization wait = %v", err)
				}
			case <-time.After(500 * time.Millisecond):
				release()
				t.Fatal("authorization wait ignored its deadline")
			}
			if exclusive {
				readerCtx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				readerRelease, err := store.AcquireAuthorizationLease(readerCtx, id)
				if err != nil {
					release()
					t.Fatalf("canceled writer still blocks readers: %v", err)
				}
				readerRelease()
			}
			release()
			nextRelease, err := store.AcquireAuthorizationChange(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			nextRelease()
		})
	}
}

// TestPluginUpgradeWaitHonorsContext checks cancellation at the plugin identity lock without changing the instance.
func TestPluginUpgradeWaitHonorsContext(t *testing.T) {
	ctx := context.Background()
	store, _ := newPluginFixture(t)
	plugin, err := store.InstallBuiltIn(ctx, testInferencePlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.InstallBuiltIn(ctx, strings.Replace(testInferencePlugin, "version: 1.0.0", "version: 1.1.0", 1)); err != nil {
		t.Fatal(err)
	}
	id := "upgrade-lease-test"
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: id, PluginID: plugin.ID, PluginVersion: plugin.Version,
		Name: "Lease", Enabled: true, Deletable: true, ApprovePermissions: true,
		Settings: map[string]any{"base_url": "https://example.com/api"},
	}); err != nil {
		t.Fatal(err)
	}
	release, err := store.AcquireAuthorizationLease(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- store.UpgradeInstances(waitCtx, plugin.ID, "1.1.0") }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			release()
			t.Fatalf("blocked plugin upgrade = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		release()
		t.Fatal("plugin upgrade ignored its deadline")
	}
	release()
	if err := store.UpgradeInstances(ctx, plugin.ID, "1.1.0"); err != nil {
		t.Fatalf("canceled upgrade prevented later upgrade: %v", err)
	}
}
