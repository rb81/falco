// This file stores short-lived public IDs separately from private plugin locators.
package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

const (
	// ReferenceTTL bounds how long a listed resource ID can be reused.
	ReferenceTTL = 15 * time.Minute
	// MaxReferencesPerIssue bounds one plugin reply, including a continuation cursor.
	MaxReferencesPerIssue = MaxListLimit + 1
	// MaxReferencesPerInstance bounds stale and active IDs for one account.
	MaxReferencesPerInstance = 2_000
	// MaxReferencesTotal bounds the cache across all instances.
	MaxReferencesTotal = 20_000
	// MaxPluginLocatorBytes bounds the private identifier retained from a plugin reply.
	MaxPluginLocatorBytes = 4 << 10
)

// Reference kinds distinguish file, folder and continuation tokens.
const (
	ReferenceFile   = "file"
	ReferenceFolder = "folder"
	ReferenceCursor = "cursor"
)

var (
	// ErrReferenceNotFound hides missing, expired, cross-instance and stale IDs uniformly.
	ErrReferenceNotFound = errors.New("files: reference not found")
	// ErrReferenceLimit means the bounded reference cache has reached its limit.
	ErrReferenceLimit = errors.New("files: reference cache limit reached")
	// ErrInvalidReference means a plugin returned an invalid reference candidate.
	ErrInvalidReference = errors.New("files: invalid reference")
)

// ReferenceInput is an untrusted plugin locator and its bounded display metadata.
type ReferenceInput struct {
	Locator    string
	Name       string
	Kind       string
	Size       *int64
	ModifiedAt string
	ETag       string
}

// Reference is the safe public view of one expiring resource ID.
type Reference struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	Kind       string `json:"kind"`
	Size       *int64 `json:"size,omitempty"`
	ModifiedAt string `json:"modified_at,omitempty"`
	ETag       string `json:"etag,omitempty"`
}

// ResolvedReference contains the private locator for adapter-internal use.
// The locator is excluded from JSON so it cannot appear in normal results.
type ResolvedReference struct {
	Reference
	Locator string `json:"-"`
}

// ReferenceStore persists expiring, instance-bound opaque IDs.
type ReferenceStore struct {
	db  *sql.DB
	now func() time.Time
}

// NewReferenceStore creates a store over a migrated Falco database.
func NewReferenceStore(db *sql.DB) *ReferenceStore {
	return &ReferenceStore{db: db, now: time.Now}
}

// Issue creates random public IDs for one bounded plugin result page.
// Call InvalidateInstance after an endpoint or root configuration change.
func (s *ReferenceStore) Issue(ctx context.Context, instanceID, pluginID, pluginVersion string, inputs []ReferenceInput) ([]Reference, error) {
	return s.issue(ctx, instanceID, pluginID, pluginVersion, "", inputs)
}

// IssueReplacing atomically retires an old file ID and issues its replacement.
func (s *ReferenceStore) IssueReplacing(ctx context.Context, instanceID, pluginID, pluginVersion, oldID string, input ReferenceInput) ([]Reference, error) {
	if !opaqueIDPattern.MatchString(oldID) || input.Kind != ReferenceFile {
		return nil, ErrInvalidReference
	}
	return s.issue(ctx, instanceID, pluginID, pluginVersion, oldID, []ReferenceInput{input})
}

// issue performs the shared bounded insert, optionally replacing one file ID.
func (s *ReferenceStore) issue(ctx context.Context, instanceID, pluginID, pluginVersion, replaceID string, inputs []ReferenceInput) ([]Reference, error) {
	if s == nil || s.db == nil || !validScopeText(instanceID, 128) ||
		!validScopeText(pluginID, 128) || !validScopeText(pluginVersion, 128) {
		return nil, ErrInvalidReference
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin file reference insert: %w", err)
	}
	defer tx.Rollback()
	result, err := s.issueTx(ctx, tx, instanceID, pluginID, pluginVersion, replaceID, inputs)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit file references: %w", err)
	}
	return result, nil
}

// IssueTx creates references in a caller-owned transaction so authorization,
// a file operation and its returned references can commit as one unit.
func (s *ReferenceStore) IssueTx(ctx context.Context, tx *sql.Tx, instanceID, pluginID, pluginVersion string, inputs []ReferenceInput) ([]Reference, error) {
	if tx == nil {
		return nil, ErrInvalidReference
	}
	return s.issueTx(ctx, tx, instanceID, pluginID, pluginVersion, "", inputs)
}

