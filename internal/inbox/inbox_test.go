// Tests for the shared, durable conversation and worker inbox.
package inbox_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"falco/internal/inbox"
	"falco/internal/storage"
)

// TestConversationInboxKeepsOrderAndHistory checks isolation and restart recovery.
func TestConversationInboxKeepsOrderAndHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "inbox.db")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	second, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	a, b := inbox.Conversation(first), inbox.Conversation(second)
	one, err := inbox.Send(ctx, db, a, "First")
	if err != nil {
		t.Fatal(err)
	}
	other, err := inbox.Send(ctx, db, b, "Another conversation")
	if err != nil {
		t.Fatal(err)
	}
	two, err := inbox.Send(ctx, db, a, "Second")
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.Acknowledge(ctx, db, a, two); !errors.Is(err, inbox.ErrConflict) {
		t.Fatalf("out-of-order acknowledgement: %v", err)
	}
	if err := inbox.Acknowledge(ctx, db, a, other); !errors.Is(err, inbox.ErrConflict) {
		t.Fatalf("cross-conversation acknowledgement: %v", err)
	}
	if err := inbox.Acknowledge(ctx, db, a, one); err != nil {
		t.Fatal(err)
	}
	if err := inbox.Acknowledge(ctx, db, a, one); !errors.Is(err, inbox.ErrConflict) {
		t.Fatalf("duplicate acknowledgement: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pending, err := inbox.Pending(ctx, db, a, 0, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != two {
		t.Fatalf("pending after restart: %#v, %v", pending, err)
	}
	history, err := inbox.History(ctx, db, a, 0, 1)
	if err != nil || len(history) != 1 || history[0].ID != one || !history[0].Delivered {
		t.Fatalf("first history page: %#v, %v", history, err)
	}
	history, err = inbox.History(ctx, db, a, one, 10)
	if err != nil || len(history) != 1 || history[0].ID != two || history[0].Delivered {
		t.Fatalf("second history page: %#v, %v", history, err)
	}
	pending, err = inbox.Pending(ctx, db, b, 0, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != other {
		t.Fatalf("other conversation: %#v, %v", pending, err)
	}
}

// TestInboxRejectsInvalidOperations checks bounds and missing recipients.
func TestInboxRejectsInvalidOperations(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "inbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	r := inbox.Conversation(id)
	for _, text := range []string{" ", string([]byte{0xff}), strings.Repeat("x", 16385)} {
		if _, err := inbox.Send(ctx, db, r, text); err == nil {
			t.Fatal("invalid message accepted")
		}
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation("missing"), "hello"); !errors.Is(err, inbox.ErrConflict) {
		t.Fatalf("missing recipient accepted: %v", err)
	}
	if _, err := inbox.Pending(ctx, db, inbox.Conversation("missing"), 0, 1); !errors.Is(err, inbox.ErrNotFound) {
		t.Fatalf("missing recipient not reported: %v", err)
	}
	if _, err := inbox.Pending(ctx, db, r, -1, 1); err == nil {
		t.Fatal("negative cursor accepted")
	}
	if _, err := inbox.History(ctx, db, r, 0, 101); err == nil {
		t.Fatal("oversized page accepted")
	}
	if _, err := inbox.Send(ctx, db, inbox.Recipient{}, "hello"); err == nil {
		t.Fatal("empty recipient accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := inbox.Send(cancelled, db, r, "not saved"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled send: %v", err)
	}
	messages, err := inbox.History(ctx, db, r, 0, 10)
	if err != nil || len(messages) != 0 {
		t.Fatalf("invalid or cancelled message was saved: %#v, %v", messages, err)
	}
}

// TestPendingLimitIsAtomic prevents concurrent senders from exceeding the limit.
func TestPendingLimitIsAtomic(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "inbox.db")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	other, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 999; i++ {
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_messages(conversation_id, content, created_at)
			VALUES (?, 'queued', '2026-01-01T00:00:00Z')`, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	outcomes := make(chan error, 2)
	var wg sync.WaitGroup
	for _, connection := range []bool{false, true} {
		wg.Add(1)
		go func(useOther bool) {
			defer wg.Done()
			conn := db
			if useOther {
				conn = other
			}
			_, err := inbox.Send(ctx, conn, inbox.Conversation(id), "last")
			outcomes <- err
		}(connection)
	}
	wg.Wait()
	close(outcomes)
	var success, conflict int
	for err := range outcomes {
		switch {
		case err == nil:
			success++
		case errors.Is(err, inbox.ErrConflict):
			conflict++
		default:
			t.Fatalf("concurrent send failed: %v", err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("successes: %d, conflicts: %d", success, conflict)
	}
}
