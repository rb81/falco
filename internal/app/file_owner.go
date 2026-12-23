// This file implements authenticated owner browsing, upload, download, move and delete for remote file accounts.
package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"falco/internal/files"
	"falco/internal/filesdav"
	"falco/internal/filesftp"
	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/toolpolicy"
	"falco/internal/web"
)

const ownerMaxTransferBytes = 50 << 20

// fileOwnerManager serves owner requests against remote file accounts.
type fileOwnerManager struct {
	db       *sql.DB
	plugins  *plugins.Store
	refs     *files.ReferenceStore
	targets  *files.TargetApprovals
	client   *files.Client
	backends *files.BackendRegistry
}

// newFileOwnerManager creates the owner file service over app-owned stores.
func newFileOwnerManager(db *sql.DB, store *plugins.Store, refs *files.ReferenceStore, targets *files.TargetApprovals, client *files.Client, backends *files.BackendRegistry) *fileOwnerManager {
	return &fileOwnerManager{db: db, plugins: store, refs: refs, targets: targets, client: client, backends: backends}
}

// OwnerUploadAvailable reports whether an enabled account can accept owner binary uploads.
func (m *fileOwnerManager) OwnerUploadAvailable(ctx context.Context, instanceID string) bool {
	inst, plugin, err := m.account(ctx, instanceID, pluginmeta.ClassRead)
	if err != nil {
		return false
	}
	backend, target, err := m.remoteBackend(ctx, inst, plugin)
	if err != nil {
		return false
	}
	defer closeOwnerBackend(backend)()
	if target.RequiresCreateOnlyWriteConfirmation && !target.CreateOnlyWritesAccepted {
		return false
	}
	_, supported := backend.(ownerBinaryCreator)
	return supported
}

// Browse returns one bounded page of direct children using instance-bound IDs.
func (m *fileOwnerManager) Browse(ctx context.Context, instanceID, folderID, cursor string, limit int) (web.OwnerFilePage, error) {
	inst, plugin, err := m.account(ctx, instanceID, pluginmeta.ClassRead)
	if err != nil {
		return web.OwnerFilePage{}, err
	}
	if limit < 1 || limit > 100 {
		return web.OwnerFilePage{}, web.ErrOwnerInvalid
	}
	return m.browseRemote(ctx, inst, plugin, folderID, cursor, limit)
}

// Upload creates one bounded binary file without overwriting an existing name.
func (m *fileOwnerManager) Upload(ctx context.Context, instanceID, parentID, name string, data []byte) (web.OwnerFile, error) {
	inst, plugin, err := m.account(ctx, instanceID, pluginmeta.ClassWrite)
	if err != nil {
		return web.OwnerFile{}, err
	}
	if len(data) > ownerMaxTransferBytes || !validOwnerFileName(name) {
		return web.OwnerFile{}, web.ErrOwnerInvalid
	}
	return m.uploadRemote(ctx, inst, plugin, parentID, name, data)
}

// Download returns a stable, bounded byte snapshot for one current file reference.
func (m *fileOwnerManager) Download(ctx context.Context, instanceID, fileID string) (web.OwnerDownload, error) {
	inst, plugin, err := m.account(ctx, instanceID, pluginmeta.ClassRead)
	if err != nil {
		return web.OwnerDownload{}, err
	}
	return m.downloadRemote(ctx, inst, plugin, fileID)
}

// Move renames or relocates one version-matched file without replacing a destination.
func (m *fileOwnerManager) Move(ctx context.Context, instanceID, fileID, destinationFolderID, newName string) error {
	if ctx == nil || newName != "" && !validOwnerFileName(newName) {
		return web.ErrOwnerInvalid
	}
	inst, plugin, err := m.account(ctx, instanceID, pluginmeta.ClassWrite)
	if err != nil {
		return err
	}
	return m.moveRemote(ctx, inst, plugin, fileID, destinationFolderID, newName)
}

// Delete permanently removes one version-matched file after the account's access is rechecked.
func (m *fileOwnerManager) Delete(ctx context.Context, instanceID, fileID string) error {
	if ctx == nil {
		return web.ErrOwnerInvalid
	}
	inst, plugin, err := m.account(ctx, instanceID, pluginmeta.ClassDelete)
	if err != nil {
		return err
	}
	return m.deleteRemote(ctx, inst, plugin, fileID)
}

