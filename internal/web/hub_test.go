// Tests for the live event hub that feeds the chat SSE stream.
package web

import (
	"testing"
	"time"
)

// TestHubDeliversAndStops checks delivery to the right conversation only, and
// that a cancelled subscriber gets nothing more.
func TestHubDeliversAndStops(t *testing.T) {
	h := NewHub()
	a, cancelA := h.Subscribe("a")
	b, cancelB := h.Subscribe("b")
	defer cancelB()
	h.Publish("a", Event{Name: "snapshot", Text: "hi"})
	select {
	case ev := <-a:
		if ev.Name != "snapshot" || ev.Text != "hi" {
			t.Fatalf("event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no event")
	}
	select {
	case ev := <-b:
		t.Fatalf("other conversation got %+v", ev)
	default:
	}
	cancelA()
	h.Publish("a", Event{Name: "turn_end"})
	select {
	case ev := <-a:
		t.Fatalf("event after cancel: %+v", ev)
	default:
	}
}

// TestHubSlowSubscriber checks that a full buffer drops events instead of
// blocking the publisher.
func TestHubSlowSubscriber(t *testing.T) {
	h := NewHub()
	_, cancel := h.Subscribe("a")
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < subscriberBuffer*3; i++ {
			h.Publish("a", Event{Name: "snapshot"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publisher blocked by a slow subscriber")
	}
}

// TestHubErrors checks the remembered error and its clearing.
func TestHubErrors(t *testing.T) {
	h := NewHub()
	h.SetError("a", "boom")
	if h.LastError("a") != "boom" {
		t.Fatal("error not kept")
	}
	h.ClearError("a")
	if h.LastError("a") != "" {
		t.Fatal("error not cleared")
	}
}
