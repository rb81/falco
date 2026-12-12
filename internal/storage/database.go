// Package storage opens Falco's SQLite database and applies its schema migrations.
package storage

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// Open configures each connection and applies all supported migrations.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("database path is empty")
	}
	var dsn string
	if path == ":memory:" {
		dsn = "file::memory:"
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("resolve database path: %w", err)
		}
		dsn = (&url.URL{Scheme: "file", Path: absolute}).String()
	}
	// SQLite PRAGMAs are connection-local, so set them when each connection opens.
	dsn += "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := Migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// DatabasePath returns SQLite's main file path, or an empty string for memory.
func DatabasePath(ctx context.Context, db *sql.DB) (string, error) {
	var path string
	if err := db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil {
		return "", fmt.Errorf("read database identity: %w", err)
	}
	return path, nil
}

// Migrate advances an existing SQLite database atomically without owning it.
// Callers supplying their own database must configure its connection settings.
func Migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version < 0 || version > 9 {
		return fmt.Errorf("unsupported schema version %d", version)
	}
	if version == 1 {
		legacySkills, err := tableMatches(ctx, tx, legacySkillsVersion)
		if err != nil {
			return err
		}
		if legacySkills {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master
			WHERE name IN ('results', 'result_chunks', 'workers', 'worker_guidance',
				'conversations', 'inbox_messages', 'conversation_runs', 'conversation_turns')`).Scan(&count); err != nil {
				return fmt.Errorf("identify legacy skills database: %w", err)
			}
			if count == 0 {
				version = 0
			} else {
				var results int
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'results'`).Scan(&results); err != nil {
					return fmt.Errorf("identify shared database: %w", err)
				}
				if results != 1 {
					return fmt.Errorf("incomplete version 1 shared schema")
				}
			}
		}
	}
	if version < 1 {
		if _, err := tx.ExecContext(ctx, resultsSchema); err != nil {
			return fmt.Errorf("create results schema: %w", err)
		}
	}
	if version < 2 {
		if _, err := tx.ExecContext(ctx, workersSchema); err != nil {
			return fmt.Errorf("create workers schema: %w", err)
		}
	}
	if version < 3 {
		if _, err := tx.ExecContext(ctx, inboxSchema); err != nil {
			return fmt.Errorf("create inbox schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 3"); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	}
	if version < 4 {
		if _, err := tx.ExecContext(ctx, conversationSchema); err != nil {
			return fmt.Errorf("create conversation schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 4"); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	}
	if version < 5 {
		if err := installAuxiliarySchemas(ctx, tx, false); err != nil {
			return fmt.Errorf("migrate auth and skills schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 5"); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	} else if err := installAuxiliarySchemas(ctx, tx, true); err != nil {
		return fmt.Errorf("validate auth and skills schema: %w", err)
	}
	if version < 6 {
		if _, err := tx.ExecContext(ctx, conversationSearchSchema); err != nil {
			return fmt.Errorf("create conversation search index: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 6"); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	}
	if version < 7 {
		if err := installTableGroup(ctx, tx, instructionsTables, false); err != nil {
			return fmt.Errorf("create instructions schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 7"); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	} else if err := installTableGroup(ctx, tx, instructionsTables, true); err != nil {
		return fmt.Errorf("validate instructions schema: %w", err)
	}
	if version < 8 {
		if err := installTableGroup(ctx, tx, handoffTables, false); err != nil {
			return fmt.Errorf("create worker handoff schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `CREATE INDEX worker_handoffs_pending ON worker_handoffs(inbox_id, id)`); err != nil {
			return fmt.Errorf("create worker handoff index: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 8"); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	} else if err := installTableGroup(ctx, tx, handoffTables, true); err != nil {
		return fmt.Errorf("validate worker handoff schema: %w", err)
	}
	if version < 9 {
		hasCallID, err := conversationToolCallIDColumn(ctx, tx)
		if err != nil {
			return err
		}
		if !hasCallID {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE conversation_turns
				ADD COLUMN tool_call_id TEXT NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("add conversation tool-call IDs: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 9"); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	} else {
		hasCallID, err := conversationToolCallIDColumn(ctx, tx)
		if err != nil {
			return err
		}
		if !hasCallID {
			return fmt.Errorf("version 9 schema is missing conversation tool-call IDs")
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration: %w", err)
	}
	return nil
}

// conversationToolCallIDColumn validates the full tool-call ID column contract when present.
func conversationToolCallIDColumn(ctx context.Context, tx *sql.Tx) (bool, error) {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info(conversation_turns)")
	if err != nil {
		return false, fmt.Errorf("inspect conversation turn columns: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var index, notNull, primaryKey int
		var name, dataType string
		var defaultValue sql.NullString
		if err := rows.Scan(&index, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, fmt.Errorf("read conversation turn columns: %w", err)
		}
		if name == "tool_call_id" {
			if !strings.EqualFold(dataType, "TEXT") || notNull != 1 || primaryKey != 0 ||
				!defaultValue.Valid || strings.TrimSpace(defaultValue.String) != "''" {
				return false, fmt.Errorf("incompatible conversation tool-call ID column")
			}
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("iterate conversation turn columns: %w", err)
	}
	return false, nil
}

var handoffTables = []auxiliaryTable{
	{"worker_origins", `CREATE TABLE worker_origins (
 worker_id TEXT PRIMARY KEY REFERENCES workers(id),
 conversation_id TEXT NOT NULL REFERENCES conversations(id)
)`},
	{"worker_handoffs", `CREATE TABLE worker_handoffs (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 worker_id TEXT NOT NULL UNIQUE REFERENCES worker_origins(worker_id),
 content TEXT NOT NULL,
 created_at TEXT NOT NULL,
 inbox_id INTEGER UNIQUE REFERENCES inbox_messages(id)
)`},
}

const resultsSchema = `
CREATE TABLE results (
 id TEXT PRIMARY KEY, task_id TEXT NOT NULL, tool TEXT NOT NULL,
 created_at TEXT NOT NULL, bytes INTEGER NOT NULL, chunk_count INTEGER NOT NULL,
 incomplete INTEGER NOT NULL, truncated INTEGER NOT NULL
);
CREATE TABLE result_chunks (
 id INTEGER PRIMARY KEY, result_id TEXT NOT NULL REFERENCES results(id) ON DELETE CASCADE,
 number INTEGER NOT NULL, content TEXT NOT NULL, UNIQUE(result_id, number)
);
CREATE VIRTUAL TABLE result_chunks_fts USING fts5(content, content='result_chunks', content_rowid='id');
CREATE TRIGGER result_chunks_insert AFTER INSERT ON result_chunks BEGIN
 INSERT INTO result_chunks_fts(rowid, content) VALUES (new.id, new.content);
END;
CREATE TRIGGER result_chunks_delete AFTER DELETE ON result_chunks BEGIN
 INSERT INTO result_chunks_fts(result_chunks_fts, rowid, content) VALUES ('delete', old.id, old.content);
END;`

const workersSchema = `
CREATE TABLE workers (
 queue_order INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
 goal TEXT NOT NULL, instructions TEXT NOT NULL,
 model TEXT NOT NULL, tools TEXT NOT NULL, max_tool_calls INTEGER NOT NULL,
 max_seconds INTEGER NOT NULL, status TEXT NOT NULL CHECK(status IN
 ('queued', 'running', 'completed', 'stopped', 'limit_reached', 'failed')),
 stop_requested INTEGER NOT NULL DEFAULT 0,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 summary TEXT NOT NULL DEFAULT '', result_id TEXT REFERENCES results(id),
 error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX workers_queue ON workers(status, queue_order);
CREATE TABLE worker_events (
 id INTEGER PRIMARY KEY AUTOINCREMENT, worker_id TEXT NOT NULL REFERENCES workers(id),
 created_at TEXT NOT NULL, status TEXT NOT NULL, detail TEXT NOT NULL
);
CREATE INDEX worker_events_worker ON worker_events(worker_id, id);
CREATE TABLE worker_guidance (
 id INTEGER PRIMARY KEY AUTOINCREMENT, worker_id TEXT NOT NULL REFERENCES workers(id),
 content TEXT NOT NULL, created_at TEXT NOT NULL, delivered INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX worker_guidance_pending ON worker_guidance(worker_id, delivered, id);`

const inboxSchema = `
CREATE TABLE conversations (
 id TEXT PRIMARY KEY, created_at TEXT NOT NULL
);
CREATE TABLE inbox_messages (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 worker_id TEXT REFERENCES workers(id),
 conversation_id TEXT REFERENCES conversations(id),
 content TEXT NOT NULL, created_at TEXT NOT NULL,
 delivered INTEGER NOT NULL DEFAULT 0 CHECK(delivered IN (0, 1)),
 CHECK((worker_id IS NOT NULL) != (conversation_id IS NOT NULL))
);
CREATE INDEX inbox_worker ON inbox_messages(worker_id, delivered, id);
CREATE INDEX inbox_conversation ON inbox_messages(conversation_id, delivered, id);
INSERT INTO inbox_messages(id, worker_id, content, created_at, delivered)
 SELECT id, worker_id, content, created_at, delivered FROM worker_guidance ORDER BY id;
DROP TABLE worker_guidance;`

const conversationSchema = `
CREATE TABLE conversation_runs (
 conversation_id TEXT PRIMARY KEY REFERENCES conversations(id),
 state TEXT NOT NULL CHECK(state IN ('idle', 'running', 'uncertain')),
 outcome TEXT NOT NULL DEFAULT '',
 owner TEXT NOT NULL DEFAULT '',
 pending_call INTEGER REFERENCES conversation_turns(id)
);
CREATE TABLE conversation_turns (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 conversation_id TEXT NOT NULL REFERENCES conversations(id),
 kind TEXT NOT NULL CHECK(kind IN ('user', 'assistant', 'call', 'tool', 'review')),
 content TEXT NOT NULL, name TEXT NOT NULL DEFAULT '',
 inbox_id INTEGER UNIQUE REFERENCES inbox_messages(id),
 created_at TEXT NOT NULL
);
CREATE INDEX conversation_turns_order ON conversation_turns(conversation_id, id);`

const conversationSearchSchema = `
CREATE VIRTUAL TABLE conversation_turns_fts USING fts5(content, content='conversation_turns', content_rowid='id');
CREATE TRIGGER conversation_turns_search_insert AFTER INSERT ON conversation_turns BEGIN
 INSERT INTO conversation_turns_fts(rowid, content) VALUES (new.id, new.content);
END;
CREATE TRIGGER conversation_turns_search_delete AFTER DELETE ON conversation_turns BEGIN
 INSERT INTO conversation_turns_fts(conversation_turns_fts, rowid, content) VALUES ('delete', old.id, old.content);
END;
CREATE TRIGGER conversation_turns_search_update AFTER UPDATE ON conversation_turns BEGIN
 INSERT INTO conversation_turns_fts(conversation_turns_fts, rowid, content) VALUES ('delete', old.id, old.content);
 INSERT INTO conversation_turns_fts(rowid, content) VALUES (new.id, new.content);
END;
INSERT INTO conversation_turns_fts(conversation_turns_fts) VALUES ('rebuild');`
