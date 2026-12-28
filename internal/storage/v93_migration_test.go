// This test checks the Back Office provenance backfill and its independence
// from the lifetime of the origin chat.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV93AutomatedSourceBackfill preserves known provenance after origin deletion.
func TestV93AutomatedSourceBackfill(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`ALTER TABLE conversations DROP COLUMN automated_source`,
		`INSERT INTO conversations(id,created_at) VALUES ('origin','now'), ('normal','now')`,
		`INSERT INTO conversations(id,created_at,origin_chat_id) VALUES ('automated','now','origin')`,
		`PRAGMA user_version=92`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM conversations WHERE id='origin'`); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"automated": "back_office", "normal": ""} {
		var got string
		if err := db.QueryRow(`SELECT automated_source FROM conversations WHERE id=? AND origin_chat_id IS NULL`, id).Scan(&got); err != nil || got != want {
			t.Errorf("%s provenance = %q, want %q (%v)", id, got, want, err)
		}
	}
}