// account loads current plugin metadata and enforces the requested access before remote work.
func (m *fileOwnerManager) account(ctx context.Context, instanceID, class string) (plugins.Instance, plugins.Plugin, error) {
	if m == nil || m.plugins == nil || instanceID == "" {
		return plugins.Instance{}, plugins.Plugin{}, web.ErrOwnerUnavailable
	}
	inst, err := m.plugins.GetInstance(ctx, instanceID)
	if err != nil {
		return plugins.Instance{}, plugins.Plugin{}, web.ErrOwnerNotFound
	}
	plugin, err := m.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil || plugin.Adapter != files.Adapter {
		return plugins.Instance{}, plugins.Plugin{}, web.ErrOwnerNotFound
	}
	if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest || inst.PluginDigest != plugin.Digest {
		return plugins.Instance{}, plugins.Plugin{}, web.ErrOwnerConflict
	}
	if !pluginmeta.AccessAllows(files.Adapter, inst.Access, class) {
		return plugins.Instance{}, plugins.Plugin{}, web.ErrOwnerDenied
	}
	if m.targets == nil {
		return plugins.Instance{}, plugins.Plugin{}, web.ErrOwnerDenied
	}
	if _, err := m.targets.CurrentApproval(ctx, instanceID); err != nil {
		return plugins.Instance{}, plugins.Plugin{}, web.ErrOwnerDenied
	}
	return inst, plugin, nil
}

type ownerBinaryDownloader interface {
	DownloadBinary(context.Context, string, string) ([]byte, error)
}

type ownerBinaryCreator interface {
	CreateBinary(context.Context, string, string, []byte) (string, error)
}

type ownerBinaryMover interface {
	MoveBinary(context.Context, string, string, string) error
}

// browseRemote executes one approved backend list call and issues owner references from its validated result.
func (m *fileOwnerManager) browseRemote(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, folderID, cursor string, limit int) (web.OwnerFilePage, error) {
	args, err := json.Marshal(struct {
		FolderID string `json:"folder_id"`
		Limit    int    `json:"limit"`
		After    string `json:"after"`
	}{folderID, limit, cursor})
	if err != nil || files.ValidateArguments(files.OpListFiles, args) != nil {
		return web.OwnerFilePage{}, web.ErrOwnerInvalid
	}
	resolved, err := files.ResolveRequestReferences(ctx, m.refs, inst.ID, files.OpListFiles, args)
	if err != nil {
		return web.OwnerFilePage{}, web.ErrOwnerNotFound
	}
	backend, target, err := m.remoteBackend(ctx, inst, plugin)
	if err != nil {
		return web.OwnerFilePage{}, err
	}
	closeBackend := closeOwnerBackend(backend)
	defer closeBackend()
	release, err := m.targets.AcquireCurrentApproval(ctx, inst.ID, target)
	if err != nil {
		return web.OwnerFilePage{}, web.ErrOwnerDenied
	}
	defer release()
	if err := m.verifyRemoteOwner(ctx, inst, plugin, pluginmeta.ClassRead, target); err != nil {
		return web.OwnerFilePage{}, err
	}
	// Re-resolve after acquiring the lease so retired IDs cannot survive a configuration change.
	resolved, err = files.ResolveRequestReferences(ctx, m.refs, inst.ID, files.OpListFiles, args)
	if err != nil {
		return web.OwnerFilePage{}, web.ErrOwnerNotFound
	}
	raw, err := backend.Execute(ctx, files.BackendRequest{
		InstanceID: inst.ID, Operation: files.OpListFiles,
		Arguments: args, References: resolved,
	})
	if err != nil {
		return web.OwnerFilePage{}, ownerRemoteError(err)
	}
	if err := m.verifyRemoteOwner(ctx, inst, plugin, pluginmeta.ClassRead, target); err != nil {
		return web.OwnerFilePage{}, err
	}
	tool, ok := ownerFilesTool(inst, files.OpListFiles)
	if !ok || m.client == nil {
		return web.OwnerFilePage{}, web.ErrOwnerUnavailable
	}
	framed, err := m.client.ValidateOutput(ctx, tool, args, raw, m.refs)
	if err != nil {
		return web.OwnerFilePage{}, ownerRemoteError(err)
	}
	_, payload, ok := strings.Cut(framed, "\n")
	if !ok {
		return web.OwnerFilePage{}, web.ErrOwnerUnavailable
	}
	var decoded struct {
		Items      []files.Reference `json:"items"`
		NextCursor string            `json:"next_cursor"`
		Truncated  bool              `json:"truncated"`
	}
	if json.Unmarshal([]byte(payload), &decoded) != nil || len(decoded.Items) > limit ||
		decoded.Truncated != (decoded.NextCursor != "") {
		return web.OwnerFilePage{}, web.ErrOwnerUnavailable
	}
	page := web.OwnerFilePage{Items: make([]web.OwnerFile, len(decoded.Items)), NextCursor: decoded.NextCursor}
	hashBudget := int64(16 << 20)
	for i, item := range decoded.Items {
		if item.Kind == files.ReferenceFile && item.ETag == "" && target.NonAtomicMutationsAccepted {
			item, err = m.bindOwnerContentVersion(ctx, backend, inst, item, &hashBudget)
			if err != nil {
				return web.OwnerFilePage{}, err
			}
		}
		page.Items[i] = web.OwnerFile{ID: item.ID, Name: item.Name, Kind: item.Kind, Size: cloneOwnerSize(item.Size), MutationAvailable: item.Kind == files.ReferenceFile && item.ETag != ""}
	}
	return page, nil
}

