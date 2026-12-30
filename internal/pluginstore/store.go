// This file keeps the plugin store's opt-in state and the cached listing in
// SQLite: whether the user turned the store on, which terms version they
// accepted, and the last fetched index.yaml with its ETag and fetch time.
package pluginstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// CurrentTermsVersion identifies the store terms text the client shows.
// Enabling the store requires accepting this exact version; bump it when the
// terms text changes so users re-accept the new text.
const CurrentTermsVersion = "2026-12-30"

// TermsText is the store terms the enable dialog shows. Keep it in sync with
// CurrentTermsVersion: bump the version whenever this text changes.
const TermsText = "The plugin store connects Falco to the official plugin registry run by the Falco project. When the store is on, Falco downloads the registry listing and, only when you choose, plugin packages from that registry. Every plugin still runs in Falco's sandbox, and you review its permissions before installing. The registry and its plugins are provided as-is, without warranty; you are responsible for reviewing what you install. You can turn the store off at any time — installed plugins keep working."

var (
	// ErrTermsRequired means enabling the store was refused because the
	// current terms version has not been accepted.
	ErrTermsRequired = errors.New("pluginstore: the current store terms have not been accepted")
	// ErrInvalid means store input failed validation.
	ErrInvalid = errors.New("pluginstore: invalid input")
)

// Store keeps the plugin store's state and listing cache on the shared database.
type Store struct {
	db *sql.DB
}

// NewStore returns a Store on the shared database.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// switchInt maps a boolean to the 0/1 the schema checks enforce.
func switchInt(on bool) int {
	if on {
		return 1
	}
	return 0
}

// Enabled reports whether the user turned the store on. No row means off.
func (s *Store) Enabled(ctx context.Context) (bool, error) {
	var on int
	err := s.db.QueryRowContext(ctx, `SELECT enabled FROM plugin_store_state WHERE id = 1`).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("pluginstore: read state: %w", err)
	}
	return on == 1, nil
}

// TermsVersion returns the accepted terms version, or "" when none was accepted.
func (s *Store) TermsVersion(ctx context.Context) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT terms_version FROM plugin_store_state WHERE id = 1`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("pluginstore: read terms: %w", err)
	}
	return v, nil
}

// setEnabledCol upserts only the enabled column, so a concurrent terms
// acceptance is never clobbered by a stale read of the other column.
func (s *Store) setEnabledCol(ctx context.Context, on bool) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO plugin_store_state (id, enabled) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET enabled = excluded.enabled`, switchInt(on))
	if err != nil {
		return fmt.Errorf("pluginstore: write state: %w", err)
	}
	return nil
}

// setTermsCol upserts only the terms column, so a concurrent enable or
// disable is never clobbered by a stale read of the other column.
func (s *Store) setTermsCol(ctx context.Context, version string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO plugin_store_state (id, enabled, terms_version) VALUES (1, 0, ?)
		ON CONFLICT(id) DO UPDATE SET terms_version = excluded.terms_version`, version)
	if err != nil {
		return fmt.Errorf("pluginstore: write state: %w", err)
	}
	return nil
}

// SetEnabled switches the store on or off. Turning it on requires acceptance
// of the current terms version; turning it off never does, and neither change
// touches the accepted terms or the cached listing.
func (s *Store) SetEnabled(ctx context.Context, on bool) error {
	if on {
		terms, err := s.TermsVersion(ctx)
		if err != nil {
			return err
		}
		if terms != CurrentTermsVersion {
			return ErrTermsRequired
		}
	}
	return s.setEnabledCol(ctx, on)
}

// Active reports whether the store is on AND the accepted terms are current.
// A terms version bump therefore counts as off until the user re-accepts.
func (s *Store) Active(ctx context.Context) (bool, error) {
	on, err := s.Enabled(ctx)
	if err != nil || !on {
		return false, err
	}
	v, err := s.TermsVersion(ctx)
	if err != nil {
		return false, err
	}
	return v == CurrentTermsVersion, nil
}

// AcceptTerms records acceptance of the current terms version. Any other
// version is refused, so a client showing stale text cannot accept on the
// user's behalf.
func (s *Store) AcceptTerms(ctx context.Context, version string) error {
	if version != CurrentTermsVersion {
		return fmt.Errorf("%w: unknown terms version %q", ErrInvalid, version)
	}
	return s.setTermsCol(ctx, version)
}

// CachedIndex returns the cached listing with its ETag and fetch time. ok is
// false when nothing has been fetched yet.
func (s *Store) CachedIndex(ctx context.Context) (data []byte, etag string, fetchedAt time.Time, ok bool, err error) {
	var raw string
	err = s.db.QueryRowContext(ctx, `SELECT index_data, etag, fetched_at FROM plugin_store_cache WHERE id = 1`).
		Scan(&data, &etag, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", time.Time{}, false, nil
	}
	if err != nil {
		return nil, "", time.Time{}, false, fmt.Errorf("pluginstore: read cache: %w", err)
	}
	fetchedAt, err = time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, "", time.Time{}, false, fmt.Errorf("pluginstore: parse cache time: %w", err)
	}
	return data, etag, fetchedAt, true, nil
}

// CachedPackage returns the cached zip of one plugin version with its
// recorded SHA-256. ok is false when that version was never downloaded.
func (s *Store) CachedPackage(ctx context.Context, pluginID, version string) (data []byte, sha string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT zip_data, zip_sha256 FROM plugin_store_packages WHERE plugin_id = ? AND version = ?`,
		pluginID, version).Scan(&data, &sha)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, fmt.Errorf("pluginstore: read package cache: %w", err)
	}
	return data, sha, true, nil
}

