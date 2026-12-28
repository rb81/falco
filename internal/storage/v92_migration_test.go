// These tests check that timer handoffs survive deleting their source chat
// and that the migration recovers known IDs after v83 reset the sequence.
package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// TestV92TimerHistoryRepair upgrades the original handoff and checks both
// sources of historical timer IDs, without trusting unrelated message keys.
func TestV92TimerHistoryRepair(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		handoffID, messageID int64
		wantNextID           int64
	}{
		{"handoff", 120, 10, 121},
		{"message", 10, 120, 121},
		{"retain higher sequence", 10, 11, 51},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db, err := Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, stmt := range []string{
				`DROP TABLE timer_outcomes`,
				timerOutcomesDDL,
				`INSERT INTO conversations(id,created_at) VALUES ('source','now')`,
				`DELETE FROM sqlite_sequence WHERE name='timers'`,
				`INSERT INTO sqlite_sequence(name,seq) VALUES ('timers',50)`,
				`PRAGMA user_version=91`,
			} {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec(`INSERT INTO timer_outcomes(timer_id,run_at,conversation_id,outcome,message_id,delivered)
				VALUES (?,'2030-01-01T12:00:00Z','source','sent',42,0)`, tc.handoffID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO channel_messages(plugin_id,instance_id,direction,status,recipients_json,subject,body,attachments_json,thread_id,provider_ref,idempotency_key,detail,created_at,updated_at)
				VALUES ('p','i','out','sent','[]','','','[]','','','timer-' || ? || '-2030-01-01T12:00:00Z','','now','now'),
					('p','i','out','sent','[]','','','[]','','','timer-9999-not-a-stamp','','now','now')`, tc.messageID); err != nil {
				t.Fatal(err)
			}
			if err := Migrate(ctx, db); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`DELETE FROM conversations WHERE id='source'`); err != nil {
				t.Fatal(err)
			}
			var outcome string
			var messageID, delivered int
			if err := db.QueryRow(`SELECT outcome,message_id,delivered FROM timer_outcomes WHERE timer_id=?`, tc.handoffID).
				Scan(&outcome, &messageID, &delivered); err != nil || outcome != "sent" || messageID != 42 || delivered != 0 {
				t.Fatalf("handoff after removing source: %q, %d, %d (%v)", outcome, messageID, delivered, err)
			}
			res, err := db.Exec(`INSERT INTO timers(operation,args_json,title,run_at,status,detail,created_by,created_at,updated_at)
				VALUES ('reminder','{}','Next','2030-01-01T12:00:00Z','pending','','agent','now','now')`)
			if err != nil {
				t.Fatal(err)
			}
			if id, err := res.LastInsertId(); err != nil || id != tc.wantNextID {
				t.Errorf("next timer id = %d, want %d (%v)", id, tc.wantNextID, err)
			}
		})
	}
}
