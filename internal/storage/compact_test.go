// This file tests that deleted text does not stay in the database file: rows
// are zeroed when deleted (secure_delete) and Compact drops the free pages.
package storage

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeletedTextLeavesTheFile(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	secret := "needle-" + strings.Repeat("x", 40)
	if _, err := db.Exec(`CREATE TABLE scratch(body TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO scratch VALUES (?)`, secret); err != nil {
		t.Fatal(err)
	}
	has := func() bool {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Contains(b, []byte(secret))
	}
	if !has() {
		t.Fatal("test setup: text should be in the file before deleting")
	}
	if _, err := db.Exec(`DELETE FROM scratch`); err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Fatal("deleted text left in the file")
	}
	if err := Compact(ctx, db); err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Fatal("deleted text left after compact")
	}
}
