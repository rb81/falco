// Tests for the Mailbox store operations: the four box filters, archiving
// (organizational only — the message stays agent-visible), moving to the
// Trash (which leaves the agent's sight and the search index at once and
// unlinks inbound mail from its chat), restoring, and hard-deleting a trashed
// message with its search rows while approval receipts survive.
package channel

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"falco/internal/storage"
)

// mailboxStore opens a migrated database with one channel account, "i", so
// accepted mail is indexed, and returns the message store over it.
func mailboxStore(t *testing.T) (*Store, context.Context) {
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
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('i', 'p', '1', 'i', 1, 1, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	return NewStore(db), ctx
}

// addMsg stores one message and returns its id.
func addMsg(t *testing.T, s *Store, ctx context.Context, direction, status, conversationID string) int64 {
	t.Helper()
	id, err := s.CreateMessage(ctx, Message{
		PluginID: "p", InstanceID: "i", Direction: direction, Status: status,
		Subject: "subject", Body: "body", IdempotencyKey: NewKey(), ConversationID: conversationID,
		Recipients: []Recipient{{Identifier: "eve@example.com", IdentifierType: "email", Role: "from"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// boxIDs lists the message ids of one box.
func boxIDs(t *testing.T, s *Store, ctx context.Context, box string) []int64 {
	t.Helper()
	list, err := s.ListMessages(ctx, "", "", box, 100)
	if err != nil {
		t.Fatal(err)
	}
	out := []int64{}
	for _, m := range list {
		out = append(out, m.ID)
	}
	return out
}

// indexed reports whether the message's text sits in the search index.
func indexed(t *testing.T, s *Store, id int64) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM content_items WHERE kind = 'mail'
		AND ref = (SELECT instance_id || '/' || id FROM channel_messages WHERE id = ?)`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// TestMailboxBoxes checks the four box filters and that an unknown box is
// refused while the empty box lists everything.
func TestMailboxBoxes(t *testing.T) {
	s, ctx := mailboxStore(t)
	inbox := addMsg(t, s, ctx, "in", MsgReceived, "")
	sent := addMsg(t, s, ctx, "out", MsgSent, "")
	failed := addMsg(t, s, ctx, "out", MsgFailed, "")
	addMsg(t, s, ctx, "out", MsgHeld, "")
	addMsg(t, s, ctx, "in", MsgQuarantined, "")
	archived := addMsg(t, s, ctx, "in", MsgReceived, "")
	trashed := addMsg(t, s, ctx, "in", MsgReceived, "")
	if err := s.SetArchived(ctx, archived, true); err != nil {
		t.Fatal(err)
	}
	if err := s.TrashMessage(ctx, trashed); err != nil {
		t.Fatal(err)
	}
	want := map[string][]int64{
		"inbox":   {inbox},
		"sent":    {failed, sent}, // newest first
		"archive": {archived},
		"trash":   {trashed},
	}
	for box, ids := range want {
		got := boxIDs(t, s, ctx, box)
		if len(got) != len(ids) {
			t.Errorf("box %s = %v, want %v", box, got, ids)
			continue
		}
		for i, id := range ids {
			if got[i] != id {
				t.Errorf("box %s = %v, want %v", box, got, ids)
				break
			}
		}
	}
	if got := boxIDs(t, s, ctx, ""); len(got) != 7 {
		t.Errorf("unfiltered listing = %d messages, want all 7", len(got))
	}
	if _, err := s.ListMessages(ctx, "", "", "quarantined", 10); err != ErrUnknownBox {
		t.Errorf("unknown box error = %v, want ErrUnknownBox", err)
	}
}

// TestMailboxEligibility checks that Review and unfinished messages cannot
// move through the Mailbox, even if they already have a legacy filing flag.
func TestMailboxEligibility(t *testing.T) {
	s, ctx := mailboxStore(t)
	tests := []struct{ direction, status string }{
		{"in", MsgQuarantined}, {"out", MsgHeld}, {"out", MsgSending},
		{"in", MsgDiscarded}, {"out", MsgDiscarded},
	}
	for _, tt := range tests {
		t.Run(tt.direction+"/"+tt.status, func(t *testing.T) {
			id := addMsg(t, s, ctx, tt.direction, tt.status, "review-chat")
			if err := s.SetArchived(ctx, id, true); err != ErrNotFound {
				t.Fatalf("archive = %v, want ErrNotFound", err)
			}
			if err := s.TrashMessage(ctx, id); err != ErrNotFound {
				t.Fatalf("trash = %v, want ErrNotFound", err)
			}
			if _, err := s.db.Exec(`UPDATE channel_messages SET archived_at = 'old' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
			if err := s.SetArchived(ctx, id, false); err != ErrNotFound {
				t.Errorf("unarchive = %v, want ErrNotFound", err)
			}
			if got := boxIDs(t, s, ctx, "archive"); len(got) != 0 {
				t.Errorf("archive = %v, want empty", got)
			}
			if _, err := s.db.Exec(`UPDATE channel_messages SET deleted_at = 'old' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
			if got := boxIDs(t, s, ctx, "trash"); len(got) != 0 {
				t.Errorf("trash = %v, want empty", got)
			}
			if err := s.RestoreMessage(ctx, id); err != ErrNotFound {
				t.Errorf("restore = %v, want ErrNotFound", err)
			}
			if err := s.HardDeleteMessage(ctx, id); err != ErrNotFound {
				t.Errorf("hard delete = %v, want ErrNotFound", err)
			}
			if m, err := s.GetMessage(ctx, id); err != nil || m.Status != tt.status || m.ConversationID != "review-chat" {
				t.Errorf("message = %v (%v), want original status and link", m, err)
			}
		})
	}
}

// TestListMessagesPage checks that filters precede the limit and that a page
// cursor skips its own row and all newer rows.
func TestListMessagesPage(t *testing.T) {
	s, ctx := mailboxStore(t)
	old := addMsg(t, s, ctx, "in", MsgReceived, "chat")
	addMsg(t, s, ctx, "in", MsgReceived, "other")
	middle := addMsg(t, s, ctx, "in", MsgReceived, "chat")
	otherPlugin := addMsg(t, s, ctx, "in", MsgReceived, "chat")
	if _, err := s.db.Exec(`UPDATE channel_messages SET plugin_id = 'other' WHERE id = ?`, otherPlugin); err != nil {
		t.Fatal(err)
	}
	archived := addMsg(t, s, ctx, "in", MsgReceived, "chat")
	if err := s.SetArchived(ctx, archived, true); err != nil {
		t.Fatal(err)
	}
	latest := addMsg(t, s, ctx, "in", MsgReceived, "chat")
	addMsg(t, s, ctx, "in", MsgQuarantined, "chat")
	addMsg(t, s, ctx, "in", MsgReceived, "other")
	list := func(before int64, limit int, want ...int64) {
		t.Helper()
		rows, err := s.ListMessagesPage(ctx, "p", MsgReceived, "inbox", "chat", before, limit)
		var got []int64
		for _, m := range rows {
			got = append(got, m.ID)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("before %d: page = %v (%v), want %v", before, got, err, want)
		}
	}
	list(0, 2, latest, middle) // A one-row page plus its lookahead.
	addMsg(t, s, ctx, "in", MsgReceived, "chat")
	list(latest, 2, middle, old)
	list(old, 2)
}

// TestTrashMessageTxRollback checks that a caller can roll back the move,
// conversation unlink and search removal together.
func TestTrashMessageTxRollback(t *testing.T) {
	s, ctx := mailboxStore(t)
	id := addMsg(t, s, ctx, "in", MsgReceived, "chat")
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := s.TrashMessageTx(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	if m, err := s.GetMessageTx(ctx, tx, id); err != nil || m.ConversationID != "" {
		t.Fatalf("inside transaction = %v (%v), want no chat link", m, err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM content_items WHERE kind = 'mail'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("inside transaction, index rows = %d (%v), want 0", n, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if m, err := s.GetReceivedMessage(ctx, id); err != nil || m.ConversationID != "chat" || !indexed(t, s, id) {
		t.Fatalf("rollback = %v (%v), want readable, linked and indexed", m, err)
	}
}

// TestSetArchived checks archiving is organizational: the message keeps its
// agent visibility and search text, the compare-and-swap refuses a repeated
// action, and a trashed message cannot be archived.
func TestSetArchived(t *testing.T) {
	s, ctx := mailboxStore(t)
	id := addMsg(t, s, ctx, "in", MsgReceived, "")
	if err := s.SetArchived(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	var archived string
	if err := s.db.QueryRow(`SELECT archived_at FROM channel_messages WHERE id = ?`, id).Scan(&archived); err != nil || archived == "" {
		t.Errorf("archived_at = %q (%v)", archived, err)
	}
	// Archived mail stays agent-visible and indexed.
	if _, err := s.GetReceivedMessage(ctx, id); err != nil {
		t.Errorf("archived message left the agent's sight: %v", err)
	}
	if !indexed(t, s, id) {
		t.Error("archived message lost its search text")
	}
	if err := s.SetArchived(ctx, id, true); err != ErrNotFound {
		t.Errorf("second archive = %v, want ErrNotFound", err)
	}
	if err := s.SetArchived(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetArchived(ctx, id, false); err != ErrNotFound {
		t.Errorf("second unarchive = %v, want ErrNotFound", err)
	}
	// A trashed message cannot be archived or unarchived.
	if err := s.TrashMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, archived2 := range []bool{true, false} {
		if err := s.SetArchived(ctx, id, archived2); err != ErrNotFound {
			t.Errorf("set archived %v on a trashed message = %v, want ErrNotFound", archived2, err)
		}
	}
}

// TestTrashMessage checks that trashing sets deleted_at, unlinks inbound mail
// from its chat while outbound mail keeps its origin chat, removes the
// message from the agent's sight and the search index at once, and refuses a
// second trash.
func TestTrashMessage(t *testing.T) {
	s, ctx := mailboxStore(t)
	in := addMsg(t, s, ctx, "in", MsgReceived, "chat-in")
	out := addMsg(t, s, ctx, "out", MsgSent, "chat-out")
	if !indexed(t, s, in) {
		t.Fatal("accepted mail was not indexed")
	}
	if err := s.TrashMessage(ctx, in); err != nil {
		t.Fatal(err)
	}
	var deleted, conv string
	if err := s.db.QueryRow(`SELECT deleted_at, conversation_id FROM channel_messages WHERE id = ?`, in).Scan(&deleted, &conv); err != nil || deleted == "" {
		t.Errorf("trashed inbound: deleted_at = %q (%v)", deleted, err)
	}
	if conv != "" {
		t.Errorf("trashed inbound mail kept its chat link %q", conv)
	}
	if indexed(t, s, in) {
		t.Error("trashed message kept its search text")
	}
	if _, err := s.GetReceivedMessage(ctx, in); err != ErrNotFound {
		t.Errorf("trashed message still agent-visible: %v", err)
	}
	if list, err := s.ListReceived(ctx, "i", 10); err != nil || len(list) != 0 {
		t.Errorf("trashed message still listed for the agent: %v %v", list, err)
	}
	if err := s.TrashMessage(ctx, in); err != ErrNotFound {
		t.Errorf("second trash = %v, want ErrNotFound", err)
	}
	// Outbound mail keeps the chat its agent wrote it from.
	if err := s.TrashMessage(ctx, out); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT conversation_id FROM channel_messages WHERE id = ?`, out).Scan(&conv); err != nil || conv != "chat-out" {
		t.Errorf("trashed outbound mail lost its origin chat: %q (%v)", conv, err)
	}
}

// TestRestoreMessage checks that restoring clears deleted_at, re-indexes
// accepted mail in the same transaction, does not recreate the chat link, and
// refuses a message that is not in the Trash.
func TestRestoreMessage(t *testing.T) {
	s, ctx := mailboxStore(t)
	id := addMsg(t, s, ctx, "in", MsgReceived, "chat-gone")
	if err := s.TrashMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	var deleted, conv string
	if err := s.db.QueryRow(`SELECT COALESCE(deleted_at, ''), conversation_id FROM channel_messages WHERE id = ?`, id).Scan(&deleted, &conv); err != nil || deleted != "" {
		t.Errorf("restored message: deleted_at = %q (%v)", deleted, err)
	}
	if conv != "" {
		t.Errorf("restore recreated the chat link %q", conv)
	}
	if !indexed(t, s, id) {
		t.Error("restored message was not re-indexed")
	}
	if _, err := s.GetReceivedMessage(ctx, id); err != nil {
		t.Errorf("restored message not agent-visible: %v", err)
	}
	if err := s.RestoreMessage(ctx, id); err != ErrNotFound {
		t.Errorf("second restore = %v, want ErrNotFound", err)
	}
	fresh := addMsg(t, s, ctx, "in", MsgReceived, "")
	if err := s.RestoreMessage(ctx, fresh); err != ErrNotFound {
		t.Errorf("restore of a message not in the Trash = %v, want ErrNotFound", err)
	}
	failed := addMsg(t, s, ctx, "out", MsgFailed, "origin")
	if err := s.SetArchived(ctx, failed, true); err != nil {
		t.Fatal(err)
	}
	if err := s.TrashMessage(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreMessage(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if m, err := s.GetMessage(ctx, failed); err != nil || m.Status != MsgFailed || m.ConversationID != "origin" {
		t.Errorf("restored mail = %v (%v), want original delivery status and chat", m, err)
	}
	if got := boxIDs(t, s, ctx, "archive"); !slices.Equal(got, []int64{failed}) {
		t.Errorf("archive after restore = %v, want [%d]", got, failed)
	}
}

// TestHardDeleteMessage checks that only a trashed message can be hard-
// deleted, that the row goes with its file snapshots, index-failure rows and
// search text in one transaction, and that an approval receipt — a plain text
// reference — survives.
func TestHardDeleteMessage(t *testing.T) {
	s, ctx := mailboxStore(t)
	id := addMsg(t, s, ctx, "in", MsgReceived, "")
	if err := s.HardDeleteMessage(ctx, id); err != ErrNotFound {
		t.Fatalf("hard delete of a message not in the Trash = %v, want ErrNotFound", err)
	}
	if err := s.TrashMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	// Rows that must cascade through their foreign keys, and the receipt that
	// must survive as plain text.
	for _, q := range []string{
		`INSERT INTO channel_message_files(message_id, position, data) VALUES (?, 0, x'00')`,
		`INSERT INTO mail_index_failures(message_id, reason) VALUES (?, 'test')`,
	} {
		if _, err := s.db.Exec(q, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO approval_receipts(kind, source, summary, requested_by, decision, decided_at)
		VALUES ('message', ?, 'summary', 'agent', 'approved', 'now')`, fmt.Sprintf("channel_messages:%d", id)); err != nil {
		t.Fatal(err)
	}
	if err := s.HardDeleteMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetMessage(ctx, id); err != ErrNotFound {
		t.Errorf("hard-deleted message still loads: %v", err)
	}
	for table, q := range map[string]string{
		"channel_message_files": `SELECT count(*) FROM channel_message_files WHERE message_id = ?`,
		"mail_index_failures":   `SELECT count(*) FROM mail_index_failures WHERE message_id = ?`,
		"content_items":         `SELECT count(*) FROM content_items WHERE kind = 'mail' AND ref = 'i/' || ?`,
	} {
		var n int
		if err := s.db.QueryRow(q, id).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s rows after hard delete = %d (%v), want 0", table, n, err)
		}
	}
	var receipts int
	if err := s.db.QueryRow(`SELECT count(*) FROM approval_receipts WHERE source = ?`, fmt.Sprintf("channel_messages:%d", id)).Scan(&receipts); err != nil || receipts != 1 {
		t.Errorf("approval receipt did not survive the hard delete: %d (%v)", receipts, err)
	}
	if err := s.HardDeleteMessage(ctx, id); err != ErrNotFound {
		t.Errorf("second hard delete = %v, want ErrNotFound", err)
	}
}
