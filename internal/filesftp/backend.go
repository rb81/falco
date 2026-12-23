// This file adapts bounded SFTP reads to the host-owned files backend contract.
package filesftp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"falco/internal/files"
)

const (
	backendReplyLimit     = 256 << 10
	maxBackendListEntries = 10_000
	maxSearchDirectories  = 64
	maxSearchDepth        = 32
	maxSearchResultBytes  = 1 << 20
	maxVersionedReadFile  = files.MaxAgentReadOffset
	pageCursorBytes       = 1 + sha256.Size + 4
	pageCursorVersion     = 1
)

// SFTPMutationWarning is the warning trusted setup must show before granting remote changes.
const SFTPMutationWarning = "SFTP changes are not atomic: concurrent server changes may be overwritten or deleted, and a lost response can leave the result uncertain."

var (
	// ErrMutationUnsupported means this transport cannot enforce the files adapter's mutation guarantees.
	ErrMutationUnsupported = errors.New("SFTP files mutations are unsupported")
	// ErrMutationConsentRequired means the current host target approval does not accept non-atomic mutations.
	ErrMutationConsentRequired = errors.New("SFTP non-atomic mutation approval is required")
	// ErrCreateConsentRequired means the current target grant did not accept create-only writes.
	ErrCreateConsentRequired = errors.New("SFTP create-only write approval is required")
	// ErrMutationVersionConflict means the file content no longer matches the supplied version.
	ErrMutationVersionConflict = errors.New("SFTP file version does not match")
	// ErrMutationOutcomeUnknown means a mutation may have reached the server but was not confirmed.
	ErrMutationOutcomeUnknown = errors.Join(errors.New("SFTP mutation outcome is uncertain"), files.ErrMutationUncertain)
	// ErrOwnerBinaryUploadFailed hides remote paths and server error text from host callers.
	ErrOwnerBinaryUploadFailed = errors.New("SFTP owner binary upload failed")
	// ErrOwnerRootMoveFailed hides remote paths and server error text from host callers.
	ErrOwnerRootMoveFailed = errors.New("SFTP owner root move failed")
	// ErrBinaryVersionUnsupported means the requested binary version is not a supported SHA-256 token.
	ErrBinaryVersionUnsupported = errors.New("SFTP binary version token is unsupported")
	// ErrBinaryDownloadFailed hides remote paths and server error text from host callers.
	ErrBinaryDownloadFailed = errors.New("SFTP binary download failed")
)

// CredentialProvider returns host-held authentication material for one operation.
// It must return an owned password slice and must not derive endpoint authority from plugin settings.
type CredentialProvider func(context.Context) (Credential, error)

// ApprovedEndpoint binds an independently approved endpoint to a trusted credential provider.
// Its fields are private so only NewApprovedEndpoint can create a usable value.
type ApprovedEndpoint struct {
	approval          EndpointApproval
	credential        CredentialProvider
	cleanupCredential func()
	exclusiveCreate   bool
}

// ExclusiveCreateApproval records trusted verification of a pinned server's CREATE|EXCL behavior.
type ExclusiveCreateApproval struct {
	host        string
	port        uint16
	configured  string
	fingerprint string
}

// ConfirmServerExclusiveCreate records trusted setup's out-of-band verification of one endpoint.
// It does not probe or prove that the remote server follows the SFTP protocol.
func ConfirmServerExclusiveCreate(approval EndpointApproval) (ExclusiveCreateApproval, error) {
	if validateApproval(approval) != nil {
		return ExclusiveCreateApproval{}, ErrEndpointDenied
	}
	return ExclusiveCreateApproval{
		host: approval.host, port: approval.port,
		configured: approval.configured, fingerprint: approval.fingerprint,
	}, nil
}

// NewApprovedEndpoint creates a capability from a pinned, jail-confirmed endpoint.
func NewApprovedEndpoint(approval EndpointApproval, credential CredentialProvider) (ApprovedEndpoint, error) {
	return NewApprovedEndpointWithCleanup(approval, credential, nil)
}

// NewApprovedEndpointWithCleanup adds a host-owned cleanup hook for credential material.
func NewApprovedEndpointWithCleanup(approval EndpointApproval, credential CredentialProvider, cleanup func()) (ApprovedEndpoint, error) {
	if validateApproval(approval) != nil || credential == nil {
		return ApprovedEndpoint{}, ErrEndpointDenied
	}
	return ApprovedEndpoint{approval: approval, credential: credential, cleanupCredential: cleanup}, nil
}

// NewApprovedEndpointWithExclusiveCreate enables create-only writes after the pinned server is verified.
func NewApprovedEndpointWithExclusiveCreate(
	approval EndpointApproval,
	createApproval ExclusiveCreateApproval,
	credential CredentialProvider,
) (ApprovedEndpoint, error) {
	return NewApprovedEndpointWithExclusiveCreateAndCleanup(approval, createApproval, credential, nil)
}

// NewApprovedEndpointWithExclusiveCreateAndCleanup also clears host-held material when the backend call ends.
func NewApprovedEndpointWithExclusiveCreateAndCleanup(
	approval EndpointApproval,
	createApproval ExclusiveCreateApproval,
	credential CredentialProvider,
	cleanup func(),
) (ApprovedEndpoint, error) {
	if validateApproval(approval) != nil || credential == nil ||
		createApproval.host != approval.host || createApproval.port != approval.port ||
		createApproval.configured != approval.configured ||
		createApproval.fingerprint != approval.fingerprint {
		return ApprovedEndpoint{}, ErrEndpointDenied
	}
	return ApprovedEndpoint{
		approval: approval, credential: credential,
		cleanupCredential: cleanup, exclusiveCreate: true,
	}, nil
}

