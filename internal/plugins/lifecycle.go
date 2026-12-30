// This file adds the plugin life cycle to the store: finding the newest
// version of a plugin, listing the plugins of one adapter, and uninstalling a
// plugin so that nothing it owns is left behind.
package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"falco/internal/mailindex"
	"falco/internal/pluginmeta"
	"falco/internal/records"
	"falco/internal/secrets"
)

// ErrProtected means the plugin is a default one and cannot be uninstalled.
// It wraps ErrConflict.
var ErrProtected = fmt.Errorf("%w: this plugin is part of the default setup and cannot be uninstalled", ErrConflict)

// Protect marks plugins as not uninstallable. It is meant to be called at
// startup for the default plugins; the flag is not stored.
func (s *Store) Protect(ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.protected == nil {
		s.protected = map[string]bool{}
	}
	for _, id := range ids {
		s.protected[id] = true
	}
}

// IsProtected reports whether a plugin cannot be uninstalled.
func (s *Store) IsProtected(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.protected[id]
}

// Refuse marks plugin ids as retired: installing them is refused. The list is
// injected by the app at startup, so the store names no plugin itself. Without
// it, an upload or registry download reusing a retired id would install fine
// and then be silently uninstalled — with all its data — at the next start.
func (s *Store) Refuse(ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused == nil {
		s.refused = map[string]bool{}
	}
	for _, id := range ids {
		s.refused[id] = true
	}
}

// PluginEnabled reports whether a plugin is switched on. A plugin with no
// stored state is enabled.
func (s *Store) PluginEnabled(ctx context.Context, pluginID string) (bool, error) {
	var on bool
	err := s.db.QueryRowContext(ctx, `SELECT coalesce((SELECT enabled FROM plugin_state WHERE plugin_id = ?), 1)`, pluginID).Scan(&on)
	if err != nil {
		return false, fmt.Errorf("read plugin state: %w", err)
	}
	return on, nil
}

// SetPluginEnabled switches a whole plugin on or off. It never touches the
// instances' own switches, so switching back on restores their earlier state.
// Protected plugins cannot be switched off; unknown plugins give ErrNotFound.
func (s *Store) SetPluginEnabled(ctx context.Context, pluginID string, enabled bool) error {
	release, err := s.acquireAuthorizationIdentity(ctx, "plugin:"+pluginID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !enabled && s.protected[pluginID] {
		return fmt.Errorf("%w: this plugin is part of the default setup and cannot be disabled", ErrConflict)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM plugins WHERE id = ?`, pluginID).Scan(&count); err != nil {
		return fmt.Errorf("find plugin: %w", err)
	}
	if count == 0 {
		return ErrNotFound
	}
	if enabled {
		_, err = s.db.ExecContext(ctx, `DELETE FROM plugin_state WHERE plugin_id = ?`, pluginID)
	} else {
		_, err = s.db.ExecContext(ctx, `INSERT INTO plugin_state(plugin_id, enabled) VALUES (?, 0)
			ON CONFLICT(plugin_id) DO UPDATE SET enabled = 0`, pluginID)
	}
	if err != nil {
		return fmt.Errorf("set plugin enabled: %w", err)
	}
	return nil
}

// Latest returns the newest installed version of a plugin, or ErrNotFound.
// Newest means the highest semantic version, not the most recently installed
// row: versions are immutable records that can sit side by side, and string
// ordering would rank 0.9.0 above 0.10.0.
func (s *Store) Latest(ctx context.Context, id string) (Plugin, error) {
	version, err := s.highestVersion(ctx, id)
	if err != nil {
		return Plugin{}, err
	}
	return s.GetPlugin(ctx, id, version)
}

// highestVersion returns the highest semantic version installed for id, or
// ErrNotFound when the plugin is not installed.
func (s *Store) highestVersion(ctx context.Context, id string) (string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT version FROM plugins WHERE id = ?`, id)
	if err != nil {
		return "", fmt.Errorf("find plugin: %w", err)
	}
	defer rows.Close()
	best := ""
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return "", fmt.Errorf("read plugin version: %w", err)
		}
		if best == "" || versionGreater(v, best) {
			best = v
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("find plugin: %w", err)
	}
	if best == "" {
		return "", ErrNotFound
	}
	return best, nil
}

