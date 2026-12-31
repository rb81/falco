// Package storage opens Falco's SQLite database and applies its schema migrations.
package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// CurrentSchemaVersion is the latest SQLite user_version managed by Migrate.
const CurrentSchemaVersion = 98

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
	// Transactions take the write lock when they begin: a transaction that reads
	// first and writes later fails at once with "database is locked" when another
	// handle (such as a background worker) writes in between, and busy_timeout
	// cannot help in that case.
	// secure_delete overwrites deleted content with zeros instead of leaving it in free pages.
	dsn += "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=secure_delete(1)&_txlock=immediate"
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

// Compact rewrites the database file so that free pages, which may still hold
// text from deleted data, are removed. It also empties the write-ahead log if
// one is used. It can take a while on a large database and blocks other
// writers meanwhile, so callers run it after a deletion, not on every change.
func Compact(ctx context.Context, db *sql.DB) error {
	// The checkpoint only applies in write-ahead mode; its failure is harmless.
	_, _ = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
		return fmt.Errorf("compact database: %w", err)
	}
	return nil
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
	if version < 0 || version > CurrentSchemaVersion {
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
	if err := upgradePluginsAdapters(ctx, tx, version); err != nil {
		return err
	}
	if err := upgradePluginsReadingAdapter(ctx, tx, version); err != nil {
		return err
	}
	if err := upgradeModelRoles(ctx, tx, version); err != nil {
		return err
	}
	if version < 10 {
		if err := installTableGroup(ctx, tx, applicationTables, false); err != nil {
			return fmt.Errorf("create application schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS worker_call_logs_worker ON worker_call_logs(worker_id, id)`); err != nil {
			return fmt.Errorf("create worker call log index: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 10"); err != nil {
			return fmt.Errorf("set schema version: %w", err)
		}
	} else if err := installTableGroup(ctx, tx, applicationTables, true); err != nil {
		return fmt.Errorf("validate application schema: %w", err)
	}
	if err := migrateV11(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV12(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV13(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV14(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV15(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV16(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV17(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV18(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV19(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV20(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV21(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV22(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV23(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV24(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV25(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV26(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV27(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV28(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV29(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV30(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV31(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV32(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV33(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV34(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV35(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV36(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV37(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV38(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV39(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV40(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV41(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV42(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV43(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV44(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV45(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV46(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV47(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV48(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV49(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV50(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV51(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV52(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV53(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV54(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV55(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV56(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV57(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV58(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV59(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV60(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV61(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV62(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV63(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV64(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV65(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV66(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV67(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV68(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV69(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV70(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV71(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV72(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV73(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV74(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV75(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV76(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV77(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV78(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV79(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV80(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV81(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV82(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV83(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV84(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV85(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV86(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV87(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV88(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV89(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV90(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateReplyTrigger(ctx, tx, version, 91); err != nil {
		return err
	}
	if err := migrateV92(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV93(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV94(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV95(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV96(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV97(ctx, tx, version); err != nil {
		return err
	}
	if err := migrateV98(ctx, tx, version); err != nil {
		return err
	}
	// Plugin versions are immutable: their source and digest can never change or be removed.
	for _, ddl := range []string{
		`CREATE TRIGGER IF NOT EXISTS plugins_no_update BEFORE UPDATE ON plugins
		 BEGIN SELECT RAISE(ABORT, 'plugin versions are immutable'); END`,
		`CREATE TRIGGER IF NOT EXISTS plugins_no_delete BEFORE DELETE ON plugins
		 WHEN (SELECT count(*) FROM plugin_removal) = 0
		 BEGIN SELECT RAISE(ABORT, 'plugin versions are immutable'); END`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("create plugin immutability trigger: %w", err)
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

var applicationTables = []auxiliaryTable{
	{"plugins", `CREATE TABLE plugins (
 id TEXT NOT NULL,
 version TEXT NOT NULL,
 adapter TEXT NOT NULL CHECK(adapter IN ('inference', 'mcp', 'calendar', 'channel', 'voice', 'files', 'reading')),
 digest BLOB NOT NULL CHECK(typeof(digest) = 'blob' AND length(digest) = 32),
 source TEXT NOT NULL,
 metadata_json TEXT NOT NULL,
 built_in INTEGER NOT NULL CHECK(built_in IN (0, 1)),
 created_at TEXT NOT NULL,
 PRIMARY KEY(id, version)
)`},
	{"plugin_instances", `CREATE TABLE plugin_instances (
 id TEXT PRIMARY KEY,
 plugin_id TEXT NOT NULL,
 plugin_version TEXT NOT NULL,
 name TEXT NOT NULL,
 enabled INTEGER NOT NULL CHECK(enabled IN (0, 1)),
 deletable INTEGER NOT NULL CHECK(deletable IN (0, 1)),
 settings_json TEXT NOT NULL,
 approved_digest BLOB NOT NULL CHECK(typeof(approved_digest) = 'blob' AND length(approved_digest) = 32),
 approved_http_insecure INTEGER NOT NULL DEFAULT 0 CHECK(approved_http_insecure IN (0, 1)),
 approved_private_net INTEGER NOT NULL DEFAULT 0 CHECK(approved_private_net IN (0, 1)),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 FOREIGN KEY(plugin_id, plugin_version) REFERENCES plugins(id, version)
)`},
	{"mcp_tools", `CREATE TABLE mcp_tools (
 instance_id TEXT NOT NULL REFERENCES plugin_instances(id) ON DELETE CASCADE,
 name TEXT NOT NULL,
 version TEXT NOT NULL,
 definition_json TEXT NOT NULL,
 definition_digest BLOB NOT NULL CHECK(typeof(definition_digest) = 'blob' AND length(definition_digest) = 32),
 approved INTEGER NOT NULL DEFAULT 0 CHECK(approved IN (0, 1)),
 discovered_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 PRIMARY KEY(instance_id, name)
)`},
	{"model_roles", `CREATE TABLE model_roles (
 role TEXT PRIMARY KEY CHECK(role IN ('orchestrator', 'worker', 'guardian')),
 instance_id TEXT NOT NULL REFERENCES plugin_instances(id),
 model TEXT NOT NULL,
 stream INTEGER NOT NULL DEFAULT 1 CHECK(stream IN (0, 1)),
 options_json TEXT NOT NULL DEFAULT '{}',
 updated_at TEXT NOT NULL
)`},
	{"worker_models", `CREATE TABLE worker_models (
 name TEXT PRIMARY KEY,
 sort_order INTEGER NOT NULL,
 instance_id TEXT NOT NULL REFERENCES plugin_instances(id),
 model TEXT NOT NULL,
 capabilities_json TEXT NOT NULL,
 stream INTEGER NOT NULL DEFAULT 1 CHECK(stream IN (0, 1)),
 options_json TEXT NOT NULL DEFAULT '{}',
 updated_at TEXT NOT NULL
)`},
	{"model_catalog_cache", `CREATE TABLE model_catalog_cache (
 source TEXT PRIMARY KEY,
 models_json TEXT NOT NULL,
 fetched_at TEXT NOT NULL
)`},
	{"runtime_settings", `CREATE TABLE runtime_settings (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 max_concurrent_workers INTEGER NOT NULL,
 max_orchestrator_tool_calls INTEGER NOT NULL,
 default_worker_tool_calls INTEGER NOT NULL,
 default_worker_seconds INTEGER NOT NULL,
 max_worker_tool_calls INTEGER NOT NULL,
 max_worker_seconds INTEGER NOT NULL,
 max_model_retries INTEGER NOT NULL,
 loop_threshold INTEGER NOT NULL,
 chunk_tokens INTEGER NOT NULL,
 prune_trigger_percent INTEGER NOT NULL,
 prune_target_percent INTEGER NOT NULL,
 updated_at TEXT NOT NULL
)`},
	{"worker_call_logs", `CREATE TABLE worker_call_logs (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 worker_id TEXT NOT NULL REFERENCES workers(id),
 kind TEXT NOT NULL CHECK(kind IN ('tool_call', 'tool_result', 'tool_error', 'model_error', 'reasoning')),
 name TEXT NOT NULL DEFAULT '',
 detail TEXT NOT NULL,
 created_at TEXT NOT NULL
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

// migrateV11 adds the optional conversation title and the agent profile
// (name and description). Both are plain editable text. The title column is
// added only when missing so the step can be repeated safely.
func migrateV11(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 11 {
		return nil
	}
	var hasTitle bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('conversations') WHERE name = 'title')`).Scan(&hasTitle); err != nil {
		return fmt.Errorf("inspect conversation columns: %w", err)
	}
	if !hasTitle {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE conversations ADD COLUMN title TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add conversation title: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS agent_profile (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 name TEXT NOT NULL DEFAULT '',
 description TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return fmt.Errorf("create agent profile: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 11"); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return nil
}

// migrateV12 adds the per-preset worker mode ("agent" or "one-shot") and the
// optional note that tells the agent how to use the worker. They live in their
// own table so the existing worker_models table stays untouched; a preset with
// no row here is an ordinary tool-using ("agent") worker with no note.
func migrateV12(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 12 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS worker_model_extras (
 name TEXT PRIMARY KEY,
 mode TEXT NOT NULL DEFAULT 'agent' CHECK(mode IN ('agent', 'one-shot')),
 notes TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return fmt.Errorf("create worker model extras: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 12"); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return nil
}

// migrateV13 adds the per-preset structured-output setting (auto, on or off)
// to the worker model extras table.
func migrateV13(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 13 {
		return nil
	}
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('worker_model_extras') WHERE name = 'structured'`).Scan(&have); err != nil {
		return fmt.Errorf("check structured output setting: %w", err)
	}
	if have == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE worker_model_extras
 ADD COLUMN structured TEXT NOT NULL DEFAULT 'auto' CHECK(structured IN ('auto', 'on', 'off'))`); err != nil {
			return fmt.Errorf("add structured output setting: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 13"); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return nil
}

// migrateV14 adds the per-instance access level (see pluginmeta.AccessLevels).
// It lives in its own table so plugin_instances stays untouched. An instance of
// an adapter that has levels but no row here is treated as the adapter's least
// access level, so a missing row can never widen access.
func migrateV14(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 14 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS instance_access (
 instance_id TEXT PRIMARY KEY REFERENCES plugin_instances(id) ON DELETE CASCADE,
 level TEXT NOT NULL CHECK(length(level) BETWEEN 1 AND 64),
 updated_at TEXT NOT NULL
)`); err != nil {
		return fmt.Errorf("create instance access: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 14"); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return nil
}

// Historical adapter lists of the plugins table.
const (
	legacyAdapterCheck   = "CHECK(adapter IN ('inference', 'mcp'))"
	calendarAdapterCheck = "CHECK(adapter IN ('inference', 'mcp', 'calendar'))"
	channelAdapterCheck  = "CHECK(adapter IN ('inference', 'mcp', 'calendar', 'channel'))"
	voiceAdapterCheck    = "CHECK(adapter IN ('inference', 'mcp', 'calendar', 'channel', 'voice'))"
	previousAdapterCheck = "CHECK(adapter IN ('inference', 'mcp', 'calendar', 'channel', 'voice', 'files'))"
	currentAdapterCheck  = "CHECK(adapter IN ('inference', 'mcp', 'calendar', 'channel', 'voice', 'files', 'reading'))"
)

// upgradePluginsAdapters rebuilds a recognized historical plugins table so it
// accepts the current adapters. SQLite cannot change a CHECK constraint in
// place, so rows are copied, the table is recreated and data is restored inside
// the migration transaction. Immutability triggers are recreated afterwards.
func upgradePluginsAdapters(ctx context.Context, tx *sql.Tx, version int) error {
	if version < 10 || version >= 60 {
		return nil
	}
	var current, want string
	for _, t := range applicationTables {
		if t.name == "plugins" {
			want = t.sql
		}
	}
	var def sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'plugins'`).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect plugins table: %w", err)
	}
	matches := false
	for _, old := range []string{
		legacyAdapterCheck, calendarAdapterCheck, channelAdapterCheck, voiceAdapterCheck,
	} {
		current = strings.Replace(want, currentAdapterCheck, old, 1)
		if def.Valid && normalizeSchema(def.String) == normalizeSchema(current) {
			matches = true
		}
	}
	if !matches {
		return nil
	}
	for _, stmt := range []string{
		`PRAGMA defer_foreign_keys = ON`,
		`CREATE TEMP TABLE plugins_backup AS SELECT * FROM plugins`,
		`DROP TABLE plugins`,
		want,
		`INSERT INTO plugins SELECT * FROM plugins_backup`,
		`DROP TABLE plugins_backup`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild plugins table: %w", err)
		}
	}
	return nil
}

// migrateV15 adds the stored result of the latest connection check for each
// plugin instance, so the settings page can say when it last looked and what
// it found, even after a restart.
func migrateV15(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 15 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS instance_health (
 instance_id TEXT PRIMARY KEY REFERENCES plugin_instances(id) ON DELETE CASCADE,
 state TEXT NOT NULL CHECK(state IN ('ok', 'error')),
 detail TEXT NOT NULL CHECK(length(detail) <= 500),
 checked_at TEXT NOT NULL
)`); err != nil {
		return fmt.Errorf("create instance health: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 15"); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return nil
}

// migrateV16 adds the user's timezone and location, which are sent to the
// model with every request so it knows the date, time and place.
func migrateV16(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 16 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS user_context (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 timezone TEXT NOT NULL CHECK(length(timezone) <= 64),
 location TEXT NOT NULL CHECK(length(location) <= 200)
)`); err != nil {
		return fmt.Errorf("create user context: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 16"); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return nil
}

// migrateV17 lets a plugin be uninstalled. Plugin rows stay immutable except
// while the plugin_removal table holds a row, which only the uninstall
// transaction inserts (and removes again before it commits). The delete
// trigger is recreated at the end of Migrate with this condition.
func migrateV17(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 17 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS plugin_removal (plugin_id TEXT PRIMARY KEY)`,
		`DROP TRIGGER IF EXISTS plugins_no_delete`,
		"PRAGMA user_version = 17",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 17: %w", err)
		}
	}
	return nil
}

// migrateV18 adds the facts (size, prices, features) a provider itself reports
// for its models. They belong to one instance and go away with it.
func migrateV18(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 18 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS instance_model_facts (
 instance_id TEXT PRIMARY KEY REFERENCES plugin_instances(id) ON DELETE CASCADE,
 models_json TEXT NOT NULL CHECK(length(models_json) <= 4194304),
 fetched_at TEXT NOT NULL
)`,
		"PRAGMA user_version = 18",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 18: %w", err)
		}
	}
	return nil
}

// timersV19DDL is the original timers table, before the local-time columns.
const timersV19DDL = `CREATE TABLE IF NOT EXISTS timers (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 instance_id TEXT REFERENCES plugin_instances(id) ON DELETE CASCADE,
 conversation_id TEXT NOT NULL DEFAULT '',
 operation TEXT NOT NULL CHECK(length(operation) BETWEEN 1 AND 64),
 args_json TEXT NOT NULL CHECK(length(args_json) <= 65536),
 title TEXT NOT NULL CHECK(length(title) <= 200),
 run_at TEXT NOT NULL,
 every_seconds INTEGER NOT NULL DEFAULT 0 CHECK(every_seconds >= 0),
 status TEXT NOT NULL CHECK(status IN ('pending', 'running', 'done', 'failed', 'uncertain', 'missed', 'cancelled')),
 attempts INTEGER NOT NULL DEFAULT 0,
 detail TEXT NOT NULL CHECK(length(detail) <= 500),
 created_by TEXT NOT NULL CHECK(created_by IN ('agent', 'user')),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
)`

// migrateV19 adds the communication channel tables. Contacts and messages
// survive plugin removal; timers are tied to their instance and go with it.
func migrateV19(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 19 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS contacts (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 plugin_id TEXT NOT NULL CHECK(length(plugin_id) BETWEEN 1 AND 128),
 instance_id TEXT NOT NULL CHECK(length(instance_id) <= 256),
 identifier_type TEXT NOT NULL CHECK(identifier_type IN ('email', 'phone', 'handle', 'id')),
 identifier TEXT NOT NULL CHECK(length(identifier) BETWEEN 1 AND 320),
 name TEXT NOT NULL CHECK(length(name) <= 200),
 status TEXT NOT NULL CHECK(status IN ('pending', 'approved', 'blocked')),
 is_approver INTEGER NOT NULL DEFAULT 0 CHECK(is_approver IN (0, 1)),
 source TEXT NOT NULL CHECK(source IN ('user', 'outbound', 'inbound')),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 UNIQUE(plugin_id, identifier_type, identifier)
)`,
		`CREATE TABLE IF NOT EXISTS channel_messages (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 plugin_id TEXT NOT NULL,
 instance_id TEXT NOT NULL,
 direction TEXT NOT NULL CHECK(direction IN ('out', 'in')),
 status TEXT NOT NULL CHECK(status IN ('held', 'sending', 'sent', 'failed', 'uncertain', 'discarded')),
 recipients_json TEXT NOT NULL CHECK(length(recipients_json) <= 65536),
 subject TEXT NOT NULL CHECK(length(subject) <= 998),
 body TEXT NOT NULL CHECK(length(body) <= 200000),
 attachments_json TEXT NOT NULL CHECK(length(attachments_json) <= 65536),
 thread_id TEXT NOT NULL CHECK(length(thread_id) <= 998),
 provider_ref TEXT NOT NULL CHECK(length(provider_ref) <= 998),
 idempotency_key TEXT NOT NULL UNIQUE,
 detail TEXT NOT NULL CHECK(length(detail) <= 500),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
)`,
		timersV19DDL,
		`CREATE INDEX IF NOT EXISTS timers_due ON timers(status, run_at)`,
		"PRAGMA user_version = 19",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 19: %w", err)
		}
	}
	return nil
}

// upgradeModelRoles rebuilds the model role table so it also accepts the
// guardian role. It runs before the application tables are checked, and only
// when the stored table is exactly the previous definition.
func upgradeModelRoles(ctx context.Context, tx *sql.Tx, version int) error {
	if version < 10 || version >= 20 {
		return nil
	}
	var want string
	for _, t := range applicationTables {
		if t.name == "model_roles" {
			want = t.sql
		}
	}
	old := strings.Replace(want, "'orchestrator', 'worker', 'guardian'", "'orchestrator', 'worker'", 1)
	var def sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'model_roles'`).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect model roles table: %w", err)
	}
	if !def.Valid || normalizeSchema(def.String) != normalizeSchema(old) {
		return nil
	}
	for _, stmt := range []string{
		`PRAGMA defer_foreign_keys = ON`,
		`CREATE TEMP TABLE model_roles_backup AS SELECT * FROM model_roles`,
		`DROP TABLE model_roles`,
		want,
		`INSERT INTO model_roles SELECT * FROM model_roles_backup`,
		`DROP TABLE model_roles_backup`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild model roles table: %w", err)
		}
	}
	return nil
}

// migrateV20 adds what receiving messages needs: the message log learns the
// "quarantined" and "received" states and a verdict, and each channel instance
// gets a cursor remembering how far its inbox has been read. The cursor goes
// with the instance; the messages stay, like all message records.
func migrateV20(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 20 {
		return nil
	}
	for _, stmt := range []string{
		`PRAGMA defer_foreign_keys = ON`,
		`CREATE TEMP TABLE channel_messages_backup AS SELECT * FROM channel_messages`,
		`DROP TABLE channel_messages`,
		`CREATE TABLE channel_messages (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 plugin_id TEXT NOT NULL,
 instance_id TEXT NOT NULL,
 direction TEXT NOT NULL CHECK(direction IN ('out', 'in')),
 status TEXT NOT NULL CHECK(status IN ('held', 'sending', 'sent', 'failed', 'uncertain', 'discarded', 'quarantined', 'received')),
 recipients_json TEXT NOT NULL CHECK(length(recipients_json) <= 65536),
 subject TEXT NOT NULL CHECK(length(subject) <= 998),
 body TEXT NOT NULL CHECK(length(body) <= 200000),
 attachments_json TEXT NOT NULL CHECK(length(attachments_json) <= 65536),
 thread_id TEXT NOT NULL CHECK(length(thread_id) <= 998),
 provider_ref TEXT NOT NULL CHECK(length(provider_ref) <= 998),
 idempotency_key TEXT NOT NULL UNIQUE,
 detail TEXT NOT NULL CHECK(length(detail) <= 500),
 verdict TEXT NOT NULL DEFAULT '' CHECK(length(verdict) <= 32),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
)`,
		`INSERT INTO channel_messages(id, plugin_id, instance_id, direction, status, recipients_json, subject, body,
 attachments_json, thread_id, provider_ref, idempotency_key, detail, created_at, updated_at)
 SELECT id, plugin_id, instance_id, direction, status, recipients_json, subject, body,
 attachments_json, thread_id, provider_ref, idempotency_key, detail, created_at, updated_at FROM channel_messages_backup`,
		`DROP TABLE channel_messages_backup`,
		`CREATE INDEX IF NOT EXISTS channel_messages_status ON channel_messages(direction, status, id)`,
		`CREATE TABLE IF NOT EXISTS channel_cursors (
 instance_id TEXT PRIMARY KEY REFERENCES plugin_instances(id) ON DELETE CASCADE,
 cursor TEXT NOT NULL CHECK(length(cursor) <= 512),
 updated_at TEXT NOT NULL
)`,
		"PRAGMA user_version = 20",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 20: %w", err)
		}
	}
	return nil
}

// migrateV21 lets a message remember the conversation whose agent wrote it, so
// an approval request can be shown in that chat. It is empty for messages sent
// by timers or logged before this version. It is plain text, not a foreign
// key: messages outlive conversations, like all message records.
func migrateV21(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 21 {
		return nil
	}
	for _, stmt := range []string{
		`ALTER TABLE channel_messages ADD COLUMN conversation_id TEXT NOT NULL DEFAULT '' CHECK(length(conversation_id) <= 128)`,
		"PRAGMA user_version = 21",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 21: %w", err)
		}
	}
	return nil
}

// migrateV22 turns the flat contact list into a small contact book: people
// who each have any number of contact details (addresses). Contacts no longer
// belong to one plugin; each detail records which plugins created or used it.
// The old contacts are copied, one person per distinct address (a blocked
// duplicate wins over an approved one, and an approved one over a pending
// one), and the old table is dropped. Changes the agent asks for wait in
// contact_changes until the user decides.
func migrateV22(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 22 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS people (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL CHECK(length(name) BETWEEN 1 AND 200),
 notes TEXT NOT NULL DEFAULT '' CHECK(length(notes) <= 2000),
 group_name TEXT NOT NULL DEFAULT '' CHECK(length(group_name) <= 100),
 is_me INTEGER NOT NULL DEFAULT 0 CHECK(is_me IN (0, 1)),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS people_one_me ON people(is_me) WHERE is_me = 1`,
		`CREATE TABLE IF NOT EXISTS contact_details (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
 identifier_type TEXT NOT NULL CHECK(identifier_type IN ('email', 'phone', 'handle', 'id')),
 identifier TEXT NOT NULL CHECK(length(identifier) BETWEEN 1 AND 320),
 label TEXT NOT NULL DEFAULT '' CHECK(length(label) <= 100),
 status TEXT NOT NULL CHECK(status IN ('pending', 'approved', 'blocked')),
 is_approver INTEGER NOT NULL DEFAULT 0 CHECK(is_approver IN (0, 1)),
 source TEXT NOT NULL CHECK(source IN ('user', 'outbound', 'inbound', 'agent')),
 instance_id TEXT NOT NULL DEFAULT '' CHECK(length(instance_id) <= 256),
 plugin_ids_json TEXT NOT NULL DEFAULT '[]' CHECK(length(plugin_ids_json) <= 4096),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 UNIQUE(identifier_type, identifier)
)`,
		`CREATE INDEX IF NOT EXISTS contact_details_person ON contact_details(person_id)`,
		`CREATE TABLE IF NOT EXISTS contact_changes (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 action TEXT NOT NULL CHECK(action IN ('edit', 'delete')),
 person_id INTEGER NOT NULL,
 detail_id INTEGER NOT NULL DEFAULT 0,
 summary TEXT NOT NULL CHECK(length(summary) <= 2000),
 changes_json TEXT NOT NULL CHECK(length(changes_json) <= 16384),
 status TEXT NOT NULL CHECK(status IN ('pending', 'approved', 'rejected')),
 plugin_id TEXT NOT NULL DEFAULT '' CHECK(length(plugin_id) <= 128),
 conversation_id TEXT NOT NULL DEFAULT '' CHECK(length(conversation_id) <= 128),
 created_at TEXT NOT NULL,
 decided_at TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX IF NOT EXISTS contact_changes_status ON contact_changes(status)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 22: %w", err)
		}
	}
	var hasOld int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'contacts'`).Scan(&hasOld); err != nil {
		return fmt.Errorf("migrate to version 22: %w", err)
	}
	if hasOld == 0 {
		_, err := tx.ExecContext(ctx, "PRAGMA user_version = 22")
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT identifier_type, identifier,
		MAX(name), MAX(CASE status WHEN 'blocked' THEN 3 WHEN 'approved' THEN 2 ELSE 1 END),
		MAX(is_approver), MIN(source), MIN(instance_id), MIN(created_at), MAX(updated_at)
		FROM contacts GROUP BY identifier_type, identifier ORDER BY MIN(id)`)
	if err != nil {
		return fmt.Errorf("migrate to version 22: read contacts: %w", err)
	}
	type old struct {
		typ, id, name, source, instance, created, updated string
		rank, approver                                    int
	}
	var all []old
	for rows.Next() {
		var o old
		if err := rows.Scan(&o.typ, &o.id, &o.name, &o.rank, &o.approver, &o.source, &o.instance, &o.created, &o.updated); err != nil {
			rows.Close()
			return fmt.Errorf("migrate to version 22: read contact: %w", err)
		}
		all = append(all, o)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, o := range all {
		name := o.name
		if name == "" {
			name = o.id
		}
		status := map[int]string{1: "pending", 2: "approved", 3: "blocked"}[o.rank]
		if status != "approved" {
			o.approver = 0
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO people(name, created_at, updated_at) VALUES (?, ?, ?)`, name, o.created, o.updated)
		if err != nil {
			return fmt.Errorf("migrate to version 22: copy person: %w", err)
		}
		pid, _ := res.LastInsertId()
		var plugins []string
		prows, err := tx.QueryContext(ctx, `SELECT DISTINCT plugin_id FROM contacts WHERE identifier_type = ? AND identifier = ? ORDER BY plugin_id`, o.typ, o.id)
		if err != nil {
			return fmt.Errorf("migrate to version 22: read plugins: %w", err)
		}
		for prows.Next() {
			var pl string
			if err := prows.Scan(&pl); err != nil {
				prows.Close()
				return err
			}
			plugins = append(plugins, pl)
		}
		if err := prows.Close(); err != nil {
			return err
		}
		pj, _ := json.Marshal(plugins)
		if _, err := tx.ExecContext(ctx, `INSERT INTO contact_details(person_id, identifier_type, identifier, status, is_approver, source, instance_id, plugin_ids_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, pid, o.typ, o.id, status, o.approver, o.source, o.instance, string(pj), o.created, o.updated); err != nil {
			return fmt.Errorf("migrate to version 22: copy detail: %w", err)
		}
	}
	for _, stmt := range []string{`DROP TABLE IF EXISTS contacts`, "PRAGMA user_version = 22"} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 22: %w", err)
		}
	}
	return nil
}

// migrateV23 adds workspaces: named groups of conversations, each with its own
// instructions. A conversation belongs to at most one workspace, so the link
// is a nullable column on conversations (null means no workspace) rather than
// a mapping table: it needs no join and cannot hold two workspaces. Deleting a
// workspace sets the column back to null and never deletes conversations.
// name_key holds the lower-cased name so names are unique ignoring case for
// every script, which SQLite's own NOCASE collation does not do. Existing
// conversations keep a null link. The column is added only when missing so the
// step can be repeated safely.
func migrateV23(ctx context.Context, tx *sql.Tx, version int) error {
	if version >= 23 {
		return nil
	}
	var hasColumn bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('conversations') WHERE name = 'workspace_id')`).Scan(&hasColumn); err != nil {
		return fmt.Errorf("migrate to version 23: %w", err)
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS workspaces (
 id TEXT PRIMARY KEY CHECK(length(id) BETWEEN 1 AND 64),
 name TEXT NOT NULL CHECK(length(CAST(name AS BLOB)) BETWEEN 1 AND 80),
 name_key TEXT NOT NULL UNIQUE CHECK(length(CAST(name_key AS BLOB)) BETWEEN 1 AND 320),
 instructions TEXT NOT NULL DEFAULT '' CHECK(length(CAST(instructions AS BLOB)) <= 16384),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
)`,
	}
	if !hasColumn {
		stmts = append(stmts, `ALTER TABLE conversations ADD COLUMN workspace_id TEXT REFERENCES workspaces(id) ON DELETE SET NULL`)
	}
	stmts = append(stmts,
		`CREATE INDEX IF NOT EXISTS conversations_workspace ON conversations(workspace_id)`,
		"PRAGMA user_version = 23")
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate to version 23: %w", err)
		}
	}
	return nil
}