// NewBackendFactory creates a backend from endpoint capabilities and the current host target grant.
// It ignores BackendConfig settings and secrets; mutation consent comes only from TargetApproval.
func NewBackendFactory(endpoints map[string]ApprovedEndpoint) (files.BackendFactory, error) {
	if len(endpoints) == 0 {
		return nil, files.ErrBackendUnavailable
	}
	approved := make(map[string]ApprovedEndpoint, len(endpoints))
	for instanceID, endpoint := range endpoints {
		if !validBackendInstanceID(instanceID) ||
			validateApproval(endpoint.approval) != nil ||
			endpoint.credential == nil {
			return nil, ErrEndpointDenied
		}
		approved[instanceID] = endpoint
	}
	return func(_ context.Context, config files.BackendConfig) (files.Backend, error) {
		endpoint, ok := approved[config.InstanceID]
		if !ok {
			return nil, files.ErrBackendUnavailable
		}
		mutations := false
		if config.TargetApproval != nil {
			if !targetApprovalMatchesEndpoint(config, endpoint) {
				return nil, files.ErrTargetUnapproved
			}
			mutations = config.TargetApproval.NonAtomicMutationsAccepted
		}
		backend := &filesBackend{
			instanceID: config.InstanceID,
			endpoint:   endpoint,
			mutations:  mutations,
			createOnlyWrites: config.TargetApproval != nil &&
				config.TargetApproval.CreateOnlyWritesAccepted,
		}
		if !mutations {
			return backend, nil
		}
		if backend.createOnlyWrites && endpoint.exclusiveCreate {
			return &filesBackendWithOwnerCreateAndMove{filesBackend: backend}, nil
		}
		return &filesBackendWithOwnerMove{filesBackend: backend}, nil
	}, nil
}

// targetApprovalMatchesEndpoint checks that the current host grant names the endpoint capability exactly.
func targetApprovalMatchesEndpoint(config files.BackendConfig, endpoint ApprovedEndpoint) bool {
	target := config.TargetApproval
	if target == nil {
		return false
	}
	approval := endpoint.approval
	return target.InstanceID == config.InstanceID &&
		target.PluginDigest == config.PluginDigest &&
		target.Backend == "sftp" &&
		target.Endpoint == net.JoinHostPort(approval.host, strconv.Itoa(int(approval.port))) &&
		target.Root == approval.configured &&
		target.ServerRoot == approval.serverRoot.accountRoot &&
		target.HostKeyPin == approval.fingerprint &&
		target.AllowPrivateNetwork == approval.allowPrivate &&
		target.PeerIdentityConfirmed &&
		target.ServerRootConfirmed
}

// filesBackend implements bounded reads and mutations only when trusted setup approves them for this endpoint.
type filesBackend struct {
	instanceID       string
	endpoint         ApprovedEndpoint
	closeOnce        sync.Once
	mutations        bool
	createOnlyWrites bool
}

// filesBackendWithOwnerMove exposes root moves only under an accepted mutation-risk grant.
type filesBackendWithOwnerMove struct {
	*filesBackend
}

// MoveBinary relocates one host-resolved file to the configured remote root.
func (b *filesBackendWithOwnerMove) MoveBinary(
	ctx context.Context,
	sourceLocator, name, expectedVersion string,
) error {
	return b.filesBackend.moveBinaryToRoot(ctx, sourceLocator, name, expectedVersion)
}

// filesBackendWithOwnerCreateAndMove exposes owner upload only with both persisted consent and EXCL approval.
type filesBackendWithOwnerCreateAndMove struct {
	*filesBackend
}

// CreateBinary exclusively creates bounded owner-upload bytes and returns their content version.
func (b *filesBackendWithOwnerCreateAndMove) CreateBinary(
	ctx context.Context,
	parent, name string,
	data []byte,
) (string, error) {
	return b.filesBackend.createBinary(ctx, parent, name, data)
}

// MoveBinary relocates one host-resolved file to the configured remote root.
func (b *filesBackendWithOwnerCreateAndMove) MoveBinary(
	ctx context.Context,
	sourceLocator, name, expectedVersion string,
) error {
	return b.filesBackend.moveBinaryToRoot(ctx, sourceLocator, name, expectedVersion)
}

// Execute validates one fixed files request and returns a bounded host-side result.
func (b *filesBackend) Execute(ctx context.Context, request files.BackendRequest) (json.RawMessage, error) {
	if b == nil || ctx == nil || request.InstanceID == "" || request.InstanceID != b.instanceID {
		return nil, files.ErrInvalidArguments
	}
	if err := files.ValidateArguments(request.Operation, request.Arguments); err != nil {
		return nil, err
	}
	switch request.Operation {
	case files.OpMoveFile:
		if !b.mutations {
			return nil, ErrMutationConsentRequired
		}
		if err := validateBackendReferences(request); err != nil {
			return nil, err
		}
		return b.executeMutation(ctx, request)
	case files.OpWriteFile:
		if !b.mutations {
			return nil, ErrMutationConsentRequired
		}
		if !b.endpoint.exclusiveCreate {
			return nil, ErrMutationUnsupported
		}
		if !b.createOnlyWrites {
			return nil, ErrCreateConsentRequired
		}
		if err := validateBackendReferences(request); err != nil {
			return nil, err
		}
		return b.executeCreate(ctx, request)
	case files.OpReplaceFile, files.OpDeleteFile:
		if !b.mutations {
			return nil, ErrMutationConsentRequired
		}
		if err := validateBackendReferences(request); err != nil {
			return nil, err
		}
		return b.executeMutation(ctx, request)
	case files.OpListFiles, files.OpReadFile, files.OpSearchFiles:
		if err := validateBackendReferences(request); err != nil {
			return nil, err
		}
		return b.executeRead(ctx, request)
	default:
		return nil, files.ErrToolDenied
	}
}

