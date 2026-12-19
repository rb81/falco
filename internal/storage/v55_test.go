// Tests for schema v55: the inbox system flag exists and defaults to 0.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV55InboxSystemColumn checks the column is present and defaults to 0.
func TestV55InboxSystemColumn(t *testing.T) {
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('inbox_messages') WHERE name='system' AND dflt_value='0'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("system column: %d %v", n, err)
	}
}
