// Tests for the conversation management operations (manage.go): rename,
// delete and rewind, and how each interacts with the conversation's run slot.
package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/storage"
)

// manageLoop returns a loop on a fresh database with one conversation.
func manageLoop(t *testing.T) (*Loop, string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "manage.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conv, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	return &Loop{db: db}, conv
}

// TestSetTitleDuringRun locks in the documented contract: a rename does not
// take the run slot, so it succeeds while a run is active, unlike Delete,
// which must refuse with ErrBusy.
func TestSetTitleDuringRun(t *testing.T) {
	ctx := context.Background()
	l, conv := manageLoop(t)
	owner, err := l.claim(ctx, conv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.release(context.Background(), conv, owner, "", false) }()

	if err := l.SetTitle(ctx, conv, "Renamed"); err != nil {
		t.Fatalf("rename during a run: %v", err)
	}
	var title string
	if err := l.db.QueryRowContext(ctx, `SELECT title FROM conversations WHERE id = ?`, conv).Scan(&title); err != nil || title != "Renamed" {
		t.Fatalf("title after rename: %q, %v", title, err)
	}
	if err := l.Delete(ctx, conv); !errors.Is(err, ErrBusy) {
		t.Fatalf("delete during a run: want ErrBusy, got %v", err)
	}
	// Validation and missing conversations still fail.
	if err := l.SetTitle(ctx, conv, strings.Repeat("x", MaxTitleBytes+1)); err == nil {
		t.Fatal("over-long title must fail")
	}
	if err := l.SetTitle(ctx, "missing", "t"); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("rename of a missing conversation: want ErrConversationNotFound, got %v", err)
	}
}
