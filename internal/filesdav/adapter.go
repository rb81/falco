// This file adapts the bounded WebDAV client to the fixed files backend contract.
package filesdav

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"falco/internal/files"
)

const (
	searchEntryLimit = 10_000
	searchDepthLimit = 32
	versionTagPrefix = byte('e')
)

// FilesBackend binds one WebDAV root to one files instance for one adapter call.
type FilesBackend struct {
	instanceID string

	mu      sync.Mutex
	backend *Backend
	used    bool
}

// NewFilesBackend wraps a preconstructed WebDAV backend for one files instance.
// The backend must already be bound by trusted host code to an approved origin
// and root; this adapter never derives network approval from plugin settings.
func NewFilesBackend(instanceID string, backend *Backend) (*FilesBackend, error) {
	if instanceID == "" || len(instanceID) > 128 || backend == nil ||
		backend.client == nil || backend.root == nil {
		return nil, ErrInvalidConfig
	}
	return &FilesBackend{instanceID: instanceID, backend: backend}, nil
}

// Check is the owner's connection test: one light request to the root folder. Like Execute it is
// one-shot and closes the backend. Failures are mapped to the fixed owner-facing categories.
func (a *FilesBackend) Check(ctx context.Context, instanceID string) error {
	backend, err := a.takeBackend()
	if err != nil {
		return err
	}
	defer backend.Close()
	if ctx == nil || instanceID != a.instanceID {
		return files.ErrInvalidArguments
	}
	if err := backend.Probe(ctx); err != nil {
		return peerError(ctx, err)
	}
	return nil
}

// Execute performs one validated files operation using only adapter-resolved
// references. The wrapper is one-shot and closes its underlying backend.
func (a *FilesBackend) Execute(ctx context.Context, request files.BackendRequest) (json.RawMessage, error) {
	backend, err := a.takeBackend()
	if err != nil {
		return nil, err
	}
	defer backend.Close()

	if ctx == nil || request.InstanceID != a.instanceID ||
		files.ValidateArguments(request.Operation, request.Arguments) != nil {
		return nil, files.ErrInvalidArguments
	}
	switch request.Operation {
	case files.OpListFiles:
		return a.list(ctx, backend, request)
	case files.OpSearchFiles:
		return a.search(ctx, backend, request)
	case files.OpReadFile:
		return a.read(ctx, backend, request)
	case files.OpWriteFile:
		return a.write(ctx, backend, request)
	case files.OpReplaceFile:
		return a.replace(ctx, backend, request)
	case files.OpMoveFile:
		return a.move(ctx, backend, request)
	case files.OpDeleteFile:
		return a.delete(ctx, backend, request)
	default:
		return nil, files.ErrToolDenied
	}
}

