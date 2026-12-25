// This file takes the consistent database snapshot a backup is built from.
package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Snapshot writes a consistent copy of the open database to destPath using
// SQLite's VACUUM INTO: the copy is read inside a single transaction, so the
// app keeps running while the snapshot is taken. destPath must not exist yet:
// Snapshot checks first, because VACUUM INTO refuses an existing valid
// database but silently overwrites a near-empty file, which SQLite treats as
// an empty database. The statement cannot run inside an open transaction, so
// callers pass a bare *sql.DB.
func Snapshot(ctx context.Context, db *sql.DB, destPath string) error {
	if db == nil || destPath == "" {
		return fmt.Errorf("%w: database and destination path are required", ErrInvalid)
	}
	if strings.ContainsRune(destPath, 0) {
		return fmt.Errorf("%w: destination path contains a NUL byte", ErrInvalid)
	}
	if _, err := os.Stat(destPath); err == nil {
		return fmt.Errorf("%w: snapshot destination %s already exists", ErrInvalid, destPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup: stat snapshot destination: %w", err)
	}
	// The path is server-generated, not user input; quoting it as a literal
	// keeps the statement driver-independent.
	quoted := "'" + strings.ReplaceAll(destPath, "'", "''") + "'"
	if _, err := db.ExecContext(ctx, "VACUUM INTO "+quoted); err != nil {
		return fmt.Errorf("backup: snapshot: %w", err)
	}
	return nil
}
