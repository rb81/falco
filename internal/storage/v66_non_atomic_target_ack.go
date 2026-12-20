// This migration binds explicit non-atomic mutation consent to remote file grants.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

var fileTargetApprovalRiskTable = []auxiliaryTable{
	{"file_target_approvals", `CREATE TABLE file_target_approvals (
 instance_id TEXT PRIMARY KEY NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
 backend TEXT NOT NULL CHECK(length(backend) BETWEEN 1 AND 64 AND backend NOT GLOB '*[^a-z0-9-]*'),
 plugin_digest BLOB NOT NULL CHECK(typeof(plugin_digest) = 'blob' AND length(plugin_digest) = 32),
 endpoint TEXT NOT NULL CHECK(length(CAST(endpoint AS BLOB)) BETWEEN 1 AND 2048),
 root TEXT NOT NULL CHECK(length(CAST(root AS BLOB)) BETWEEN 1 AND 4096),
 server_root TEXT NOT NULL CHECK(length(CAST(server_root AS BLOB)) <= 4096),
 host_key_pin TEXT NOT NULL CHECK(length(CAST(host_key_pin AS BLOB)) <= 256),
 allow_private_network INTEGER NOT NULL CHECK(allow_private_network IN (0, 1)),
 peer_identity_confirmed INTEGER NOT NULL CHECK(peer_identity_confirmed IN (0, 1)),
 server_root_confirmed INTEGER NOT NULL CHECK(server_root_confirmed IN (0, 1)),
 approved_at INTEGER NOT NULL CHECK(typeof(approved_at) = 'integer'),
 non_atomic_mutations_accepted INTEGER NOT NULL DEFAULT 0 CHECK(non_atomic_mutations_accepted IN (0, 1))
)`},
}

// migrateV66 adds and validates the persisted acknowledgement for non-atomic mutations.
func migrateV66(ctx context.Context, tx *sql.Tx, version int) error {
	if version < 66 {
		var columns int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('file_target_approvals')
			WHERE name = 'non_atomic_mutations_accepted'`).Scan(&columns); err != nil {
			return fmt.Errorf("inspect non-atomic target acknowledgement: %w", err)
		}
		if columns == 0 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE file_target_approvals
				ADD COLUMN non_atomic_mutations_accepted INTEGER NOT NULL DEFAULT 0
				CHECK(non_atomic_mutations_accepted IN (0, 1))`); err != nil {
				return fmt.Errorf("add non-atomic target acknowledgement: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 66`); err != nil {
			return fmt.Errorf("set schema version 66: %w", err)
		}
	}
	var laterColumns int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('file_target_approvals')
		WHERE name = 'create_only_writes_accepted'`).Scan(&laterColumns); err != nil {
		return fmt.Errorf("inspect later target approval columns: %w", err)
	}
	if laterColumns == 0 {
		if err := installTableGroup(ctx, tx, fileTargetApprovalRiskTable, true); err != nil {
			return fmt.Errorf("validate non-atomic target acknowledgement: %w", err)
		}
	}
	return nil
}
