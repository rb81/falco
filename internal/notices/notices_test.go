// These tests check the notices service with a controllable clock: inserting,
// viewing (which marks seen), counting, expiry and owner cascades.
package notices

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"falco/internal/storage"
)

type fixture struct {
	svc *Service
	db  *sql.DB
	now time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &fixture{db: db, now: time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)}
	f.svc = New(db, Options{Now: func() time.Time { return f.now }})
	return f
}

func (f *fixture) insert(t *testing.T, ownerType, ownerID, chatID, title string) Notice {
	t.Helper()
	n, err := f.svc.Insert(context.Background(), Input{OwnerType: ownerType, OwnerID: ownerID, ChatID: chatID, Title: title, Body: "body text"})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestInsertViewAndCount checks the unseen lifecycle: insert, count, view
// (which marks seen), and that nothing is viewable once all are seen.
func TestInsertViewAndCount(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.insert(t, "timer", "1", "chat1", "Timer one")
	f.insert(t, "timer", "2", "", "Timer two")
	if n, err := f.svc.CountUnseen(ctx); err != nil || n != 2 {
		t.Fatalf("count = %d, %v", n, err)
	}
	got, err := f.svc.View(ctx, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("view = %v, %v", got, err)
	}
	for _, n := range got {
		if n.State != StateSeen || n.SeenAt == "" {
			t.Fatalf("viewed notice not marked seen: %+v", n)
		}
	}
	if n, err := f.svc.CountUnseen(ctx); err != nil || n != 0 {
		t.Fatalf("count after view = %d, %v", n, err)
	}
	if got, err := f.svc.View(ctx, 10); err != nil || len(got) != 0 {
		t.Fatalf("view with none unseen = %v, %v", got, err)
	}
	// Seen rows stay stored until their owner cascade removes them.
	var stored int
	if err := f.db.QueryRow(`SELECT count(*) FROM notices`).Scan(&stored); err != nil || stored != 2 {
		t.Fatalf("stored = %d, %v", stored, err)
	}
}

// TestViewLimit checks viewing is bounded and marks only what it returned.
func TestViewLimit(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, id := range []string{"1", "2", "3"} {
		f.insert(t, "timer", id, "", "T"+id)
	}
	got, err := f.svc.View(ctx, 2)
	if err != nil || len(got) != 2 {
		t.Fatalf("view = %v, %v", got, err)
	}
	if n, _ := f.svc.CountUnseen(ctx); n != 1 {
		t.Fatalf("unseen after limited view = %d", n)
	}
}

// TestInsertValidation checks the bounded fields are enforced.
func TestInsertValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, in := range []Input{
		{OwnerType: "", OwnerID: "1", Title: "T"},
		{OwnerType: "timer", OwnerID: "", Title: "T"},
		{OwnerType: "timer", OwnerID: "1", Title: ""},
		{OwnerType: "timer", OwnerID: "1", Title: string(make([]byte, MaxTitle+1))},
	} {
		if _, err := f.svc.Insert(ctx, in); err == nil {
			t.Fatalf("accepted invalid notice: %+v", in)
		}
	}
}

// TestDeleteForOwner checks the owner cascade returns the recorded chat ids.
func TestDeleteForOwner(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.insert(t, "timer", "1", "chat1", "T1")
	f.insert(t, "timer", "1", "chat2", "T1b")
	f.insert(t, "timer", "2", "chat3", "T2")
	chats, err := f.svc.DeleteForOwner(ctx, "timer", "1")
	if err != nil || len(chats) != 2 || chats[0] != "chat1" || chats[1] != "chat2" {
		t.Fatalf("chats = %v, %v", chats, err)
	}
	if n, _ := f.svc.CountUnseen(ctx); n != 1 {
		t.Fatalf("unseen after cascade = %d", n)
	}
}

// TestExpiry checks the ignore archive: set expiry, expired lists it, and
// deleting removes it.
func TestExpiry(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	n := f.insert(t, "channel_message", "7", "chat9", "Mail")
	if err := f.svc.SetExpiry(ctx, n.ID, f.now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.Expired(ctx, f.now.Add(23*time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("expired early = %v, %v", got, err)
	}
	got, err := f.svc.Expired(ctx, f.now.Add(24*time.Hour))
	if err != nil || len(got) != 1 || got[0].ID != n.ID {
		t.Fatalf("expired = %v, %v", got, err)
	}
	if err := f.svc.Delete(ctx, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Get(ctx, n.ID); err != ErrNotFound {
		t.Fatalf("get after delete = %v", err)
	}
}