// bindOwnerContentVersion binds a bounded file hash before its opaque ID is returned to the owner.
// Files beyond the page's read budget retain an unversioned ID and cannot be mutated.
func (m *fileOwnerManager) bindOwnerContentVersion(ctx context.Context, backend files.Backend, inst plugins.Instance, item files.Reference, budget *int64) (files.Reference, error) {
	if item.Size == nil || *item.Size > *budget {
		return item, nil
	}
	reader, ok := backend.(ownerBinaryDownloader)
	if !ok {
		return item, nil
	}
	ref, err := m.refs.Resolve(ctx, inst.ID, item.ID, files.ReferenceFile)
	if err != nil {
		return files.Reference{}, web.ErrOwnerNotFound
	}
	data, err := reader.DownloadBinary(ctx, ref.Locator, "")
	if err != nil {
		return files.Reference{}, ownerRemoteError(err)
	}
	if int64(len(data)) != *item.Size || int64(len(data)) > *budget {
		return files.Reference{}, web.ErrOwnerConflict
	}
	*budget -= int64(len(data))
	digest := sha256.Sum256(data)
	issued, err := m.refs.IssueReplacing(ctx, inst.ID, inst.PluginID, inst.PluginVersion, item.ID, files.ReferenceInput{
		Locator: ref.Locator, Name: ref.Name, Kind: ref.Kind, Size: ref.Size,
		ModifiedAt: ref.ModifiedAt, ETag: "sha256_" + base64.RawURLEncoding.EncodeToString(digest[:]),
	})
	if err != nil || len(issued) != 1 {
		return files.Reference{}, web.ErrOwnerUnavailable
	}
	return issued[0], nil
}

// downloadRemote streams one bounded binary resource through an approved wrapper.
func (m *fileOwnerManager) downloadRemote(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, fileID string) (web.OwnerDownload, error) {
	ref, err := m.refs.Resolve(ctx, inst.ID, fileID, files.ReferenceFile)
	if err != nil {
		return web.OwnerDownload{}, web.ErrOwnerNotFound
	}
	backend, target, err := m.remoteBackend(ctx, inst, plugin)
	if err != nil {
		return web.OwnerDownload{}, err
	}
	closeBackend := closeOwnerBackend(backend)
	defer closeBackend()
	transfer, ok := backend.(ownerBinaryDownloader)
	if !ok {
		return web.OwnerDownload{}, web.ErrOwnerUnsupported
	}
	release, err := m.targets.AcquireCurrentApproval(ctx, inst.ID, target)
	if err != nil {
		return web.OwnerDownload{}, web.ErrOwnerDenied
	}
	defer release()
	ref, err = m.refs.Resolve(ctx, inst.ID, fileID, files.ReferenceFile)
	if err != nil {
		return web.OwnerDownload{}, web.ErrOwnerNotFound
	}
	if err := m.verifyRemoteOwner(ctx, inst, plugin, pluginmeta.ClassRead, target); err != nil {
		return web.OwnerDownload{}, err
	}
	expectedVersion := ref.ETag
	data, err := transfer.DownloadBinary(ctx, ref.Locator, expectedVersion)
	if err != nil {
		return web.OwnerDownload{}, ownerRemoteError(err)
	}
	if err := m.verifyRemoteOwner(ctx, inst, plugin, pluginmeta.ClassRead, target); err != nil {
		return web.OwnerDownload{}, web.ErrOwnerUncertain
	}
	if len(data) > ownerMaxTransferBytes || !validOwnerFileName(ref.Name) {
		return web.OwnerDownload{}, web.ErrOwnerTooLarge
	}
	return web.OwnerDownload{Name: ref.Name, Data: data}, nil
}

