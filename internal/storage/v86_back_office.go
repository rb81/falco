// This migration adds the system-owned Back Office workspace: the workspaces
// table learns a "system" flag (a workspace Falco itself owns, which the user
// cannot rename or delete) and a "hidden" flag (the user's choice to keep it
// out of the chat list), and the Back Office workspace itself is seeded when no
// system workspace exists yet. Its instructions are the notice text the chat
// agent reads in every Back Office chat (see docs/workspaces.md).
package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// backOfficeName is the seeded name of the system-owned workspace.
const backOfficeName = "Back Office"

// backOfficeNotice is the instruction text seeded into the Back Office
// workspace. The chat agent reads it as the workspace instructions of every
// chat created there, so it says what the workspace is for in plain words.
const backOfficeNotice = "This workspace is owned by Falco, not by the user: it is the assistant's own working space for things that arrive from outside a chat. Inbound messages, timers and other triggers each open a fresh chat here with an event message that says what happened; work from that event and reply with exactly NO_REPLY when there is nothing to tell the user. Chats in this workspace are working chats, not conversations with the user: when the user writes in one, the chat moves to the global chat list and is kept. This workspace cannot be renamed or deleted; the user can hide it in Settings."

// migrateV86 flags system-owned workspaces and seeds the Back Office
// workspace. Each column is added only when missing and the seed runs only
// when no system workspace exists, so re-running the migration on a rewound
// database is safe and never duplicates the workspace.
func migrateV86(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 86 {
		return nil
	}
	for _, col := range []struct {
		name string
		ddl  string
	}{
		{"system", `ALTER TABLE workspaces ADD COLUMN system INTEGER NOT NULL DEFAULT 0 CHECK(system IN (0, 1))`},
		{"hidden", `ALTER TABLE workspaces ADD COLUMN hidden INTEGER NOT NULL DEFAULT 0 CHECK(hidden IN (0, 1))`},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('workspaces') WHERE name = ?`, col.name).Scan(&present); err != nil {
			return fmt.Errorf("migrate to version 86: inspect workspaces columns: %w", err)
		}
		if present == 0 {
			if _, err := tx.ExecContext(ctx, col.ddl); err != nil {
				return fmt.Errorf("migrate to version 86: add %s column: %w", col.name, err)
			}
		}
	}
	var seeded int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE system = 1`).Scan(&seeded); err != nil {
		return fmt.Errorf("migrate to version 86: count system workspaces: %w", err)
	}
	if seeded == 0 {
		if err := seedBackOffice(ctx, tx); err != nil {
			return fmt.Errorf("migrate to version 86: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 86`); err != nil {
		return fmt.Errorf("migrate to version 86: %w", err)
	}
	return nil
}

// seedBackOffice inserts the system-owned Back Office workspace. The name must
// stay unique ignoring case, so a name the user already used gets a numbered
// suffix rather than failing the migration. The id is random like every
// workspace id the store creates.
func seedBackOffice(ctx context.Context, tx *sql.Tx) error {
	name := backOfficeName
	for i := 2; ; i++ {
		var taken int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE name_key = ?`, strings.ToLower(name)).Scan(&taken); err != nil {
			return fmt.Errorf("seed Back Office workspace: %w", err)
		}
		if taken == 0 {
			break
		}
		if i > 100 {
			return fmt.Errorf("seed Back Office workspace: no free name")
		}
		name = fmt.Sprintf("%s (%d)", backOfficeName, i)
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Errorf("seed Back Office workspace: generate id: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO workspaces(id, name, name_key, instructions, created_at, updated_at, system, hidden)
		VALUES (?, ?, ?, ?, ?, ?, 1, 0)`,
		hex.EncodeToString(raw), name, strings.ToLower(name), backOfficeNotice, now, now); err != nil {
		return fmt.Errorf("seed Back Office workspace: %w", err)
	}
	return nil
}
