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
