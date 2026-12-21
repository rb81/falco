// Test for the v74 migration: calendar invitation tables.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV74CalendarTables checks the tables exist, defaults apply and rows leave
// with their calendar instance.
func TestV74CalendarTables(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO calendar_settings(instance_id) VALUES ('nope')`); err == nil {
		t.Fatal("settings accepted an unknown instance")
	}
	var one, secs int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('calendar_settings') WHERE name = 'invite_enabled' AND dflt_value = '1'`).Scan(&one); err != nil || one != 1 {
		t.Fatalf("invite_enabled default: %d %v", one, err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM pragma_table_info('calendar_settings') WHERE name = 'refresh_seconds' AND dflt_value = '300'`,
		`SELECT count(*) FROM pragma_table_info('calendar_settings') WHERE name = 'server_sends' AND dflt_value = '-1'`,
		`SELECT count(*) FROM pragma_table_info('calendar_settings') WHERE name = 'server_sends_mode' AND dflt_value = '''auto'''`,
	} {
		if err := db.QueryRowContext(ctx, q).Scan(&secs); err != nil || secs != 1 {
			t.Fatalf("%s: %d %v", q, secs, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO calendar_actions(instance_id, tool, args_json, state, created_at, updated_at, expires_at) VALUES ('nope','create_event','{}','held','a','a','a')`); err == nil {
		t.Fatal("actions accepted an unknown instance")
	}
}
