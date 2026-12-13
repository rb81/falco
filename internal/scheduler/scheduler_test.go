// Tests for the background worker pool and the conversation waker.
package scheduler

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/workers"
)

// fakeRunner serves a fixed number of jobs and records concurrency.
type fakeRunner struct {
	mu       sync.Mutex
	jobs     int
	active   int
	peak     int
	done     int
	calls    int
	hold     chan struct{}
	failWith error
}

// RunNext claims a job if any remain, holds it until released and records the peak.
func (f *fakeRunner) RunNext(ctx context.Context) (string, error) {
	f.mu.Lock()
	f.calls++
	if f.failWith != nil {
		f.mu.Unlock()
		return "", f.failWith
	}
	if f.jobs == 0 {
		f.mu.Unlock()
		return "", workers.ErrQueueEmpty
	}
	f.jobs--
	f.active++
	f.peak = max(f.peak, f.active)
	f.mu.Unlock()
	select {
	case <-f.hold:
	case <-ctx.Done():
	}
	f.mu.Lock()
	f.active--
	f.done++
	f.mu.Unlock()
	return "w", nil
}

// addJobs queues more fake work.
func (f *fakeRunner) addJobs(n int) {
	f.mu.Lock()
	f.jobs += n
	f.mu.Unlock()
}

// stats returns peak concurrency and completed runs.
func (f *fakeRunner) stats() (peak, done, calls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peak, f.done, f.calls
}

// eventually polls a condition for a short time.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// start runs a scheduler and returns a stop function that waits for it.
func start(t *testing.T, s *Scheduler) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- s.Run(ctx) }()
	return func() error { cancel(); return <-errc }
}

