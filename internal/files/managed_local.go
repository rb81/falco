// This file implements the managed-local backend using only opaque root-relative references.
package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"database/sql"

	"falco/internal/managedfiles"
)

const (
	managedFileBytes   = int64(50 << 20)
	managedRootBytes   = int64(50 << 20)
	managedGlobalBytes = int64(512 << 20)
	managedSearchItems = 10_000
	rootCleanupTimeout = 5 * time.Second
)

// ManagedLocalBackend stores each instance under a durable, random private root.
type ManagedLocalBackend struct {
	operations sync.RWMutex
	db         *sql.DB
	dataDir    string
	mu         sync.Mutex
	store      *managedfiles.Store
	closed     bool
}

// NewManagedLocalBackend creates a lazy-opening backend with bounded storage quotas.
func NewManagedLocalBackend(db *sql.DB, dataDir string) *ManagedLocalBackend {
	return &ManagedLocalBackend{db: db, dataDir: dataDir}
}

// Close releases the managed directory handle without deleting roots or bytes.
func (b *ManagedLocalBackend) Close() error {
	if b == nil {
		return nil
	}
	b.operations.Lock()
	defer b.operations.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	if b.store == nil {
		return nil
	}
	return b.store.Close()
}

// Check opens managed storage and lists an existing account root without creating one or changing file contents.
func (b *ManagedLocalBackend) Check(ctx context.Context, instanceID string) error {
	if b == nil || b.db == nil || ctx == nil {
		return ErrUnsupported
	}
	b.operations.RLock()
	defer b.operations.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	store, err := b.openStore()
	if errors.Is(err, managedfiles.ErrUnsupported) {
		return ErrUnsupported
	}
	if err != nil {
		return ErrBackendOperation
	}
	var rootID string
	err = b.db.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = ?`, instanceID).Scan(&rootID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return ErrBackendOperation
	}
	if _, _, err := store.ListPage(rootID, "", "", 1); err != nil {
		return ErrBackendOperation
	}
	return nil
}

// Execute performs one fixed files operation inside the instance's managed root.
func (b *ManagedLocalBackend) Execute(ctx context.Context, request BackendRequest) (json.RawMessage, error) {
	if b == nil || b.db == nil || ctx == nil || ValidateArguments(request.Operation, request.Arguments) != nil {
		return nil, ErrInvalidArguments
	}
	b.operations.RLock()
	defer b.operations.RUnlock()
	rootID, store, err := b.root(ctx, request.InstanceID)
	if err != nil {
		return nil, ErrBackendOperation
	}
	switch request.Operation {
	case OpListFiles:
		return b.list(ctx, store, rootID, request)
	case OpSearchFiles:
		return b.search(ctx, store, rootID, request)
	case OpReadFile:
		return b.read(ctx, store, rootID, request)
	case OpWriteFile:
		return b.write(ctx, store, rootID, request)
	case OpReplaceFile:
		return b.replace(ctx, store, rootID, request)
	case OpMoveFile:
		return b.move(ctx, store, rootID, request)
	case OpDeleteFile:
		return b.delete(ctx, store, rootID, request)
	default:
		return nil, ErrToolDenied
	}
}

// WithStore runs trusted owner work while excluding backend close and, when
// exclusive is true, every worker file operation.
func (b *ManagedLocalBackend) WithStore(ctx context.Context, exclusive bool, action func(*managedfiles.Store) error) error {
	if b == nil || ctx == nil || action == nil {
		return ErrBackendOperation
	}
	if exclusive {
		b.operations.Lock()
		defer b.operations.Unlock()
	} else {
		b.operations.RLock()
		defer b.operations.RUnlock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	store, err := b.openStore()
	if err != nil {
		return ErrBackendOperation
	}
	return action(store)
}

// root obtains or creates the durable mapping for one plugin instance.
func (b *ManagedLocalBackend) root(ctx context.Context, instanceID string) (string, *managedfiles.Store, error) {
	if instanceID == "" || len(instanceID) > 128 {
		return "", nil, ErrBackendOperation
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return "", nil, ErrBackendOperation
	}
	if b.db == nil || b.dataDir == "" {
		return "", nil, ErrBackendOperation
	}
	store, err := b.openStoreLocked()
	if err != nil {
		return "", nil, err
	}
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	var rootID string
	err = tx.QueryRowContext(ctx, `SELECT root_id FROM managed_file_root_bindings WHERE instance_id = ?`, instanceID).Scan(&rootID)
	if err == nil {
		if err := tx.Commit(); err != nil {
			return "", nil, err
		}
		return rootID, store, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}
	rootID, err = b.store.CreateRoot()
	if err != nil {
		return "", nil, err
	}
	created := time.Now().UTC().Unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO managed_file_roots(root_id, created_at)
		VALUES (?, ?)`, rootID, created); err != nil {
		return "", nil, errors.Join(err, rollbackAndDiscardRoot(tx, b, store, rootID))
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO managed_file_root_bindings(instance_id, root_id, created_at)
		VALUES (?, ?, ?)`, instanceID, rootID, created); err != nil {
		return "", nil, errors.Join(err, rollbackAndDiscardRoot(tx, b, store, rootID))
	}
	if err := tx.Commit(); err != nil {
		return "", nil, errors.Join(err, b.DiscardUnboundRoot(ctx, store, rootID))
	}
	return rootID, store, nil
}

// DiscardUnboundRoot removes a newly-created root that failed to bind, or records it as detached for recovery.
func (b *ManagedLocalBackend) DiscardUnboundRoot(ctx context.Context, store *managedfiles.Store, rootID string) error {
	if b == nil || b.db == nil || store == nil || rootID == "" {
		return ErrBackendOperation
	}
	cleanupCtx := detachedCleanupContext(ctx)
	defer cleanupCtx.cancel()
	return discardUnboundRoot(cleanupCtx.ctx, b.db, rootID, store.RemoveRoot)
}

// DiscardRolledBackRoot removes a root created by a transaction that is known to have rolled back.
func (b *ManagedLocalBackend) DiscardRolledBackRoot(ctx context.Context, store *managedfiles.Store, rootID string) error {
	if b == nil || b.db == nil || store == nil || rootID == "" {
		return ErrBackendOperation
	}
	cleanupCtx := detachedCleanupContext(ctx)
	defer cleanupCtx.cancel()
	return discardRolledBackRoot(cleanupCtx.ctx, b.db, rootID, store.RemoveRoot)
}

type detachedContext struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// detachedCleanupContext gives cleanup a bounded context independent of request cancellation.
func detachedCleanupContext(ctx context.Context) detachedContext {
	cleanupCtx := context.Background()
	if ctx != nil {
		cleanupCtx = context.WithoutCancel(ctx)
	}
	cleanupCtx, cancel := context.WithTimeout(cleanupCtx, rootCleanupTimeout)
	return detachedContext{ctx: cleanupCtx, cancel: cancel}
}

// discardRolledBackRoot removes a root known to have no committed binding or records it as detached.
func discardRolledBackRoot(ctx context.Context, db *sql.DB, rootID string, remove func(string) error) error {
	if db == nil || rootID == "" || remove == nil {
		return ErrBackendOperation
	}
	removeErr := remove(rootID)
	if removeErr == nil || errors.Is(removeErr, managedfiles.ErrNotFound) {
		return nil
	}
	return recordDetachedRoot(ctx, db, rootID, remove, removeErr)
}

// discardUnboundRoot removes an unmanifested root or records it for owner recovery.
func discardUnboundRoot(ctx context.Context, db *sql.DB, rootID string, remove func(string) error) error {
	if db == nil || rootID == "" || remove == nil {
		return ErrBackendOperation
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots WHERE root_id = ?`, rootID).Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		return nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_root_bindings WHERE root_id = ?`, rootID).Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		return ErrBackendOperation
	}
	removeErr := remove(rootID)
	if removeErr == nil || errors.Is(removeErr, managedfiles.ErrNotFound) {
		return nil
	}
	return recordDetachedRootTx(ctx, tx, db, rootID, remove, removeErr)
}

// recordDetachedRoot stores a root after a confirmed rollback when safe removal fails.
func recordDetachedRoot(ctx context.Context, db *sql.DB, rootID string, remove func(string) error, removeErr error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return errors.Join(removeErr, err, retryRootRemoval(rootID, remove))
	}
	defer tx.Rollback()
	return recordDetachedRootTx(ctx, tx, db, rootID, remove, removeErr)
}

// recordDetachedRootTx persists a detached root after checking that no account is bound to it.
func recordDetachedRootTx(ctx context.Context, tx *sql.Tx, db *sql.DB, rootID string, remove func(string) error, removeErr error) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_root_bindings WHERE root_id = ?`, rootID).Scan(&present); err != nil {
		return errors.Join(removeErr, err, retryRootRemoval(rootID, remove))
	}
	if present != 0 {
		return errors.Join(removeErr, ErrBackendOperation)
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots WHERE root_id = ?`, rootID).Scan(&present); err != nil {
		return errors.Join(removeErr, err, retryRootRemoval(rootID, remove))
	}
	if present != 0 {
		return nil
	}
	now := time.Now().UTC().Unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO managed_file_roots(root_id, created_at) VALUES (?, ?)`, rootID, now); err != nil {
		return errors.Join(removeErr, err, retryRootRemoval(rootID, remove))
	}
	if err := tx.Commit(); err != nil {
		var roots int
		queryErr := db.QueryRowContext(ctx, `SELECT count(*) FROM managed_file_roots WHERE root_id = ?`, rootID).Scan(&roots)
		if queryErr == nil && roots == 1 {
			return errors.Join(removeErr, err)
		}
		if queryErr == nil && roots == 0 {
			return errors.Join(removeErr, err, retryRootRemoval(rootID, remove))
		}
		return errors.Join(removeErr, err, queryErr)
	}
	return nil
}