// uploadRemote creates one binary resource only through an approved create-only backend hook.
func (m *fileOwnerManager) uploadRemote(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, parentID, name string, data []byte) (web.OwnerFile, error) {
	parent := ""
	backend, target, err := m.remoteBackend(ctx, inst, plugin)
	if err != nil {
		return web.OwnerFile{}, err
	}
	closeBackend := closeOwnerBackend(backend)
	defer closeBackend()
	if target.RequiresCreateOnlyWriteConfirmation && !target.CreateOnlyWritesAccepted {
		return web.OwnerFile{}, web.ErrOwnerUnsupported
	}
	creator, ok := backend.(ownerBinaryCreator)
	if !ok {
		return web.OwnerFile{}, web.ErrOwnerUnsupported
	}
	release, err := m.targets.AcquireCurrentApproval(ctx, inst.ID, target)
	if err != nil {
		return web.OwnerFile{}, web.ErrOwnerDenied
	}
	defer release()
	if err := m.remoteTransaction(ctx, inst, plugin, pluginmeta.ClassWrite, target, func(tx *sql.Tx) error {
		if parentID == "" {
			return nil
		}
		ref, err := m.refs.ResolveTx(ctx, tx, inst.ID, parentID, files.ReferenceFolder)
		if err != nil {
			return web.ErrOwnerNotFound
		}
		parent = ref.Locator
		return nil
	}); err != nil {
		return web.OwnerFile{}, err
	}
	version, err := creator.CreateBinary(ctx, parent, name, data)
	if err != nil {
		return web.OwnerFile{}, ownerRemoteError(err)
	}
	if err := m.verifyRemoteOwner(ctx, inst, plugin, pluginmeta.ClassWrite, target); err != nil {
		return web.OwnerFile{}, web.ErrOwnerUncertain
	}
	locator := ownerChildPath(parent, name)
	size := int64(len(data))
	var result web.OwnerFile
	err = m.remoteTransaction(ctx, inst, plugin, pluginmeta.ClassWrite, target, func(tx *sql.Tx) error {
		issued, err := m.refs.IssueTx(ctx, tx, inst.ID, inst.PluginID, inst.PluginVersion,
			[]files.ReferenceInput{{Locator: locator, Name: name, Kind: files.ReferenceFile, Size: &size, ETag: version}})
		if err != nil || len(issued) != 1 {
			return web.ErrOwnerUncertain
		}
		result = web.OwnerFile{ID: issued[0].ID, Name: name, Kind: files.ReferenceFile, Size: cloneOwnerSize(issued[0].Size), MutationAvailable: issued[0].ETag != ""}
		return nil
	})
	if err != nil {
		return web.OwnerFile{}, web.ErrOwnerUncertain
	}
	return result, nil
}

// moveRemote permits only registered backends that explicitly support conditional moves.
func (m *fileOwnerManager) moveRemote(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, fileID, destinationFolderID, newName string) error {
	if destinationFolderID == "" {
		return m.moveRemoteToRoot(ctx, inst, plugin, fileID, newName)
	}
	return m.mutateRemote(ctx, inst, plugin, files.OpMoveFile, pluginmeta.ClassWrite,
		fileID, destinationFolderID, newName)
}

