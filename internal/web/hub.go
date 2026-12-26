// This file is the in-memory event hub that carries live chat events (partial
// model text, errors) from the orchestrator to the browsers watching a
// conversation. Nothing here is stored; durable data stays in the database.
package web

import (
	"sync"
	"time"
)

// Event is one live message for a conversation's stream.
type Event struct {
	// Name is the SSE event name: "snapshot", "thoughts", "turn_end" or "error".
	Name string `json:"name"`
	// Text is the (already redacted) payload text.
	Text string `json:"text"`
}

// subscriberBuffer bounds the events queued for one slow browser.
const subscriberBuffer = 64

// maxRememberedErrors bounds how many conversations keep a last error.
const maxRememberedErrors = 256

// lastError is the most recent run error of a conversation.
type lastError struct {
	text string
	at   time.Time
}

// Hub fans live events out to subscribers of each conversation.
type Hub struct {
	mu     sync.Mutex
	subs   map[string]map[chan Event]struct{}
	errors map[string]lastError
}

// NewHub creates an empty hub.
func NewHub() *Hub {
	return &Hub{subs: map[string]map[chan Event]struct{}{}, errors: map[string]lastError{}}
}

// Subscribe returns a channel of events for one conversation and a function
// that ends the subscription. The channel is never closed by the hub.
func (h *Hub) Subscribe(conversationID string) (<-chan Event, func()) {
	ch := make(chan Event, subscriberBuffer)
	h.mu.Lock()
	if h.subs[conversationID] == nil {
		h.subs[conversationID] = map[chan Event]struct{}{}
	}
	h.subs[conversationID][ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs[conversationID], ch)
		if len(h.subs[conversationID]) == 0 {
			delete(h.subs, conversationID)
		}
		h.mu.Unlock()
	}
}

// Publish sends an event to every subscriber. A subscriber whose buffer is
// full loses the event rather than slowing the model down.
func (h *Hub) Publish(conversationID string, ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[conversationID] {
		select {
		case ch <- ev:
		default:
		}
	}
}

// SetError records the latest run error text (already redacted and bounded)
// for a conversation and tells subscribers.
func (h *Hub) SetError(conversationID, text string) {
	h.mu.Lock()
	if len(h.errors) >= maxRememberedErrors {
		for k := range h.errors {
			delete(h.errors, k)
			break
		}
	}
	h.errors[conversationID] = lastError{text: text, at: time.Now()}
	h.mu.Unlock()
	h.Publish(conversationID, Event{Name: "error", Text: text})
}

// ClearError forgets the last error, for example when a new run starts.
func (h *Hub) ClearError(conversationID string) {
	h.mu.Lock()
	delete(h.errors, conversationID)
	h.mu.Unlock()
}

// LastError returns the latest error text of a conversation, if any.
func (h *Hub) LastError(conversationID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.errors[conversationID].text
}
