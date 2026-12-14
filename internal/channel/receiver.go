// This file runs the background loop that keeps every inbound channel up to
// date. For each enabled instance whose plugin declares inbound support it
// repeats: fetch what is new, then wait for news (the plugin's "watch", when
// it has one) or sleep. The loop knows nothing about any protocol.
package channel

import (
	"context"
	"sync"
	"time"
)

// ReceiverOptions tune the loop. Zero values select the defaults.
type ReceiverOptions struct {
	// Rescan is how often the set of inbound instances is re-read.
	Rescan time.Duration
	// PollEvery is the wait between fetches for a plugin without watch.
	PollEvery time.Duration
	// MinCycle is the shortest time between two fetches of one instance, so a
	// misbehaving plugin cannot make the loop spin.
	MinCycle time.Duration
	// MaxBackoff caps the growing wait after errors.
	MaxBackoff time.Duration
}

// Receiver keeps inbound channels polled.
type Receiver struct {
	c    *Client
	opts ReceiverOptions

	mu     sync.Mutex
	errors map[string]string
}

// NewReceiver creates a Receiver for a client.
func NewReceiver(c *Client, opts ReceiverOptions) *Receiver {
	if opts.Rescan <= 0 {
		opts.Rescan = 30 * time.Second
	}
	if opts.PollEvery <= 0 {
		opts.PollEvery = 5 * time.Minute
	}
	if opts.MinCycle <= 0 {
		opts.MinCycle = 5 * time.Second
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = 5 * time.Minute
	}
	return &Receiver{c: c, opts: opts, errors: map[string]string{}}
}

// LastError returns the latest receive problem of an instance, or "".
func (r *Receiver) LastError(instanceID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.errors[instanceID]
}

// setError remembers (or clears) the latest problem of an instance.
func (r *Receiver) setError(id string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		delete(r.errors, id)
		return
	}
	r.errors[id] = boundedDetail(err.Error())
}

// Run blocks until ctx ends, starting a worker for each inbound instance and
// stopping workers whose instance was disabled, changed or removed.
func (r *Receiver) Run(ctx context.Context) {
	running := map[string]context.CancelFunc{}
	var wg sync.WaitGroup
	defer func() {
		for _, cancel := range running {
			cancel()
		}
		wg.Wait()
	}()
	for {
		want := r.eligible(ctx)
		for id, cancel := range running {
			if !want[id] {
				cancel()
				delete(running, id)
			}
		}
		for id := range want {
			if _, ok := running[id]; ok {
				continue
			}
			wctx, cancel := context.WithCancel(ctx)
			running[id] = cancel
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				r.work(wctx, id)
			}(id)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.opts.Rescan):
		}
	}
}

// eligible returns the enabled instances whose plugin can receive.
func (r *Receiver) eligible(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	insts, err := r.c.plugins.ListInstances(ctx)
	if err != nil {
		return out
	}
	for _, inst := range insts {
		if _, p, err := r.c.instance(ctx, inst.ID); err == nil && inst.Enabled && p.Meta.Inbound != nil {
			out[inst.ID] = true
		}
	}
	return out
}

// work is the loop of one instance.
func (r *Receiver) work(ctx context.Context, id string) {
	backoff := time.Duration(0)
	for ctx.Err() == nil {
		started := time.Now()
		_, err := r.c.Poll(ctx, id)
		if err == nil && r.c.watches(ctx, id) {
			_, err = r.c.Watch(ctx, id, MaxWatch)
		}
		if ctx.Err() != nil {
			return
		}
		r.setError(id, err)
		wait := r.opts.PollEvery
		switch {
		case err != nil:
			backoff = min(max(backoff*2, 30*time.Second), r.opts.MaxBackoff)
			wait = backoff
		case r.c.watches(ctx, id):
			backoff = 0
			wait = max(r.opts.MinCycle-time.Since(started), 0)
		default:
			backoff = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// watches reports whether the instance's plugin implements watch.
func (c *Client) watches(ctx context.Context, instanceID string) bool {
	_, p, err := c.instance(ctx, instanceID)
	return err == nil && p.Meta.Inbound != nil && p.Meta.Inbound.Watch
}