// rollbackAndDiscardRoot releases a failed root transaction before cleanup.
func rollbackAndDiscardRoot(tx *sql.Tx, backend *ManagedLocalBackend, store *managedfiles.Store, rootID string) error {
	if tx != nil {
		_ = tx.Rollback()
	}
	return backend.DiscardRolledBackRoot(context.Background(), store, rootID)
}

// retryRootRemoval makes one final safe attempt if the detached-root record could not be committed.
func retryRootRemoval(rootID string, remove func(string) error) error {
	err := remove(rootID)
	if errors.Is(err, managedfiles.ErrNotFound) {
		return nil
	}
	return err
}

// openStore returns the process-wide managed store while protecting its lifetime.
func (b *ManagedLocalBackend) openStore() (*managedfiles.Store, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.openStoreLocked()
}

// openStoreLocked lazily opens the managed store while b.mu is held.
func (b *ManagedLocalBackend) openStoreLocked() (*managedfiles.Store, error) {
	if b.closed || b.db == nil || b.dataDir == "" {
		return nil, ErrBackendOperation
	}
	if b.store == nil {
		store, err := managedfiles.Open(b.dataDir, managedfiles.Limits{
			FileBytes: managedFileBytes, RootBytes: managedRootBytes, GlobalBytes: managedGlobalBytes,
		})
		if err != nil {
			return nil, err
		}
		b.store = store
	}
	return b.store, nil
}

