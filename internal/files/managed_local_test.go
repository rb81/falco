//go:build linux

// This file verifies transactional managed-root creation and failure recovery.
package files

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"falco/internal/managedfiles"
	"falco/internal/plugins"
)

// TestManagedRootInsertFailuresRemoveUnmanifestedDirectories injects failures at both database inserts.
func TestManagedRootInsertFailuresRemoveUnmanifestedDirectories(t *testing.T) {
	probe, err := managedfiles.Open(t.TempDir(), managedfiles.Limits{
		FileBytes: managedFileBytes, RootBytes: managedRootBytes, GlobalBytes: managedGlobalBytes,
	})
	if errors.Is(err, managedfiles.ErrUnsupported) {
		t.Skip("secure managed-file operations are unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"managed_file_roots", "managed_file_root_bindings"} {
		t.Run(table, func(t *testing.T) {
			ctx := context.Background()
			db, pluginStore, _ := newTestStores(t)
			plugin, err := pluginStore.InstallBuiltIn(ctx, testPlugin)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pluginStore.CreateInstance(ctx, plugins.CreateInstanceInput{
				ID: "root-failure-instance", PluginID: plugin.ID, PluginVersion: plugin.Version,
				Name: "Files", Enabled: true, Deletable: true, ApprovePermissions: true, Access: "full",
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_managed_root_insert
				BEFORE INSERT ON `+table+`
				BEGIN SELECT RAISE(ABORT, 'injected root transaction failure'); END`); err != nil {
				t.Fatal(err)
			}

			dataDir := t.TempDir()
			backend := NewManagedLocalBackend(db, dataDir)
			t.Cleanup(func() { _ = backend.Close() })
			if _, _, err := backend.root(ctx, "root-failure-instance"); err == nil {
				t.Fatal("root transaction unexpectedly succeeded")
			}
			var roots int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots`).Scan(&roots); err != nil || roots != 0 {
				t.Fatalf("root records after rollback = %d, %v", roots, err)
			}
			entries, err := os.ReadDir(filepath.Join(dataDir, "managed-files"))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("unmanifested filesystem roots remain: %v", entries)
			}
		})
	}
}

// TestUnremovableRootIsRecordedForRecovery injects filesystem cleanup failure and checks durable retention.
func TestUnremovableRootIsRecordedForRecovery(t *testing.T) {
	ctx := context.Background()
	db, _, _ := newTestStores(t)
	dataDir := t.TempDir()
	store, err := managedfiles.Open(dataDir, managedfiles.Limits{
		FileBytes: managedFileBytes, RootBytes: managedRootBytes, GlobalBytes: managedGlobalBytes,
	})
	if errors.Is(err, managedfiles.ErrUnsupported) {
		t.Skip("secure managed-file operations are unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rootID, err := store.CreateRoot()
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected root-removal failure")
	if err := discardRolledBackRoot(ctx, db, rootID, func(string) error { return injected }); err != nil {
		t.Fatalf("record detached root: %v", err)
	}
	var roots, bindings, jobs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots WHERE root_id = ?`, rootID).Scan(&roots); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_root_bindings WHERE root_id = ?`, rootID).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_cleanup_jobs WHERE root_id = ?`, rootID).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if roots != 1 || bindings != 0 || jobs != 0 {
		t.Fatalf("failed cleanup state: roots=%d bindings=%d jobs=%d", roots, bindings, jobs)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "managed-files", rootID)); err != nil {
		t.Fatalf("root was not preserved for recovery: %v", err)
	}
}
