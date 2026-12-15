// This file tests the upgrade of databases made before the calendar adapter
// existed: their plugins table must be rebuilt without losing rows.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// TestPluginsTableUpgradeKeepsRows downgrades a fresh database to the old
// plugins definition, reopens it and checks the data survived and the new
// adapter is accepted.
func TestPluginsTableUpgradeKeepsRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('mcp', '1.0.0', 'mcp', CAST(? AS BLOB), 'src', '{}', 1, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('exa', 'mcp', '1.0.0', 'Exa', 1, 0, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var current string
	for _, tbl := range applicationTables {
		if tbl.name == "plugins" {
			current = tbl.sql
		}
	}
	legacy := strings.Replace(current, currentAdapterCheck, legacyAdapterCheck, 1)
	if legacy == current {
		t.Fatal("test could not build the legacy definition")
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TEMP TABLE b AS SELECT * FROM plugins`, `DROP TABLE plugins`, legacy,
		`INSERT INTO plugins SELECT * FROM b`, `DROP TABLE b`, `DROP TABLE instance_access`, `PRAGMA user_version = 13`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('c', '1.0.0', 'calendar', CAST('` + digest + `' AS BLOB), 's', '{}', 1, 'now')`); err == nil {
		t.Fatal("legacy table should reject the calendar adapter")
	}
	_ = raw.Close()

	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM plugins`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("plugin rows after upgrade: %d, %v", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM plugin_instances`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("instance rows after upgrade: %d, %v", n, err)
	}
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('c', '1.0.0', 'calendar', CAST(? AS BLOB), 's', '{}', 1, 'now')`, digest); err != nil {
		t.Fatalf("calendar adapter rejected after upgrade: %v", err)
	}
	if _, err := db.Exec(`UPDATE plugins SET source = 'x'`); err == nil {
		t.Fatal("immutability trigger missing after upgrade")
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign key violations after upgrade")
	}
}

// TestPluginsTableUpgradeAddsChannelAdapter downgrades a version 18 database
// (calendar adapter, no channel tables) and checks the upgrade keeps its rows
// and accepts the channel adapter.
func TestPluginsTableUpgradeAddsChannelAdapter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v18.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('cal', '1.0.0', 'calendar', CAST(? AS BLOB), 'src', '{}', 0, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('c1', 'cal', '1.0.0', 'C', 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	var current string
	for _, tbl := range applicationTables {
		if tbl.name == "plugins" {
			current = tbl.sql
		}
	}
	old := strings.Replace(current, currentAdapterCheck, calendarAdapterCheck, 1)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TEMP TABLE b AS SELECT * FROM plugins`, `DROP TABLE plugins`, old,
		`INSERT INTO plugins SELECT * FROM b`, `DROP TABLE b`,
		`DROP TABLE people`, `DROP TABLE channel_messages`, `DROP TABLE timers`, `PRAGMA user_version = 18`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = raw.Close()
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_instances`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("instance rows after upgrade: %d, %v", n, err)
	}
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('m', '1.0.0', 'channel', CAST(? AS BLOB), 's', '{}', 0, 'now')`, digest); err != nil {
		t.Fatalf("channel adapter rejected after upgrade: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM people`).Scan(&n); err != nil {
		t.Fatalf("people table missing: %v", err)
	}
}

