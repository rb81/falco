// These tests cover adoption and rollback of legacy authentication and skills tables.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// legacyAuxiliarySchema reproduces the tables created by the original stores.
const legacyAuxiliarySchema = `
CREATE TABLE IF NOT EXISTS auth_admin (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 password_hash TEXT NOT NULL CHECK(typeof(password_hash) = 'text')
);
CREATE TABLE IF NOT EXISTS auth_sessions (
 token_digest BLOB PRIMARY KEY NOT NULL CHECK(typeof(token_digest) = 'blob' AND length(token_digest) = 32),
 expires_at INTEGER NOT NULL CHECK(typeof(expires_at) = 'integer')
);
CREATE TABLE IF NOT EXISTS skills_schema (
 id INTEGER PRIMARY KEY CHECK(id = 1), version INTEGER NOT NULL);
INSERT INTO skills_schema VALUES(1, 1);
CREATE TABLE IF NOT EXISTS skills_core (
 id TEXT PRIMARY KEY NOT NULL CHECK(length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
 version TEXT NOT NULL CHECK(length(CAST(version AS BLOB)) BETWEEN 1 AND 128),
 text TEXT NOT NULL CHECK(length(CAST(text AS BLOB)) BETWEEN 1 AND 65536)
);
CREATE TABLE IF NOT EXISTS skills_preferences (
 skill_id TEXT PRIMARY KEY NOT NULL REFERENCES skills_core(id),
 text TEXT NOT NULL CHECK(length(CAST(text AS BLOB)) <= 16384)
);
INSERT INTO auth_admin VALUES(1, 'stored hash');
INSERT INTO auth_sessions VALUES(zeroblob(32), 2000000000);
INSERT INTO skills_core VALUES('example', '1', 'core');
INSERT INTO skills_preferences VALUES('example', 'preference');`

// TestAdoptLegacyTables preserves both stores for standalone and shared histories.
func TestAdoptLegacyTables(t *testing.T) {
	for _, test := range []struct {
		name   string
		prefix string
	}{
		{"standalone-zero", ""},
		{"standalone-one", "PRAGMA user_version=1;"},
		{"shared-one", resultsSchema + "PRAGMA user_version=1;"},
		{"shared-four", resultsSchema + workersSchema + inboxSchema + conversationSchema + "PRAGMA user_version=4;"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.db")
			old, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := old.Exec(test.prefix + legacyAuxiliarySchema); err != nil {
				t.Fatal(err)
			}
			old.Close()
			for range 2 {
				db, err := Open(context.Background(), path)
				if err != nil {
					t.Fatal(err)
				}
				var hash, core, pref string
				var sessions, version int
				err = db.QueryRow(`SELECT a.password_hash, c.text, p.text,
					(SELECT count(*) FROM auth_sessions WHERE token_digest = zeroblob(32) AND expires_at = 2000000000)
					FROM auth_admin a JOIN skills_core c JOIN skills_preferences p ON p.skill_id = c.id`).Scan(&hash, &core, &pref, &sessions)
				if err != nil || hash != "stored hash" || core != "core" || pref != "preference" || sessions != 1 {
					t.Fatalf("legacy data: %q %q %q %d, %v", hash, core, pref, sessions, err)
				}
				if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != CurrentSchemaVersion {
					t.Fatalf("version: %d, %v", version, err)
				}
				db.Close()
			}
		})
	}
}

