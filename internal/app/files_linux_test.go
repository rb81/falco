//go:build linux

// This file verifies files-tool routing, the bundled bridge and retained local data.
package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/bundled"
	"falco/internal/files"
	"falco/internal/managedfiles"
	"falco/internal/plugins"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
	"falco/internal/web"
)

// TestManagedLocalFilesWorkerRouteAndRetention exercises the real runtime path and uninstall lifecycle.
func TestManagedLocalFilesWorkerRouteAndRetention(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	probe, err := managedfiles.Open(dataDir, managedfiles.Limits{
		FileBytes: 50 << 20, RootBytes: 50 << 20, GlobalBytes: 512 << 20,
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

	a, err := New(ctx, Options{DataDir: dataDir, Origin: "http://127.0.0.1:8484"})
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = a.Close()
		}
	})
	plugin, err := a.Plugins.InstallBuiltIn(ctx, bundled.ManagedLocalFiles)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "managed-local-e2e", PluginID: plugin.ID, PluginVersion: plugin.Version,
		Name: "Managed local", Enabled: true, Deletable: true, Access: "full",
		ApprovePermissions: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	a.Reload(ctx)
	if a.OwnerFiles == nil || a.OwnerFileMutations == nil || a.FileAccountStatus == nil {
		t.Fatal("owner file service was not injected")
	}
	statusTools, err := a.FileAccountStatus.Tools(ctx, instance.ID)
	if err != nil || len(statusTools) != 7 {
		t.Fatalf("managed-local authorized account tools = %v, %v", statusTools, err)
	}
	if err := a.FileAccountStatus.Check(ctx, instance.ID); err != nil {
		t.Fatalf("unprovisioned managed-local storage check: %v", err)
	}
	checkedHealth, found, err := a.Plugins.GetHealth(ctx, instance.ID)
	if err != nil || !found {
		t.Fatalf("managed-local check did not record health: %v", err)
	}
	a.Reload(ctx)
	if health, found, err := a.Plugins.GetHealth(ctx, instance.ID); err != nil || !found || health != checkedHealth {
		t.Fatalf("routine reload changed file health: before=%#v after=%#v found=%v err=%v", checkedHealth, health, found, err)
	}
	var boundRoots int
	if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_root_bindings WHERE instance_id = ?`, instance.ID).Scan(&boundRoots); err != nil || boundRoots != 0 {
		t.Fatalf("storage check provisioned an account root: count=%d err=%v", boundRoots, err)
	}
	ownerUpload, err := a.OwnerFiles.Upload(ctx, instance.ID, "", "owner-binary.bin", []byte{0, 0xff, '\n', 0x80})
	if err != nil || !ownerUpload.MutationAvailable {
		t.Fatalf("owner binary upload: %v", err)
	}
	if err := a.FileAccountStatus.Check(ctx, instance.ID); err != nil {
		t.Fatalf("bound managed-local root check: %v", err)
	}
	ownerDownload, err := a.OwnerFiles.Download(ctx, instance.ID, ownerUpload.ID)
	if err != nil || ownerDownload.Name != "owner-binary.bin" ||
		string(ownerDownload.Data) != string([]byte{0, 0xff, '\n', 0x80}) {
		t.Fatalf("owner binary download = %#v, %v", ownerDownload, err)
	}
	ownerPage, err := a.OwnerFiles.Browse(ctx, instance.ID, "", "", 100)
	if err != nil || len(ownerPage.Items) != 1 || ownerPage.Items[0].Name != "owner-binary.bin" ||
		ownerPage.Items[0].ID == ownerUpload.ID || !ownerPage.Items[0].MutationAvailable {
		t.Fatalf("owner browse = %#v, %v", ownerPage, err)
	}
	mutationUpload, err := a.OwnerFiles.Upload(ctx, instance.ID, "", "mutation-source.bin", []byte("versioned"))
	if err != nil || mutationUpload.ID == "" {
		t.Fatalf("upload mutation fixture: %v", err)
	}
	mutationPage, err := a.OwnerFiles.Browse(ctx, instance.ID, "", "", 100)
	if err != nil {
		t.Fatalf("browse mutation fixture: %v", err)
	}
	var mutationFile web.OwnerFile
	for _, item := range mutationPage.Items {
		if item.Name == "mutation-source.bin" {
			mutationFile = item
			break
		}
	}
	if mutationFile.ID == "" {
		t.Fatal("mutation source reference was not issued")
	}
	if err := a.OwnerFileMutations.Move(ctx, instance.ID, mutationFile.ID, "", "owner-binary.bin"); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("owner move overwrote an existing file: %v", err)
	}
	if err := a.OwnerFileMutations.Move(ctx, instance.ID, mutationFile.ID, "", "mutation-moved.bin"); err != nil {
		t.Fatalf("versioned owner move: %v", err)
	}
	if _, err := a.OwnerFiles.Download(ctx, instance.ID, mutationFile.ID); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("moved source reference remains usable: %v", err)
	}
	movedPage, err := a.OwnerFiles.Browse(ctx, instance.ID, "", "", 100)
	if err != nil {
		t.Fatalf("browse moved file: %v", err)
	}
	var movedFile web.OwnerFile
	for _, item := range movedPage.Items {
		if item.Name == "mutation-moved.bin" {
			movedFile = item
			break
		}
	}
	if movedFile.ID == "" {
		t.Fatal("moved file reference was not issued")
	}
	if err := a.OwnerFileMutations.Delete(ctx, instance.ID, movedFile.ID); err != nil {
		t.Fatalf("versioned owner delete: %v", err)
	}
	if _, err := a.OwnerFiles.Download(ctx, instance.ID, movedFile.ID); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("deleted file reference remains usable: %v", err)
	}
	staleUpload, err := a.OwnerFiles.Upload(ctx, instance.ID, "", "stale-source.bin", []byte("before"))
	if err != nil {
		t.Fatalf("upload stale mutation fixture: %v", err)
	}
	staleRef, err := a.fileOwner.refs.Resolve(ctx, instance.ID, staleUpload.ID, files.ReferenceFile)
	if err != nil || staleRef.ETag == "" {
		t.Fatalf("upload did not bind a version: %#v, %v", staleRef, err)
	}
	if err := a.fileOwner.local.WithStore(ctx, true, func(store *managedfiles.Store) error {
		var rootID string
		if err := a.DB.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = ?`, instance.ID).Scan(&rootID); err != nil {
			return err
		}
		return store.ReplaceFile(rootID, staleRef.Locator, []byte("after"), staleRef.ETag)
	}); err != nil {
		t.Fatalf("change file after reference issuance: %v", err)
	}
	if err := a.OwnerFileMutations.Delete(ctx, instance.ID, staleUpload.ID); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("stale owner delete = %v, want conflict", err)
	}
	currentPage, err := a.OwnerFiles.Browse(ctx, instance.ID, "", "", 100)
	if err != nil {
		t.Fatalf("browse updated file: %v", err)
	}
	var currentFile web.OwnerFile
	for _, item := range currentPage.Items {
		if item.Name == "stale-source.bin" {
			currentFile = item
			break
		}
	}
	if currentFile.ID == "" {
		t.Fatal("updated file reference was not issued")
	}
	if err := a.OwnerFileMutations.Delete(ctx, instance.ID, currentFile.ID); err != nil {
		t.Fatalf("delete file with current version: %v", err)
	}

	tools, err := files.Tools(instance.ID, instance.Name, instance.Access)
	if err != nil {
		t.Fatal(err)
	}
	executor := &routedExecutor{plugins: a.Plugins, files: a.files}
	call := func(operation, args string) string {
		t.Helper()
		if err := files.ValidateArguments(operation, []byte(args)); err != nil {
			t.Fatalf("invalid test input for %s: %v", operation, err)
		}
		for _, tool := range tools {
			if tool.Name != operation {
				continue
			}
			result, err := executor.Execute(ctx, "worker-e2e", tool, []byte(args))
			if err != nil {
				t.Fatalf("%s: %v", operation, err)
			}
			return result
		}
		t.Fatalf("missing tool %s", operation)
		return ""
	}
	payload := func(result string, target any) {
		t.Helper()
		parts := strings.SplitN(result, "\n", 2)
		if len(parts) != 2 {
			t.Fatalf("invalid framed result: %q", result)
		}
		if err := json.Unmarshal([]byte(parts[1]), target); err != nil {
			t.Fatalf("decode framed result: %v (%q)", err, parts[1])
		}
	}
	var created struct {
		File files.Reference `json:"file"`
	}
	payload(call(files.OpWriteFile, `{"name":"retained.txt","text":"private bytes"}`), &created)
	if created.File.ID == "" || strings.Contains(created.File.ID, "retained.txt") {
		t.Fatalf("write returned an unsafe file reference: %+v", created.File)
	}
	var read struct {
		Text    string `json:"text"`
		Version string `json:"version"`
	}
	payload(call(files.OpReadFile, `{"file_id":"`+created.File.ID+`"}`), &read)
	if read.Text != "private bytes" || read.Version == "" {
		t.Fatalf("read returned %#v", read)
	}
	var replaced struct {
		File files.Reference `json:"file"`
	}
	payload(call(files.OpReplaceFile, `{"file_id":"`+created.File.ID+`","text":"updated bytes","expected_etag":"`+read.Version+`"}`), &replaced)
	if replaced.File.ID == "" || replaced.File.ID == created.File.ID {
		t.Fatalf("replace did not rotate the file reference: %+v", replaced.File)
	}
	var updated struct {
		Text    string `json:"text"`
		Version string `json:"version"`
	}
	payload(call(files.OpReadFile, `{"file_id":"`+replaced.File.ID+`"}`), &updated)
	if updated.Text != "updated bytes" || updated.Version == "" {
		t.Fatalf("read after replace returned %#v", updated)
	}

	var disposable struct {
		File files.Reference `json:"file"`
	}
	payload(call(files.OpWriteFile, `{"name":"discard.txt","text":"remove me"}`), &disposable)
	var disposableContents struct {
		Version string `json:"version"`
	}
	payload(call(files.OpReadFile, `{"file_id":"`+disposable.File.ID+`"}`), &disposableContents)
	var deleted struct {
		Deleted bool `json:"deleted"`
	}
	payload(call(files.OpDeleteFile, `{"file_id":"`+disposable.File.ID+`","expected_etag":"`+disposableContents.Version+`"}`), &deleted)
	if !deleted.Deleted {
		t.Fatal("delete did not confirm removal")
	}

	var rootID string
	if err := a.DB.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = ?`, instance.ID).Scan(&rootID); err != nil {
		t.Fatal(err)
	}
	if err := a.Plugins.DeleteInstance(ctx, instance.ID); err != nil {
		t.Fatal(err)
	}
	retainedPage, err := a.OwnerFiles.Retained(ctx, "", 100)
	if err != nil || len(retainedPage.Items) != 1 || retainedPage.Items[0].ID != rootID {
		t.Fatalf("retained roots after account deletion = %#v, %v", retainedPage, err)
	}
	instance, err = a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "managed-local-e2e", PluginID: plugin.ID, PluginVersion: plugin.Version,
		Name: "Managed local", Enabled: true, Deletable: true, Access: "full",
		ApprovePermissions: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	a.Reload(ctx)
	var newAccountFile struct {
		File files.Reference `json:"file"`
	}
	payload(call(files.OpWriteFile, `{"name":"new-account.txt","text":"new identity"}`), &newAccountFile)
	var newRootID string
	if err := a.DB.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = ?`, instance.ID).Scan(&newRootID); err != nil {
		t.Fatal(err)
	}
	if newRootID == rootID {
		t.Fatal("recreated account was rebound to its former managed root")
	}
	recovery, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "managed-local-recovery", PluginID: plugin.ID, PluginVersion: plugin.Version,
		Name: "Managed local recovery", Enabled: true, Deletable: true, Access: "full",
		ApprovePermissions: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.OwnerFiles.Recover(ctx, rootID, recovery.ID); err != nil {
		t.Fatalf("recover retained root: %v", err)
	}
	recovered, err := a.OwnerFiles.Browse(ctx, recovery.ID, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var foundBinary bool
	for _, entry := range recovered.Items {
		if entry.Name == "owner-binary.bin" {
			foundBinary = true
			got, err := a.OwnerFiles.Download(ctx, recovery.ID, entry.ID)
			if err != nil || string(got.Data) != string([]byte{0, 0xff, '\n', 0x80}) {
				t.Fatalf("recovered binary = %#v, %v", got, err)
			}
		}
	}
	if !foundBinary {
		t.Fatalf("recovered root did not contain owner upload: %#v", recovered.Items)
	}

	if err := a.Plugins.SetAccess(ctx, recovery.ID, "read"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.OwnerFiles.Upload(ctx, recovery.ID, "", "denied.bin", []byte("no")); !errors.Is(err, web.ErrOwnerDenied) {
		t.Fatalf("owner upload after access downgrade = %v", err)
	}

	cleanupInstance, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "managed-local-cleanup", PluginID: plugin.ID, PluginVersion: plugin.Version,
		Name: "Managed local cleanup", Enabled: true, Deletable: true, Access: "full",
		ApprovePermissions: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.OwnerFiles.Browse(ctx, cleanupInstance.ID, "", "", 10); err != nil {
		t.Fatal(err)
	}
	var cleanupRoot string
	if err := a.DB.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = ?`, cleanupInstance.ID).Scan(&cleanupRoot); err != nil {
		t.Fatal(err)
	}
	if err := a.Plugins.DeleteInstance(ctx, cleanupInstance.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.OwnerFiles.Cleanup(ctx, cleanupRoot); err != nil {
		t.Fatalf("queue root cleanup: %v", err)
	}
	for range 3 {
		a.fileOwner.processCleanupPass(ctx)
	}
	var cleanupRoots int
	if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots WHERE root_id = ?`, cleanupRoot).Scan(&cleanupRoots); err != nil || cleanupRoots != 0 {
		t.Fatalf("root after bounded cleanup = %d, %v", cleanupRoots, err)
	}

	policy := toolpolicy.NewStore(a.DB)
	if _, err := policy.RevokeServer(ctx, instance.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Plugins.Uninstall(ctx, plugin.ID); err != nil {
		t.Fatal(err)
	}
	var retainedRoots int
	if err := a.DB.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots`).Scan(&retainedRoots); err != nil || retainedRoots != 2 {
		t.Fatalf("managed roots after plugin uninstall = %d, %v", retainedRoots, err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true

	retained, err := managedfiles.Open(dataDir, managedfiles.Limits{
		FileBytes: 50 << 20, RootBytes: 50 << 20, GlobalBytes: 512 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer retained.Close()
	got, err := retained.ReadFile(rootID, filepath.Clean("retained.txt"))
	if err != nil || string(got) != "updated bytes" {
		t.Fatalf("bytes after uninstall = %q, %v", got, err)
	}
	got, err = retained.ReadFile(newRootID, filepath.Clean("new-account.txt"))
	if err != nil || string(got) != "new identity" {
		t.Fatalf("bytes from recreated account = %q, %v", got, err)
	}
	if _, err := retained.ReadFile(rootID, filepath.Clean("discard.txt")); err == nil {
		t.Fatal("deleted file remained in managed storage")
	}
}

// newLocalOwnerTest creates a small owner service without starting background loops.
func newLocalOwnerTest(t *testing.T) (*fileOwnerManager, plugins.Instance) {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dataDir, "files.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := plugins.NewStore(db, nil, nil)
	plugin, err := store.InstallBuiltIn(ctx, bundled.ManagedLocalFiles)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "owner-local", PluginID: plugin.ID, PluginVersion: plugin.Version, Name: "Local files", Enabled: true, Deletable: true, Access: "full", ApprovePermissions: true})
	if err != nil {
		t.Fatal(err)
	}
	local := files.NewManagedLocalBackend(db, dataDir)
	t.Cleanup(func() { _ = local.Close() })
	owner := newFileOwnerManager(db, store, files.NewReferenceStore(db), local, nil, nil, nil)
	if _, err := owner.Browse(ctx, inst.ID, "", "", 1); err != nil {
		t.Fatal(err)
	}
	return owner, inst
}

// TestLocalOwnerPagination scopes continuations and returns every file exactly once.
func TestLocalOwnerPagination(t *testing.T) {
	owner, inst := newLocalOwnerTest(t)
	ctx := context.Background()
	for i := range 5 {
		if _, err := owner.Upload(ctx, inst.ID, "", fmt.Sprintf("file%d", i), []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := owner.Browse(ctx, inst.ID, "", "", 2)
	if err != nil || len(first.Items) != 2 || first.NextCursor == "" {
		t.Fatalf("first page: %#v %v", first, err)
	}
	names := []string{first.Items[0].Name, first.Items[1].Name}
	cursor := first.NextCursor
	for cursor != "" {
		page, err := owner.Browse(ctx, inst.ID, "", cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			names = append(names, item.Name)
		}
		cursor = page.NextCursor
	}
	if strings.Join(names, ",") != "file0,file1,file2,file3,file4" {
		t.Fatalf("paged names: %v", names)
	}
	var root string
	if err := owner.db.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = ?`, inst.ID).Scan(&root); err != nil {
		t.Fatal(err)
	}
	if err := owner.local.WithStore(ctx, true, func(s *managedfiles.Store) error { return s.Mkdir(root, "folder") }); err != nil {
		t.Fatal(err)
	}
	page, err := owner.Browse(ctx, inst.ID, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var folder string
	for _, item := range page.Items {
		if item.Kind == files.ReferenceFolder {
			folder = item.ID
		}
	}
	if _, err := owner.Browse(ctx, inst.ID, folder, first.NextCursor, 2); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("cross-folder cursor: %v", err)
	}
	other, err := owner.plugins.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "other-local", PluginID: inst.PluginID, PluginVersion: inst.PluginVersion, Name: "Other files", Enabled: true, Deletable: true, Access: "full", ApprovePermissions: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Browse(ctx, other.ID, "", first.NextCursor, 2); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("cross-account cursor: %v", err)
	}
	if _, err := owner.db.ExecContext(ctx, `UPDATE file_references SET expires_at = 0 WHERE id = ?`, first.NextCursor); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Browse(ctx, inst.ID, "", first.NextCursor, 2); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("expired cursor: %v", err)
	}
}

