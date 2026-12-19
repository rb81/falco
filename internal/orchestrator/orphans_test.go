// Tests for leftover cleanup: a live chat's workers must not be stopped by
// PurgeOrphan, which is only for chats that no longer exist.
package orchestrator

import (
	"context"
	"testing"
)

// TestPurgeOrphanLeavesLiveChatWorkers checks that calling PurgeOrphan for an
// existing chat does nothing, in particular not stopping its workers.
func TestPurgeOrphanLeavesLiveChatWorkers(t *testing.T) {
	ctx := context.Background()
	model := conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	})
	loop, db, id := loopFixture(t, model, loopConfig())
	w, err := loop.gateway.workers.CreateForConversation(ctx, definition(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.PurgeOrphan(ctx, id); err != nil {
		t.Fatal(err)
	}
	var status string
	var stopRequested int
	if err := db.QueryRowContext(ctx, `SELECT status, stop_requested FROM workers WHERE id = ?`, w.ID).Scan(&status, &stopRequested); err != nil {
		t.Fatal(err)
	}
	if status != "queued" || stopRequested != 0 {
		t.Fatalf("a live chat's worker was stopped: status %q stop_requested %d", status, stopRequested)
	}
	var origins, chats int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM worker_origins WHERE worker_id = ? AND conversation_id = ?`, w.ID, id).Scan(&origins); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM conversations WHERE id = ?`, id).Scan(&chats); err != nil {
		t.Fatal(err)
	}
	if origins != 1 || chats != 1 {
		t.Fatalf("live chat touched: origins %d chats %d", origins, chats)
	}
}