// DownloadBinary returns one bounded binary file to trusted host code and verifies an optional content version.
func (b *filesBackend) DownloadBinary(ctx context.Context, relativePath, expectedVersion string) ([]byte, error) {
	if b == nil || ctx == nil || b.endpoint.credential == nil {
		return nil, files.ErrInvalidArguments
	}
	if expectedVersion != "" && !validContentVersionToken(expectedVersion) {
		return nil, ErrBinaryVersionUnsupported
	}
	if err := validateRelativePath(relativePath, false); err != nil {
		return nil, err
	}

	credential, err := b.endpoint.credential(ctx)
	if err != nil {
		clear(credential.Password)
		return nil, safeBackendError(ctx)
	}
	session, err := Connect(ctx, b.endpoint.approval, credential)
	clear(credential.Password)
	if err != nil {
		return nil, safeConnectError(ctx, err)
	}
	defer session.Close()

	data, err := session.readBinary(ctx, relativePath)
	if err != nil {
		if errors.Is(err, ErrTooLarge) || errors.Is(err, ErrInvalidPath) ||
			errors.Is(err, ErrSymlink) || errors.Is(err, ErrUnsupportedEntry) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, ErrBinaryDownloadFailed
	}
	if expectedVersion != "" && contentVersionBytes(data) != expectedVersion {
		return nil, ErrMutationVersionConflict
	}
	return data, nil
}

// createBinary performs an owner-only exclusive create beneath the configured SFTP root.
func (b *filesBackend) createBinary(ctx context.Context, parent, name string, data []byte) (string, error) {
	if b == nil || ctx == nil || b.endpoint.credential == nil {
		return "", files.ErrInvalidArguments
	}
	if !b.mutations {
		return "", ErrMutationConsentRequired
	}
	if !b.endpoint.exclusiveCreate {
		return "", ErrMutationUnsupported
	}
	if !b.createOnlyWrites {
		return "", ErrCreateConsentRequired
	}
	if len(data) > MaxCreateBytes {
		return "", ErrTooLarge
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if validateRelativePath(parent, true) != nil || !validFilesName(name) {
		return "", files.ErrInvalidArguments
	}
	locator := childLocator(parent, name)
	if err := validateRelativePath(locator, false); err != nil {
		return "", err
	}
	payload := append([]byte(nil), data...)

	credential, err := b.endpoint.credential(ctx)
	if err != nil {
		clear(credential.Password)
		return "", safeBackendError(ctx)
	}
	session, err := Connect(ctx, b.endpoint.approval, credential)
	clear(credential.Password)
	if err != nil {
		return "", safeConnectError(ctx, err)
	}
	defer session.Close()

	if err := session.CreateFile(ctx, locator, payload); err != nil {
		if errors.Is(err, ErrCreateOutcomeUnknown) || errors.Is(err, os.ErrExist) ||
			errors.Is(err, ErrTooLarge) || errors.Is(err, ErrInvalidPath) ||
			errors.Is(err, ErrSymlink) || errors.Is(err, ErrUnsupportedEntry) ||
			errors.Is(err, os.ErrNotExist) || errors.Is(err, context.Canceled) ||
			errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		return "", ErrOwnerBinaryUploadFailed
	}

	item, version, err := mutationItem(ctx, session, locator)
	if err != nil || version != contentVersionBytes(payload) ||
		item.Size == nil || *item.Size != int64(len(payload)) {
		return "", ErrCreateOutcomeUnknown
	}
	return version, nil
}

// moveBinaryToRoot moves one owner-resolved regular file to the configured root after a content-version check.
func (b *filesBackend) moveBinaryToRoot(ctx context.Context, sourceLocator, name, expectedVersion string) error {
	if b == nil || ctx == nil || b.endpoint.credential == nil {
		return files.ErrInvalidArguments
	}
	if !b.mutations {
		return ErrMutationConsentRequired
	}
	if expectedVersion == "" {
		return ErrMutationVersionConflict
	}
	if err := validateRelativePath(sourceLocator, false); err != nil {
		return err
	}
	if name == "" {
		name = path.Base(sourceLocator)
	}
	if !validFilesName(name) {
		return files.ErrInvalidArguments
	}
	destination := name
	if sourceLocator == destination {
		return files.ErrInvalidArguments
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	credential, err := b.endpoint.credential(ctx)
	if err != nil {
		clear(credential.Password)
		return safeBackendError(ctx)
	}
	session, err := Connect(ctx, b.endpoint.approval, credential)
	clear(credential.Password)
	if err != nil {
		return safeConnectError(ctx, err)
	}
	defer session.Close()

	if _, err := precheckOwnerMoveVersion(ctx, session, sourceLocator, expectedVersion); err != nil {
		return err
	}
	if err := session.Rename(ctx, sourceLocator, destination); err != nil {
		if errors.Is(err, ErrMutationOutcomeUnknown) || errors.Is(err, ErrInvalidPath) ||
			errors.Is(err, ErrSymlink) || errors.Is(err, ErrUnsupportedEntry) ||
			errors.Is(err, os.ErrExist) || errors.Is(err, os.ErrNotExist) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return ErrOwnerRootMoveFailed
	}
	_, movedVersion, err := mutationItem(ctx, session, destination)
	if err != nil || movedVersion != expectedVersion {
		return ErrMutationOutcomeUnknown
	}
	if _, err := session.Stat(ctx, sourceLocator); err == nil || !errors.Is(err, os.ErrNotExist) {
		return ErrMutationOutcomeUnknown
	}
	return nil
}

// precheckOwnerMoveVersion hashes one bounded source before a host-only root move.
func precheckOwnerMoveVersion(ctx context.Context, session *Session, locator, expected string) (string, error) {
	entry, err := session.Stat(ctx, locator)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", os.ErrNotExist
		}
		return "", ErrOwnerRootMoveFailed
	}
	if entry.Kind != EntryFile {
		return "", ErrUnsupportedEntry
	}
	if entry.Size > maxVersionedReadFile {
		return "", ErrTooLarge
	}
	version, err := contentVersion(ctx, session, locator, entry)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrMutationVersionConflict
	}
	if version != expected {
		return "", ErrMutationVersionConflict
	}
	return version, nil
}

// Close clears host-held credential bytes retained for this one-call backend.
func (b *filesBackend) Close() error {
	if b != nil {
		b.closeOnce.Do(func() {
			if b.endpoint.cleanupCredential != nil {
				b.endpoint.cleanupCredential()
			}
		})
	}
	return nil
}

// CallScoped marks this wrapper as holding credentials for one host runtime call.
func (b *filesBackend) CallScoped() {}

