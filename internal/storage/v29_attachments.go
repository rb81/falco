// This file adds the version 29 schema: files a user attaches to a chat
// message (images, and PDFs whose text is stored as a result).
package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// attachmentsTable is the one definition of the attachments table. kind says
// how the file is used: an image keeps its bytes here, a PDF keeps only the
// id of the result that holds its extracted text. inbox_id is empty until
// the message the file belongs to is sent. The size and kind rules repeat
// what the attachments package enforces in Go.
var attachmentsTable = auxiliaryTable{"attachments", `CREATE TABLE attachments (
 id TEXT PRIMARY KEY CHECK(length(id) BETWEEN 1 AND 64),
 conversation_id TEXT NOT NULL,
 inbox_id INTEGER,
 name TEXT NOT NULL CHECK(length(CAST(name AS BLOB)) <= 255),
 kind TEXT NOT NULL CHECK(kind IN ('image', 'pdf')),
 mime TEXT NOT NULL,
 size INTEGER NOT NULL CHECK(size >= 1),
 sha256 TEXT NOT NULL CHECK(length(sha256) = 64),
 pages INTEGER NOT NULL DEFAULT 0,
 result_id TEXT NOT NULL DEFAULT '',
 data BLOB,
 created_at TEXT NOT NULL,
 CHECK((kind = 'image' AND typeof(data) = 'blob' AND length(data) = size) OR (kind = 'pdf' AND data IS NULL))
)`}

// workerAttachmentsTable lists the attached files the agent handed to a
// worker. The file ID has no foreign key: a file removed with its
// conversation simply stops resolving.
var workerAttachmentsTable = auxiliaryTable{"worker_attachments", `CREATE TABLE worker_attachments (
 worker_id TEXT NOT NULL REFERENCES workers(id) ON DELETE CASCADE,
 attachment_id TEXT NOT NULL CHECK(length(attachment_id) BETWEEN 1 AND 64),
 PRIMARY KEY (worker_id, attachment_id)
)`}

// migrateV29 adds the attachment tables and their indexes. Existing data is not
// touched, and the step can be repeated safely.
func migrateV29(ctx context.Context, tx *sql.Tx, version int) error {
	if err := installTableGroup(ctx, tx, []auxiliaryTable{attachmentsTable, workerAttachmentsTable}, version >= 29); err != nil {
		return fmt.Errorf("migrate to version 29: %w", err)
	}
	if version >= 29 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS attachments_conversation ON attachments(conversation_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS attachments_inbox ON attachments(inbox_id)`,
		"PRAGMA user_version = 29",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 29: %w", err)
		}
	}
	return nil
}