// versionGreater reports whether a ranks above b: semantic version order,
// with ties (equal precedence, such as build-metadata differences) broken by
// string order so the result is deterministic.
func versionGreater(a, b string) bool {
	c := pluginmeta.CompareVersions(a, b)
	return c > 0 || c == 0 && a > b
}

// ListPlugins returns the newest version of every installed plugin, ordered by
// id. A non-empty adapter limits the list to the plugins of that adapter.
func (s *Store) ListPlugins(ctx context.Context, adapter string) ([]Plugin, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT id FROM plugins WHERE (? = '' OR adapter = ?) ORDER BY id`, adapter, adapter)
	if err != nil {
		return nil, fmt.Errorf("list plugins: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read plugin id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make([]Plugin, 0, len(ids))
	for _, id := range ids {
		p, err := s.Latest(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// InstancesOf returns the instances created from any version of a plugin.
func (s *Store) InstancesOf(ctx context.Context, pluginID string) ([]Instance, error) {
	all, err := s.ListInstances(ctx)
	if err != nil {
		return nil, err
	}
	var out []Instance
	for _, in := range all {
		if in.PluginID == pluginID {
			out = append(out, in)
		}
	}
	return out, nil
}

// Uninstall removes a plugin: every version of its code and extra files, every
// instance with its settings, secrets, access level and health record, and its
// skill, all in one transaction. It is refused for protected plugins and while
// a model role still uses one of the plugin's instances; nothing changes in
// either case. The plugin rows are otherwise immutable, so the delete runs
// inside a transaction that raises the plugin_removal flag for its duration
// only. Callers remove state held outside the plugin tables (such as tool
// approvals) before calling this.
func (s *Store) Uninstall(ctx context.Context, pluginID string) error {
	release, err := s.acquireAuthorizationIdentity(ctx, "plugin:"+pluginID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.protected[pluginID] {
		return ErrProtected
	}
	var count int
	var builtIn bool
	if err := s.db.QueryRowContext(ctx, `SELECT count(*), coalesce(max(built_in), 1) FROM plugins WHERE id = ?`, pluginID).Scan(&count, &builtIn); err != nil {
		return fmt.Errorf("find plugin: %w", err)
	}
	if count == 0 {
		return ErrNotFound
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM plugin_instances WHERE plugin_id = ?`, pluginID)
	if err != nil {
		return fmt.Errorf("list instances: %w", err)
	}
	var instanceIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("read instance id: %w", err)
		}
		instanceIDs = append(instanceIDs, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var refs []secrets.Ref
	if s.secrets != nil {
		for _, id := range instanceIDs {
			r, err := s.secrets.ListRefs(ctx, secretScope(id))
			if err != nil {
				return err
			}
			refs = append(refs, r...)
		}
	}
	err = s.commitWithRedactor(ctx, func(tx *sql.Tx, sec *secrets.Store) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_instances WHERE plugin_id = ?`, pluginID); err != nil {
			return fmt.Errorf("%w: an instance is still in use: %v", ErrConflict, err)
		}
		for _, id := range instanceIDs {
			if _, err := records.PurgeTx(ctx, tx, id); err != nil {
				return err
			}
			if err := mailindex.PurgeInstanceTx(ctx, tx, id); err != nil {
				return err
			}
		}
		for _, stmt := range []string{
			`INSERT INTO plugin_removal(plugin_id) VALUES (?)`,
			`DELETE FROM plugin_state WHERE plugin_id = ?`,
			`DELETE FROM plugin_files WHERE plugin_id = ?`,
			`DELETE FROM plugins WHERE id = ?`,
			`DELETE FROM plugin_removal WHERE plugin_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, stmt, pluginID); err != nil {
				return fmt.Errorf("remove plugin: %w", err)
			}
		}
		if err := recordEvent(ctx, tx, pluginID, "", nil, "removed", builtIn); err != nil {
			return err
		}
		for _, ref := range refs {
			if err := sec.Delete(ctx, ref.Scope, ref.Name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
				return err
			}
		}
		// The skill goes in the same commit, so an uninstall never leaves the
		// plugin gone but its skill behind (or the other way round).
		if s.skills != nil {
			if err := s.skills.RemoveTx(ctx, tx, pluginID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}