// validateBackendReferences checks every host-owned locator before credentials or network access.
func validateBackendReferences(request files.BackendRequest) error {
	switch request.Operation {
	case files.OpListFiles:
		var args struct {
			FolderID string `json:"folder_id"`
			After    string `json:"after"`
		}
		if json.Unmarshal(request.Arguments, &args) != nil ||
			!referencesOnly(request, "folder_id", "after") {
			return files.ErrBackendOperation
		}
		if _, err := resolvedPath(request, "folder_id", files.ReferenceFolder, args.FolderID, true); err != nil {
			return err
		}
		_, err := resolvedCursor(request, args.After)
		return err
	case files.OpSearchFiles:
		var args struct {
			FolderID string `json:"folder_id"`
			After    string `json:"after"`
		}
		if json.Unmarshal(request.Arguments, &args) != nil ||
			!referencesOnly(request, "folder_id", "after") {
			return files.ErrBackendOperation
		}
		if _, err := resolvedPath(request, "folder_id", files.ReferenceFolder, args.FolderID, true); err != nil {
			return err
		}
		_, err := resolvedCursor(request, args.After)
		return err
	case files.OpReadFile:
		var args struct {
			FileID string `json:"file_id"`
		}
		if json.Unmarshal(request.Arguments, &args) != nil ||
			!referencesOnly(request, "file_id") {
			return files.ErrBackendOperation
		}
		_, err := resolvedPath(request, "file_id", files.ReferenceFile, args.FileID, false)
		return err
	case files.OpWriteFile:
		var args struct {
			ParentID string `json:"parent_id"`
		}
		if json.Unmarshal(request.Arguments, &args) != nil ||
			!referencesOnly(request, "parent_id") {
			return files.ErrBackendOperation
		}
		_, err := resolvedPath(request, "parent_id", files.ReferenceFolder, args.ParentID, true)
		return err
	case files.OpReplaceFile, files.OpDeleteFile:
		var args struct {
			FileID string `json:"file_id"`
		}
		if json.Unmarshal(request.Arguments, &args) != nil ||
			!referencesOnly(request, "file_id") {
			return files.ErrBackendOperation
		}
		_, err := resolvedPath(request, "file_id", files.ReferenceFile, args.FileID, false)
		return err
	case files.OpMoveFile:
		var args struct {
			FileID              string `json:"file_id"`
			DestinationFolderID string `json:"destination_folder_id"`
		}
		if json.Unmarshal(request.Arguments, &args) != nil ||
			!referencesOnly(request, "file_id", "destination_folder_id") {
			return files.ErrBackendOperation
		}
		if _, err := resolvedPath(request, "file_id", files.ReferenceFile, args.FileID, false); err != nil {
			return err
		}
		_, err := resolvedPath(request, "destination_folder_id", files.ReferenceFolder, args.DestinationFolderID, false)
		return err
	default:
		return files.ErrToolDenied
	}
}

// executeCreate opens one approved session and runs one exclusive file creation.
func (b *filesBackend) executeCreate(ctx context.Context, request files.BackendRequest) (json.RawMessage, error) {
	credential, err := b.endpoint.credential(ctx)
	if err != nil {
		clear(credential.Password)
		return nil, safeBackendError(ctx)
	}
	session, err := Connect(ctx, b.endpoint.approval, credential)
	clear(credential.Password)
	if err != nil {
		return nil, safeConnectError(ctx, err)
	}
	defer session.Close()

	result, err := b.create(ctx, session, request)
	if err != nil {
		if errors.Is(err, ErrCreateOutcomeUnknown) || errors.Is(err, ErrMutationOutcomeUnknown) ||
			errors.Is(err, os.ErrExist) {
			return nil, err
		}
		return nil, safeBackendError(ctx)
	}
	if len(result) == 0 || len(result) > backendReplyLimit || !json.Valid(result) {
		return nil, ErrCreateOutcomeUnknown
	}
	return result, nil
}

