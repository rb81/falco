// This file tests the version 56 step: a fresh database has the chat deletion
// job tables, and an item's state must be one of the known values.
package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeletionTablesExist(t *testing.T) {
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id := strings.Repeat("a", 32)
	if _, err := db.Exec(`INSERT INTO deletion_jobs(id, created_at) VALUES(?, 'now')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO deletion_items(job_id, conversation_id, state) VALUES(?, 'c', 'pending')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO deletion_items(job_id, conversation_id, state) VALUES(?, 'd', 'bogus')`, id); err == nil {
		t.Fatal("unknown state accepted")
	}
}
