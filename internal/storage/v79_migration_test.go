// These tests cover the version 79 voice mode switch: upgrading a v78 database
// adds the table and turns voice mode on only for a user who saved a listening
// model, and reopening is stable.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// rewindToV78 drops the voice mode table and marks the database as version 78,
// so the next open runs the v79 upgrade again.
func rewindToV78(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{`DROP TABLE voice_mode`, `PRAGMA user_version = 78`} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
}

// TestV79VoiceModeSeededForSavers checks that a saved listening model keeps
// voice mode on across the upgrade.
func TestV79VoiceModeSeededForSavers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO voice_prefs(id, tts_plugin, tts_voice, stt_plugin, speed, overrides_json)
		VALUES (1, '', '', 'stt-saved', 1, '{}')`); err != nil {
		t.Fatal(err)
	}
	rewindToV78(t, ctx, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		var enabled int
		if err := db.QueryRowContext(ctx, `SELECT enabled FROM voice_mode WHERE id = 1`).Scan(&enabled); err != nil || enabled != 1 {
			t.Fatalf("enabled = %d, want 1 (%v)", enabled, err)
		}
		var version int
		if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
			t.Fatalf("user_version = %d, want %d (%v)", version, CurrentSchemaVersion, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestV79VoiceModeOffByDefault checks that a user without a saved listening
// model starts with voice mode off, including one who explicitly saved none.
func TestV79VoiceModeOffByDefault(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name  string
		prefs string
	}{
		{"never-saved", ""},
		{"saved-none", `INSERT INTO voice_prefs(id, tts_plugin, tts_voice, stt_plugin, speed, overrides_json) VALUES (1, '', '', '', 1, '{}')`},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "falco.db")
			db, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if test.prefs != "" {
				if _, err := db.ExecContext(ctx, test.prefs); err != nil {
					t.Fatal(err)
				}
			}
			rewindToV78(t, ctx, db)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				db, err = Open(ctx, path)
				if err != nil {
					t.Fatal(err)
				}
				var n int
				if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM voice_mode`).Scan(&n); err != nil || n != 0 {
					t.Fatalf("voice_mode rows = %d, want 0 (%v)", n, err)
				}
				// The schema checks the switch like the other flags.
				if _, err := db.ExecContext(ctx, `INSERT INTO voice_mode(id, enabled) VALUES (1, 2)`); err == nil {
					t.Fatal("enabled = 2 must be rejected by the schema")
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