// moveRemoteToRoot uses a host-owned single-name hook without inventing a folder ID.
func (m *fileOwnerManager) moveRemoteToRoot(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, fileID, newName string) error {
	if !ownerBackendSupports(m.backends, plugin.Meta.Backend, files.OpMoveFile) {
		return web.ErrOwnerUnsupported
	}
	backend, target, err := m.remoteBackend(ctx, inst, plugin)
	if err != nil {
		return err
	}
	defer closeOwnerBackend(backend)()
	mover, ok := backend.(ownerBinaryMover)
	if !ok {
		return web.ErrOwnerUnsupported
	}
	release, err := m.targets.AcquireCurrentApproval(ctx, inst.ID, target)
	if err != nil {
		return web.ErrOwnerDenied
	}
	defer release()
	var source files.ResolvedReference
	if err := m.remoteTransaction(ctx, inst, plugin, pluginmeta.ClassWrite, target, func(tx *sql.Tx) error {
		ref, err := m.refs.ResolveTx(ctx, tx, inst.ID, fileID, files.ReferenceFile)
		if err != nil {
			return web.ErrOwnerNotFound
		}
		source = ref
		return nil
	}); err != nil {
		return err
	}
	name := newName
	if name == "" {
		name = source.Name
	}
	if !validOwnerFileName(name) {
		return web.ErrOwnerInvalid
	}
	if source.ETag == "" {
		return web.ErrOwnerConflict
	}
	if err := mover.MoveBinary(ctx, source.Locator, name, source.ETag); err != nil {
		switch {
		case errors.Is(err, filesdav.ErrConflict), errors.Is(err, filesdav.ErrNotFound),
			errors.Is(err, filesdav.ErrForbidden), errors.Is(err, filesdav.ErrLocked),
			errors.Is(err, filesdav.ErrQuotaExceeded), errors.Is(err, filesdav.ErrInvalidRequest),
			errors.Is(err, filesdav.ErrInvalidConfig), errors.Is(err, filesdav.ErrClosed),
			errors.Is(err, filesftp.ErrMutationVersionConflict), errors.Is(err, os.ErrExist),
			errors.Is(err, web.ErrOwnerConflict), errors.Is(err, filesftp.ErrMutationUnsupported):
			return ownerRemoteError(err)
		default:
			return m.uncertainRemoteMutation(ctx, inst.ID)
		}
	}
	if err := m.verifyRemoteOwner(ctx, inst, plugin, pluginmeta.ClassWrite, target); err != nil {
		return m.uncertainRemoteMutation(ctx, inst.ID)
	}
	if err := m.retireRemoteMutation(ctx, inst.ID); err != nil {
		return errors.Join(web.ErrOwnerUncertain, err)
	}
	return nil
}

// deleteRemote permits only registered backends that explicitly support conditional deletion.
func (m *fileOwnerManager) deleteRemote(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, fileID string) error {
	return m.mutateRemote(ctx, inst, plugin, files.OpDeleteFile, pluginmeta.ClassDelete, fileID, "", "")
}

