//go:build !linux

// These tests check that unsupported platforms refuse secret key operations.
package secrets

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// TestUnsupportedPlatform checks that both entry points fail before database access.
func TestUnsupportedPlatform(t *testing.T) {
	db := new(sql.DB)
	if _, err := Initialize(context.Background(), db, "key"); !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatalf("initialize: %v", err)
	}
	if _, err := Open(context.Background(), db, "key"); !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatalf("open: %v", err)
	}
}
