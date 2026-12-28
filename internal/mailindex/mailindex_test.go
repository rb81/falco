// Tests for the mail index: that only accepted mail is ever indexed, that a
// status change or a block removes text at once, that deleting an account
// purges it, and that the backfill is safe to repeat.
package mailindex

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/content"
	"falco/internal/storage"
)

// setup opens a migrated database with two plugin instances, "a" and "b".
func setup(t *testing.T) (*sql.DB, context.Context) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('p', '1', 'channel', CAST(? AS BLOB), 's', '{}', 0, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
			approved_digest, created_at, updated_at) VALUES (?, 'p', '1', ?, 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, id, id, digest); err != nil {
			t.Fatal(err)
		}
	}
	return db, ctx
}

// keys makes unique idempotency keys.
var keys atomic.Int64

// add inserts an inbound message row without indexing it and returns its id.
func add(t *testing.T, db *sql.DB, instance, status, from, body string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json,
		thread_id, provider_ref, idempotency_key, detail, created_at, updated_at)
		VALUES ('p', ?, 'in', ?, ?, 'Subject line', ?, '[]', '', '', ?, '', 'now', 'now')`,
		instance, status, `[{"name":"Eve","identifier":"`+from+`","identifier_type":"email","role":"from"}]`, body, fmt.Sprint(keys.Add(1)))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// setStatus changes a message status and syncs, as the channel store does.
func setStatus(t *testing.T, db *sql.DB, ctx context.Context, id int64, status string) {
	t.Helper()
	tx, _ := db.Begin()
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE channel_messages SET status = ? WHERE id = ?`, status, id); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncTx(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// sync runs SyncTx in its own transaction and returns whether it indexed.
func sync(t *testing.T, db *sql.DB, ctx context.Context, id int64) bool {
	t.Helper()
	tx, _ := db.Begin()
	defer tx.Rollback()
	ok, err := SyncTx(ctx, tx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return ok
}

// found counts keyword hits for a word among indexed mail.
func found(t *testing.T, db *sql.DB, ctx context.Context, word string) int {
	t.Helper()
	hits, err := content.New(db).Search(ctx, word, content.Scope{Everywhere: true}, []string{Kind}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return len(hits)
}

// TestLifecycle follows a message from quarantine to release to rejection.
func TestLifecycle(t *testing.T) {
	db, ctx := setup(t)
	received := add(t, db, "a", "received", "eve@example.com", "zebra crossing")
	held := add(t, db, "a", "quarantined", "eve@example.com", "giraffe secret")
	for _, id := range []int64{received, held} {
		sync(t, db, ctx, id)
	}
	if found(t, db, ctx, "zebra") != 1 || found(t, db, ctx, "giraffe") != 0 {
		t.Fatal("only the accepted message may be indexed")
	}
	if found(t, db, ctx, "Subject") != 1 || found(t, db, ctx, "eve@example.com") != 1 {
		t.Fatal("subject and sender are indexed")
	}
	setStatus(t, db, ctx, held, "received")
	if found(t, db, ctx, "giraffe") != 1 {
		t.Fatal("a released message must become searchable")
	}
	setStatus(t, db, ctx, held, "discarded")
	setStatus(t, db, ctx, received, "discarded")
	if found(t, db, ctx, "giraffe")+found(t, db, ctx, "zebra") != 0 {
		t.Fatal("a rejected message must be purged at once")
	}
	var n int
	_ = db.QueryRow(`SELECT count(*) FROM content_chunks`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d chunks left", n)
	}
}

// TestOnlyInboundReceived checks other directions and statuses are never indexed.
func TestOnlyInboundReceived(t *testing.T) {
	db, ctx := setup(t)
	for _, st := range []string{"held", "sent", "failed", "uncertain", "discarded", "quarantined"} {
		if sync(t, db, ctx, add(t, db, "a", st, "x@example.com", "text "+st)) {
			t.Errorf("status %s was indexed", st)
		}
	}
	res, _ := db.Exec(`INSERT INTO channel_messages(plugin_id, instance_id, direction, status, recipients_json, subject, body, attachments_json,
		thread_id, provider_ref, idempotency_key, detail, created_at, updated_at) VALUES ('p', 'a', 'out', 'received', '[]', 's', 'outgoing', '[]', '', '', 'k', '', 'now', 'now')`)
	id, _ := res.LastInsertId()
	if sync(t, db, ctx, id) {
		t.Error("an outgoing message was indexed")
	}
}

// TestTrashedMail checks that a trashed message leaves the index and the
// accepted counts at once, that an archived message stays indexed, and that
// restoring brings the text back.
func TestTrashedMail(t *testing.T) {
	db, ctx := setup(t)
	id := add(t, db, "a", "received", "eve@example.com", "pangolin trash")
	if !sync(t, db, ctx, id) {
		t.Fatal("accepted mail was not indexed")
	}
	// Archiving is organizational: the message stays indexed and counted.
	if _, err := db.Exec(`UPDATE channel_messages SET archived_at = 'now' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if !sync(t, db, ctx, id) {
		t.Error("archived mail left the index")
	}
	// Trashing removes the text at once, like a rejection.
	if _, err := db.Exec(`UPDATE channel_messages SET deleted_at = 'now' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if sync(t, db, ctx, id) {
		t.Error("trashed mail was indexed")
	}
	if found(t, db, ctx, "pangolin") != 0 {
		t.Error("trashed mail still searchable")
	}
	if indexed, total, err := Counts(ctx, db); err != nil || indexed != 0 || total != 0 {
		t.Errorf("counts with trashed mail = %d/%d (%v), want 0/0", indexed, total, err)
	}
	// Restoring brings the text back.
	if _, err := db.Exec(`UPDATE channel_messages SET deleted_at = NULL WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if !sync(t, db, ctx, id) {
		t.Error("restored mail was not indexed again")
	}
	if found(t, db, ctx, "pangolin") != 1 {
		t.Error("restored mail not searchable")
	}
}

// TestBlockedSender checks blocking purges and prevents indexing.
func TestBlockedSender(t *testing.T) {
	db, ctx := setup(t)
	id := add(t, db, "a", "received", "bad@example.com", "wombat")
	sync(t, db, ctx, id)
	if _, err := db.Exec(`INSERT INTO people(id, name, created_at, updated_at) VALUES (1, 'Bad', 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO contact_details(person_id, identifier_type, identifier, status, source, created_at, updated_at)
		VALUES (1, 'email', 'bad@example.com', 'blocked', 'inbound', 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	tx, _ := db.Begin()
	if err := PurgeSenderTx(ctx, tx, "email", "bad@example.com"); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if found(t, db, ctx, "wombat") != 0 {
		t.Fatal("blocked sender's mail still indexed")
	}
	if sync(t, db, ctx, id) {
		t.Fatal("a blocked sender's mail was indexed again")
	}
}

// TestPurgeInstance checks deleting an account removes only its mail.
func TestPurgeInstance(t *testing.T) {
	db, ctx := setup(t)
	sync(t, db, ctx, add(t, db, "a", "received", "x@example.com", "okapi"))
	sync(t, db, ctx, add(t, db, "b", "received", "x@example.com", "okapi"))
	tx, _ := db.Begin()
	if err := PurgeInstanceTx(ctx, tx, "a"); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	hits, _ := content.New(db).Search(ctx, "okapi", content.Scope{Everywhere: true}, []string{Kind}, 0, 10)
	if len(hits) != 1 || !strings.HasPrefix(hits[0].Item.Ref, "b/") {
		t.Fatalf("hits after purge: %+v", hits)
	}
}

// TestBackfillIdempotent indexes old mail, skips the rest and repeats safely.
func TestBackfillIdempotent(t *testing.T) {
	db, ctx := setup(t)
	for i := 0; i < 5; i++ {
		add(t, db, "a", "received", "x@example.com", "lemur")
	}
	add(t, db, "a", "quarantined", "x@example.com", "lemur")
	if idx, total, _ := Counts(ctx, db); idx != 0 || total != 5 {
		t.Fatalf("counts before: %d of %d", idx, total)
	}
	Run(ctx, db, time.Millisecond)
	if idx, total, _ := Counts(ctx, db); idx != 5 || total != 5 {
		t.Fatalf("counts after: %d of %d", idx, total)
	}
	var chunks int
	_ = db.QueryRow(`SELECT count(*) FROM content_chunks`).Scan(&chunks)
	Run(ctx, db, time.Millisecond)
	if done, _, _, _ := Backfill(ctx, db, 0, 10); done != 0 {
		t.Fatalf("second backfill did %d", done)
	}
	var again int
	_ = db.QueryRow(`SELECT count(*) FROM content_chunks`).Scan(&again)
	if again != chunks || found(t, db, ctx, "lemur") != 5 {
		t.Fatal("backfill changed the index")
	}
}

// TestBackfillSkipsDeletedAccount checks mail of an account that no longer
// exists is not brought back by the backfill.
func TestBackfillSkipsDeletedAccount(t *testing.T) {
	db, ctx := setup(t)
	add(t, db, "gone", "received", "x@example.com", "dodo")
	Run(ctx, db, time.Millisecond)
	if found(t, db, ctx, "dodo") != 0 {
		t.Fatal("mail of a deleted account was indexed")
	}
}

// TestRefRoundTrip checks refs parse back.
func TestRefRoundTrip(t *testing.T) {
	if inst, id, ok := ParseRef(Ref("acct/1", 42)); !ok || inst != "acct/1" || id != 42 {
		t.Fatal("ref round trip")
	}
	if _, _, ok := ParseRef("bad"); ok {
		t.Fatal("bad ref parsed")
	}
}