// create exclusively creates one validated UTF-8 text file and returns its private locator.
func (b *filesBackend) create(ctx context.Context, session *Session, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		ParentID string `json:"parent_id"`
		Name     string `json:"name"`
		Text     string `json:"text"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	parent, err := resolvedPath(request, "parent_id", files.ReferenceFolder, args.ParentID, true)
	if err != nil {
		return nil, err
	}
	locator := childLocator(parent, args.Name)
	if err := session.CreateFile(ctx, locator, []byte(args.Text)); err != nil {
		return nil, err
	}
	item, version, err := mutationItem(ctx, session, locator)
	if err != nil || version != contentVersionBytes([]byte(args.Text)) ||
		item.Size == nil || *item.Size != int64(len(args.Text)) {
		return nil, ErrCreateOutcomeUnknown
	}
	output, err := marshalBackendOutput(struct {
		ProtocolVersion int          `json:"protocol_version"`
		Item            backendEntry `json:"item"`
	}{1, item})
	if err != nil {
		return nil, ErrCreateOutcomeUnknown
	}
	return output, nil
}

// executeMutation opens one session and runs one version-checked SFTP mutation without retrying it.
func (b *filesBackend) executeMutation(ctx context.Context, request files.BackendRequest) (json.RawMessage, error) {
	credential, err := b.endpoint.credential(ctx)
	if err != nil {
		clear(credential.Password)
		return nil, safeBackendError(ctx)
	}
	session, err := Connect(ctx, b.endpoint.approval, credential)
	clear(credential.Password)
	if err != nil {
		return nil, safeConnectError(ctx, err)
	}
	defer session.Close()

	var result json.RawMessage
	switch request.Operation {
	case files.OpReplaceFile:
		result, err = b.replace(ctx, session, request)
	case files.OpMoveFile:
		result, err = b.move(ctx, session, request)
	case files.OpDeleteFile:
		result, err = b.delete(ctx, session, request)
	default:
		return nil, files.ErrToolDenied
	}
	if err != nil {
		if errors.Is(err, ErrMutationOutcomeUnknown) ||
			errors.Is(err, ErrMutationVersionConflict) ||
			errors.Is(err, os.ErrExist) {
			return nil, err
		}
		return nil, safeBackendError(ctx)
	}
	if len(result) == 0 || len(result) > backendReplyLimit || !json.Valid(result) {
		return nil, ErrMutationOutcomeUnknown
	}
	return result, nil
}

// replace checks the supplied content version before truncating and rewriting the existing file.
func (b *filesBackend) replace(ctx context.Context, session *Session, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		FileID       string `json:"file_id"`
		Text         string `json:"text"`
		ExpectedETag string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	locator, err := resolvedPath(request, "file_id", files.ReferenceFile, args.FileID, false)
	if err != nil {
		return nil, err
	}
	if _, _, err := precheckFileVersion(ctx, session, locator, args.ExpectedETag); err != nil {
		return nil, err
	}
	if err := session.ReplaceFile(ctx, locator, []byte(args.Text)); err != nil {
		return nil, err
	}
	item, version, err := mutationItem(ctx, session, locator)
	if err != nil || version != contentVersionBytes([]byte(args.Text)) {
		return nil, ErrMutationOutcomeUnknown
	}
	return marshalMutationItem(item)
}

// move checks the source version and destination before one standard SFTP rename request.
func (b *filesBackend) move(ctx context.Context, session *Session, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		FileID              string `json:"file_id"`
		DestinationFolderID string `json:"destination_folder_id"`
		NewName             string `json:"new_name"`
		ExpectedETag        string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	source, err := resolvedPath(request, "file_id", files.ReferenceFile, args.FileID, false)
	if err != nil {
		return nil, err
	}
	destinationFolder, err := resolvedPath(request, "destination_folder_id", files.ReferenceFolder, args.DestinationFolderID, true)
	if err != nil {
		return nil, err
	}
	_, version, err := precheckFileVersion(ctx, session, source, args.ExpectedETag)
	if err != nil {
		return nil, err
	}
	folder, err := session.Stat(ctx, destinationFolder)
	if err != nil || folder.Kind != EntryDirectory {
		return nil, files.ErrBackendOperation
	}
	name := args.NewName
	if name == "" {
		name = path.Base(source)
	}
	if !validFilesName(name) {
		return nil, files.ErrInvalidArguments
	}
	destination := childLocator(destinationFolder, name)
	if destination == source {
		return nil, files.ErrInvalidArguments
	}
	if err := session.Rename(ctx, source, destination); err != nil {
		return nil, err
	}
	item, movedVersion, err := mutationItem(ctx, session, destination)
	if err != nil || movedVersion != version {
		return nil, ErrMutationOutcomeUnknown
	}
	return marshalMutationItem(item)
}

// delete checks the supplied content version before sending one SFTP remove request.
func (b *filesBackend) delete(ctx context.Context, session *Session, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		FileID       string `json:"file_id"`
		ExpectedETag string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	locator, err := resolvedPath(request, "file_id", files.ReferenceFile, args.FileID, false)
	if err != nil {
		return nil, err
	}
	if _, _, err := precheckFileVersion(ctx, session, locator, args.ExpectedETag); err != nil {
		return nil, err
	}
	if err := session.RemoveFile(ctx, locator); err != nil {
		return nil, err
	}
	if _, err := session.Stat(ctx, locator); err == nil || !errors.Is(err, os.ErrNotExist) {
		return nil, ErrMutationOutcomeUnknown
	}
	output, err := marshalBackendOutput(struct {
		ProtocolVersion int  `json:"protocol_version"`
		Deleted         bool `json:"deleted"`
	}{1, true})
	if err != nil {
		return nil, ErrMutationOutcomeUnknown
	}
	return output, nil
}

// precheckFileVersion hashes the current bounded file before a non-atomic mutation.
func precheckFileVersion(ctx context.Context, session *Session, locator, expected string) (Entry, string, error) {
	entry, err := session.Stat(ctx, locator)
	if err != nil || entry.Kind != EntryFile {
		return Entry{}, "", files.ErrBackendOperation
	}
	version, err := contentVersion(ctx, session, locator, entry)
	if err != nil {
		return Entry{}, "", files.ErrBackendOperation
	}
	if version != expected {
		return Entry{}, "", ErrMutationVersionConflict
	}
	return entry, version, nil
}

// mutationItem returns bounded metadata and a fresh content version for one changed file.
func mutationItem(ctx context.Context, session *Session, locator string) (backendEntry, string, error) {
	entry, err := session.Stat(ctx, locator)
	if err != nil || entry.Kind != EntryFile || entry.Size < 0 || entry.Size > maxVersionedReadFile {
		return backendEntry{}, "", files.ErrBackendOperation
	}
	version, err := contentVersion(ctx, session, locator, entry)
	if err != nil {
		return backendEntry{}, "", err
	}
	parent := path.Dir(locator)
	if parent == "." {
		parent = ""
	}
	item, err := makeBackendEntry(parent, entry)
	if err != nil {
		return backendEntry{}, "", err
	}
	item.ETag = version
	return item, version, nil
}

// contentVersionBytes computes the version token used by contentVersion for a bounded byte slice.
func contentVersionBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256_" + base64.RawURLEncoding.EncodeToString(sum[:])
}

// validContentVersionToken accepts only canonical tokens produced by contentVersionBytes.
func validContentVersionToken(version string) bool {
	const prefix = "sha256_"
	if !strings.HasPrefix(version, prefix) {
		return false
	}
	encoded := strings.TrimPrefix(version, prefix)
	digest, err := base64.RawURLEncoding.DecodeString(encoded)
	return err == nil && len(digest) == sha256.Size &&
		base64.RawURLEncoding.EncodeToString(digest) == encoded
}

// marshalMutationItem encodes one strict versioned item response.
func marshalMutationItem(item backendEntry) (json.RawMessage, error) {
	output, err := marshalBackendOutput(struct {
		ProtocolVersion int          `json:"protocol_version"`
		Item            backendEntry `json:"item"`
	}{1, item})
	if err != nil {
		return nil, ErrMutationOutcomeUnknown
	}
	return output, nil
}

// executeRead opens one approved SFTP session and closes it after one read operation.
func (b *filesBackend) executeRead(ctx context.Context, request files.BackendRequest) (json.RawMessage, error) {
	credential, err := b.endpoint.credential(ctx)
	if err != nil {
		clear(credential.Password)
		return nil, safeBackendError(ctx)
	}
	session, err := Connect(ctx, b.endpoint.approval, credential)
	clear(credential.Password)
	if err != nil {
		return nil, safeConnectError(ctx, err)
	}
	defer session.Close()

	var result json.RawMessage
	switch request.Operation {
	case files.OpListFiles:
		result, err = b.list(ctx, session, request)
	case files.OpSearchFiles:
		result, err = b.search(ctx, session, request)
	case files.OpReadFile:
		result, err = b.read(ctx, session, request)
	}
	if err != nil {
		if errors.Is(err, files.ErrInvalidArguments) || errors.Is(err, files.ErrToolDenied) {
			return nil, err
		}
		return nil, safeBackendError(ctx)
	}
	if len(result) == 0 || len(result) > backendReplyLimit || !json.Valid(result) {
		return nil, files.ErrBackendOperation
	}
	return result, nil
}

// list returns one metadata page whose cursor is bound to the current directory snapshot.
func (b *filesBackend) list(ctx context.Context, session *Session, request files.BackendRequest) (json.RawMessage, error) {
	if !referencesOnly(request, "folder_id", "after") {
		return nil, files.ErrBackendOperation
	}
	var args struct {
		FolderID string `json:"folder_id"`
		Limit    *int   `json:"limit"`
		After    string `json:"after"`
	}
	if err := json.Unmarshal(request.Arguments, &args); err != nil {
		return nil, files.ErrInvalidArguments
	}
	folder, err := resolvedPath(request, "folder_id", files.ReferenceFolder, args.FolderID, true)
	if err != nil {
		return nil, err
	}
	after, err := resolvedCursor(request, args.After)
	if err != nil {
		return nil, err
	}
	entries, err := session.ListDirectory(ctx, folder)
	if err != nil || len(entries) > maxBackendListEntries {
		return nil, files.ErrBackendOperation
	}
	// Skip entries the files adapter would reject anyway, so one oddly named
	// remote file cannot fail the whole page.
	entries = usableEntries(folder, entries)
	snapshot, err := directorySnapshot(folder, entries)
	if err != nil {
		return nil, files.ErrBackendOperation
	}
	start, err := cursorOffset(after, snapshot)
	if err != nil || start > len(entries) {
		return nil, files.ErrBackendOperation
	}
	limit := files.DefaultListLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	end := min(start+limit, len(entries))
	items := make([]backendEntry, 0, end-start)
	for _, entry := range entries[start:end] {
		item, err := makeBackendEntry(folder, entry)
		if err != nil {
			return nil, files.ErrBackendOperation
		}
		items = append(items, item)
	}
	truncated := end < len(entries)
	var next *string
	if truncated {
		value := encodePageCursor(snapshot, end)
		next = &value
	}
	return marshalBackendList(items, next, truncated)
}

// search walks a bounded number of directories and pages matching names in sorted path order.
func (b *filesBackend) search(ctx context.Context, session *Session, request files.BackendRequest) (json.RawMessage, error) {
	if !referencesOnly(request, "folder_id", "after") {
		return nil, files.ErrBackendOperation
	}
	var args struct {
		Query    string `json:"query"`
		FolderID string `json:"folder_id"`
		Limit    *int   `json:"limit"`
		After    string `json:"after"`
	}
	if err := json.Unmarshal(request.Arguments, &args); err != nil {
		return nil, files.ErrInvalidArguments
	}
	start, err := resolvedPath(request, "folder_id", files.ReferenceFolder, args.FolderID, true)
	if err != nil {
		return nil, err
	}
	after, err := resolvedCursor(request, args.After)
	if err != nil {
		return nil, err
	}
	query := strings.ToLower(args.Query)
	results := make([]backendEntry, 0)
	resultBytes := 0
	scanned, directories := 0, 0
	snapshotHash := sha256.New()
	writeHashField(snapshotHash, []byte("sftp-search-v1"))
	writeHashField(snapshotHash, []byte(start))
	writeHashField(snapshotHash, []byte(query))

	var visit func(string, int) error
	visit = func(directory string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > maxSearchDepth || directories >= maxSearchDirectories {
			return files.ErrBackendOperation
		}
		directories++
		entries, err := session.ListDirectory(ctx, directory)
		if err != nil || len(entries) > maxBackendListEntries {
			return files.ErrBackendOperation
		}
		writeHashField(snapshotHash, []byte(directory))
		for _, entry := range entries {
			scanned++
			if scanned > maxBackendListEntries {
				return files.ErrBackendOperation
			}
			// Skip entries the files adapter would reject anyway, so one oddly
			// named remote file cannot fail the whole search.
			if !usableEntry(directory, entry) {
				continue
			}
			if err := hashBackendEntry(snapshotHash, entry); err != nil {
				return err
			}
			locator := childLocator(directory, entry.Name)
			if strings.Contains(strings.ToLower(entry.Name), query) {
				item, err := makeBackendEntry(directory, entry)
				if err != nil {
					return err
				}
				resultBytes += len(item.Locator) + len(item.Name) + 32
				if resultBytes > maxSearchResultBytes {
					return files.ErrBackendOperation
				}
				results = append(results, item)
			}
			if entry.Kind == EntryDirectory {
				if err := visit(locator, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(start, 0); err != nil {
		return nil, safeBackendError(ctx)
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Locator < results[j].Locator })
	var snapshot [sha256.Size]byte
	copy(snapshot[:], snapshotHash.Sum(nil))
	pageStart, err := cursorOffset(after, snapshot)
	if err != nil || pageStart > len(results) {
		return nil, files.ErrBackendOperation
	}
	limit := files.DefaultListLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	pageEnd := min(pageStart+limit, len(results))
	page := results[pageStart:pageEnd]
	truncated := pageEnd < len(results)
	var next *string
	if truncated {
		value := encodePageCursor(snapshot, pageEnd)
		next = &value
	}
	return marshalBackendList(page, next, truncated)
}

// read returns one UTF-8 page after checking a bounded content hash before and after the read.
func (b *filesBackend) read(ctx context.Context, session *Session, request files.BackendRequest) (json.RawMessage, error) {
	if !referencesOnly(request, "file_id") {
		return nil, files.ErrBackendOperation
	}
	var args struct {
		FileID  string `json:"file_id"`
		Offset  *int64 `json:"offset"`
		Length  *int   `json:"length"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(request.Arguments, &args); err != nil {
		return nil, files.ErrInvalidArguments
	}
	locator, err := resolvedPath(request, "file_id", files.ReferenceFile, args.FileID, false)
	if err != nil {
		return nil, err
	}
	offset, length := int64(0), files.MaxReadPageBytes
	if args.Offset != nil {
		offset = *args.Offset
	}
	if args.Length != nil {
		length = *args.Length
	}
	before, err := session.Stat(ctx, locator)
	if err != nil || before.Kind != EntryFile || before.Size < 0 || before.Size > maxVersionedReadFile {
		return nil, files.ErrBackendOperation
	}
	version, err := contentVersion(ctx, session, locator, before)
	if err != nil || args.Version != "" && args.Version != version {
		return nil, files.ErrBackendOperation
	}
	page, err := session.ReadRange(ctx, locator, offset, length+4)
	if err != nil || len(page.Data) > length+4 {
		return nil, files.ErrBackendOperation
	}
	if !utf8.Valid(page.Data) {
		return nil, files.ErrBackendOperation
	}
	textBytes := min(len(page.Data), length)
	for textBytes > 0 && !utf8.Valid(page.Data[:textBytes]) {
		textBytes--
	}
	if textBytes == 0 && len(page.Data) > 0 {
		return nil, files.ErrBackendOperation
	}
	if textBytes == 0 && offset < before.Size {
		return nil, files.ErrBackendOperation
	}
	after, err := session.Stat(ctx, locator)
	if err != nil || !sameFileMetadata(before, after) {
		return nil, files.ErrBackendOperation
	}
	finalVersion, err := contentVersion(ctx, session, locator, after)
	if err != nil || finalVersion != version {
		return nil, files.ErrBackendOperation
	}
	nextOffset := offset + int64(textBytes)
	eof := nextOffset >= before.Size
	output := struct {
		ProtocolVersion int    `json:"protocol_version"`
		Text            string `json:"text"`
		FileVersion     string `json:"file_version"`
		NextOffset      int64  `json:"next_offset"`
		EOF             bool   `json:"eof"`
	}{
		ProtocolVersion: 1,
		Text:            string(page.Data[:textBytes]),
		FileVersion:     version,
		NextOffset:      nextOffset,
		EOF:             eof,
	}
	return marshalBackendOutput(output)
}