// list returns one stable page from the selected folder.
func (b *ManagedLocalBackend) list(ctx context.Context, store *managedfiles.Store, rootID string, request BackendRequest) (json.RawMessage, error) {
	var args struct {
		FolderID string `json:"folder_id"`
		Limit    *int   `json:"limit"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, ErrInvalidArguments
	}
	folder := request.References["folder_id"].Locator
	after := request.References["after"].Locator
	limit := DefaultListLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	entries, more, err := store.ListPage(rootID, folder, after, limit)
	if err != nil {
		return nil, ErrBackendOperation
	}
	items := make([]wireEntry, 0, len(entries))
	for _, entry := range entries {
		locator := childPath(folder, entry.Name)
		kind := ReferenceFile
		var size *int64
		if entry.IsDir {
			kind = ReferenceFolder
		} else {
			value := entry.Size
			size = &value
		}
		items = append(items, fileWireEntry(locator, entry.Name, kind, size, ""))
	}
	var next *string
	if more && len(entries) > 0 {
		value := entries[len(entries)-1].Name
		next = &value
	}
	return marshalList(items, next, more)
}

// search recursively finds bounded name matches without reading file contents.
func (b *ManagedLocalBackend) search(ctx context.Context, store *managedfiles.Store, rootID string, request BackendRequest) (json.RawMessage, error) {
	var args struct {
		FolderID string `json:"folder_id"`
		Query    string `json:"query"`
		Limit    *int   `json:"limit"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, ErrInvalidArguments
	}
	start := request.References["folder_id"].Locator
	query := strings.ToLower(args.Query)
	after := request.References["after"].Locator
	limit := DefaultListLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	results := make([]searchEntry, 0)
	scanned := 0
	var visit func(string, int) error
	visit = func(directory string, depth int) error {
		if depth > 32 {
			return ErrBackendOperation
		}
		cursor := ""
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			page, more, err := store.ListPage(rootID, directory, cursor, 100)
			if err != nil {
				return err
			}
			for _, entry := range page {
				scanned++
				if scanned > managedSearchItems {
					return ErrBackendOperation
				}
				locator := childPath(directory, entry.Name)
				if strings.Contains(strings.ToLower(entry.Name), query) {
					kind := ReferenceFile
					var size *int64
					if entry.IsDir {
						kind = ReferenceFolder
					} else {
						value := entry.Size
						size = &value
					}
					results = append(results, searchEntry{path: locator, name: entry.Name, kind: kind, size: size})
				}
				if entry.IsDir {
					if err := visit(locator, depth+1); err != nil {
						return err
					}
				}
			}
			if !more || len(page) == 0 {
				return nil
			}
			cursor = page[len(page)-1].Name
		}
	}
	if err := visit(start, 0); err != nil {
		return nil, ErrBackendOperation
	}
	sort.Slice(results, func(i, j int) bool { return results[i].path < results[j].path })
	filtered := results[:0]
	for _, result := range results {
		if result.path > after {
			filtered = append(filtered, result)
		}
	}
	results = filtered
	more := len(results) > limit
	if more {
		results = results[:limit]
	}
	items := make([]wireEntry, 0, len(results))
	for _, result := range results {
		items = append(items, fileWireEntry(result.path, result.name, result.kind, result.size, ""))
	}
	var next *string
	if more && len(results) > 0 {
		value := results[len(results)-1].path
		next = &value
	}
	return marshalList(items, next, more)
}

