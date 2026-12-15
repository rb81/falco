// This file tests the voice tap: markers are hidden, the speech event is sent
// once with sentence chunks, and a reply without a block falls back to its
// first sentences while narration before a tool call does not.
package app

import (
	"strings"
	"testing"
	"time"

	"falco/internal/orchestrator"
	"falco/internal/redact"
	"falco/internal/voice"
	"falco/internal/web"
)

// newTap builds a tap over a real hub and returns it with the event channel.
func newTap(t *testing.T) (*voiceTap, <-chan web.Event) {
	t.Helper()
	r, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := web.NewHub()
	ch, cancel := hub.Subscribe("c")
	t.Cleanup(cancel)
	return &voiceTap{hooks: &voiceHooks{client: voice.NewClient(nil, nil)}, hub: hub, id: "c", redactor: func() *redact.Redactor { return r }}, ch
}

// next returns the next speech event or fails after a short wait.
func next(t *testing.T, ch <-chan web.Event) (web.Event, bool) {
	t.Helper()
	select {
	case e := <-ch:
		return e, true
	case <-time.After(300 * time.Millisecond):
		return web.Event{}, false
	}
}

// TestVoiceTapStripsAndEmitsOnce hides the block while streaming and speaks it once.
func TestVoiceTapStripsAndEmitsOnce(t *testing.T) {
	tap, ch := newTap(t)
	full := "<spoken>Done. It is sunny.</spoken>\n\nThe forecast is sunny."
	for _, cut := range []int{4, 12, 30, len(full)} {
		if got := tap.filter(full[:cut], false); strings.Contains(got, "spoken") || strings.Contains(got, "<") {
			t.Fatalf("marker leaked at %d: %q", cut, got)
		}
	}
	turn := tap.finish(orchestrator.ConversationTurn{Answer: full})
	if turn.Answer != "The forecast is sunny." {
		t.Fatalf("answer %q", turn.Answer)
	}
	e, ok := next(t, ch)
	if !ok || e.Name != "speech" || !strings.Contains(e.Text, "It is sunny.") {
		t.Fatalf("event %+v %v", e, ok)
	}
	if _, again := next(t, ch); again {
		t.Fatal("speech sent twice")
	}
}

// TestVoiceTapFallback speaks the first sentences of a final answer without a block, but not narration.
func TestVoiceTapFallback(t *testing.T) {
	tap, ch := newTap(t)
	tap.finish(orchestrator.ConversationTurn{Answer: "First sentence. Second one. Third one."})
	if e, ok := next(t, ch); !ok || strings.Contains(e.Text, "Third") {
		t.Fatalf("fallback %+v %v", e, ok)
	}
	tap2, ch2 := newTap(t)
	tap2.finish(orchestrator.ConversationTurn{Narration: "Let me look that up.", Call: &orchestrator.ConversationCall{}})
	if _, ok := next(t, ch2); ok {
		t.Fatal("narration was spoken as a fallback")
	}
}