// contentVersion hashes a bounded regular file and rejects metadata changes during the scan.
func contentVersion(ctx context.Context, session *Session, locator string, initial Entry) (string, error) {
	if initial.Kind != EntryFile || initial.Size < 0 || initial.Size > maxVersionedReadFile {
		return "", files.ErrBackendOperation
	}
	digest := sha256.New()
	for offset := int64(0); offset < initial.Size; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		length := int(min(int64(MaxRangeBytes), initial.Size-offset))
		result, err := session.ReadRange(ctx, locator, offset, length)
		if err != nil || len(result.Data) != length || result.NextOffset != offset+int64(length) {
			return "", files.ErrBackendOperation
		}
		_, _ = digest.Write(result.Data)
		offset += int64(length)
	}
	current, err := session.Stat(ctx, locator)
	if err != nil || !sameFileMetadata(initial, current) {
		return "", files.ErrBackendOperation
	}
	return "sha256_" + base64.RawURLEncoding.EncodeToString(digest.Sum(nil)), nil
}

// resolvedPath retrieves one matching instance-bound locator and validates its relative-path shape.
func resolvedPath(request files.BackendRequest, key, kind, id string, allowRoot bool) (string, error) {
	if id == "" {
		if _, exists := request.References[key]; exists && allowRoot {
			return "", files.ErrBackendOperation
		}
		if allowRoot {
			return "", nil
		}
		return "", files.ErrBackendOperation
	}
	reference, ok := request.References[key]
	if !ok || reference.ID != id || reference.Kind != kind ||
		reference.Locator == "" ||
		validateRelativePath(reference.Locator, allowRoot) != nil {
		return "", files.ErrBackendOperation
	}
	return reference.Locator, nil
}