// DownloadBinary returns one bounded resource without converting it to text.
func (a *FilesBackend) DownloadBinary(ctx context.Context, relativePath, expectedVersion string) ([]byte, error) {
	backend, err := a.takeBackend()
	if err != nil {
		return nil, err
	}
	defer backend.Close()
	if ctx == nil {
		return nil, ErrInvalidRequest
	}
	expectedETag := ""
	if expectedVersion != "" {
		expectedETag, err = etagFromVersion(expectedVersion)
		if err != nil {
			return nil, ErrInvalidRequest
		}
	}
	download, err := backend.OpenDownload(ctx, relativePath, expectedETag)
	if err != nil {
		return nil, err
	}
	defer download.Body.Close()
	if download.Size > MaxTransferBytes {
		return nil, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(download.Body, MaxTransferBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxTransferBytes {
		return nil, ErrTooLarge
	}
	if download.Size >= 0 && int64(len(data)) != download.Size {
		return nil, ErrMalformedResponse
	}
	return data, nil
}

// CreateBinary creates one resource with an HTTP no-overwrite precondition.
func (a *FilesBackend) CreateBinary(ctx context.Context, parent, name string, data []byte) (string, error) {
	backend, err := a.takeBackend()
	if err != nil {
		return "", err
	}
	defer backend.Close()
	if ctx == nil {
		return "", ErrInvalidRequest
	}
	if int64(len(data)) > MaxTransferBytes {
		return "", ErrTooLarge
	}
	locator, err := joinLocator(parent, name)
	if err != nil {
		return "", err
	}
	var source io.Reader
	if len(data) > 0 {
		source = bytes.NewReader(data)
	}
	etag, err := backend.Put(ctx, locator, source, int64(len(data)), "")
	if err != nil {
		return "", err
	}
	version, _ := versionFromETag(etag)
	return version, nil
}

// MoveBinary conditionally moves one file to a single name at the collection root.
func (a *FilesBackend) MoveBinary(ctx context.Context, relativePath, name, expectedVersion string) error {
	backend, err := a.takeBackend()
	if err != nil {
		return err
	}
	defer backend.Close()
	if ctx == nil {
		return ErrInvalidRequest
	}
	if _, err := validateRelativePath(relativePath, false); err != nil {
		return ErrInvalidRequest
	}
	destination, err := joinLocator("", name)
	if err != nil {
		return ErrInvalidRequest
	}
	expectedETag, err := etagFromVersion(expectedVersion)
	if err != nil {
		return ErrInvalidRequest
	}
	return backend.Move(ctx, relativePath, destination, expectedETag)
}

// takeBackend claims this wrapper's backend for one operation.
func (a *FilesBackend) takeBackend() (*Backend, error) {
	if a == nil {
		return nil, files.ErrBackendOperation
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	backend := a.backend
	if backend == nil || a.used {
		return nil, files.ErrBackendOperation
	}
	a.used = true
	a.backend = nil
	return backend, nil
}

// Close releases credentials even if the authorized plugin did not execute.
func (a *FilesBackend) Close() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	backend := a.backend
	a.backend = nil
	a.mu.Unlock()
	if backend == nil {
		return nil
	}
	return backend.Close()
}

// CallScoped marks this wrapper as holding credentials for one host runtime call.
func (a *FilesBackend) CallScoped() {}

// list pages a bounded shallow snapshot, rejecting changed continuation snapshots.
func (a *FilesBackend) list(ctx context.Context, backend *Backend, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		FolderID string `json:"folder_id"`
		Limit    *int   `json:"limit"`
		After    string `json:"after"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrBackendOperation
	}
	folder, err := resolvedLocator(request, "folder_id", args.FolderID, files.ReferenceFolder, true)
	if err != nil {
		return nil, err
	}
	limit := files.DefaultListLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	offset := 0
	cursor := ""
	if args.After != "" {
		ref, ok := request.References["after"]
		if !ok || ref.ID != args.After || ref.Kind != files.ReferenceCursor {
			return nil, files.ErrBackendOperation
		}
		cursor = ref.Locator
		offset, err = listingCursorOffset(cursor)
		if err != nil {
			return nil, files.ErrBackendOperation
		}
	} else if hasReference(request, "after") {
		return nil, files.ErrBackendOperation
	}
	listing, err := backend.List(ctx, folder, MaxListEntries)
	if err != nil {
		return nil, peerError(ctx, err)
	}
	if listing.Truncated {
		return nil, files.ErrBackendOperation
	}
	if cursor != "" {
		expected, err := listingCursor(a.instanceID, backend.root.String(), folder, offset, listing.Entries)
		if err != nil || cursor != expected || offset >= len(listing.Entries) {
			return nil, files.ErrBackendOperation
		}
	}
	end := offset + limit
	if end > len(listing.Entries) {
		end = len(listing.Entries)
	}
	items, err := wireEntries(listing.Entries[offset:end])
	if err != nil {
		return nil, err
	}
	var next *string
	if end < len(listing.Entries) {
		value, err := listingCursor(a.instanceID, backend.root.String(), folder, end, listing.Entries)
		if err != nil {
			return nil, files.ErrBackendOperation
		}
		next = &value
	}
	return marshalFilesOutput(struct {
		ProtocolVersion int            `json:"protocol_version"`
		Items           []adapterEntry `json:"items"`
		NextCursor      *string        `json:"next_cursor,omitempty"`
		Truncated       bool           `json:"truncated"`
	}{1, items, next, next != nil})
}

// listingCursor binds an offset to the observed listing and its trusted scope.
// The files reference store keeps this locator private and provides opaque IDs.
func listingCursor(instance, root, folder string, offset int, entries []Entry) (string, error) {
	data, err := json.Marshal(struct {
		Instance, Root, Folder string
		Offset                 int
		Entries                []Entry
	}{instance, root, folder, offset, entries})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return "d1_" + strconv.Itoa(offset) + "_" + base64.RawURLEncoding.EncodeToString(digest[:]), nil
}

// listingCursorOffset parses the canonical bounded private cursor representation.
func listingCursorOffset(cursor string) (int, error) {
	// The digest itself may contain underscores, so split only the prefix.
	if !strings.HasPrefix(cursor, "d1_") {
		return 0, ErrInvalidRequest
	}
	rest := strings.TrimPrefix(cursor, "d1_")
	separator := strings.IndexByte(rest, '_')
	if separator <= 0 {
		return 0, ErrInvalidRequest
	}
	offset, err := strconv.Atoi(rest[:separator])
	if err != nil || offset < 1 || offset > MaxListEntries || strconv.Itoa(offset) != rest[:separator] ||
		len(rest[separator+1:]) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return 0, ErrInvalidRequest
	}
	return offset, nil
}

// search traverses bounded shallow listings and refuses partial results.
func (a *FilesBackend) search(ctx context.Context, backend *Backend, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		Query    string `json:"query"`
		FolderID string `json:"folder_id"`
		Limit    *int   `json:"limit"`
		After    string `json:"after"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil || args.After != "" ||
		hasReference(request, "after") {
		return nil, files.ErrBackendOperation
	}
	folder, err := resolvedLocator(request, "folder_id", args.FolderID, files.ReferenceFolder, true)
	if err != nil {
		return nil, err
	}
	limit := files.DefaultListLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	type pendingFolder struct {
		locator string
		depth   int
	}
	pending := []pendingFolder{{locator: folder}}
	seen := map[string]struct{}{folder: {}}
	matches := make([]Entry, 0)
	scanned := 0
	for len(pending) > 0 {
		if ctx.Err() != nil {
			return nil, files.ErrBackendOperation
		}
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if current.depth > searchDepthLimit {
			return nil, files.ErrBackendOperation
		}
		listing, err := backend.List(ctx, current.locator, MaxListEntries)
		if err != nil || listing.Truncated {
			return nil, files.ErrBackendOperation
		}
		scanned += len(listing.Entries)
		if scanned > searchEntryLimit {
			return nil, files.ErrBackendOperation
		}
		for _, entry := range listing.Entries {
			if strings.Contains(strings.ToLower(entry.Name), strings.ToLower(args.Query)) {
				matches = append(matches, entry)
			}
			if entry.Kind == files.ReferenceFolder {
				if _, exists := seen[entry.Locator]; exists {
					return nil, files.ErrBackendOperation
				}
				seen[entry.Locator] = struct{}{}
				pending = append(pending, pendingFolder{locator: entry.Locator, depth: current.depth + 1})
			}
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].Locator < matches[j].Locator })
	if len(matches) > limit {
		return nil, files.ErrBackendOperation
	}
	items, err := wireEntries(matches)
	if err != nil {
		return nil, err
	}
	return marshalFilesOutput(struct {
		ProtocolVersion int            `json:"protocol_version"`
		Items           []adapterEntry `json:"items"`
		Truncated       bool           `json:"truncated"`
	}{1, items, false})
}

// read returns one UTF-8 page with a reversible safe token for its strong ETag.
func (a *FilesBackend) read(ctx context.Context, backend *Backend, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		FileID  string `json:"file_id"`
		Offset  *int64 `json:"offset"`
		Length  *int   `json:"length"`
		Version string `json:"version"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	file, err := resolvedLocator(request, "file_id", args.FileID, files.ReferenceFile, false)
	if err != nil {
		return nil, err
	}
	offset := int64(0)
	if args.Offset != nil {
		offset = *args.Offset
	}
	length := files.MaxReadPageBytes
	if args.Length != nil {
		length = *args.Length
	}
	expectedETag := ""
	if args.Version != "" {
		expectedETag, err = etagFromVersion(args.Version)
		if err != nil {
			return nil, files.ErrBackendOperation
		}
	}
	page, err := backend.ReadRange(ctx, file, offset, length, expectedETag)
	if err != nil || !strongETag(page.ETag) {
		return nil, files.ErrBackendOperation
	}
	version, ok := versionFromETag(page.ETag)
	if !ok {
		return nil, files.ErrBackendOperation
	}
	text := page.Data
	eof := page.EOF
	if !utf8.Valid(text) {
		prefix := validUTF8Prefix(text)
		if prefix == len(text) || prefix == 0 || utf8.FullRune(text[prefix:]) || page.EOF {
			return nil, files.ErrBackendOperation
		}
		text = text[:prefix]
		eof = false
	}
	if len(text) == 0 && !eof {
		return nil, files.ErrBackendOperation
	}
	return marshalFilesOutput(struct {
		ProtocolVersion int    `json:"protocol_version"`
		Text            string `json:"text"`
		FileVersion     string `json:"file_version"`
		NextOffset      int64  `json:"next_offset"`
		EOF             bool   `json:"eof"`
	}{1, string(text), version, offset + int64(len(text)), eof})
}

// write creates one text file beneath a resolved host-owned parent locator.
func (a *FilesBackend) write(ctx context.Context, backend *Backend, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		ParentID string `json:"parent_id"`
		Name     string `json:"name"`
		Text     string `json:"text"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	parent, err := resolvedLocator(request, "parent_id", args.ParentID, files.ReferenceFolder, true)
	if err != nil {
		return nil, err
	}
	locator, err := joinLocator(parent, args.Name)
	if err != nil {
		return nil, err
	}
	tag, err := backend.Put(ctx, locator, textReader(args.Text), int64(len(args.Text)), "")
	if err != nil {
		return nil, safeMutationError(err)
	}
	return marshalFilesOutput(itemOutput{
		ProtocolVersion: 1,
		Item:            adapterFileEntry(locator, args.Name, tag, files.ReferenceFile, "", nil),
	})
}

// replace conditionally replaces the file selected by its resolved reference.
func (a *FilesBackend) replace(ctx context.Context, backend *Backend, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		FileID       string `json:"file_id"`
		Text         string `json:"text"`
		ExpectedETag string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	file, err := resolvedReference(request, "file_id", args.FileID, files.ReferenceFile)
	if err != nil {
		return nil, err
	}
	etag, err := etagFromVersion(args.ExpectedETag)
	if err != nil {
		return nil, files.ErrBackendOperation
	}
	tag, err := backend.Put(ctx, file.Locator, textReader(args.Text), int64(len(args.Text)), etag)
	if err != nil {
		return nil, safeMutationError(err)
	}
	return marshalFilesOutput(itemOutput{
		ProtocolVersion: 1,
		Item:            adapterFileEntry(file.Locator, file.Name, tag, files.ReferenceFile, "", nil),
	})
}

// textReader supplies no body for an empty file, as required by Put.
func textReader(text string) io.Reader {
	if text == "" {
		return nil
	}
	return strings.NewReader(text)
}

// move renames or relocates one file beneath a resolved destination folder.
func (a *FilesBackend) move(ctx context.Context, backend *Backend, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		FileID              string `json:"file_id"`
		DestinationFolderID string `json:"destination_folder_id"`
		NewName             string `json:"new_name"`
		ExpectedETag        string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	file, err := resolvedReference(request, "file_id", args.FileID, files.ReferenceFile)
	if err != nil {
		return nil, err
	}
	folder, err := resolvedLocator(request, "destination_folder_id", args.DestinationFolderID, files.ReferenceFolder, false)
	if err != nil {
		return nil, err
	}
	name := file.Name
	if args.NewName != "" {
		name = args.NewName
	}
	destination, err := joinLocator(folder, name)
	if err != nil {
		return nil, err
	}
	etag, err := etagFromVersion(args.ExpectedETag)
	if err != nil {
		return nil, files.ErrBackendOperation
	}
	if err := backend.Move(ctx, file.Locator, destination, etag); err != nil {
		return nil, safeMutationError(err)
	}
	return marshalFilesOutput(itemOutput{
		ProtocolVersion: 1,
		Item:            adapterFileEntry(destination, name, "", files.ReferenceFile, "", nil),
	})
}

// delete conditionally removes one file selected by its resolved reference.
func (a *FilesBackend) delete(ctx context.Context, backend *Backend, request files.BackendRequest) (json.RawMessage, error) {
	var args struct {
		FileID       string `json:"file_id"`
		ExpectedETag string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, files.ErrInvalidArguments
	}
	file, err := resolvedReference(request, "file_id", args.FileID, files.ReferenceFile)
	if err != nil {
		return nil, err
	}
	etag, err := etagFromVersion(args.ExpectedETag)
	if err != nil {
		return nil, files.ErrBackendOperation
	}
	if err := backend.Delete(ctx, file.Locator, etag); err != nil {
		return nil, safeMutationError(err)
	}
	return marshalFilesOutput(struct {
		ProtocolVersion int  `json:"protocol_version"`
		Deleted         bool `json:"deleted"`
	}{1, true})
}

// safeMutationError preserves uncertainty without returning remote error details.
func safeMutationError(err error) error {
	if errors.Is(err, ErrUncertainOutcome) {
		return errors.Join(files.ErrBackendOperation, files.ErrMutationUncertain)
	}
	return files.ErrBackendOperation
}

type adapterEntry struct {
	Locator    string `json:"locator"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Size       *int64 `json:"size,omitempty"`
	ModifiedAt string `json:"modified_at,omitempty"`
	ETag       string `json:"etag,omitempty"`
}

type itemOutput struct {
	ProtocolVersion int          `json:"protocol_version"`
	Item            adapterEntry `json:"item"`
}

// wireEntries converts safe WebDAV metadata to the private files protocol.
func wireEntries(entries []Entry) ([]adapterEntry, error) {
	if len(entries) > files.MaxListLimit {
		return nil, files.ErrBackendOperation
	}
	result := make([]adapterEntry, 0, len(entries))
	for _, entry := range entries {
		parts, err := validateRelativePath(entry.Locator, false)
		if err != nil || !safeName(entry.Name) ||
			(entry.Kind != files.ReferenceFile && entry.Kind != files.ReferenceFolder) ||
			entry.Kind == files.ReferenceFolder && entry.Size != nil ||
			entry.Size != nil && *entry.Size < 0 {
			return nil, files.ErrBackendOperation
		}
		if parts[len(parts)-1] != entry.Name {
			return nil, files.ErrBackendOperation
		}
		result = append(result, adapterFileEntry(entry.Locator, entry.Name, entry.ETag, entry.Kind, entry.ModifiedAt, entry.Size))
	}
	return result, nil
}

// adapterFileEntry creates one private candidate and converts only strong ETags.
func adapterFileEntry(locator, name, etag, kind, modifiedAt string, size *int64) adapterEntry {
	version, _ := versionFromETag(etag)
	return adapterEntry{Locator: locator, Name: name, Kind: kind, Size: size,
		ModifiedAt: modifiedAt, ETag: version}
}

// resolvedLocator verifies a reference ID and returns only its safe host locator.
func resolvedLocator(request files.BackendRequest, key, id, kind string, allowRoot bool) (string, error) {
	if id == "" {
		if hasReference(request, key) {
			return "", files.ErrBackendOperation
		}
		if allowRoot {
			return "", nil
		}
		return "", files.ErrBackendOperation
	}
	ref, err := resolvedReference(request, key, id, kind)
	if err != nil {
		return "", err
	}
	return ref.Locator, nil
}

// resolvedReference checks that one call-scoped ID resolves to the expected host locator.
func resolvedReference(request files.BackendRequest, key, id, kind string) (files.ResolvedReference, error) {
	ref, ok := request.References[key]
	if !ok || id == "" || ref.ID != id || ref.Kind != kind ||
		!safeName(ref.Name) {
		return files.ResolvedReference{}, files.ErrBackendOperation
	}
	parts, err := validateRelativePath(ref.Locator, false)
	if err != nil || parts[len(parts)-1] != ref.Name {
		return files.ResolvedReference{}, files.ErrBackendOperation
	}
	return ref, nil
}

// joinLocator appends one validated name to a resolved host-owned folder path.
func joinLocator(folder, name string) (string, error) {
	parts, err := validateRelativePath(name, false)
	if err != nil || len(parts) != 1 {
		return "", files.ErrInvalidArguments
	}
	if folder == "" {
		return parts[0], nil
	}
	return folder + "/" + parts[0], nil
}

// hasReference reports whether a resolved reference key was supplied.
func hasReference(request files.BackendRequest, key string) bool {
	_, ok := request.References[key]
	return ok
}

// safeName checks one bounded file or folder display name.
func safeName(name string) bool {
	parts, err := validateRelativePath(name, false)
	return err == nil && len(parts) == 1
}

// versionFromETag encodes one strong HTTP ETag as a reversible files version token.
func versionFromETag(etag string) (string, bool) {
	if !strongETag(etag) {
		return "", false
	}
	token := string(versionTagPrefix) + base64.RawURLEncoding.EncodeToString([]byte(etag))
	if len(token) > 256 {
		return "", false
	}
	return token, true
}

// etagFromVersion decodes only a canonical token produced from a strong ETag.
func etagFromVersion(token string) (string, error) {
	if len(token) < 2 || len(token) > 256 || token[0] != versionTagPrefix {
		return "", ErrInvalidRequest
	}
	raw, err := base64.RawURLEncoding.DecodeString(token[1:])
	if err != nil || !strongETag(string(raw)) {
		return "", ErrInvalidRequest
	}
	canonical, ok := versionFromETag(string(raw))
	if !ok || canonical != token {
		return "", ErrInvalidRequest
	}
	return string(raw), nil
}

// validUTF8Prefix returns the complete, valid UTF-8 prefix of a byte page.
func validUTF8Prefix(data []byte) int {
	for offset := 0; offset < len(data); {
		_, size := utf8.DecodeRune(data[offset:])
		if size == 1 && data[offset] >= utf8.RuneSelf {
			return offset
		}
		offset += size
	}
	return len(data)
}

// marshalFilesOutput enforces the adapter's strict host-reply byte ceiling.
func marshalFilesOutput(value any) (json.RawMessage, error) {
	output, err := json.Marshal(value)
	if err != nil || len(output) == 0 || len(output) > files.MaxPluginReplyBytes {
		return nil, files.ErrBackendOperation
	}
	return json.RawMessage(output), nil
}

// Compile-time assertion that the wrapper satisfies the generic host contract.
var _ files.Backend = (*FilesBackend)(nil)
var _ files.ConnectionChecker = (*FilesBackend)(nil)

// peerError turns a connection failure into one of the fixed categories the owner can be told about,
// so a failed check says what to fix. It never carries server text, URLs or credentials.
func peerError(ctx context.Context, err error) error {
	var status *StatusError
	switch {
	case ctx != nil && ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrForbidden):
		return files.ErrPeerAuthFailed
	case errors.Is(err, ErrNotFound):
		return files.ErrPeerNotFound
	case errors.Is(err, ErrEndpointDenied):
		return files.ErrPeerNotAllowed
	case errors.Is(err, ErrTransport):
		return files.ErrPeerUnreachable
	case errors.As(err, &status):
		return &files.PeerStatusError{Code: status.Code}
	case errors.Is(err, ErrRedirect), errors.Is(err, ErrMalformedResponse), errors.Is(err, ErrConflict):
		return files.ErrPeerBadResponse
	}
	return files.ErrBackendOperation
}
