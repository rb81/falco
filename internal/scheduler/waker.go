// This file wakes idle conversations: when messages or worker completions are
// waiting and no orchestrator run is active, it starts a run.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"falco/internal/orchestrator"
)

const (
	defaultSweep         = 30 * time.Second
	defaultWakeRuns      = 4
	maxWakeRuns          = 64
	maxRememberedWakeups = 4096
)

// Conversations is what the waker needs from an orchestrator loop;
// *orchestrator.Loop implements it.
type Conversations interface {
	Run(ctx context.Context, id string) (string, error)
	HasPending(ctx context.Context, id string) (bool, error)
	PendingConversations(ctx context.Context) ([]string, error)
}

// WakerConfig supplies the waker's collaborators.
type WakerConfig struct {
	Conversations Conversations
	// Origin maps a worker to its conversation (workers.Store.Origin). It is
	// only needed for WakeWorker.
	Origin func(ctx context.Context, workerID string) (string, error)
	// MaxRuns bounds simultaneous conversation runs; zero means four.
	MaxRuns int
	// Sweep is how often all pending conversations are rechecked; zero means 30 seconds.
	Sweep time.Duration
	// OnError receives run and lookup errors; the conversation ID may be empty.
	OnError func(conversationID string, err error)
}

// Waker starts orchestrator runs for conversations with waiting messages.
type Waker struct {
	cfg     WakerConfig
	kick    chan struct{}
	mu      sync.Mutex
	want    map[string]bool
	running map[string]bool
	// dirty marks a wake request that arrived during a run.
	dirty map[string]bool
}

// NewWaker validates the configuration.
func NewWaker(cfg WakerConfig) (*Waker, error) {
	if cfg.Conversations == nil || cfg.MaxRuns < 0 || cfg.MaxRuns > maxWakeRuns || cfg.Sweep < 0 {
		return nil, errors.New("invalid waker configuration")
	}
	if cfg.MaxRuns == 0 {
		cfg.MaxRuns = defaultWakeRuns
	}
	if cfg.Sweep == 0 {
		cfg.Sweep = defaultSweep
	}
	return &Waker{
		cfg: cfg, kick: make(chan struct{}, 1),
		want: map[string]bool{}, running: map[string]bool{}, dirty: map[string]bool{},
	}, nil
}

// Wake asks for a run of the conversation if it has pending messages. Call it
// after storing a user message. It never blocks. If a run is already active,
// another check happens when that run ends; at most one run per conversation
// exists at a time.
func (w *Waker) Wake(conversationID string) {
	if conversationID == "" {
		return
	}
	w.mu.Lock()
	if w.running[conversationID] {
		w.dirty[conversationID] = true
	} else if len(w.want) < maxRememberedWakeups {
		w.want[conversationID] = true
	}
	w.mu.Unlock()
	w.signal()
}

// WakeWorker wakes the conversation that created the worker. Use it from the
// scheduler's OnRun hook after a worker finishes.
func (w *Waker) WakeWorker(ctx context.Context, workerID string) {
	if w.cfg.Origin == nil {
		return
	}
	id, err := w.cfg.Origin(ctx, workerID)
	if err != nil {
		w.report("", fmt.Errorf("find worker conversation: %w", err))
		return
	}
	w.Wake(id)
}

// signal nudges the dispatch loop without blocking.
func (w *Waker) signal() {
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// report passes an error to the optional hook.
func (w *Waker) report(id string, err error) {
	if w.cfg.OnError != nil {
		w.cfg.OnError(id, err)
	}
}

// Run wakes conversations that already have pending messages, then serves
// Wake calls and periodic sweeps until ctx ends. It returns after every
// started run has finished.
func (w *Waker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	ticker := time.NewTicker(w.cfg.Sweep)
	defer ticker.Stop()
	w.sweep(ctx)
	for {
		w.dispatch(ctx, &wg)
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-w.kick:
		case <-ticker.C:
			w.sweep(ctx)
		}
	}
}

// sweep queues every conversation that has pending messages, which covers
// startup and messages whose wake call was missed.
func (w *Waker) sweep(ctx context.Context) {
	ids, err := w.cfg.Conversations.PendingConversations(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.report("", err)
		}
		return
	}
	for _, id := range ids {
		w.Wake(id)
	}
}

// dispatch starts runs for requested conversations up to the concurrency limit.
func (w *Waker) dispatch(ctx context.Context, wg *sync.WaitGroup) {
	if ctx.Err() != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ids := make([]string, 0, len(w.want))
	for id := range w.want {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if len(w.running) >= w.cfg.MaxRuns {
			return
		}
		delete(w.want, id)
		w.running[id] = true
		wg.Add(1)
		go w.run(ctx, wg, id)
	}
}

// run starts the orchestrator only when something is waiting, then repeats the
// request if another wake arrived meanwhile.
func (w *Waker) run(ctx context.Context, wg *sync.WaitGroup, id string) {
	defer wg.Done()
	pending, err := w.cfg.Conversations.HasPending(ctx, id)
	if err == nil && pending {
		_, err = w.cfg.Conversations.Run(ctx, id)
	}
	if err != nil && ctx.Err() == nil {
		w.report(id, err)
	}
	w.mu.Lock()
	delete(w.running, id)
	again := w.dirty[id]
	delete(w.dirty, id)
	if again {
		w.want[id] = true
	}
	w.mu.Unlock()
	// A freed slot may let a waiting conversation start.
	w.signal()
}

var _ Conversations = (*orchestrator.Loop)(nil)