// mutateRemote performs one approved, version-checked remote mutation and retires all cached references.
func (m *fileOwnerManager) mutateRemote(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, operation, class, fileID, destinationFolderID, newName string) error {
	tool, ok := ownerFilesTool(inst, operation)
	if !ok || m.client == nil || m.backends == nil {
		return web.ErrOwnerUnsupported
	}
	backend, target, err := m.remoteBackend(ctx, inst, plugin)
	if err != nil {
		return err
	}
	defer closeOwnerBackend(backend)()
	if !ownerBackendSupports(m.backends, target.Backend, operation) {
		return web.ErrOwnerUnsupported
	}
	release, err := m.targets.AcquireCurrentApproval(ctx, inst.ID, target)
	if err != nil {
		return web.ErrOwnerDenied
	}
	defer release()

	var args []byte
	references := make(map[string]files.ResolvedReference, 2)
	err = m.remoteTransaction(ctx, inst, plugin, class, target, func(tx *sql.Tx) error {
		source, err := m.refs.ResolveTx(ctx, tx, inst.ID, fileID, files.ReferenceFile)
		if err != nil {
			return web.ErrOwnerNotFound
		}
		references["file_id"] = source
		if operation == files.OpMoveFile {
			destination, err := m.refs.ResolveTx(ctx, tx, inst.ID, destinationFolderID, files.ReferenceFolder)
			if err != nil {
				return web.ErrOwnerNotFound
			}
			references["destination_folder_id"] = destination
		}
		return nil
	})
	if err != nil {
		return err
	}
	source := references["file_id"]
	if source.ETag == "" {
		return web.ErrOwnerConflict
	}
	references["file_id"] = source
	if operation == files.OpMoveFile {
		args, err = json.Marshal(struct {
			FileID              string `json:"file_id"`
			DestinationFolderID string `json:"destination_folder_id"`
			NewName             string `json:"new_name,omitempty"`
			ExpectedETag        string `json:"expected_etag"`
		}{fileID, destinationFolderID, newName, source.ETag})
	} else {
		args, err = json.Marshal(struct {
			FileID       string `json:"file_id"`
			ExpectedETag string `json:"expected_etag"`
		}{fileID, source.ETag})
	}
	if err != nil || files.ValidateArguments(operation, args) != nil {
		return web.ErrOwnerInvalid
	}
	raw, err := backend.Execute(ctx, files.BackendRequest{
		InstanceID: inst.ID, Operation: operation, Arguments: args, References: references,
	})
	if err != nil {
		if errors.Is(err, filesftp.ErrMutationVersionConflict) || errors.Is(err, os.ErrExist) ||
			errors.Is(err, filesftp.ErrMutationUnsupported) {
			return ownerRemoteError(err)
		}
		return m.uncertainRemoteMutation(ctx, inst.ID)
	}
	if err := m.verifyRemoteOwner(ctx, inst, plugin, class, target); err != nil {
		return m.uncertainRemoteMutation(ctx, inst.ID)
	}
	if _, err := m.client.ValidateOutput(ctx, tool, args, raw, m.refs); err != nil {
		return m.uncertainRemoteMutation(ctx, inst.ID)
	}
	if err := m.verifyRemoteOwner(ctx, inst, plugin, class, target); err != nil {
		return m.uncertainRemoteMutation(ctx, inst.ID)
	}
	if err := m.retireRemoteMutation(ctx, inst.ID); err != nil {
		return errors.Join(web.ErrOwnerUncertain, err)
	}
	return nil
}

// retireRemoteMutation clears every cached ID after a remote mutation or uncertain result.
func (m *fileOwnerManager) retireRemoteMutation(ctx context.Context, instanceID string) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := m.refs.InvalidateInstance(cleanupCtx, instanceID); err != nil {
		return web.ErrOwnerUnavailable
	}
	return nil
}

// uncertainRemoteMutation retires cached IDs after a failed or uncertain remote call.
func (m *fileOwnerManager) uncertainRemoteMutation(ctx context.Context, instanceID string) error {
	return errors.Join(web.ErrOwnerUncertain, m.retireRemoteMutation(ctx, instanceID))
}

// ownerBackendSupports checks the fixed operation allow-list installed by trusted host setup.
func ownerBackendSupports(registry *files.BackendRegistry, backend, operation string) bool {
	if registry == nil || backend == "" || operation == "" {
		return false
	}
	for _, supported := range registry.SupportedOperations(backend) {
		if supported == operation {
			return true
		}
	}
	return false
}

// remoteBackend constructs one call-scoped backend from current host-held settings and target approval.
func (m *fileOwnerManager) remoteBackend(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin) (files.Backend, files.TargetApproval, error) {
	if m.backends == nil || m.targets == nil || plugin.Meta.Backend == "" {
		return nil, files.TargetApproval{}, web.ErrOwnerDenied
	}
	target, err := m.targets.CurrentApproval(ctx, inst.ID)
	if err != nil {
		return nil, files.TargetApproval{}, web.ErrOwnerDenied
	}
	call, settings, err := m.plugins.RuntimeConfig(ctx, inst.ID)
	if err != nil || call.InstanceID != inst.ID || call.PluginID != plugin.ID {
		return nil, files.TargetApproval{}, web.ErrOwnerConflict
	}
	backend, err := m.backends.Resolve(ctx, plugin.Meta.Backend, files.BackendConfig{
		InstanceID: inst.ID, PluginDigest: plugin.Digest, Settings: settings,
		Secrets: call.Secrets, TargetApproval: &target,
	})
	if err != nil {
		return nil, files.TargetApproval{}, ownerRemoteError(err)
	}
	return backend, target, nil
}

