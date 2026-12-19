// Tests for the deletion jobs: progress, failures, cancelling, and carrying on
// after a restart.
package deletion

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"falco/internal/inbox"
	"falco/internal/orchestrator"
	"falco/internal/storage"
)

// fakeChats deletes chats straight from the table, failing for chosen ones.
type fakeChats struct {
	db   *sql.DB
	mu   sync.Mutex
	fail map[string]error
	gate chan struct{} // when set, Delete waits for it
}

func (f *fakeChats) Stop(string) bool { return false }

func (f *fakeChats) Orphans(context.Context) ([]string, error) { return nil, nil }

func (f *fakeChats) PurgeOrphan(context.Context, string) error { return nil }

func (f *fakeChats) Delete(ctx context.Context, id string) error {
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	err := f.fail[id]
	f.mu.Unlock()
	if err != nil {
		return err
	}
	_, err = f.db.ExecContext(ctx, `DELETE FROM conversations WHERE id = ?`, id)
	return err
}

// fixture opens a database with n chats.
func fixture(t *testing.T, n int) (*sql.DB, []string) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var ids []string
	for i := 0; i < n; i++ {
		id, err := inbox.CreateConversation(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return db, ids
}

// run starts the runner and returns a function that stops it and waits.
func run(t *testing.T, s *Service) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("runner did not stop")
		}
	}
}

// finished waits until a job has nothing pending.
func finished(t *testing.T, s *Service, id string) Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if j, err := s.Status(context.Background(), id); err != nil {
			t.Fatal(err)
		} else if j.Pending == 0 {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return Job{}
}

// TestJobRemovesChatsAndReportsFailures checks progress, that one busy chat
// does not stop the others, and that each removed chat is announced.
func TestJobRemovesChatsAndReportsFailures(t *testing.T) {
	db, ids := fixture(t, 3)
	chats := &fakeChats{db: db, fail: map[string]error{ids[1]: orchestrator.ErrBusy}}
	var told []string
	var mu sync.Mutex
	s := New(db, chats, func(id string) { mu.Lock(); told = append(told, id); mu.Unlock() })
	defer run(t, s)()
	job, err := s.Start(context.Background(), ids)
	if err != nil || job.Total != 3 {
		t.Fatalf("start: %+v %v", job, err)
	}
	job = finished(t, s, job.ID)
	if job.Done != 2 || job.Failed != 1 || len(job.Failures) != 1 || job.Failures[0].ID != ids[1] {
		t.Fatalf("result: %+v", job)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 2 {
		t.Fatalf("announced %v", told)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM conversations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("chats left: %d %v", n, err)
	}
}

// TestStartRejectsUnknownChat checks that one missing chat stores nothing.
func TestStartRejectsUnknownChat(t *testing.T) {
	db, ids := fixture(t, 1)
	s := New(db, &fakeChats{db: db}, nil)
	if _, err := s.Start(context.Background(), []string{ids[0], "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM deletion_jobs`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("job stored: %d %v", n, err)
	}
	if _, err := s.Status(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("status of unknown job: %v", err)
	}
}

// TestJobResumesAfterRestart checks that chats left pending when the app stops
// are removed by a new service on the same database.
func TestJobResumesAfterRestart(t *testing.T) {
	db, ids := fixture(t, 2)
	first := New(db, &fakeChats{db: db}, nil)
	job, err := first.Start(context.Background(), ids) // never run: the app "crashed"
	if err != nil {
		t.Fatal(err)
	}
	if active, err := first.Active(context.Background()); err != nil || len(active) != 1 {
		t.Fatalf("active: %v %v", active, err)
	}
	second := New(db, &fakeChats{db: db}, nil)
	defer run(t, second)()
	if got := finished(t, second, job.ID); got.Done != 2 {
		t.Fatalf("after restart: %+v", got)
	}
}

// TestShutdownKeepsChatPending checks that stopping the runner during a removal
// does not mark the chat failed.
func TestShutdownKeepsChatPending(t *testing.T) {
	db, ids := fixture(t, 1)
	chats := &fakeChats{db: db, gate: make(chan struct{})}
	s := New(db, chats, nil)
	stop := run(t, s)
	job, err := s.Start(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	stop()
	if got, _ := s.Status(context.Background(), job.ID); got.Pending != 1 || got.Failed != 0 {
		t.Fatalf("after shutdown: %+v", got)
	}
}

// TestCancelLeavesUnreachedChats checks that cancelling keeps the chats the
// runner has not reached.
func TestCancelLeavesUnreachedChats(t *testing.T) {
	db, ids := fixture(t, 3)
	s := New(db, &fakeChats{db: db}, nil)
	job, err := s.Start(context.Background(), ids) // not running yet
	if err != nil {
		t.Fatal(err)
	}
	job, err = s.Cancel(context.Background(), job.ID)
	if err != nil || job.Cancelled != 3 || job.Pending != 0 {
		t.Fatalf("cancel: %+v %v", job, err)
	}
	defer run(t, s)()
	time.Sleep(100 * time.Millisecond)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM conversations`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("chats left: %d %v", n, err)
	}
}

// TestOldFinishedJobsAreForgotten checks pruning keeps recent and pending jobs.
func TestOldFinishedJobsAreForgotten(t *testing.T) {
	db, ids := fixture(t, 2)
	s := New(db, &fakeChats{db: db}, nil)
	old, _ := s.Start(context.Background(), ids[:1])
	fresh, _ := s.Start(context.Background(), ids[1:])
	for _, q := range []string{
		`UPDATE deletion_jobs SET created_at = '2020-01-01T00:00:00Z'`,
		`UPDATE deletion_items SET state = 'done' WHERE job_id = '` + old.ID + `'`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.prune(context.Background())
	if _, err := s.Status(context.Background(), old.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old job kept: %v", err)
	}
	if _, err := s.Status(context.Background(), fresh.ID); err != nil {
		t.Fatalf("pending job lost: %v", err)
	}
}
