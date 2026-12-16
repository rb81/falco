// This file adds the version 27 schema: a small table of voice options that
// were added after the first voice preferences (how deeply the agent thinks
// before it answers in voice mode).
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// voiceOptionsTable holds the one row of extra voice options. reply_depth is
// "deep" (the model's normal thinking) or "fast" (less thinking, quicker
// answers).
var voiceOptionsTable = auxiliaryTable{"voice_options", `CREATE TABLE voice_options (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 reply_depth TEXT NOT NULL DEFAULT 'deep' CHECK(reply_depth IN ('deep', 'fast'))
)`}

// migrateV27 adds the voice options table. Existing data is not touched, and
// the step can be repeated safely.
func migrateV27(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, []auxiliaryTable{voiceOptionsTable}, version >= 27); err != nil {
		return fmt.Errorf("migrate to version 27: %w", err)
	}
	if version >= 27 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 27"); err != nil {
		return fmt.Errorf("migrate to version 27: %w", err)
	}
	return nil
}