// verifyRemoteOwner rechecks account access and the exact endpoint grant under one database transaction.
func (m *fileOwnerManager) verifyRemoteOwner(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, class string, target files.TargetApproval) error {
	return m.remoteTransaction(ctx, inst, plugin, class, target, func(*sql.Tx) error { return nil })
}

// remoteTransaction serializes target approval checks with remote owner work and optional reference issuance.
func (m *fileOwnerManager) remoteTransaction(ctx context.Context, inst plugins.Instance, plugin plugins.Plugin, class string, target files.TargetApproval, action func(*sql.Tx) error) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return web.ErrOwnerUnavailable
	}
	defer tx.Rollback()
	if err := verifyOwnerAccountTx(ctx, tx, inst, plugin, class); err != nil {
		return err
	}
	if err := m.verifyTargetTx(ctx, tx, inst, plugin, target); err != nil {
		return err
	}
	if err := action(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return web.ErrOwnerUnavailable
	}
	return nil
}

// verifyTargetTx compares the live grant and settings to the exact approved endpoint snapshot.
func (m *fileOwnerManager) verifyTargetTx(ctx context.Context, tx *sql.Tx, inst plugins.Instance, plugin plugins.Plugin, target files.TargetApproval) error {
	if m.backends == nil || target.InstanceID != inst.ID || target.Backend != plugin.Meta.Backend ||
		target.PluginDigest != plugin.Digest {
		return web.ErrOwnerDenied
	}
	policy, ok := m.backends.TargetPolicy(target.Backend)
	if !ok {
		return web.ErrOwnerUnsupported
	}
	var backend, endpoint, root, serverRoot, hostKeyPin, settingsJSON string
	var digest []byte
	var allowPrivate, peerConfirmed, serverRootConfirmed bool
	var nonAtomicAccepted, createOnlyAccepted bool
	err := tx.QueryRowContext(ctx, `SELECT a.backend, a.plugin_digest, a.endpoint, a.root,
		a.server_root, a.host_key_pin, a.allow_private_network, a.peer_identity_confirmed,
		a.server_root_confirmed, a.non_atomic_mutations_accepted,
		a.create_only_writes_accepted, i.settings_json
		FROM file_target_approvals a JOIN plugin_instances i ON i.id = a.instance_id
		WHERE a.instance_id = ?`, inst.ID).Scan(
		&backend, &digest, &endpoint, &root, &serverRoot, &hostKeyPin,
		&allowPrivate, &peerConfirmed, &serverRootConfirmed,
		&nonAtomicAccepted, &createOnlyAccepted, &settingsJSON)
	if err != nil || backend != target.Backend || string(digest) != string(target.PluginDigest[:]) ||
		endpoint != target.Endpoint || root != target.Root || serverRoot != target.ServerRoot ||
		hostKeyPin != target.HostKeyPin || allowPrivate != target.AllowPrivateNetwork ||
		peerConfirmed != target.PeerIdentityConfirmed || serverRootConfirmed != target.ServerRootConfirmed ||
		nonAtomicAccepted != target.NonAtomicMutationsAccepted || createOnlyAccepted != target.CreateOnlyWritesAccepted {
		return web.ErrOwnerDenied
	}
	var settings map[string]any
	if json.Unmarshal([]byte(settingsJSON), &settings) != nil {
		return web.ErrOwnerDenied
	}
	spec, err := policy.InspectTarget(settings)
	if err != nil || spec.Endpoint != target.Endpoint || spec.Root != target.Root ||
		spec.ServerRoot != target.ServerRoot || spec.HostKeyPin != target.HostKeyPin {
		return web.ErrOwnerDenied
	}
	return nil
}

// ownerFilesTool finds one adapter-generated operation for the current access level.
func ownerFilesTool(inst plugins.Instance, operation string) (toolpolicy.Tool, bool) {
	tools, err := files.Tools(inst.ID, inst.Name, inst.Access)
	if err != nil {
		return toolpolicy.Tool{}, false
	}
	for _, tool := range tools {
		if tool.Name == operation {
			return tool, true
		}
	}
	return toolpolicy.Tool{}, false
}

// closeOwnerBackend releases credentials and transport resources for one remote call.
func closeOwnerBackend(backend files.Backend) func() {
	if scoped, ok := backend.(files.CallScopedBackend); ok {
		return func() { _ = scoped.Close() }
	}
	return func() {}
}