// resolvedCursor checks that a continuation ID resolves to the same cursor supplied by the request.
func resolvedCursor(request files.BackendRequest, id string) (string, error) {
	if id == "" {
		if _, exists := request.References["after"]; exists {
			return "", files.ErrBackendOperation
		}
		return "", nil
	}
	reference, ok := request.References["after"]
	if !ok || reference.ID != id || reference.Kind != files.ReferenceCursor ||
		reference.Locator == "" || len(reference.Locator) > files.MaxPluginLocatorBytes {
		return "", files.ErrBackendOperation
	}
	return reference.Locator, nil
}

// referencesOnly rejects unresolved or irrelevant locator fields for one operation.
func referencesOnly(request files.BackendRequest, allowed ...string) bool {
	for key := range request.References {
		found := false
		for _, candidate := range allowed {
			if key == candidate {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// makeBackendEntry converts one SFTP child to a private, root-relative files entry.
func makeBackendEntry(directory string, entry Entry) (backendEntry, error) {
	if !validFilesName(entry.Name) || entry.Size < 0 {
		return backendEntry{}, files.ErrBackendOperation
	}
	locator := childLocator(directory, entry.Name)
	if validateRelativePath(locator, false) != nil || len(locator) > files.MaxPluginLocatorBytes {
		return backendEntry{}, files.ErrBackendOperation
	}
	kind := files.ReferenceFile
	var size *int64
	if entry.Kind == EntryDirectory {
		kind = files.ReferenceFolder
	} else if entry.Kind == EntryFile {
		value := entry.Size
		size = &value
	} else {
		return backendEntry{}, files.ErrBackendOperation
	}
	return backendEntry{
		Locator:    locator,
		Name:       entry.Name,
		Kind:       kind,
		Size:       size,
		ModifiedAt: entry.ModTime.UTC().Format(time.RFC3339Nano),
	}, nil
}

// validFilesName applies the files adapter's single-segment filename rules to remote names.
func validFilesName(name string) bool {
	if name == "" || len(name) > files.MaxNameBytes || !utf8.ValidString(name) ||
		name == "." || name == ".." || strings.ContainsAny(name, `/\:`) ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, character := range name {
		// Mirror the adapter rule: control characters and invisible Unicode
		// format characters (for example bidi overrides) are refused in names.
		if unicode.IsControl(character) || unicode.Is(unicode.Cf, character) {
			return false
		}
	}
	return true
}

// usableEntry reports whether one listed entry can appear in a files reply.
// Entries the files adapter would reject anyway (an oddly named remote file, a
// negative size or an over-long locator) are skipped so a single strange entry
// cannot fail a whole list or search page; anything that could escape the
// configured root still fails closed in the listing layer.
func usableEntry(directory string, entry Entry) bool {
	if !validFilesName(entry.Name) || entry.Size < 0 {
		return false
	}
	locator := childLocator(directory, entry.Name)
	return validateRelativePath(locator, false) == nil && len(locator) <= files.MaxPluginLocatorBytes
}

// usableEntries keeps only the listed entries that can appear in a files reply.
func usableEntries(directory string, entries []Entry) []Entry {
	kept := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		if usableEntry(directory, entry) {
			kept = append(kept, entry)
		}
	}
	return kept
}

// childLocator joins one validated child name to a relative folder locator.
func childLocator(directory, name string) string {
	if directory == "" {
		return name
	}
	return path.Join(directory, name)
}

// directorySnapshot hashes stable listing metadata to detect ordinary changes between pages.
func directorySnapshot(directory string, entries []Entry) ([sha256.Size]byte, error) {
	digest := sha256.New()
	writeHashField(digest, []byte("sftp-list-v1"))
	writeHashField(digest, []byte(directory))
	for _, entry := range entries {
		if err := hashBackendEntry(digest, entry); err != nil {
			return [sha256.Size]byte{}, err
		}
	}
	var result [sha256.Size]byte
	copy(result[:], digest.Sum(nil))
	return result, nil
}

// hashBackendEntry adds one listing entry's bounded metadata to a snapshot digest.
func hashBackendEntry(digest hash.Hash, entry Entry) error {
	if !validFilesName(entry.Name) || entry.Size < 0 {
		return files.ErrBackendOperation
	}
	writeHashField(digest, []byte(entry.Name))
	writeHashField(digest, []byte(entry.ModTime.UTC().Format(time.RFC3339Nano)))
	var metadata [13]byte
	metadata[0] = byte(entry.Kind)
	binary.BigEndian.PutUint64(metadata[1:9], uint64(entry.Size))
	binary.BigEndian.PutUint32(metadata[9:13], entry.Mode)
	writeHashField(digest, metadata[:])
	return nil
}

// writeHashField adds a length-delimited value to a snapshot digest.
func writeHashField(digest hash.Hash, value []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(value)))
	_, _ = digest.Write(length[:])
	_, _ = digest.Write(value)
}

// encodePageCursor stores a snapshot digest and the next result index in a compact opaque token.
func encodePageCursor(snapshot [sha256.Size]byte, offset int) string {
	raw := make([]byte, pageCursorBytes)
	raw[0] = pageCursorVersion
	copy(raw[1:1+sha256.Size], snapshot[:])
	binary.BigEndian.PutUint32(raw[1+sha256.Size:], uint32(offset))
	return base64.RawURLEncoding.EncodeToString(raw)
}

// cursorOffset accepts a cursor only for the exact snapshot it was issued against.
func cursorOffset(encoded string, snapshot [sha256.Size]byte) (int, error) {
	if encoded == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) != pageCursorBytes || raw[0] != pageCursorVersion ||
		string(raw[1:1+sha256.Size]) != string(snapshot[:]) {
		return 0, files.ErrBackendOperation
	}
	offset := binary.BigEndian.Uint32(raw[1+sha256.Size:])
	if offset > maxBackendListEntries {
		return 0, files.ErrBackendOperation
	}
	return int(offset), nil
}