// issueTx performs the bounded insert, optionally replacing one file ID.
func (s *ReferenceStore) issueTx(ctx context.Context, tx *sql.Tx, instanceID, pluginID, pluginVersion, replaceID string, inputs []ReferenceInput) ([]Reference, error) {
	if s == nil || s.db == nil || tx == nil || !validScopeText(instanceID, 128) ||
		!validScopeText(pluginID, 128) || !validScopeText(pluginVersion, 128) {
		return nil, ErrInvalidReference
	}
	if len(inputs) > MaxReferencesPerIssue {
		return nil, ErrReferenceLimit
	}
	inputs = append([]ReferenceInput(nil), inputs...)
	for i := range inputs {
		input, err := normalizeReferenceInput(inputs[i])
		if err != nil {
			return nil, err
		}
		inputs[i] = input
	}
	if len(inputs) == 0 {
		return []Reference{}, nil
	}

	var currentID, currentVersion, adapter string
	var enabled bool
	var approvedDigest, pluginDigest []byte
	err := tx.QueryRowContext(ctx, `SELECT i.plugin_id, i.plugin_version, i.enabled,
		i.approved_digest, p.digest, p.adapter
		FROM plugin_instances i JOIN plugins p ON p.id = i.plugin_id AND p.version = i.plugin_version
		WHERE i.id = ?`, instanceID).
		Scan(&currentID, &currentVersion, &enabled, &approvedDigest, &pluginDigest, &adapter)
	if errors.Is(err, sql.ErrNoRows) || err == nil &&
		(!enabled || adapter != Adapter || currentID != pluginID || currentVersion != pluginVersion ||
			!bytes.Equal(approvedDigest, pluginDigest)) {
		return nil, ErrReferenceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("check file reference instance: %w", err)
	}

	now := s.clock().UTC().Truncate(time.Second)
	if _, err := tx.ExecContext(ctx, `DELETE FROM file_references WHERE expires_at <= ?`, now.Unix()); err != nil {
		return nil, fmt.Errorf("expire old file references: %w", err)
	}
	if replaceID != "" {
		result, err := tx.ExecContext(ctx, `DELETE FROM file_references
			WHERE id = ? AND instance_id = ? AND plugin_id = ? AND plugin_version = ?
				AND kind = 'file' AND expires_at > ?`,
			replaceID, instanceID, pluginID, pluginVersion, now.Unix())
		if err != nil {
			return nil, fmt.Errorf("retire replaced file reference: %w", err)
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			if err != nil {
				return nil, fmt.Errorf("check replaced file reference: %w", err)
			}
			return nil, ErrReferenceNotFound
		}
	}
	var instanceCount, totalCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM file_references WHERE instance_id = ?`, instanceID).Scan(&instanceCount); err != nil {
		return nil, fmt.Errorf("count instance file references: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM file_references`).Scan(&totalCount); err != nil {
		return nil, fmt.Errorf("count file references: %w", err)
	}
	if instanceCount+len(inputs) > MaxReferencesPerInstance || totalCount+len(inputs) > MaxReferencesTotal {
		return nil, ErrReferenceLimit
	}

	expires := now.Add(ReferenceTTL).Unix()
	created := now.Unix()
	result := make([]Reference, 0, len(inputs))
	for _, input := range inputs {
		id, err := newReferenceID()
		if err != nil {
			return nil, fmt.Errorf("create file reference ID: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO file_references
			(id, instance_id, plugin_id, plugin_version, kind, locator, name, size,
			 modified_at, etag, expires_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, instanceID, pluginID, pluginVersion, input.Kind, input.Locator, input.Name,
			input.Size, input.ModifiedAt, input.ETag, expires, created); err != nil {
			return nil, fmt.Errorf("save file reference: %w", err)
		}
		result = append(result, Reference{
			ID: id, Name: input.Name, Kind: input.Kind, Size: cloneSize(input.Size),
			ModifiedAt: input.ModifiedAt, ETag: input.ETag,
		})
	}
	return result, nil
}

// Resolve returns a private locator only when its ID belongs to the active,
// approved files instance and the same plugin version that issued it.
func (s *ReferenceStore) Resolve(ctx context.Context, instanceID, id, expectedKind string) (ResolvedReference, error) {
	if s == nil || s.db == nil || !validScopeText(instanceID, 128) ||
		!opaqueIDPattern.MatchString(id) || !validReferenceKind(expectedKind) {
		return ResolvedReference{}, ErrReferenceNotFound
	}
	return s.resolve(ctx, s.db, instanceID, id, expectedKind)
}

// ResolveTx returns a reference using a caller-owned transaction, allowing
// owner operations to recheck authorization and reference scope atomically.
func (s *ReferenceStore) ResolveTx(ctx context.Context, tx *sql.Tx, instanceID, id, expectedKind string) (ResolvedReference, error) {
	if s == nil || s.db == nil || tx == nil || !validScopeText(instanceID, 128) ||
		!opaqueIDPattern.MatchString(id) || !validReferenceKind(expectedKind) {
		return ResolvedReference{}, ErrReferenceNotFound
	}
	return s.resolve(ctx, tx, instanceID, id, expectedKind)
}

// resolve applies the shared scope and expiry checks to either a database or transaction.
func (s *ReferenceStore) resolve(ctx context.Context, queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, instanceID, id, expectedKind string) (ResolvedReference, error) {
	var resolved ResolvedReference
	var size sql.NullInt64
	err := queryer.QueryRowContext(ctx, `SELECT r.id, r.name, r.kind, r.size, r.modified_at,
		r.etag, r.locator
		FROM file_references r
		JOIN plugin_instances i ON i.id = r.instance_id
			AND i.plugin_id = r.plugin_id AND i.plugin_version = r.plugin_version
		JOIN plugins p ON p.id = i.plugin_id AND p.version = i.plugin_version
		WHERE r.instance_id = ? AND r.id = ? AND r.kind = ? AND r.expires_at > ?
			AND i.enabled = 1 AND i.approved_digest = p.digest AND p.adapter = ?`,
		instanceID, id, expectedKind, s.clock().UTC().Unix(), Adapter).
		Scan(&resolved.ID, &resolved.Name, &resolved.Kind, &size, &resolved.ModifiedAt,
			&resolved.ETag, &resolved.Locator)
	if errors.Is(err, sql.ErrNoRows) {
		return ResolvedReference{}, ErrReferenceNotFound
	}
	if err != nil {
		return ResolvedReference{}, fmt.Errorf("resolve file reference: %w", err)
	}
	if size.Valid {
		resolved.Size = &size.Int64
	}
	return resolved, nil
}

// InvalidateInstance removes all file IDs after endpoint, root or credential changes.
func (s *ReferenceStore) InvalidateInstance(ctx context.Context, instanceID string) error {
	if s == nil || s.db == nil || !validScopeText(instanceID, 128) {
		return ErrInvalidReference
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM file_references WHERE instance_id = ?`, instanceID); err != nil {
		return fmt.Errorf("invalidate file references: %w", err)
	}
	return nil
}

// InvalidateReference retires one file ID after deletion or an uncertain mutation.
func (s *ReferenceStore) InvalidateReference(ctx context.Context, instanceID, id string) error {
	if s == nil || s.db == nil || !validScopeText(instanceID, 128) ||
		!opaqueIDPattern.MatchString(id) {
		return ErrReferenceNotFound
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM file_references WHERE instance_id = ? AND id = ? AND kind = 'file'`,
		instanceID, id)
	if err != nil {
		return fmt.Errorf("invalidate file reference: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check invalidated file reference: %w", err)
	}
	if count != 1 {
		return ErrReferenceNotFound
	}
	return nil
}

// PruneExpired removes expired IDs and returns the number of deleted rows.
func (s *ReferenceStore) PruneExpired(ctx context.Context) (int64, error) {
	if s == nil || s.db == nil {
		return 0, ErrInvalidReference
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM file_references WHERE expires_at <= ?`, s.clock().UTC().Unix())
	if err != nil {
		return 0, fmt.Errorf("prune expired file references: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pruned file references: %w", err)
	}
	return count, nil
}

// clock returns the store's configured clock, or the real clock for a zero-value store.
func (s *ReferenceStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// normalizeReferenceInput validates untrusted metadata and canonicalizes its timestamp.
func normalizeReferenceInput(input ReferenceInput) (ReferenceInput, error) {
	if !validReferenceKind(input.Kind) || len(input.Locator) == 0 ||
		len(input.Locator) > MaxPluginLocatorBytes || !utf8.ValidString(input.Locator) ||
		hasControl(input.Locator) {
		return ReferenceInput{}, ErrInvalidReference
	}
	if input.Kind == ReferenceCursor {
		if input.Name != "" || input.Size != nil || input.ModifiedAt != "" || !validVersion(input.ETag) {
			return ReferenceInput{}, ErrInvalidReference
		}
		return input, nil
	}
	if validateName(input.Name) != nil || input.Size != nil && *input.Size < 0 ||
		input.Kind == ReferenceFolder && input.Size != nil || validateETag(input.ETag) != nil {
		return ReferenceInput{}, ErrInvalidReference
	}
	if input.ModifiedAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, input.ModifiedAt)
		if err != nil {
			return ReferenceInput{}, ErrInvalidReference
		}
		input.ModifiedAt = parsed.UTC().Format(time.RFC3339Nano)
	}
	return input, nil
}

// validReferenceKind reports whether kind is one of the adapter's fixed reference types.
func validReferenceKind(kind string) bool {
	return kind == ReferenceFile || kind == ReferenceFolder || kind == ReferenceCursor
}

// validScopeText checks an opaque database key without accepting control characters.
func validScopeText(value string, max int) bool {
	return value != "" && len(value) <= max && utf8.ValidString(value) && !hasControl(value)
}

// newReferenceID generates a URL-safe 128-bit identifier for a public reference.
func newReferenceID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// cloneSize returns an independent copy of a size pointer.
func cloneSize(size *int64) *int64 {
	if size == nil {
		return nil
	}
	value := *size
	return &value
}
