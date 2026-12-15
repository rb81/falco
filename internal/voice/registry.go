// This file remembers which conversations are in voice mode right now. Voice
// mode is a per-session choice of the page, sent with each message; it is
// kept only in memory and bounded, so a restart or a flood of conversation
// ids cannot grow it or leave voice mode switched on.
package voice

import "sync"

// maxModes bounds how many conversations are remembered at once.
const maxModes = 256

// Modes is a small bounded set of conversation ids that are in voice mode.
type Modes struct {
	mu    sync.Mutex
	on    map[string]bool
	order []string
}

// NewModes creates an empty set.
func NewModes() *Modes { return &Modes{on: map[string]bool{}} }

// Set switches voice mode on or off for a conversation. The oldest entry is
// forgotten when the set is full.
func (m *Modes) Set(conversationID string, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !on {
		if m.on[conversationID] {
			delete(m.on, conversationID)
			for i, id := range m.order {
				if id == conversationID {
					m.order = append(m.order[:i], m.order[i+1:]...)
					break
				}
			}
		}
		return
	}
	if m.on[conversationID] {
		return
	}
	if len(m.order) >= maxModes {
		delete(m.on, m.order[0])
		m.order = m.order[1:]
	}
	m.on[conversationID] = true
	m.order = append(m.order, conversationID)
}

// Active reports whether the conversation is in voice mode.
func (m *Modes) Active(conversationID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.on[conversationID]
}