// marshalBackendList encodes one strict, versioned list or search page.
func marshalBackendList(items []backendEntry, next *string, truncated bool) (json.RawMessage, error) {
	return marshalBackendOutput(struct {
		ProtocolVersion int            `json:"protocol_version"`
		Items           []backendEntry `json:"items"`
		NextCursor      *string        `json:"next_cursor,omitempty"`
		Truncated       bool           `json:"truncated"`
	}{1, items, next, truncated})
}

// marshalBackendOutput encodes a result only when its JSON reply remains tightly bounded.
func marshalBackendOutput(value any) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) == 0 || len(raw) > backendReplyLimit {
		return nil, files.ErrBackendOperation
	}
	return raw, nil
}

// sameFileMetadata detects ordinary changes to the SFTP metadata used during a content hash.
func sameFileMetadata(left, right Entry) bool {
	return left.Kind == right.Kind && left.Size == right.Size &&
		left.ModTime.Equal(right.ModTime) && left.Mode == right.Mode
}

// safeBackendError keeps remote paths and server error text out of adapter-facing failures.
func safeBackendError(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return files.ErrBackendOperation
}

// validBackendInstanceID validates the host-owned map key without interpreting it as an endpoint.
func validBackendInstanceID(value string) bool {
	return value != "" && len(value) <= 128 && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

// backendEntry is one strict files-adapter wire record with a private locator.
type backendEntry struct {
	Locator    string `json:"locator"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Size       *int64 `json:"size,omitempty"`
	ModifiedAt string `json:"modified_at"`
	ETag       string `json:"etag,omitempty"`
}