type searchEntry struct {
	path string
	name string
	kind string
	size *int64
}

// read returns one bounded UTF-8 page and rejects binary or misaligned offsets.
func (b *ManagedLocalBackend) read(_ context.Context, store *managedfiles.Store, rootID string, request BackendRequest) (json.RawMessage, error) {
	var args struct {
		Offset  *int64 `json:"offset"`
		Length  *int   `json:"length"`
		Version string `json:"version"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, ErrInvalidArguments
	}
	offset, length := int64(0), MaxReadPageBytes
	if args.Offset != nil {
		offset = *args.Offset
	}
	if args.Length != nil {
		length = *args.Length
	}
	page, err := store.ReadPage(rootID, request.References["file_id"].Locator, offset, length+4, args.Version)
	if err != nil || !utf8.Valid(page.Data) {
		return nil, ErrBackendOperation
	}
	readBytes := length
	if readBytes > len(page.Data) {
		readBytes = len(page.Data)
	}
	for readBytes > 0 && !utf8.Valid(page.Data[:readBytes]) {
		readBytes--
	}
	if readBytes == 0 && len(page.Data) > 0 || !page.EOF && readBytes == 0 {
		return nil, ErrBackendOperation
	}
	text := string(page.Data[:readBytes])
	next := offset + int64(readBytes)
	eof := page.EOF && readBytes == len(page.Data)
	return json.Marshal(struct {
		ProtocolVersion int    `json:"protocol_version"`
		Text            string `json:"text"`
		FileVersion     string `json:"file_version"`
		NextOffset      int64  `json:"next_offset"`
		EOF             bool   `json:"eof"`
	}{1, text, page.Version, next, eof})
}

// write creates a new text file beneath one resolved parent folder.
func (b *ManagedLocalBackend) write(_ context.Context, store *managedfiles.Store, rootID string, request BackendRequest) (json.RawMessage, error) {
	var args struct {
		Name string `json:"name"`
		Text string `json:"text"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, ErrInvalidArguments
	}
	locator := childPath(request.References["parent_id"].Locator, args.Name)
	if err := store.CreateFile(rootID, locator, []byte(args.Text)); err != nil {
		return nil, ErrBackendOperation
	}
	return b.item(store, rootID, locator, args.Name)
}