// TestUpgradeToV20 checks that a version 19 database keeps its roles and
// messages and gains the guardian role, quarantine states and cursors.
func TestUpgradeToV20(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 32)
	for _, q := range []string{
		`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		 VALUES ('inf', '1.0.0', 'inference', CAST('` + digest + `' AS BLOB), 's', '{}', 0, 'now')`,
		`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		 approved_digest, created_at, updated_at) VALUES ('i1', 'inf', '1.0.0', 'I', 1, 1, '{}', CAST('` + digest + `' AS BLOB), 'now', 'now')`,
		`INSERT INTO model_roles(role, instance_id, model, stream, options_json, updated_at) VALUES ('worker', 'i1', 'm', 1, '{}', 'now')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = db.Close()

	var current string
	for _, tbl := range applicationTables {
		if tbl.name == "model_roles" {
			current = tbl.sql
		}
	}
	old := strings.Replace(current, "'orchestrator', 'worker', 'guardian'", "'orchestrator', 'worker'", 1)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE channel_cursors`,
		`CREATE TEMP TABLE b AS SELECT * FROM model_roles`, `DROP TABLE model_roles`, old,
		`INSERT INTO model_roles SELECT * FROM b`, `DROP TABLE b`,
		`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json,
		 thread_id, provider_ref, idempotency_key, detail, created_at, updated_at)
		 VALUES ('p', 'i', 'out', 'sent', '[]', 's', 'b', '[]', '', '', 'k', '', 'now', 'now')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 19`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM model_roles WHERE role = 'worker'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("role lost in upgrade: %d, %v", n, err)
	}
	if _, err := db.Exec(`INSERT INTO model_roles(role, instance_id, model, stream, options_json, updated_at) VALUES ('guardian', 'i1', 'm', 1, '{}', 'now')`); err != nil {
		t.Fatalf("guardian role rejected: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM channel_messages WHERE status = 'sent'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("message lost in upgrade: %d, %v", n, err)
	}
	if _, err := db.Exec(`UPDATE channel_messages SET status = 'quarantined', verdict = 'malicious'`); err != nil {
		t.Fatalf("quarantine state rejected: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM channel_cursors`).Scan(&n); err != nil {
		t.Fatalf("cursor table missing: %v", err)
	}
}

// TestUpgradeToV22 checks that the flat contact list becomes people with
// details: duplicates across plugins merge, the strongest status wins, and
// the old table is gone.
func TestUpgradeToV22(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE contact_changes`, `DROP TABLE contact_details`, `DROP TABLE people`,
		`CREATE TABLE contacts (id INTEGER PRIMARY KEY AUTOINCREMENT, plugin_id TEXT NOT NULL, instance_id TEXT NOT NULL,
 identifier_type TEXT NOT NULL, identifier TEXT NOT NULL, name TEXT NOT NULL, status TEXT NOT NULL,
 is_approver INTEGER NOT NULL DEFAULT 0, source TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 UNIQUE(plugin_id, identifier_type, identifier))`,
		`INSERT INTO contacts(plugin_id, instance_id, identifier_type, identifier, name, status, is_approver, source, created_at, updated_at) VALUES
 ('a', 'i1', 'email', 'ann@example.com', 'Ann', 'pending', 0, 'inbound', 't', 't'),
 ('b', 'i2', 'email', 'ann@example.com', '', 'approved', 1, 'user', 't', 't'),
 ('a', 'i1', 'email', 'bob@example.com', '', 'blocked', 0, 'inbound', 't', 't')`,
		`PRAGMA user_version = 21`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = db.Close()
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	defer db.Close()
	var people, details int
	var annStatus, annPlugins, bobName string
	var annApprover int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM people), (SELECT count(*) FROM contact_details)`).Scan(&people, &details); err != nil || people != 2 || details != 2 {
		t.Fatalf("rows: %d people, %d details, %v", people, details, err)
	}
	if err := db.QueryRow(`SELECT status, is_approver, plugin_ids_json FROM contact_details WHERE identifier = 'ann@example.com'`).Scan(&annStatus, &annApprover, &annPlugins); err != nil ||
		annStatus != "approved" || annApprover != 1 || annPlugins != `["a","b"]` {
		t.Fatalf("ann: %s %d %s %v", annStatus, annApprover, annPlugins, err)
	}
	if err := db.QueryRow(`SELECT p.name FROM people p JOIN contact_details d ON d.person_id = p.id WHERE d.identifier = 'bob@example.com'`).Scan(&bobName); err != nil || bobName != "bob@example.com" {
		t.Fatalf("bob: %q %v", bobName, err)
	}
	if _, err := db.Exec(`SELECT 1 FROM contacts`); err == nil {
		t.Fatal("old contacts table still exists")
	}
}

// TestPluginsTableUpgradeAddsVoiceAdapter downgrades a version 24 database
// (channel adapter, no voice preferences) and checks the upgrade keeps its
// rows, accepts the voice adapter and creates the preferences table.
func TestPluginsTableUpgradeAddsVoiceAdapter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v24.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('m', '1.0.0', 'channel', CAST(? AS BLOB), 'src', '{}', 0, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('c1', 'm', '1.0.0', 'C', 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	var current string
	for _, tbl := range applicationTables {
		if tbl.name == "plugins" {
			current = tbl.sql
		}
	}
	old := strings.Replace(current, currentAdapterCheck, channelAdapterCheck, 1)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TEMP TABLE b AS SELECT * FROM plugins`, `DROP TABLE plugins`, old,
		`INSERT INTO plugins SELECT * FROM b`, `DROP TABLE b`, `DROP TABLE voice_prefs`, `PRAGMA user_version = 24`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = raw.Close()
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_instances`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("instance rows after upgrade: %d, %v", n, err)
	}
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('v', '1.0.0', 'voice', CAST(? AS BLOB), 's', '{}', 0, 'now')`, digest); err != nil {
		t.Fatalf("voice adapter rejected after upgrade: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO voice_prefs(id) VALUES (1)`); err != nil {
		t.Fatalf("voice_prefs missing: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO voice_prefs(id, speed) VALUES (2, 1)`); err == nil {
		t.Fatal("voice_prefs must allow one row only")
	}
}