// maxCachedPackages bounds how many downloaded zips the cache keeps. The
// oldest fetched are evicted first, so browsing the store cannot grow the
// database without limit; a package the user just downloaded is always the
// newest and stays.
const maxCachedPackages = 16

// PutCachedPackage stores a downloaded zip under its plugin id and version,
// then evicts the oldest entries beyond the cache bound.
func (s *Store) PutCachedPackage(ctx context.Context, pluginID, version string, data []byte, sha string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO plugin_store_packages (plugin_id, version, zip_data, zip_sha256, fetched_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(plugin_id, version) DO UPDATE SET zip_data = excluded.zip_data, zip_sha256 = excluded.zip_sha256, fetched_at = excluded.fetched_at`,
		pluginID, version, data, sha, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("pluginstore: write package cache: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM plugin_store_packages WHERE rowid NOT IN (
		SELECT rowid FROM plugin_store_packages ORDER BY fetched_at DESC, rowid DESC LIMIT ?)`, maxCachedPackages); err != nil {
		return fmt.Errorf("pluginstore: bound package cache: %w", err)
	}
	return nil
}

// DeleteCachedPackage removes one cached version of a plugin.
func (s *Store) DeleteCachedPackage(ctx context.Context, pluginID, version string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM plugin_store_packages WHERE plugin_id = ? AND version = ?`, pluginID, version); err != nil {
		return fmt.Errorf("pluginstore: delete package cache: %w", err)
	}
	return nil
}

// DeleteCachedPackages removes every cached version of a plugin. Uninstall
// keeps the cache; a delete purges it.
func (s *Store) DeleteCachedPackages(ctx context.Context, pluginID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM plugin_store_packages WHERE plugin_id = ?`, pluginID); err != nil {
		return fmt.Errorf("pluginstore: delete package cache: %w", err)
	}
	return nil
}

// HasCachedPackages reports whether any version of the plugin has a cached
// package, so the UI can offer a delete that purges the download.
func (s *Store) HasCachedPackages(ctx context.Context, pluginID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_store_packages WHERE plugin_id = ?`, pluginID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("pluginstore: count package cache: %w", err)
	}
	return n > 0, nil
}

// PutCachedIndex stores a fetched listing with its ETag and fetch time.
func (s *Store) PutCachedIndex(ctx context.Context, data []byte, etag string, fetchedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO plugin_store_cache (id, index_data, etag, fetched_at)
		VALUES (1, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET index_data = excluded.index_data, etag = excluded.etag, fetched_at = excluded.fetched_at`,
		data, etag, fetchedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("pluginstore: write cache: %w", err)
	}
	return nil
}