// TestCapAndLiveSettings checks the cap is never exceeded and a raised cap applies.
func TestCapAndLiveSettings(t *testing.T) {
	f := &fakeRunner{jobs: 6, hold: make(chan struct{})}
	var limit atomic.Int64
	limit.Store(2)
	s, err := New(Config{Runner: f, Poll: time.Hour,
		MaxWorkers: func(context.Context) (int, error) { return int(limit.Load()), nil }})
	if err != nil {
		t.Fatal(err)
	}
	stop := start(t, s)
	s.Notify()
	eventually(t, "two running", func() bool { return s.Running() == 2 })
	time.Sleep(20 * time.Millisecond)
	if peak, _, _ := f.stats(); peak != 2 {
		t.Fatalf("peak %d, want 2", peak)
	}
	limit.Store(4)
	s.Notify()
	eventually(t, "four running", func() bool { p, _, _ := f.stats(); return p == 4 })
	close(f.hold)
	eventually(t, "all done", func() bool { _, d, _ := f.stats(); return d == 6 })
	if peak, _, _ := f.stats(); peak > 4 {
		t.Fatalf("peak %d exceeds cap", peak)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// TestNotifyWakesImmediately checks a spawn notification runs work without waiting for the poll.
func TestNotifyWakesImmediately(t *testing.T) {
	f := &fakeRunner{hold: make(chan struct{})}
	close(f.hold)
	s, _ := New(Config{Runner: f, Poll: time.Hour,
		MaxWorkers: func(context.Context) (int, error) { return 1, nil }})
	stop := start(t, s)
	time.Sleep(20 * time.Millisecond)
	f.addJobs(1)
	s.Notify()
	eventually(t, "job run", func() bool { _, d, _ := f.stats(); return d == 1 })
	_ = stop()
}

// TestErrorsDoNotSpin checks failing claims are reported at the poll rate only.
func TestErrorsDoNotSpin(t *testing.T) {
	f := &fakeRunner{failWith: errors.New("database unavailable")}
	var reported atomic.Int64
	s, _ := New(Config{Runner: f, Poll: 20 * time.Millisecond,
		MaxWorkers: func(context.Context) (int, error) { return 2, nil },
		OnError:    func(error) { reported.Add(1) }})
	stop := start(t, s)
	time.Sleep(150 * time.Millisecond)
	_ = stop()
	if _, _, calls := f.stats(); calls > 40 || reported.Load() == 0 {
		t.Fatalf("calls %d reported %d", calls, reported.Load())
	}
}

// TestLimitReadErrorAndStartupRecovery checks bad settings are reported and recovery runs first.
func TestLimitReadErrorAndStartupRecovery(t *testing.T) {
	f := &fakeRunner{jobs: 1, hold: make(chan struct{})}
	var recovered, reported atomic.Int64
	s, _ := New(Config{Runner: f, Poll: 10 * time.Millisecond,
		MaxWorkers: func(context.Context) (int, error) { return 0, nil },
		Recover:    func(context.Context) (int, error) { recovered.Add(1); return 0, nil },
		OnError:    func(error) { reported.Add(1) }})
	stop := start(t, s)
	eventually(t, "error reported", func() bool { return reported.Load() > 0 })
	_ = stop()
	if _, _, calls := f.stats(); calls != 0 || recovered.Load() != 1 {
		t.Fatalf("calls %d recovered %d", calls, recovered.Load())
	}
	bad, _ := New(Config{Runner: f, MaxWorkers: func(context.Context) (int, error) { return 1, nil },
		Recover: func(context.Context) (int, error) { return 0, errors.New("boom") }})
	if err := bad.Run(context.Background()); err == nil {
		t.Fatal("recovery failure was ignored")
	}
}

// TestStopWaitsForRuns checks Run returns only after active runs end.
func TestStopWaitsForRuns(t *testing.T) {
	f := &fakeRunner{jobs: 2, hold: make(chan struct{})}
	s, _ := New(Config{Runner: f, Poll: time.Hour,
		MaxWorkers: func(context.Context) (int, error) { return 2, nil }})
	stop := start(t, s)
	s.Notify()
	eventually(t, "running", func() bool { return s.Running() == 2 })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, done, _ := f.stats(); done != 2 || s.Running() != 0 {
		t.Fatalf("done %d running %d", done, s.Running())
	}
}

// TestNewRejectsInvalidConfig covers constructor validation.
func TestNewRejectsInvalidConfig(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("empty config accepted")
	}
}

// fakeConversations records runs and simulates pending messages.
type fakeConversations struct {
	mu      sync.Mutex
	pending map[string]bool
	runs    map[string]int
	active  map[string]int
	overlap bool
	block   chan struct{}
	err     error
}

// Run records the run, flags overlapping runs and clears the pending state.
func (c *fakeConversations) Run(ctx context.Context, id string) (string, error) {
	c.mu.Lock()
	c.runs[id]++
	c.active[id]++
	if c.active[id] > 1 {
		c.overlap = true
	}
	c.pending[id] = false
	c.mu.Unlock()
	if c.block != nil {
		select {
		case <-c.block:
		case <-ctx.Done():
		}
	}
	c.mu.Lock()
	c.active[id]--
	c.mu.Unlock()
	return "ok", c.err
}

// HasPending reports the simulated state.
func (c *fakeConversations) HasPending(_ context.Context, id string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pending[id], nil
}

// PendingConversations lists simulated pending conversations.
func (c *fakeConversations) PendingConversations(context.Context) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for id, p := range c.pending {
		if p {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// setPending marks messages as waiting.
func (c *fakeConversations) setPending(id string) {
	c.mu.Lock()
	c.pending[id] = true
	c.mu.Unlock()
}

// runCount returns runs started for a conversation.
func (c *fakeConversations) runCount(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs[id]
}

// newFake builds a fake with empty state.
func newFake() *fakeConversations {
	return &fakeConversations{pending: map[string]bool{}, runs: map[string]int{}, active: map[string]int{}}
}

// TestWakerStartupSweepAndWake checks pending conversations run at startup and on Wake,
// and that Wake without pending messages does not run the model.
func TestWakerStartupSweepAndWake(t *testing.T) {
	c := newFake()
	c.setPending("a")
	w, err := NewWaker(WakerConfig{Conversations: c, Sweep: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	eventually(t, "startup run", func() bool { return c.runCount("a") == 1 })
	w.Wake("b")
	time.Sleep(30 * time.Millisecond)
	if c.runCount("b") != 0 {
		t.Fatal("ran a conversation with nothing pending")
	}
	c.setPending("b")
	w.Wake("b")
	eventually(t, "wake run", func() bool { return c.runCount("b") == 1 })
	cancel()
	<-done
}

// TestWakerSerializesAndRepeats checks one run per conversation, with a follow-up run for a wake during a run.
func TestWakerSerializesAndRepeats(t *testing.T) {
	c := newFake()
	c.block = make(chan struct{})
	var reported atomic.Int64
	w, _ := NewWaker(WakerConfig{Conversations: c, Sweep: time.Hour,
		OnError: func(string, error) { reported.Add(1) }})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	c.setPending("a")
	w.Wake("a")
	eventually(t, "first run", func() bool { return c.runCount("a") == 1 })
	c.setPending("a")
	w.Wake("a")
	w.Wake("a")
	time.Sleep(30 * time.Millisecond)
	if c.runCount("a") != 1 {
		t.Fatal("second run started during the first")
	}
	close(c.block)
	eventually(t, "follow-up run", func() bool { return c.runCount("a") == 2 })
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done
	if c.overlap || c.runCount("a") != 2 {
		t.Fatalf("overlap %v runs %d", c.overlap, c.runCount("a"))
	}
}

// TestWakerBoundsAndReports checks the run cap and error reporting.
func TestWakerBoundsAndReports(t *testing.T) {
	c := newFake()
	c.block = make(chan struct{})
	c.err = errors.New("model failed")
	var reported atomic.Int64
	w, _ := NewWaker(WakerConfig{Conversations: c, MaxRuns: 2, Sweep: time.Hour,
		OnError: func(string, error) { reported.Add(1) }})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	for _, id := range []string{"a", "b", "c"} {
		c.setPending(id)
		w.Wake(id)
	}
	eventually(t, "two runs", func() bool {
		return c.runCount("a")+c.runCount("b")+c.runCount("c") == 2
	})
	time.Sleep(30 * time.Millisecond)
	if n := c.runCount("a") + c.runCount("b") + c.runCount("c"); n != 2 {
		t.Fatalf("%d runs exceed cap", n)
	}
	close(c.block)
	eventually(t, "third run and errors", func() bool { return c.runCount("c") == 1 && reported.Load() == 3 })
	cancel()
	<-done
}

// TestWakerWakeWorker checks a worker is mapped to its conversation.
func TestWakerWakeWorker(t *testing.T) {
	c := newFake()
	c.setPending("conv")
	w, _ := NewWaker(WakerConfig{Conversations: c, Sweep: time.Hour,
		Origin: func(_ context.Context, id string) (string, error) {
			if id == "w1" {
				return "conv", nil
			}
			return "", nil
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	eventually(t, "startup run", func() bool { return c.runCount("conv") == 1 })
	c.setPending("conv")
	w.WakeWorker(ctx, "w1")
	w.WakeWorker(ctx, "other")
	eventually(t, "worker wake", func() bool { return c.runCount("conv") == 2 })
	cancel()
	<-done
	if _, err := NewWaker(WakerConfig{}); err == nil {
		t.Fatal("missing conversations accepted")
	}
}
