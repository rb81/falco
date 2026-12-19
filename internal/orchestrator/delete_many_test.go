// Tests deleting several conversations at once (Loop.DeleteMany): the batch is
// all or nothing and never leaves a run slot held.
package orchestrator

import (
	"context"
	"errors"
	"testing"

	"falco/internal/inbox"
)

// TestDeleteManyIsAtomic checks that a busy or missing conversation stops the
// whole batch with nothing deleted and no slot left held, and that a free batch
// is removed together.
func TestDeleteManyIsAtomic(t *testing.T) {
	ctx := context.Background()
	loop, db, first := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	second, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	count := func() (n int) {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM conversations`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	owner, err := loop.claim(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.DeleteMany(ctx, []string{first, second}); !errors.Is(err, ErrBusy) || count() != 2 {
		t.Fatalf("busy batch: %v, %d chats left", err, count())
	}
	if err := loop.release(ctx, second, owner, "", false); err != nil {
		t.Fatal(err)
	}
	if err := loop.DeleteMany(ctx, []string{first, "missing"}); !errors.Is(err, ErrConversationNotFound) || count() != 2 {
		t.Fatalf("missing batch: %v, %d chats left", err, count())
	}
	// The first slot must have been released by the failed attempts.
	if err := loop.DeleteMany(ctx, []string{first, second}); err != nil || count() != 0 {
		t.Fatalf("free batch: %v, %d chats left", err, count())
	}
}

// TestDeleteWaitsForRunningWorkers checks that a chat whose worker is still
// running is not deleted (its rows would vanish under the worker), and that it
// can be deleted once the worker has ended.
func TestDeleteWaitsForRunningWorkers(t *testing.T) {
	ctx := context.Background()
	loop, db, id := loopFixture(t, conversationModelFunc(func(context.Context, ConversationRequest) (ConversationTurn, error) {
		return ConversationTurn{Answer: "ok"}, nil
	}), loopConfig())
	for _, q := range []string{
		`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
			VALUES ('w1', 'g', '', 'm', '[]', 1, 1, 'running', 'now', 'now')`,
		`INSERT INTO worker_origins(worker_id, conversation_id) SELECT 'w1', id FROM conversations`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteRows(ctx, tx, id); !errors.Is(err, ErrBusy) {
		t.Fatalf("running worker: %v", err)
	}
	_ = tx.Rollback()
	if _, err := db.ExecContext(ctx, `UPDATE workers SET status = 'stopped'`); err != nil {
		t.Fatal(err)
	}
	if err := loop.Delete(ctx, id); err != nil {
		t.Fatalf("after the worker ended: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM workers`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("workers left: %d, %v", n, err)
	}
}
