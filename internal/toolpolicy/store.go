// This file persists external tool discovery and explicit user approvals in SQLite.
package toolpolicy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrNotFound means the requested discovered tool or server instance does not exist.
var ErrNotFound = errors.New("toolpolicy: tool not found")

// StoredTool describes a discovered external tool and its current approval state.
type StoredTool struct {
	Tool         Tool
	Approved     bool
	DiscoveredAt time.Time
	UpdatedAt    time.Time
}

// Store persists external tool definitions and approvals in the shared v10 database.
type Store struct {
	db *sql.DB
}

// NewStore creates a persistent tool-policy store over an already migrated database.
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// RecordDiscovered stores a complete tool list for serverID.
// Newly discovered tools start denied; existing tools lose approval if version or definition changes.
func (s *Store) RecordDiscovered(ctx context.Context, serverID string, tools []Tool) error {
	if s == nil || s.db == nil || !validIdentifier(serverID, true) || len(tools) > MaxApprovals {
		return ErrInvalidTool
	}
	seen := make(map[string]bool, len(tools))
	digests := make([][32]byte, len(tools))
	for i, tool := range tools {
		if tool.ServerID != serverID {
			return ErrInvalidTool
		}
		key, err := keyFor(tool)
		if err != nil {
			return err
		}
		if seen[tool.Name] {
			return ErrInvalidTool
		}
		seen[tool.Name] = true
		digests[i] = key.definition
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tool discovery update: %w", err)
	}
	defer tx.Rollback()

	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM plugin_instances WHERE id = ?)`, serverID).Scan(&exists); err != nil {
		return fmt.Errorf("check server instance: %w", err)
	}
	if !exists {
		return ErrNotFound
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	// Remove tools no longer advertised by the server so stale approvals cannot linger.
	rows, err := tx.QueryContext(ctx, `SELECT name FROM mcp_tools WHERE instance_id = ?`, serverID)
	if err != nil {
		return fmt.Errorf("read existing tools: %w", err)
	}
	var existing []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("scan existing tool: %w", err)
		}
		existing = append(existing, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate existing tools: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close existing tools: %w", err)
	}
	for _, name := range existing {
		if !seen[name] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_tools WHERE instance_id = ? AND name = ?`, serverID, name); err != nil {
				return fmt.Errorf("prune removed tool: %w", err)
			}
		}
	}

	for i, tool := range tools {
		// Re-approve only if exact version and definition digest match; otherwise reset approved = 0.
		if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_tools
			(instance_id, name, version, definition_json, definition_digest, approved, discovered_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, ?, ?)
			ON CONFLICT(instance_id, name) DO UPDATE SET
				approved = CASE
					WHEN mcp_tools.version = excluded.version AND mcp_tools.definition_digest = excluded.definition_digest
					THEN mcp_tools.approved
					ELSE 0
				END,
				version = excluded.version,
				definition_json = excluded.definition_json,
				definition_digest = excluded.definition_digest,
				updated_at = excluded.updated_at`,
			serverID, tool.Name, tool.Version, string(tool.Definition), digests[i][:], now, now); err != nil {
			return fmt.Errorf("upsert discovered tool: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tool discovery: %w", err)
	}
	return nil
}

// Approve grants durable approval for an exact discovered tool identity and definition.
func (s *Store) Approve(ctx context.Context, tool Tool) error {
	if s == nil || s.db == nil {
		return ErrInvalidTool
	}
	key, err := keyFor(tool)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE mcp_tools SET approved = 1, updated_at = ?
		WHERE instance_id = ? AND name = ? AND version = ? AND definition_digest = ?`,
		now, tool.ServerID, tool.Name, tool.Version, key.definition[:])
	if err != nil {
		return fmt.Errorf("approve tool: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("check tool approval: %w", err)
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

// Revoke removes durable approval for an exact tool identity and definition.
func (s *Store) Revoke(ctx context.Context, tool Tool) (bool, error) {
	if s == nil || s.db == nil {
		return false, ErrInvalidTool
	}
	key, err := keyFor(tool)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE mcp_tools SET approved = 0, updated_at = ?
		WHERE instance_id = ? AND name = ? AND version = ? AND definition_digest = ? AND approved = 1`,
		now, tool.ServerID, tool.Name, tool.Version, key.definition[:])
	if err != nil {
		return false, fmt.Errorf("revoke tool: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("check tool revocation: %w", err)
	}
	return n > 0, nil
}

// RevokeTool removes durable approvals for all definitions of one server tool.
func (s *Store) RevokeTool(ctx context.Context, serverID, name string) (int, error) {
	if s == nil || s.db == nil || !validIdentifier(serverID, true) || !validIdentifier(name, true) {
		return 0, ErrInvalidTool
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE mcp_tools SET approved = 0, updated_at = ?
		WHERE instance_id = ? AND name = ? AND approved = 1`, now, serverID, name)
	if err != nil {
		return 0, fmt.Errorf("revoke server tool: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// RevokeServer removes durable approvals for every tool belonging to serverID.
func (s *Store) RevokeServer(ctx context.Context, serverID string) (int, error) {
	if s == nil || s.db == nil || !validIdentifier(serverID, true) {
		return 0, ErrInvalidTool
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE mcp_tools SET approved = 0, updated_at = ?
		WHERE instance_id = ? AND approved = 1`, now, serverID)
	if err != nil {
		return 0, fmt.Errorf("revoke server tools: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// List returns stored tools and approval flags for serverID (or all servers when empty).
func (s *Store) List(ctx context.Context, serverID string) ([]StoredTool, error) {
	if s == nil || s.db == nil {
		return nil, ErrInvalidTool
	}
	var rows *sql.Rows
	var err error
	if serverID != "" {
		if !validIdentifier(serverID, true) {
			return nil, ErrInvalidTool
		}
		rows, err = s.db.QueryContext(ctx, `SELECT instance_id, name, version, definition_json, approved, discovered_at, updated_at
			FROM mcp_tools WHERE instance_id = ? ORDER BY instance_id, name`, serverID)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT instance_id, name, version, definition_json, approved, discovered_at, updated_at
			FROM mcp_tools ORDER BY instance_id, name`)
	}
	if err != nil {
		return nil, fmt.Errorf("list tools: %w", err)
	}
	defer rows.Close()
	var list []StoredTool
	for rows.Next() {
		var st StoredTool
		var def, discAt, updAt string
		if err := rows.Scan(&st.Tool.ServerID, &st.Tool.Name, &st.Tool.Version, &def, &st.Approved, &discAt, &updAt); err != nil {
			return nil, fmt.Errorf("scan stored tool: %w", err)
		}
		st.Tool.Definition = json.RawMessage(def)
		if st.DiscoveredAt, err = time.Parse(time.RFC3339Nano, discAt); err != nil {
			return nil, fmt.Errorf("parse tool discovery time: %w", err)
		}
		if st.UpdatedAt, err = time.Parse(time.RFC3339Nano, updAt); err != nil {
			return nil, fmt.Errorf("parse tool update time: %w", err)
		}
		list = append(list, st)
	}
	return list, rows.Err()
}

// LoadApproved returns only explicitly approved tools whose plugin instance is enabled and approved.
func (s *Store) LoadApproved(ctx context.Context) ([]Tool, error) {
	if s == nil || s.db == nil {
		return nil, ErrInvalidTool
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.instance_id, t.name, t.version, t.definition_json, t.definition_digest
		FROM mcp_tools t
		JOIN plugin_instances i ON i.id = t.instance_id
		JOIN plugins p ON p.id = i.plugin_id AND p.version = i.plugin_version
		WHERE t.approved = 1 AND i.enabled = 1 AND i.approved_digest = p.digest
		ORDER BY t.instance_id, t.name`)
	if err != nil {
		return nil, fmt.Errorf("load approved tools: %w", err)
	}
	defer rows.Close()
	var tools []Tool
	for rows.Next() {
		var tool Tool
		var def string
		var digest []byte
		if err := rows.Scan(&tool.ServerID, &tool.Name, &tool.Version, &def, &digest); err != nil {
			return nil, fmt.Errorf("scan approved tool: %w", err)
		}
		tool.Definition = json.RawMessage(def)
		key, err := keyFor(tool)
		if err != nil || len(digest) != sha256.Size || sha256.Sum256(tool.Definition) != [32]byte(digest) {
			return nil, ErrInvalidTool
		}
		_ = key
		tools = append(tools, tool)
	}
	return tools, rows.Err()
}

// LoadPolicy constructs an in-memory Policy populated solely with currently approved tools.
func (s *Store) LoadPolicy(ctx context.Context) (*Policy, error) {
	tools, err := s.LoadApproved(ctx)
	if err != nil {
		return nil, err
	}
	p := &Policy{}
	for _, tool := range tools {
		if err := p.Approve(tool); err != nil {
			return nil, err
		}
	}
	return p, nil
}
