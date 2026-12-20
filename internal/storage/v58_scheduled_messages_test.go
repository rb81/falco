// These tests cover migration and retention of scheduled message history.
package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestV58PreservesHistory checks a real version 57 database and timer deletion.
func TestV58PreservesHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}

	for _, stmt := range []string{
		`DROP INDEX channel_messages_timer_occurrence`,
		`ALTER TABLE channel_messages DROP COLUMN timer_run_at`,
		`ALTER TABLE channel_messages DROP COLUMN timer_id`,
		`INSERT INTO timers(id,operation,args_json,title,run_at,status,detail,created_by,created_at,updated_at)
		 VALUES (1,'reminder','{}','Old','2030-01-01T00:00:00Z','pending','','user','now','now')`,
		`INSERT INTO channel_messages(plugin_id,instance_id,direction,status,recipients_json,subject,body,attachments_json,thread_id,provider_ref,idempotency_key,detail,verdict,conversation_id,reply_to,auth,created_at,updated_at)
		 VALUES ('p','i','out','sent','[]','old','body','[]','','','old-key','','','',0,'','now','now')`,
		`INSERT INTO channel_timer_files(timer_id,position,data) VALUES (1,0,x'010203')`,
		`INSERT INTO channel_message_files(message_id,position,data) VALUES (1,0,x'040506')`,
		`PRAGMA user_version=57`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		var timerID sql.NullInt64
		var runAt sql.NullString
		var timerBlob, messageBlob []byte
		if err := db.QueryRowContext(ctx, `SELECT timer_id,timer_run_at FROM channel_messages WHERE id=1`).Scan(&timerID, &runAt); err != nil || timerID.Valid || runAt.Valid {
			t.Fatalf("historical association: %v %v %v", timerID, runAt, err)
		}
		if err := db.QueryRowContext(ctx, `SELECT data FROM channel_timer_files WHERE timer_id=1`).Scan(&timerBlob); err != nil || string(timerBlob) != "\x01\x02\x03" {
			t.Fatalf("timer file: %x %v", timerBlob, err)
		}
		if err := db.QueryRowContext(ctx, `SELECT data FROM channel_message_files WHERE message_id=1`).Scan(&messageBlob); err != nil || string(messageBlob) != "\x04\x05\x06" {
			t.Fatalf("message file: %x %v", messageBlob, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `UPDATE channel_messages SET timer_id=1,timer_run_at='2030-01-01T00:00:00Z' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO channel_messages(plugin_id,instance_id,direction,status,recipients_json,subject,body,attachments_json,thread_id,provider_ref,idempotency_key,detail,verdict,conversation_id,reply_to,auth,created_at,updated_at,timer_id,timer_run_at)
		SELECT plugin_id,instance_id,direction,status,recipients_json,subject,body,attachments_json,thread_id,provider_ref,'other-key',detail,verdict,conversation_id,reply_to,auth,created_at,updated_at,timer_id,timer_run_at FROM channel_messages WHERE id=1`); err == nil {
		t.Fatal("duplicate timer occurrence accepted")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM timers WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	var timerID sql.NullInt64
	var messageBlob []byte
	if err := db.QueryRowContext(ctx, `SELECT timer_id FROM channel_messages WHERE id=1`).Scan(&timerID); err != nil || timerID.Valid {
		t.Fatalf("message association after deletion: %v %v", timerID, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT data FROM channel_message_files WHERE message_id=1`).Scan(&messageBlob); err != nil || string(messageBlob) != "\x04\x05\x06" {
		t.Fatalf("message history after deletion: %x %v", messageBlob, err)
	}
}

// TestV58RejectsWeakenedIndex keeps an invalid occurrence index from being adopted.
func TestV58RejectsWeakenedIndex(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`DROP INDEX channel_messages_timer_occurrence`,
		`CREATE INDEX channel_messages_timer_occurrence ON channel_messages(timer_id)`,
		`PRAGMA user_version=57`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, db); err == nil {
		t.Fatal("weakened index was adopted")
	}
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 57 {
		t.Fatalf("migration did not roll back: %d %v", version, err)
	}
}

// TestV59PreservesScheduledHistory upgrades existing timers and linked messages.
func TestV59PreservesScheduledHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE timer_outcomes`,
		`INSERT INTO timers(id,operation,args_json,title,run_at,status,detail,created_by,created_at,updated_at)
			 VALUES (1,'reminder','{}','Old','2030-01-01T00:00:00Z','pending','','user','now','now')`,
		`INSERT INTO channel_messages(plugin_id,instance_id,direction,status,recipients_json,subject,body,attachments_json,thread_id,provider_ref,idempotency_key,detail,verdict,conversation_id,reply_to,auth,created_at,updated_at,timer_id,timer_run_at)
			 VALUES ('p','i','out','sent','[]','old','body','[]','','','old-key','','','',0,'','now','now',1,'2030-01-01T00:00:00Z')`,
		`PRAGMA user_version=58`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err = Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		var timerAt, messageAt, status string
		var timerID int
		err := db.QueryRowContext(ctx, `SELECT t.run_at,t.status,m.timer_id,m.timer_run_at FROM timers t JOIN channel_messages m ON m.timer_id=t.id WHERE t.id=1`).
			Scan(&timerAt, &status, &timerID, &messageAt)
		if err != nil || timerAt != "2030-01-01T00:00:00Z" || messageAt != timerAt || status != "pending" || timerID != 1 {
			t.Fatalf("history changed: %q %q %q %d %v", timerAt, messageAt, status, timerID, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
