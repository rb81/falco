// Tests for provider ID validation and stable local fallback formats.
package toolcallid

import (
	"strings"
	"testing"
)

// TestValidAcceptsOpaqueIDsAndRejectsUnsafeValues checks the ID storage contract.
func TestValidAcceptsOpaqueIDsAndRejectsUnsafeValues(t *testing.T) {
	for _, id := range []string{"call_123", "provider:opaque/id", "識別子"} {
		if !Valid(id) {
			t.Errorf("valid ID rejected: %q", id)
		}
	}
	for _, id := range []string{"", " \t", "call\nid", strings.Repeat("x", 257)} {
		if Valid(id) {
			t.Errorf("invalid ID accepted: %q", id)
		}
	}
}

// TestFallbacksRemainTurnScoped keeps legacy IDs distinct by call position.
func TestFallbacksRemainTurnScoped(t *testing.T) {
	if ConversationFallback(12) != "falco-turn-12" || ConversationFallback(13) != "falco-turn-13" ||
		WorkerFallback(1) != "falco-worker-call-1" || WorkerFallback(2) != "falco-worker-call-2" {
		t.Fatal("local fallback IDs are not scoped to their call position")
	}
}

// TestUniqueFallbackAvoidsProviderIDs keeps local IDs disjoint from provider IDs.
func TestUniqueFallbackAvoidsProviderIDs(t *testing.T) {
	used := map[string]struct{}{
		"falco-turn-12":               {},
		"falco-turn-12-local-1":       {},
		"falco-worker-call-2":         {},
		"falco-worker-call-2-local-1": {},
	}
	if got := UniqueConversationFallback(12, used); got != "falco-turn-12-local-2" {
		t.Fatalf("conversation collision fallback: %q", got)
	}
	if got := UniqueWorkerFallback(2, used); got != "falco-worker-call-2-local-2" {
		t.Fatalf("worker collision fallback: %q", got)
	}
}