// TestRejectAuxiliarySchemas verifies unsafe and failed upgrades leave no changes.
func TestRejectAuxiliarySchemas(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup string
	}{
		{"future-shared", "PRAGMA user_version=11; CREATE TABLE unrelated(value TEXT);"},
		{"future-skills", legacyAuxiliarySchema + "UPDATE skills_schema SET version=2;"},
		{"partial-skills", legacyAuxiliarySchema + "DROP TABLE skills_preferences;"},
		{"partial-auth", legacyAuxiliarySchema + "DROP TABLE auth_sessions;"},
		{"weakened-auth", "CREATE TABLE auth_admin(id INTEGER PRIMARY KEY, password_hash TEXT);"},
		{"weakened-skills", "CREATE TABLE skills_core(id TEXT PRIMARY KEY, version TEXT, text TEXT);"},
		{"version-four-weakened-auth", "PRAGMA user_version=4; CREATE TABLE auth_admin(id INTEGER PRIMARY KEY, password_hash TEXT);"},
		{"version-four-rollback", resultsSchema + workersSchema + inboxSchema + conversationSchema +
			"INSERT INTO conversations VALUES('existing', 'date'); CREATE TABLE skills_core(id TEXT); PRAGMA user_version=4;"},
		{"version-four-legacy-rollback", resultsSchema + workersSchema + inboxSchema + conversationSchema +
			legacyAuxiliarySchema + "INSERT INTO skills_preferences VALUES('missing', 'orphan'); PRAGMA user_version=4;"},
		{"version-one-incomplete-shared", legacyAuxiliarySchema + "CREATE TABLE conversation_runs(id TEXT); PRAGMA user_version=1;"},
		{"bad-reference", legacyAuxiliarySchema + "INSERT INTO skills_preferences VALUES('missing', 'orphan');"},
		{"later-migration-failure", legacyAuxiliarySchema + "CREATE TABLE results(id TEXT);"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legacy.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}

			defer db.Close()
			if _, err := db.Exec(test.setup); err != nil {
				t.Fatal(err)
			}
			var before, after string
			if err := db.QueryRow(`SELECT group_concat(type || ':' || name || ':' || coalesce(sql, ''), '|') FROM
				(SELECT type, name, sql FROM sqlite_master ORDER BY type, name)`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			var versionBefore, versionAfter int
			db.QueryRow("PRAGMA user_version").Scan(&versionBefore)
			if opened, err := Open(context.Background(), path); err == nil {
				opened.Close()
				t.Fatal("incompatible database accepted")
			}
			if err := db.QueryRow(`SELECT group_concat(type || ':' || name || ':' || coalesce(sql, ''), '|') FROM
				(SELECT type, name, sql FROM sqlite_master ORDER BY type, name)`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			db.QueryRow("PRAGMA user_version").Scan(&versionAfter)
			if before != after || versionBefore != versionAfter {
				t.Fatal("failed upgrade changed schema or version")
			}
			switch test.name {
			case "later-migration-failure":
				var pref string
				if err := db.QueryRow(`SELECT text FROM skills_preferences`).Scan(&pref); err != nil || pref != "preference" {
					t.Fatalf("failed upgrade changed records: %q, %v", pref, err)
				}
			case "version-four-rollback":
				var count int
				if err := db.QueryRow(`SELECT count(*) FROM conversations WHERE id='existing'`).Scan(&count); err != nil || count != 1 {
					t.Fatalf("failed upgrade changed conversation: %d, %v", count, err)
				}
			case "version-four-legacy-rollback":
				var hash, preference string
				var sessions, preferences int
				err := db.QueryRow(`SELECT a.password_hash, p.text,
					(SELECT count(*) FROM auth_sessions),
					(SELECT count(*) FROM skills_preferences)
					FROM auth_admin a JOIN skills_preferences p ON p.skill_id='example'`).Scan(&hash, &preference, &sessions, &preferences)
				if err != nil || hash != "stored hash" || preference != "preference" || sessions != 1 || preferences != 2 {
					t.Fatalf("failed upgrade changed legacy records: %q %q %d %d, %v", hash, preference, sessions, preferences, err)
				}
			}
		})
	}
}

// TestVersionFourAddsMissingTables verifies one upgrade and a read-only reopen.
func TestVersionFourAddsMissingTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "version-four.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(resultsSchema + workersSchema + inboxSchema + conversationSchema + `
		INSERT INTO conversations VALUES('existing', 'date');
		PRAGMA user_version=4;`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO auth_admin VALUES(1, 'hash');
		INSERT INTO skills_core VALUES('example', '1', 'core');`); err != nil {
		t.Fatal(err)
	}
	var count, version, schemaVersion int
	if err := db.QueryRow(`SELECT count(*) FROM conversations WHERE id='existing'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("existing conversation: %d, %v", count, err)
	}
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("upgraded version: %d, %v", version, err)
	}
	if err := db.QueryRow(`PRAGMA schema_version`).Scan(&schemaVersion); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var reopenedVersion int
	if err := db.QueryRow(`PRAGMA schema_version`).Scan(&reopenedVersion); err != nil || reopenedVersion != schemaVersion {
		t.Fatalf("reopen changed schema: %d -> %d, %v", schemaVersion, reopenedVersion, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM auth_admin a JOIN skills_core c
		WHERE a.password_hash='hash' AND c.text='core'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("reopen changed records: %d, %v", count, err)
	}
}

// TestVersionSevenRejectsMissingTables ensures reopening cannot silently recreate missing tables.
func TestVersionSevenRejectsMissingTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "version-seven.db")
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE auth_sessions`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err := Open(context.Background(), path); err == nil {
		db.Close()
		t.Fatal("incomplete current schema accepted")
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var version, count int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("version changed: %d, %v", version, err)
	}
	if err := raw.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='auth_sessions'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("missing table was recreated: %d, %v", count, err)
	}
}
