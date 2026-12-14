// These tests check the timer service with a controllable clock and a fake
// performer: reminders, scheduled operations, repeats, missed and uncertain
// outcomes, claiming, limits and cancelling.
package timers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

const testPlugin = `/*
---
id: testmail
name: Test mail
version: 1.0.0
adapter: channel
purpose: Test channel.
identifiers: [email]
permissions:
  helpers: [log]
---
*/
throw new Error('not executed');`

type fakePerf struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakePerf) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakePerf) Perform(_ context.Context, inst, op string, args []byte, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, inst+"/"+op+"/"+key)
	return "ok", f.err
}
func (f *fakePerf) Schedulable(_ context.Context, _, op string) bool { return op == "send" }

type fixture struct {
	svc   *Service
	perf  *fakePerf
	now   time.Time
	notes []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := os.Mkdir(filepath.Join(dir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	store := plugins.NewStore(db, sec, skills.New(db))
	p, err := store.InstallBuiltIn(ctx, testPlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "mail", PluginID: p.ID, PluginVersion: p.Version,
		Name: "Mail", Enabled: true, Deletable: true, ApprovePermissions: true}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{perf: &fakePerf{}, now: time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)}
	f.svc = New(db, f.perf, Options{
		Now: func() time.Time { return f.now },
		Notify: func(_ context.Context, conv, text string) error {
			f.notes = append(f.notes, conv+": "+text)
			return nil
		},
		IsUncertain: func(err error) bool { return strings.Contains(err.Error(), "uncertain") },
	})
	return f
}

func (f *fixture) sendTimer(t *testing.T, at time.Duration, every int) Timer {
	t.Helper()
	tm, err := f.svc.Create(context.Background(), CreateInput{ConversationID: "c1", InstanceID: "mail", Operation: "send",
		Args: json.RawMessage(`{"body":"x"}`), Title: "Send it", RunAt: f.now.Add(at), EverySeconds: every, CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

// TestReminderFires checks a reminder is delivered once, on time.
func TestReminderFires(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tm, err := f.svc.Create(ctx, CreateInput{ConversationID: "c1", Text: "stand up", Title: "Standup", RunAt: f.now.Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	f.svc.fireDue(ctx)
	if len(f.notes) != 0 {
		t.Fatal("fired early")
	}
	f.now = f.now.Add(time.Hour)
	f.svc.fireDue(ctx)
	f.svc.fireDue(ctx)
	if len(f.notes) != 1 || !strings.Contains(f.notes[0], "stand up") {
		t.Fatalf("notes: %v", f.notes)
	}
	if got, _ := f.svc.Get(ctx, tm.ID); got.Status != StatusDone {
		t.Fatalf("status %s", got.Status)
	}
}

// TestOperationRunsWithStableKey checks scheduled operations reach the performer.
func TestOperationRunsWithStableKey(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tm := f.sendTimer(t, time.Minute, 0)
	f.now = f.now.Add(time.Minute)
	f.svc.fireDue(ctx)
	if len(f.perf.calls) != 1 || !strings.HasPrefix(f.perf.calls[0], "mail/send/timer-1-") {
		t.Fatalf("calls: %v", f.perf.calls)
	}
	if got, _ := f.svc.Get(ctx, tm.ID); got.Status != StatusDone {
		t.Fatalf("status %s", got.Status)
	}
}

// TestRepeatAndMissed checks repeats skip missed occurrences and late one-shots are missed.
func TestRepeatAndMissed(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	rep := f.sendTimer(t, time.Minute, 3600)
	one := f.sendTimer(t, time.Minute, 0)
	f.now = f.now.Add(5 * time.Hour) // Falco was off
	f.svc.fireDue(ctx)
	if len(f.perf.calls) != 0 {
		t.Fatalf("late timers ran: %v", f.perf.calls)
	}
	if got, _ := f.svc.Get(ctx, one.ID); got.Status != StatusMissed {
		t.Fatalf("one-shot %s", got.Status)
	}
	got, _ := f.svc.Get(ctx, rep.ID)
	next, _ := time.Parse(time.RFC3339, got.RunAt)
	if got.Status != StatusPending || !next.After(f.now) {
		t.Fatalf("repeat: %+v", got)
	}
	f.now = next
	f.svc.fireDue(ctx)
	if len(f.perf.calls) != 1 {
		t.Fatalf("repeat did not run: %v", f.perf.calls)
	}
}

// TestFailureAndUncertain checks errors are recorded, reported and not retried.
func TestFailureAndUncertain(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	failing := f.sendTimer(t, 0, 0)
	f.perf.err = errors.New("boom")
	f.svc.fireDue(ctx)
	if got, _ := f.svc.Get(ctx, failing.ID); got.Status != StatusFailed || got.Detail != "boom" {
		t.Fatalf("failed: %+v", got)
	}
	unsure := f.sendTimer(t, 0, 3600)
	f.perf.err = errors.New("delivery is uncertain")
	f.svc.fireDue(ctx)
	got, _ := f.svc.Get(ctx, unsure.ID)
	if got.Status != StatusUncertain {
		t.Fatalf("uncertain repeat must stop: %+v", got)
	}
	n := len(f.perf.calls)
	f.now = f.now.Add(2 * time.Hour)
	f.svc.fireDue(ctx)
	if len(f.perf.calls) != n || len(f.notes) != 2 {
		t.Fatalf("retried or unreported: %d calls, notes %v", len(f.perf.calls)-n, f.notes)
	}
}

// TestCreateValidation checks limits and what may be scheduled.
func TestCreateValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	ok := CreateInput{ConversationID: "c", InstanceID: "mail", Operation: "send", Args: json.RawMessage(`{}`), Title: "t", RunAt: f.now.Add(time.Hour), CreatedBy: "agent"}
	mut := map[string]func(*CreateInput){
		"past":        func(c *CreateInput) { c.RunAt = f.now.Add(-time.Hour) },
		"far":         func(c *CreateInput) { c.RunAt = f.now.Add(2 * MaxHorizon) },
		"fast repeat": func(c *CreateInput) { c.EverySeconds = 10 },
		"not allowed": func(c *CreateInput) { c.Operation = "delete_everything" },
		"bad args":    func(c *CreateInput) { c.Args = json.RawMessage(`[1]`) },
		"no title":    func(c *CreateInput) { c.Title = " " },
		"bad creator": func(c *CreateInput) { c.CreatedBy = "plugin" },
		"empty text":  func(c *CreateInput) { c.InstanceID = ""; c.Text = "" },
	}
	for name, m := range mut {
		in := ok
		m(&in)
		if _, err := f.svc.Create(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for i := 0; i < MaxPending; i++ {
		if _, err := f.svc.Create(ctx, ok); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.svc.Create(ctx, ok); !errors.Is(err, ErrTooMany) {
		t.Fatalf("cap: %v", err)
	}
}

// TestCancelAndRecover checks cancelling and crash recovery.
func TestCancelAndRecover(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	tm := f.sendTimer(t, 0, 0)
	if err := f.svc.Cancel(ctx, tm.ID); err != nil {
		t.Fatal(err)
	}
	f.svc.fireDue(ctx)
	if len(f.perf.calls) != 0 {
		t.Fatal("cancelled timer ran")
	}
	if err := f.svc.Cancel(ctx, tm.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double cancel: %v", err)
	}
	r := f.sendTimer(t, 0, 0)
	_, _ = f.svc.db.Exec(`UPDATE timers SET status = 'running' WHERE id = ?`, r.ID)
	if err := f.svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.svc.Get(ctx, r.ID); got.Status != StatusUncertain {
		t.Fatalf("recover: %s", got.Status)
	}
}

// TestRunLoopFires checks the real loop picks up a due timer.
func TestRunLoopFires(t *testing.T) {
	f := newFixture(t)
	f.now = time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.svc.Run(ctx)
	f.sendTimer(t, 0, 0)
	for i := 0; i < 100 && f.perf.count() == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if f.perf.count() != 1 {
		t.Fatal("loop did not fire the timer")
	}
}
