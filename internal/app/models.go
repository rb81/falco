// This file holds the small wrappers the application puts around the model
// clients: the orchestrator model gets live streaming and the approved-tool
// list, workers get the documentation of their tools, and conversation runs
// carry their conversation ID so streamed text reaches the right browser.
package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"falco/internal/inference"
	"falco/internal/orchestrator"
	"falco/internal/redact"
	"falco/internal/runner"
	"falco/internal/web"
	"falco/internal/workertools"
)

const (
	// snapshotEvery limits how often partial text is sent to browsers.
	snapshotEvery = 150 * time.Millisecond
	// maxSnapshotBytes caps the partial text of one reply sent to browsers.
	maxSnapshotBytes = 64 << 10
	// maxInstructionBytes is the codec limit for the orchestrator's general instructions.
	maxInstructionBytes = 16 << 10
	// maxWorkerInstructionBytes is the stored limit for a worker's instructions.
	maxWorkerInstructionBytes = 32 << 10
	// maxErrorBytes bounds error text shown in the UI.
	maxErrorBytes = 400
)

// convKey carries the conversation ID in a context.
type convKey struct{}

// convRunner runs conversations and records which one a run belongs to. It
// implements scheduler.Conversations by embedding the loop.
type convRunner struct {
	*orchestrator.Loop
}

// Run runs one conversation with its ID available to the model wrapper.
func (c *convRunner) Run(ctx context.Context, id string) (string, error) {
	return c.Loop.Run(context.WithValue(ctx, convKey{}, id), id)
}

// chatModel wraps the orchestrator model.
type chatModel struct {
	inner    orchestrator.ConversationModel
	hub      *web.Hub
	tools    *workertools.Tools
	redactor func() *redact.Redactor
}

// Next adds the approved-tool list to the instructions, streams redacted
// snapshots of the partial reply to browsers, and returns the inner result.
func (m *chatModel) Next(ctx context.Context, req orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error) {
	general := req.UserInstructions.GeneralInstructions
	if room := maxInstructionBytes - len(general) - 2; room > 0 {
		if list := m.tools.Listing(ctx, room); list != "" {
			req.UserInstructions.GeneralInstructions = strings.TrimSpace(general + "\n\n" + list)
		}
	}
	if id, _ := ctx.Value(convKey{}).(string); id != "" {
		s := &snapshotter{hub: m.hub, id: id, redactor: m.redactor}
		ctx = inference.WithStream(ctx, s.add)
		defer s.finish()
	}
	return m.inner.Next(ctx, req)
}

// snapshotter turns streamed deltas into throttled, redacted snapshots.
type snapshotter struct {
	hub      *web.Hub
	id       string
	redactor func() *redact.Redactor

	mu   sync.Mutex
	text strings.Builder
	last time.Time
	sent bool
}

// add records a text delta and publishes a snapshot if enough time has passed.
// Reasoning text is never shown.
func (s *snapshotter) add(ev inference.Event) {
	if ev.Type != inference.EventText {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.text.Len()+len(ev.Delta) <= maxSnapshotBytes {
		s.text.WriteString(ev.Delta)
	}
	if time.Since(s.last) >= snapshotEvery {
		s.publishLocked()
	}
}

// publishLocked sends the redacted text so far. Text that cannot be redacted
// is never sent.
func (s *snapshotter) publishLocked() {
	s.last = time.Now()
	r := s.redactor()
	if r == nil {
		return
	}
	out, err := r.Redact(s.text.String())
	if err != nil {
		return
	}
	s.sent = true
	s.hub.Publish(s.id, web.Event{Name: "snapshot", Text: out})
}

// finish tells browsers the streamed text is complete; the stored message
// replaces it.
func (s *snapshotter) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent {
		s.hub.Publish(s.id, web.Event{Name: "turn_end"})
	}
}

// workerModel wraps the worker model so each worker sees documentation of
// the tools it was given.
type workerModel struct {
	inner runner.Model
	tools *workertools.Tools
}

// Next appends the tool reference to the worker's instructions and calls the model.
func (m *workerModel) Next(ctx context.Context, req runner.Request) (runner.Turn, error) {
	if len(req.Definition.Tools) > 0 {
		if room := maxWorkerInstructionBytes - len(req.Definition.Instructions); room > 0 {
			req.Definition.Instructions += m.tools.Describe(ctx, req.Definition.Tools, room)
		}
	}
	return m.inner.Next(ctx, req)
}

// errorText shortens and redacts an error for display. If redaction is
// unavailable the detail is withheld.
func errorText(err error, source func() *redact.Redactor) string {
	text := fmt.Sprint(err)
	if len(text) > maxErrorBytes {
		text = strings.ToValidUTF8(text[:maxErrorBytes], "") + "..."
	}
	r := source()
	if r == nil {
		return "an error occurred (details withheld)"
	}
	out, rerr := r.Redact(text)
	if rerr != nil {
		return "an error occurred (details withheld)"
	}
	return out
}
