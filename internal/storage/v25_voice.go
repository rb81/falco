// This file adds the version 25 schema: the voice preferences. The plugins
// table also learns the voice adapter; see upgradePluginsAdapters.
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// voicePrefsTable holds the one row of voice choices: which speech and
// recognition plugin instances to use, the voice, the speaking speed and any
// download-source overrides (a JSON object of source id to base URL). The
// database repeats the bounds the voice package enforces.
var voicePrefsTable = auxiliaryTable{"voice_prefs", `CREATE TABLE voice_prefs (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 tts_plugin TEXT NOT NULL DEFAULT '' CHECK(length(tts_plugin) <= 128),
 tts_voice TEXT NOT NULL DEFAULT '' CHECK(length(tts_voice) <= 64),
 stt_plugin TEXT NOT NULL DEFAULT '' CHECK(length(stt_plugin) <= 128),
 speed REAL NOT NULL DEFAULT 1 CHECK(speed >= 0.5 AND speed <= 2),
 overrides_json TEXT NOT NULL DEFAULT '{}' CHECK(length(overrides_json) <= 4096)
)`}

// migrateV25 adds the voice preferences table. Existing data is not touched,
// and the step can be repeated safely.
func migrateV25(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, []auxiliaryTable{voicePrefsTable}, version >= 25); err != nil {
		return fmt.Errorf("migrate to version 25: %w", err)
	}
	if version >= 25 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 25"); err != nil {
		return fmt.Errorf("migrate to version 25: %w", err)
	}
	return nil
}
