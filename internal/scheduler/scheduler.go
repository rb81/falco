// Package scheduler runs queued workers in the background and wakes idle
// conversations. See docs/scheduler.md.
//
// This file holds the worker pool: it repeatedly asks the runner to claim and
// run the next queued worker, never exceeding the configured concurrency.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"falco/internal/workers"
)

const (
	// hardMaxWorkers caps any configured concurrency value.
	hardMaxWorkers = 64
	// defaultPoll is how often the pool checks for queued workers when not notified.
	defaultPoll = 2 * time.Second
)

// WorkerRunner claims and runs one queued worker. runner.Runner implements it.
// It returns workers.ErrQueueEmpty when nothing is queued.
type WorkerRunner interface {
	RunNext(ctx context.Context) (string, error)
}

// Config supplies the pool's collaborators. All functions are optional except
// Runner and MaxWorkers.
type Config struct {
	Runner WorkerRunner
	// MaxWorkers returns the current concurrency limit. It is read on every
	// cycle, so settings changes apply without a restart.
	MaxWorkers func(ctx context.Context) (int, error)
	// Recover runs once at startup, normally workers.Store.Recover.
	Recover func(ctx context.Context) (int, error)
	// Poll is the idle check interval; zero means two seconds.
	Poll time.Duration
	// OnError receives infrastructure errors (not worker outcomes).
	OnError func(error)
	// OnRun is called after each worker run ends, with the worker ID and the
	// runner's result (limits and stops are returned as errors). It must not block.
	OnRun func(workerID string, err error)
}

// Scheduler is a bounded background worker pool.
type Scheduler struct {
	cfg     Config
	wake    chan struct{}
	mu      sync.Mutex
	running int
	// wanted records a notification that arrived since the last cycle began,
	// so a finishing run can re-check the queue if the pool was full.
	wanted bool
}

// New validates the configuration.
func New(cfg Config) (*Scheduler, error) {
	if cfg.Runner == nil || cfg.MaxWorkers == nil || cfg.Poll < 0 {
		return nil, errors.New("invalid scheduler configuration")
	}
	if cfg.Poll == 0 {
		cfg.Poll = defaultPoll
	}
	return &Scheduler{cfg: cfg, wake: make(chan struct{}, 1)}, nil
}

// Notify asks the pool to check the queue now. It never blocks, so it is safe
// to call from a spawn hook.
func (s *Scheduler) Notify() {
	s.mu.Lock()
	s.wanted = true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Running reports how many runs are in progress.
func (s *Scheduler) Running() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Run recovers interrupted workers, then schedules work until ctx ends.
// It returns after every started run has finished. The only error is a failed
// startup recovery, because starting workers on an unknown state is unsafe.
func (s *Scheduler) Run(ctx context.Context) error {
	if s.cfg.Recover != nil {
		if _, err := s.cfg.Recover(ctx); err != nil {
			return fmt.Errorf("recover workers: %w", err)
		}
	}
	var wg sync.WaitGroup
	timer := time.NewTimer(s.cfg.Poll)
	defer timer.Stop()
	for {
		s.fill(ctx, &wg)
		select {
		case <-ctx.Done():
			wg.Wait()
			return nil
		case <-s.wake:
		case <-timer.C:
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(s.cfg.Poll)
	}
}

// fill starts attempts until the configured limit is reached. An attempt that
// finds an empty queue ends at once and does not trigger another cycle, so an
// idle pool does not spin.
func (s *Scheduler) fill(ctx context.Context, wg *sync.WaitGroup) {
	if ctx.Err() != nil {
		return
	}
	limit, err := s.cfg.MaxWorkers(ctx)
	if err != nil || limit < 1 {
		if err == nil {
			err = fmt.Errorf("invalid worker limit %d", limit)
		}
		s.report(fmt.Errorf("read worker limit: %w", err))
		return
	}
	limit = min(limit, hardMaxWorkers)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wanted = false
	for s.running < limit {
		s.running++
		wg.Add(1)
		go s.attempt(ctx, wg)
	}
}

// attempt claims and runs one worker, then frees its slot.
func (s *Scheduler) attempt(ctx context.Context, wg *sync.WaitGroup) {
	defer wg.Done()
	id, err := s.cfg.Runner.RunNext(ctx)
	s.mu.Lock()
	s.running--
	renotify := s.wanted
	s.mu.Unlock()
	if renotify {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	switch {
	case id != "":
		if s.cfg.OnRun != nil {
			s.cfg.OnRun(id, err)
		}
		// A slot is free and more work may be queued.
		s.Notify()
	case errors.Is(err, workers.ErrQueueEmpty), ctx.Err() != nil:
	case err != nil:
		// Not retried until the next poll or spawn notification, so failures cannot spin.
		s.report(err)
	}
}

// report passes an infrastructure error to the optional hook.
func (s *Scheduler) report(err error) {
	if s.cfg.OnError != nil {
		s.cfg.OnError(err)
	}
}