// ownerRemoteError maps wrapper failures to safe owner-facing categories.
func ownerRemoteError(err error) error {
	switch {
	case errors.Is(err, web.ErrOwnerUnsupported), errors.Is(err, filesftp.ErrMutationUnsupported):
		return web.ErrOwnerUnsupported
	case errors.Is(err, web.ErrOwnerConflict), errors.Is(err, filesftp.ErrMutationVersionConflict),
		errors.Is(err, os.ErrExist):
		return web.ErrOwnerConflict
	case errors.Is(err, web.ErrOwnerUncertain), errors.Is(err, files.ErrMutationUncertain), errors.Is(err, filesftp.ErrMutationOutcomeUnknown),
		errors.Is(err, filesftp.ErrCreateOutcomeUnknown):
		return web.ErrOwnerUncertain
	case errors.Is(err, filesdav.ErrTooLarge), errors.Is(err, filesftp.ErrTooLarge):
		return web.ErrOwnerTooLarge
	case errors.Is(err, filesdav.ErrNotFound):
		return web.ErrOwnerNotFound
	case errors.Is(err, filesdav.ErrConflict):
		return web.ErrOwnerConflict
	case errors.Is(err, filesdav.ErrQuotaExceeded):
		return web.ErrOwnerQuota
	case errors.Is(err, filesdav.ErrForbidden), errors.Is(err, files.ErrTargetUnapproved),
		errors.Is(err, files.ErrToolDenied):
		return web.ErrOwnerDenied
	case errors.Is(err, filesdav.ErrUncertainOutcome):
		return web.ErrOwnerUncertain
	case errors.Is(err, files.ErrBackendOperation), errors.Is(err, files.ErrBackendUnavailable):
		return web.ErrOwnerUnavailable
	default:
		return web.ErrOwnerUnavailable
	}
}

// verifyOwnerAccountTx confirms current identity, approval and access under the database write lock.
func verifyOwnerAccountTx(ctx context.Context, tx *sql.Tx, inst plugins.Instance, plugin plugins.Plugin, class string) error {
	var pluginID, version, adapter, access string
	var enabled bool
	var approved, digest []byte
	err := tx.QueryRowContext(ctx, `SELECT i.plugin_id, i.plugin_version, i.enabled,
		i.approved_digest, p.digest, p.adapter, COALESCE(a.level, '')
		FROM plugin_instances i
		JOIN plugins p ON p.id = i.plugin_id AND p.version = i.plugin_version
		LEFT JOIN instance_access a ON a.instance_id = i.id
		WHERE i.id = ?`, inst.ID).Scan(&pluginID, &version, &enabled, &approved, &digest, &adapter, &access)
	if errors.Is(err, sql.ErrNoRows) {
		return web.ErrOwnerNotFound
	}
	if err != nil {
		return web.ErrOwnerUnavailable
	}
	if !enabled || pluginID != inst.PluginID || version != inst.PluginVersion ||
		pluginID != plugin.ID || version != plugin.Version || adapter != files.Adapter ||
		len(digest) != len(plugin.Digest) || string(digest) != string(plugin.Digest[:]) ||
		len(approved) != len(digest) || string(approved) != string(digest) {
		return web.ErrOwnerConflict
	}
	if !pluginmeta.AccessAllows(files.Adapter, access, class) {
		return web.ErrOwnerDenied
	}
	return nil
}

var _ web.OwnerFileMutations = (*fileOwnerManager)(nil)

// ownerChildPath joins a directory locator with one child name.
func ownerChildPath(directory, name string) string {
	if directory == "" {
		return name
	}
	return path.Join(directory, name)
}

// validOwnerFileName accepts one UTF-8 name segment, never a path, and refuses
// control characters and invisible Unicode format characters (for example bidi
// overrides or zero-width marks), consistently with the files adapter's name rule.
func validOwnerFileName(name string) bool {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) || name == "." || name == ".." ||
		strings.ContainsAny(name, "/\\:") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// cloneOwnerSize copies an optional size for a public owner result.
func cloneOwnerSize(size *int64) *int64 {
	if size == nil {
		return nil
	}
	value := *size
	return &value
}
