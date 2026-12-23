// This file verifies owner transfers through host-approved remote backends.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"falco/internal/files"
	"falco/internal/filesftp"
	"falco/internal/plugins"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
	"falco/internal/web"
)

const ownerRemoteTestPlugin = `/*
---
id: owner-remote-test
name: Owner remote test
version: 1.0.0
adapter: files
backend: owner-test
purpose: Test approved owner transfers.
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

// ownerRemoteTestPolicy derives a canonical remote target from test-only non-secret settings.
type ownerRemoteTestPolicy struct{ nonAtomic bool }

// InspectTarget returns the exact endpoint and root configured for the fake remote backend.
func (p ownerRemoteTestPolicy) InspectTarget(settings map[string]any) (files.TargetSpec, error) {
	endpoint, endpointOK := settings["endpoint"].(string)
	root, rootOK := settings["root"].(string)
	if !endpointOK || !rootOK {
		return files.TargetSpec{}, files.ErrTargetUnapproved
	}
	return files.TargetSpec{
		Endpoint: endpoint, Root: root, NonAtomicMutations: p.nonAtomic,
		SupportsCreateOnlyWrites: p.nonAtomic, RequiresCreateOnlyWriteConfirmation: p.nonAtomic,
	}, nil
}

// RequiresServerRootConfirmation reports that the fake backend has no server-jail confirmation.
func (ownerRemoteTestPolicy) RequiresServerRootConfirmation() bool { return false }

// RequiresPeerIdentityConfirmation reports that the fake backend has no separate peer identity.
func (ownerRemoteTestPolicy) RequiresPeerIdentityConfirmation() bool { return false }

// ownerRemoteTestBackend models one host-approved binary remote store.
type ownerRemoteTestBackend struct {
	files          map[string][]byte
	folders        map[string]bool
	beforeMutation func()
	beforeDownload func()
	versionless    bool
	unknownSizes   map[string]bool
	// liedSizes overrides the advertised listing size for a locator, modeling a
	// remote that lists a smaller size than the bytes it actually streams.
	liedSizes map[string]int64
	// downloads counts DownloadBinary calls so tests can prove how many
	// transfers one browse attempt actually performed.
	downloads int
}

// Execute models version-checked move and delete results as well as listings.
func (b *ownerRemoteTestBackend) Execute(_ context.Context, request files.BackendRequest) (json.RawMessage, error) {
	if request.Operation != files.OpListFiles && b.beforeMutation != nil {
		b.beforeMutation()
	}
	switch request.Operation {
	case files.OpListFiles:
		folder := request.References["folder_id"].Locator
		items := make([]map[string]any, 0, len(b.files)+len(b.folders))
		for locator, data := range b.files {
			parent, name := path.Split(locator)
			parent = path.Clean(parent)
			if parent == "." {
				parent = ""
			}
			if parent == folder {
				version := b.version(data)
				if b.versionless {
					version = ""
				}
				item := map[string]any{
					"locator": locator, "name": name, "kind": files.ReferenceFile, "size": len(data), "etag": version,
				}
				if b.unknownSizes[locator] {
					delete(item, "size")
				}
				if lied, ok := b.liedSizes[locator]; ok {
					item["size"] = lied
				}
				items = append(items, item)
			}
		}
		for locator := range b.folders {
			parent, name := path.Split(locator)
			parent = path.Clean(parent)
			if parent == "." {
				parent = ""
			}
			if parent == folder {
				items = append(items, map[string]any{
					"locator": locator, "name": name, "kind": files.ReferenceFolder,
				})
			}
		}
		sort.Slice(items, func(i, j int) bool {
			return items[i]["name"].(string) < items[j]["name"].(string)
		})
		return json.Marshal(map[string]any{
			"protocol_version": 1, "items": items, "truncated": false,
		})
	case files.OpMoveFile:
		source := request.References["file_id"]
		destination := request.References["destination_folder_id"].Locator
		var args struct {
			NewName string `json:"new_name"`
		}
		if json.Unmarshal(request.Arguments, &args) != nil {
			return nil, files.ErrInvalidArguments
		}
		name := source.Name
		if args.NewName != "" {
			name = args.NewName
		}
		target := path.Join(destination, name)
		data, exists := b.files[source.Locator]
		if !exists || source.ETag != b.version(data) {
			return nil, filesftp.ErrMutationVersionConflict
		}
		if _, exists := b.files[target]; exists {
			return nil, files.ErrBackendOperation
		}
		delete(b.files, source.Locator)
		b.files[target] = data
		return json.Marshal(map[string]any{
			"protocol_version": 1,
			"item":             map[string]any{"locator": target, "name": name, "kind": files.ReferenceFile, "etag": "v2"},
		})
	case files.OpDeleteFile:
		source := request.References["file_id"]
		if data, exists := b.files[source.Locator]; !exists || source.ETag != b.version(data) {
			return nil, filesftp.ErrMutationVersionConflict
		}
		delete(b.files, source.Locator)
		return json.Marshal(map[string]any{"protocol_version": 1, "deleted": true})
	default:
		return nil, files.ErrToolDenied
	}
}

// DownloadBinary returns a copy of one binary object without exposing remote credentials.
func (b *ownerRemoteTestBackend) DownloadBinary(_ context.Context, locator, expectedVersion string) ([]byte, error) {
	b.downloads++
	if b.beforeDownload != nil {
		b.beforeDownload()
	}
	data, ok := b.files[locator]
	if !ok {
		return nil, files.ErrBackendOperation
	}
	if expectedVersion != "" && expectedVersion != b.version(data) {
		return nil, filesftp.ErrMutationVersionConflict
	}
	return append([]byte(nil), data...), nil
}

// CreateBinary creates a new file without replacing an existing object.
func (b *ownerRemoteTestBackend) CreateBinary(_ context.Context, parent, name string, data []byte) (string, error) {
	if b.beforeMutation != nil {
		b.beforeMutation()
	}
	locator := ownerChildPath(parent, name)
	if _, exists := b.files[locator]; exists {
		return "", web.ErrOwnerConflict
	}
	b.files[locator] = append([]byte(nil), data...)
	return b.version(data), nil
}

// MoveBinary conditionally relocates one source to a single collection-root name.
func (b *ownerRemoteTestBackend) MoveBinary(_ context.Context, locator, name, expectedVersion string) error {
	if b.beforeMutation != nil {
		b.beforeMutation()
	}
	data, exists := b.files[locator]
	if !exists || expectedVersion != b.version(data) {
		return filesftp.ErrMutationVersionConflict
	}
	if _, exists := b.files[name]; exists {
		return web.ErrOwnerConflict
	}
	delete(b.files, locator)
	b.files[name] = data
	return nil
}

// version returns the fake backend's current conditional or content-hash token.
func (b *ownerRemoteTestBackend) version(data []byte) string {
	if !b.versionless {
		return "v1"
	}
	digest := sha256.Sum256(data)
	return "sha256_" + base64.RawURLEncoding.EncodeToString(digest[:])
}

// TestOwnerRemoteTransfersUseCurrentGrantAndAccess checks remote browse/download/upload authorization.
func TestOwnerRemoteTransfersUseCurrentGrantAndAccess(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "owner-remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pluginStore := plugins.NewStore(db, nil, nil)
	p, err := pluginStore.InstallBuiltIn(ctx, ownerRemoteTestPlugin)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := pluginStore.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "owner-remote", PluginID: p.ID, PluginVersion: p.Version,
		Name: "Remote files", Enabled: true, Deletable: true, ApprovePermissions: true,
		Access: "full", Settings: map[string]any{
			"endpoint": "https://owner-files.example", "root": "/documents",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	backend := &ownerRemoteTestBackend{
		files:   map[string][]byte{"existing.bin": {0, 0xff, '\n'}},
		folders: map[string]bool{"archive": true},
	}
	backends := files.NewBackendRegistry()
	ops := []string{
		files.OpListFiles, files.OpReadFile, files.OpSearchFiles,
		files.OpWriteFile, files.OpReplaceFile, files.OpMoveFile, files.OpDeleteFile,
	}
	if err := backends.RegisterOperations("owner-test", ops, ownerRemoteTestPolicy{}, func(context.Context, files.BackendConfig) (files.Backend, error) {
		return backend, nil
	}); err != nil {
		t.Fatal(err)
	}
	targets := files.NewTargetApprovals(db, pluginStore, backends)
	proposal, err := targets.InspectTarget(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	private := false
	if _, err := targets.ApproveTarget(ctx, instance.ID, files.TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
	}); err != nil {
		t.Fatal(err)
	}

	policy := toolpolicy.NewStore(db)
	refs := files.NewReferenceStore(db)
	client := files.NewRuntime(nil, pluginStore, policy, refs, backends, 0)
	client.SetTargetApprovals(targets)
	if err := client.Sync(ctx, instance.ID); err != nil {
		t.Fatal(err)
	}
	owner := newFileOwnerManager(db, pluginStore, refs, targets, client, backends)

	page, err := owner.Browse(ctx, instance.ID, "", "", 10)
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("remote owner browse = %#v, %v", page, err)
	}
	var file, folder web.OwnerFile
	for _, item := range page.Items {
		if item.Name == "existing.bin" {
			file = item
		}
		if item.Name == "archive" {
			folder = item
		}
	}
	if file.ID == "" || folder.ID == "" {
		t.Fatalf("remote list omitted expected entries: %#v", page.Items)
	}
	if !file.MutationAvailable || folder.MutationAvailable {
		t.Fatalf("conditional-backend mutation availability: file=%#v folder=%#v", file, folder)
	}
	download, err := owner.Download(ctx, instance.ID, file.ID)
	if err != nil || string(download.Data) != string([]byte{0, 0xff, '\n'}) {
		t.Fatalf("remote owner download = %#v, %v", download, err)
	}
	uploaded, err := owner.Upload(ctx, instance.ID, "", "owner-upload.bin", []byte{0x80, 0, 0xfe})
	if err != nil || !uploaded.MutationAvailable {
		t.Fatalf("remote owner upload: %v", err)
	}
	download, err = owner.Download(ctx, instance.ID, uploaded.ID)
	if err != nil || string(download.Data) != string([]byte{0x80, 0, 0xfe}) {
		t.Fatalf("download uploaded remote bytes = %#v, %v", download, err)
	}
	if _, err := owner.Upload(ctx, instance.ID, "", "owner-upload.bin", []byte("overwrite")); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("remote upload overwrote an existing file: %v", err)
	}
	if err := owner.Move(ctx, instance.ID, file.ID, "", "root-renamed.bin"); err != nil {
		t.Fatalf("versioned WebDAV root move: %v", err)
	}
	if _, err := owner.Download(ctx, instance.ID, file.ID); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("remote source reference remains usable after root move: %v", err)
	}
	freshPage, err := owner.Browse(ctx, instance.ID, "", "", 10)
	if err != nil || len(freshPage.Items) != 3 {
		t.Fatalf("browse after remote root move: %#v, %v", freshPage, err)
	}
	var freshFile, freshFolder web.OwnerFile
	for _, item := range freshPage.Items {
		if item.Name == "root-renamed.bin" {
			freshFile = item
		}
		if item.Name == "archive" {
			freshFolder = item
		}
	}
	if freshFile.ID == "" || freshFolder.ID == "" {
		t.Fatalf("root move did not return to the collection root: %#v", freshPage.Items)
	}
	if err := owner.Move(ctx, instance.ID, freshFile.ID, freshFolder.ID, "renamed.bin"); err != nil {
		t.Fatalf("versioned WebDAV folder move: %v", err)
	}
	freshPage, err = owner.Browse(ctx, instance.ID, "", "", 10)
	if err != nil {
		t.Fatalf("browse after remote folder move: %v", err)
	}
	freshFolder = web.OwnerFile{}
	for _, item := range freshPage.Items {
		if item.Name == "archive" {
			freshFolder = item
		}
	}
	inside, err := owner.Browse(ctx, instance.ID, freshFolder.ID, "", 10)
	if err != nil || len(inside.Items) != 1 || inside.Items[0].Name != "renamed.bin" {
		t.Fatalf("browse moved remote file = %#v, %v", inside, err)
	}
	if err := owner.Delete(ctx, instance.ID, inside.Items[0].ID); err != nil {
		t.Fatalf("versioned WebDAV-style delete: %v", err)
	}
	if _, err := owner.Download(ctx, instance.ID, inside.Items[0].ID); !errors.Is(err, web.ErrOwnerNotFound) {
		t.Fatalf("remote deleted reference remains usable: %v", err)
	}

	if err := pluginStore.SetAccess(ctx, instance.ID, "read"); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Upload(ctx, instance.ID, "", "denied.bin", []byte("no")); !errors.Is(err, web.ErrOwnerDenied) {
		t.Fatalf("remote upload after access downgrade = %v", err)
	}
	if err := owner.Move(ctx, instance.ID, "stale-file", "stale-folder", "renamed.bin"); !errors.Is(err, web.ErrOwnerDenied) {
		t.Fatalf("remote move after access downgrade = %v", err)
	}
	if err := owner.Delete(ctx, instance.ID, "stale-file"); !errors.Is(err, web.ErrOwnerDenied) {
		t.Fatalf("remote delete after access downgrade = %v", err)
	}
	if err := targets.RevokeTarget(ctx, instance.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Download(ctx, instance.ID, page.Items[0].ID); !errors.Is(err, web.ErrOwnerDenied) {
		t.Fatalf("remote download after grant revocation = %v", err)
	}
}

var _ files.TargetPolicy = ownerRemoteTestPolicy{}
var _ files.Backend = (*ownerRemoteTestBackend)(nil)

// TestOwnerVersionlessRemoteConsentAndVersionBinding checks consent gates and changes after browse without using a real server.
func TestOwnerVersionlessRemoteConsentAndVersionBinding(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "versions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := plugins.NewStore(db, nil, nil)
	p, err := store.InstallBuiltIn(ctx, ownerRemoteTestPlugin)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "versionless", PluginID: p.ID, PluginVersion: p.Version,
		Name: "Remote", Enabled: true, Deletable: true, ApprovePermissions: true, Access: "full",
		Settings: map[string]any{"endpoint": "https://files.example", "root": "/docs"},
	})
	if err != nil {
		t.Fatal(err)
	}
	backend := &ownerRemoteTestBackend{
		files:   map[string][]byte{"existing.bin": []byte("original"), "large.bin": make([]byte, (16<<20)+1), "unknown.bin": []byte("unknown")},
		folders: map[string]bool{"archive": true}, versionless: true,
		unknownSizes: map[string]bool{"unknown.bin": true},
	}
	registry := files.NewBackendRegistry()
	if err := registry.RegisterOperations("owner-test",
		[]string{files.OpListFiles, files.OpReadFile, files.OpWriteFile, files.OpMoveFile, files.OpDeleteFile},
		ownerRemoteTestPolicy{nonAtomic: true}, func(context.Context, files.BackendConfig) (files.Backend, error) {
			return backend, nil
		}); err != nil {
		t.Fatal(err)
	}
	targets := files.NewTargetApprovals(db, store, registry)
	refs := files.NewReferenceStore(db)
	client := files.NewRuntime(nil, store, toolpolicy.NewStore(db), refs, registry, 0)
	client.SetTargetApprovals(targets)
	owner := newFileOwnerManager(db, store, refs, targets, client, registry)
	approve := func(create bool) {
		t.Helper()
		proposal, err := targets.InspectTarget(ctx, inst.ID)
		if err != nil {
			t.Fatal(err)
		}
		private := false
		if _, err := targets.ApproveTarget(ctx, inst.ID, files.TargetApprovalDecision{
			ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
			AcceptNonAtomicMutations: true, AcceptCreateOnlyWrites: create,
		}); err != nil {
			t.Fatal(err)
		}
		if err := client.Sync(ctx, inst.ID); err != nil {
			t.Fatal(err)
		}
	}
	if owner.OwnerUploadAvailable(ctx, inst.ID) {
		t.Fatal("unapproved upload advertised")
	}
	approve(false)
	if owner.OwnerUploadAvailable(ctx, inst.ID) {
		t.Fatal("upload advertised without independent create-only acceptance")
	}
	if _, err := owner.Upload(ctx, inst.ID, "", "denied.bin", []byte("no")); !errors.Is(err, web.ErrOwnerUnsupported) {
		t.Fatalf("upload without independent acceptance = %v", err)
	}
	approve(true)
	if !owner.OwnerUploadAvailable(ctx, inst.ID) {
		t.Fatal("consent-approved upload not advertised")
	}
	uploaded, err := owner.Upload(ctx, inst.ID, "", "upload.bin", []byte{0, 0xff, 0x80})
	if err != nil || !uploaded.MutationAvailable {
		t.Fatalf("consent-approved binary upload = %#v, %v", uploaded, err)
	}
	if download, err := owner.Download(ctx, inst.ID, uploaded.ID); err != nil || string(download.Data) != string([]byte{0, 0xff, 0x80}) {
		t.Fatalf("uploaded binary download = %#v, %v", download, err)
	}
	browse := func(name string) web.OwnerFile {
		t.Helper()
		page, err := owner.Browse(ctx, inst.ID, "", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if item.Name == name {
				return item
			}
		}
		t.Fatalf("file %q missing from browse", name)
		return web.OwnerFile{}
	}
	file := browse("existing.bin")
	if !file.MutationAvailable {
		t.Fatal("bounded browse did not bind a usable content version")
	}
	backend.files["existing.bin"] = []byte("changed!")
	if err := owner.Move(ctx, inst.ID, file.ID, "", "renamed.bin"); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("changed-after-browse root move = %v", err)
	}
	if _, exists := backend.files["renamed.bin"]; exists {
		t.Fatal("root move changed a file whose browse version was stale")
	}
	file = browse("existing.bin")
	if err := owner.Move(ctx, inst.ID, file.ID, "", "renamed.bin"); err != nil {
		t.Fatalf("root move with current browse hash: %v", err)
	}
	file = browse("renamed.bin")
	backend.files["renamed.bin"] = []byte("changed again")
	if err := owner.Delete(ctx, inst.ID, file.ID); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("changed-after-browse deletion = %v", err)
	}
	file = browse("renamed.bin")
	if err := owner.Delete(ctx, inst.ID, file.ID); err != nil {
		t.Fatalf("delete with current browse hash: %v", err)
	}
	large := browse("large.bin")
	if large.MutationAvailable {
		t.Fatal("over-budget file advertised mutation support")
	}
	if err := owner.Move(ctx, inst.ID, large.ID, "", "large-renamed.bin"); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("unversioned over-budget root move = %v", err)
	}
	unknown := browse("unknown.bin")
	if unknown.MutationAvailable {
		t.Fatal("unknown-size file advertised mutation support")
	}
	if err := owner.Delete(ctx, inst.ID, unknown.ID); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("unversioned unknown-size deletion = %v", err)
	}
	approve(false)
	if owner.OwnerUploadAvailable(ctx, inst.ID) {
		t.Fatal("revoked create-only consent still advertises upload")
	}
	if _, err := owner.Upload(ctx, inst.ID, "", "revoked.bin", []byte("no")); !errors.Is(err, web.ErrOwnerUnsupported) {
		t.Fatalf("upload after create-only revocation = %v", err)
	}
}

// TestOwnerRemoteMutationsHoldAuthorizationUntilCompletion protects writes against concurrent grant and instance changes.
func TestOwnerRemoteMutationsHoldAuthorizationUntilCompletion(t *testing.T) {
	for _, operation := range []string{"upload", "move-root", "move-folder", "delete", "download"} {
		for _, change := range []string{"settings", "enabled", "network", "access", "revoke"} {
			t.Run(operation+"/"+change, func(t *testing.T) {
				ctx := context.Background()
				db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "lease.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				store := plugins.NewStore(db, nil, nil)
				p, err := store.InstallBuiltIn(ctx, ownerRemoteTestPlugin)
				if err != nil {
					t.Fatal(err)
				}
				inst, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
					ID: "remote", PluginID: p.ID, PluginVersion: p.Version,
					Name: "Remote", Enabled: true, Deletable: true, ApprovePermissions: true,
					Access: "full", Settings: map[string]any{"endpoint": "https://files.example", "root": "/docs"},
				})
				if err != nil {
					t.Fatal(err)
				}
				backend := &ownerRemoteTestBackend{
					files:   map[string][]byte{"existing.bin": []byte("bytes")},
					folders: map[string]bool{"archive": true},
				}
				registry := files.NewBackendRegistry()
				if err := registry.RegisterOperations("owner-test",
					[]string{files.OpListFiles, files.OpWriteFile, files.OpMoveFile, files.OpDeleteFile},
					ownerRemoteTestPolicy{}, func(context.Context, files.BackendConfig) (files.Backend, error) {
						return backend, nil
					}); err != nil {
					t.Fatal(err)
				}
				targets := files.NewTargetApprovals(db, store, registry)
				proposal, err := targets.InspectTarget(ctx, inst.ID)
				if err != nil {
					t.Fatal(err)
				}
				private := false
				if _, err := targets.ApproveTarget(ctx, inst.ID, files.TargetApprovalDecision{
					ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private,
				}); err != nil {
					t.Fatal(err)
				}
				refs := files.NewReferenceStore(db)
				client := files.NewRuntime(nil, store, toolpolicy.NewStore(db), refs, registry, 0)
				client.SetTargetApprovals(targets)
				if err := client.Sync(ctx, inst.ID); err != nil {
					t.Fatal(err)
				}
				owner := newFileOwnerManager(db, store, refs, targets, client, registry)
				page, err := owner.Browse(ctx, inst.ID, "", "", 10)
				if err != nil {
					t.Fatal(err)
				}
				var fileID, folderID string
				for _, item := range page.Items {
					if item.Kind == files.ReferenceFile {
						fileID = item.ID
					} else {
						folderID = item.ID
					}
				}
				entered, release := make(chan struct{}), make(chan struct{})
				backend.beforeMutation = func() { close(entered); <-release }
				if operation == "download" {
					backend.beforeDownload = backend.beforeMutation
				}
				done := make(chan error, 1)
				go func() {
					var err error
					switch operation {
					case "upload":
						_, err = owner.Upload(ctx, inst.ID, "", "new.bin", []byte("new"))
					case "move-root":
						err = owner.Move(ctx, inst.ID, fileID, "", "renamed.bin")
					case "move-folder":
						err = owner.Move(ctx, inst.ID, fileID, folderID, "")
					case "delete":
						err = owner.Delete(ctx, inst.ID, fileID)
					case "download":
						_, err = owner.Download(ctx, inst.ID, fileID)
					}
					done <- err
				}()
				select {
				case <-entered:
				case err := <-done:
					t.Fatalf("mutation failed before backend: %v", err)
				case <-time.After(2 * time.Second):
					t.Fatal("backend mutation did not start")
				}
				changed := make(chan error, 1)
				go func() {
					var err error
					switch change {
					case "settings":
						_, err = store.UpdateSettings(ctx, inst.ID, map[string]any{
							"endpoint": "https://other.example", "root": "/docs",
						}, nil, nil, nil)
					case "enabled":
						err = store.SetEnabled(ctx, inst.ID, false)
					case "network":
						err = store.ApproveInstance(ctx, inst.ID, false, true)
					case "access":
						err = store.SetAccess(ctx, inst.ID, "read")
					case "revoke":
						err = targets.RevokeTarget(ctx, inst.ID)
					}
					changed <- err
				}()
				select {
				case err := <-changed:
					close(release)
					<-done
					t.Fatalf("authorization changed during owner mutation: %v", err)
				case <-time.After(20 * time.Millisecond):
				}
				close(release)
				if err := <-done; err != nil {
					t.Fatalf("complete authorized mutation: %v", err)
				}
				if err := <-changed; err != nil {
					t.Fatalf("commit authorization change: %v", err)
				}
				if _, err := owner.Upload(ctx, inst.ID, "", "stale.bin", []byte("stale")); !errors.Is(err, web.ErrOwnerDenied) && !errors.Is(err, web.ErrOwnerConflict) {
					t.Fatalf("write after authorization change = %v", err)
				}
			})
		}
	}
}

// TestValidOwnerFileNameRefusesInvisibleFormatCharacters checks owner-typed names refuse bidi
// overrides, zero-width marks and C1 controls, consistently with the files adapter's name rule.
func TestValidOwnerFileNameRefusesInvisibleFormatCharacters(t *testing.T) {
	for _, name := range []string{"report\u202Etxt.pdf", "a\u200Bb.txt", "a\u0085b.txt", "a\u2066b.txt", "a\uFEFFb.txt"} {
		if validOwnerFileName(name) {
			t.Fatalf("validOwnerFileName(%q) = true, want false", name)
		}
	}
	for _, name := range []string{"plain.txt", "unicode-\u00E9.txt", "emoji-\U0001F600.txt", "a b.txt"} {
		if !validOwnerFileName(name) {
			t.Fatalf("validOwnerFileName(%q) = false, want true", name)
		}
	}
}

// TestOwnerBrowseLyingSizeAbortsAfterOneDownload verifies a remote that advertises a smaller size
// than it streams cannot chain downloads across page items: the first size mismatch fails the whole
// browse after exactly one transfer, while honest sizes chain within the shared page budget.
func TestOwnerBrowseLyingSizeAbortsAfterOneDownload(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "lying.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := plugins.NewStore(db, nil, nil)
	p, err := store.InstallBuiltIn(ctx, ownerRemoteTestPlugin)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "lying", PluginID: p.ID, PluginVersion: p.Version,
		Name: "Remote", Enabled: true, Deletable: true, ApprovePermissions: true, Access: "full",
		Settings: map[string]any{"endpoint": "https://files.example", "root": "/docs"},
	})
	if err != nil {
		t.Fatal(err)
	}
	backend := &ownerRemoteTestBackend{
		files: map[string][]byte{
			"a-lie.bin":  make([]byte, 1<<20),
			"b-good.bin": []byte("good"),
		},
		folders: map[string]bool{}, versionless: true,
		liedSizes: map[string]int64{"a-lie.bin": 1},
	}
	registry := files.NewBackendRegistry()
	if err := registry.RegisterOperations("owner-test",
		[]string{files.OpListFiles, files.OpReadFile, files.OpWriteFile, files.OpMoveFile, files.OpDeleteFile},
		ownerRemoteTestPolicy{nonAtomic: true}, func(context.Context, files.BackendConfig) (files.Backend, error) {
			return backend, nil
		}); err != nil {
		t.Fatal(err)
	}
	targets := files.NewTargetApprovals(db, store, registry)
	refs := files.NewReferenceStore(db)
	client := files.NewRuntime(nil, store, toolpolicy.NewStore(db), refs, registry, 0)
	client.SetTargetApprovals(targets)
	owner := newFileOwnerManager(db, store, refs, targets, client, registry)
	proposal, err := targets.InspectTarget(ctx, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	private := false
	if _, err := targets.ApproveTarget(ctx, inst.ID, files.TargetApprovalDecision{
		ProposalID: proposal.ProposalID, AllowPrivateNetwork: &private, AcceptNonAtomicMutations: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := client.Sync(ctx, inst.ID); err != nil {
		t.Fatal(err)
	}

	// The lying listing advertises 1 byte for a file that streams 1 MiB. The first
	// download mismatches the advertised size and fails the whole browse.
	if _, err := owner.Browse(ctx, inst.ID, "", "", 10); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("browse with a lying advertised size = %v, want conflict", err)
	}
	if backend.downloads != 1 {
		t.Fatalf("downloads after lying browse = %d, want exactly 1: the first mismatch aborts the page instead of chaining across items", backend.downloads)
	}

	// The bound is per request and repeatable: a second lying browse again performs at most
	// one backend-capped download before aborting, never a chain across the page's items.
	if _, err := owner.Browse(ctx, inst.ID, "", "", 10); !errors.Is(err, web.ErrOwnerConflict) {
		t.Fatalf("repeated lying browse = %v, want conflict", err)
	}
	if backend.downloads != 2 {
		t.Fatalf("downloads after repeated lying browse = %d, want 2 (one bounded download per request)", backend.downloads)
	}

	// With honest sizes the same files chain within the shared 16 MiB page budget,
	// each download decrementing it, and both files receive bound content versions.
	backend.liedSizes = nil
	page, err := owner.Browse(ctx, inst.ID, "", "", 10)
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("honest browse = %#v, %v", page, err)
	}
	if backend.downloads != 4 {
		t.Fatalf("downloads after honest browse = %d, want 4 (2 lying attempts + 2 honest files)", backend.downloads)
	}
	for _, item := range page.Items {
		if !item.MutationAvailable {
			t.Fatalf("honest file %q did not receive a bound content version", item.Name)
		}
	}

	// Owner-typed names with invisible format characters are refused before any remote work.
	if _, err := owner.Upload(ctx, inst.ID, "", "bad\u202Ename.bin", []byte("x")); !errors.Is(err, web.ErrOwnerInvalid) {
		t.Fatalf("upload with a bidi name = %v, want invalid", err)
	}
	if err := owner.Move(ctx, inst.ID, page.Items[0].ID, "", "bad\u200Bname.bin"); !errors.Is(err, web.ErrOwnerInvalid) {
		t.Fatalf("move with a zero-width name = %v, want invalid", err)
	}
}
