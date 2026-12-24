// This file adds the version 79 schema step: the voice mode switch, one row
// that says whether the microphone button shows in a chat. It is its own table,
// like the voice options table before it: the existing voice tables are
// validated against their exact definition on every open, so a new option gets
// a new table instead of a changed one.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// voiceModeTable holds the one row of the voice mode switch. enabled is 1 when
// the microphone button shows in a chat. Read-aloud does not depend on it: it
// keeps working while voice mode is off, as long as a speaking voice is set.
var voiceModeTable = auxiliaryTable{"voice_mode", `CREATE TABLE voice_mode (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN (0, 1))
)`}

// migrateV79 adds the voice mode table. A user who already saved a listening
// model keeps voice mode on; everyone else starts with it off and turns it on
// in Settings, Voice. Existing data is not touched, and the step can be
// repeated safely.
func migrateV79(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, []auxiliaryTable{voiceModeTable}, version >= 79); err != nil {
		return fmt.Errorf("migrate to version 79: %w", err)
	}
	if version >= 79 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO voice_mode(id, enabled)
		SELECT 1, 1 WHERE EXISTS (SELECT 1 FROM voice_prefs WHERE id = 1 AND stt_plugin <> '')`); err != nil {
		return fmt.Errorf("migrate to version 79: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 79"); err != nil {
		return fmt.Errorf("migrate to version 79: %w", err)
	}
	return nil
}