// TestLocalOwnerDownloadRejectsChangedBytes prevents an old version-bound ID downloading new content.
func TestLocalOwnerDownloadRejectsChangedBytes(t *testing.T) {
	owner, inst := newLocalOwnerTest(t)
	ctx := context.Background()
	file, err := owner.Upload(ctx, inst.ID, "", "file", []byte("before"))
	if err != nil {
		t.Fatal(err)
	}
	ref, err := owner.refs.Resolve(ctx, inst.ID, file.ID, files.ReferenceFile)
	if err != nil {
		t.Fatal(err)
	}
	var root string
	if err := owner.db.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = ?`, inst.ID).Scan(&root); err != nil {
		t.Fatal(err)
	}
	if err := owner.local.WithStore(ctx, true, func(s *managedfiles.Store) error { return s.ReplaceFile(root, "file", []byte("after"), ref.ETag) }); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Download(ctx, inst.ID, file.ID); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("stale download: %v", err)
	}
	page, err := owner.Browse(ctx, inst.ID, "", "", 1)
	if err != nil || !page.Items[0].MutationAvailable {
		t.Fatalf("versioned browse: %#v %v", page, err)
	}
	got, err := owner.Download(ctx, inst.ID, page.Items[0].ID)
	if err != nil || string(got.Data) != "after" {
		t.Fatalf("fresh download: %#v %v", got, err)
	}
}

// TestLocalOwnerTransactionSerializesAuthorization proves the existing immediate lock excludes revocation.
func TestLocalOwnerTransactionSerializesAuthorization(t *testing.T) {
	owner, inst := newLocalOwnerTest(t)
	ctx := context.Background()
	plugin, err := owner.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	entered, finish := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- owner.local.WithStore(ctx, true, func(s *managedfiles.Store) error {
			return owner.localTransaction(ctx, s, inst, plugin, "write", true, func(_ *sql.Tx, _ plugins.Instance, root string) error {
				close(entered)
				<-finish
				return s.CreateFile(root, "authorized", []byte("ok"))
			})
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("transaction failed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("transaction did not start")
	}
	changed := make(chan error, 1)
	go func() { changed <- owner.plugins.SetEnabled(ctx, inst.ID, false) }()
	select {
	case err := <-changed:
		close(finish)
		<-done
		t.Fatalf("account changed during filesystem operation: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Upload(ctx, inst.ID, "", "denied", []byte("no")); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("disabled upload: %v", err)
	}
}

// TestLocalOwnerWaitsBeforeLockingStorage verifies lease ordering during revocation.
func TestLocalOwnerWaitsBeforeLockingStorage(t *testing.T) {
	owner, inst := newLocalOwnerTest(t)
	ctx := context.Background()
	release, err := owner.plugins.AcquireAuthorizationChange(ctx, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	waitCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := owner.Upload(waitCtx, inst.ID, "", "blocked", []byte("no")); done <- err }()
	if err := <-done; !errors.Is(err, web.ErrOwnerUnavailable) {
		t.Fatalf("lease wait: %v", err)
	}
	if err := owner.local.WithStore(ctx, true, func(*managedfiles.Store) error { return nil }); err != nil {
		t.Fatal(err)
	}
	page, err := owner.Browse(waitCtx, inst.ID, "", "", 1)
	if err == nil || len(page.Items) != 0 {
		t.Fatalf("canceled browse: %#v %v", page, err)
	}
}