// replace atomically replaces a file only when its content version still matches.
func (b *ManagedLocalBackend) replace(_ context.Context, store *managedfiles.Store, rootID string, request BackendRequest) (json.RawMessage, error) {
	var args struct {
		Text         string `json:"text"`
		ExpectedETag string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, ErrInvalidArguments
	}
	file := request.References["file_id"]
	if err := store.ReplaceFile(rootID, file.Locator, []byte(args.Text), args.ExpectedETag); err != nil {
		return nil, ErrBackendOperation
	}
	return b.item(store, rootID, file.Locator, file.Name)
}

// move moves a regular file beneath another managed folder with a version check.
func (b *ManagedLocalBackend) move(_ context.Context, store *managedfiles.Store, rootID string, request BackendRequest) (json.RawMessage, error) {
	var args struct {
		NewName      string `json:"new_name"`
		ExpectedETag string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, ErrInvalidArguments
	}
	file := request.References["file_id"]
	name := file.Name
	if args.NewName != "" {
		name = args.NewName
	}
	destination := childPath(request.References["destination_folder_id"].Locator, name)
	if err := store.MoveFile(rootID, file.Locator, destination, args.ExpectedETag); err != nil {
		return nil, ErrBackendOperation
	}
	return b.item(store, rootID, destination, name)
}

// delete removes one regular file only when its content version still matches.
func (b *ManagedLocalBackend) delete(_ context.Context, store *managedfiles.Store, rootID string, request BackendRequest) (json.RawMessage, error) {
	var args struct {
		ExpectedETag string `json:"expected_etag"`
	}
	if json.Unmarshal(request.Arguments, &args) != nil {
		return nil, ErrInvalidArguments
	}
	if err := store.DeleteFile(rootID, request.References["file_id"].Locator, args.ExpectedETag); err != nil {
		return nil, ErrBackendOperation
	}
	return json.Marshal(struct {
		ProtocolVersion int  `json:"protocol_version"`
		Deleted         bool `json:"deleted"`
	}{1, true})
}

// item builds an output reference after a successful mutation.
func (b *ManagedLocalBackend) item(store *managedfiles.Store, rootID, locator, name string) (json.RawMessage, error) {
	page, err := store.ReadPage(rootID, locator, 0, 1, "")
	if err != nil {
		return nil, ErrBackendOperation
	}
	item := fileWireEntry(locator, name, ReferenceFile, nil, page.Version)
	return json.Marshal(itemOutput{ProtocolVersion: intPointer(1), Item: &item})
}

// marshalList encodes the strict, versioned list/search response.
func marshalList(items []wireEntry, next *string, truncated bool) (json.RawMessage, error) {
	return json.Marshal(listOutput{
		ProtocolVersion: intPointer(1), Items: &items, NextCursor: next, Truncated: boolPointer(truncated),
	})
}

// fileWireEntry makes a bounded public candidate with a private root-relative locator.
func fileWireEntry(locator, name, kind string, size *int64, etag string) wireEntry {
	return wireEntry{
		Locator: &locator, Name: &name, Kind: &kind, Size: size, ETag: etag,
	}
}

// childPath joins a trusted relative directory and one validated entry name.
func childPath(directory, name string) string {
	if directory == "" {
		return name
	}
	return path.Join(directory, name)
}

// intPointer returns a pointer to a protocol version.
func intPointer(value int) *int { return &value }

// boolPointer returns a pointer to a protocol flag.
func boolPointer(value bool) *bool { return &value }

// managedRootHash exposes no root path and keeps mapping checks deterministic.
func managedRootHash(rootID string) string {
	sum := sha256.Sum256([]byte(rootID))
	return hex.EncodeToString(sum[:])
}
