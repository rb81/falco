// These tests check 128-bit request ID correlation and replay/mismatch rejection.
package pluginrt

import (
	"errors"
	"testing"
	"time"
)

// TestRequestRegistryLifecycle verifies unique 128-bit IDs and rejects invalid completions.
func TestRequestRegistryLifecycle(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	reg := NewRequestRegistry()
	reg.now = func() time.Time { return now }

	id1, err := reg.Register("plugin-a", "inst-1", "chat", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := reg.Register("plugin-a", "inst-1", "chat", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(id1) != 32 || id1 == id2 {
		t.Fatalf("expected distinct 128-bit hex IDs, got %q and %q", id1, id2)
	}

	// Unknown ID is rejected.
	if err := reg.Complete("00000000000000000000000000000000", "plugin-a", "inst-1", "chat"); !errors.Is(err, ErrRequestID) {
		t.Fatalf("unknown ID: got %v, want ErrRequestID", err)
	}
	// Wrong plugin, instance, or operation is rejected.
	if err := reg.Complete(id1, "plugin-b", "inst-1", "chat"); !errors.Is(err, ErrRequestID) {
		t.Fatalf("wrong plugin: got %v, want ErrRequestID", err)
	}
	if err := reg.Complete(id1, "plugin-a", "inst-2", "chat"); !errors.Is(err, ErrRequestID) {
		t.Fatalf("wrong instance: got %v, want ErrRequestID", err)
	}
	if err := reg.Complete(id1, "plugin-a", "inst-1", "list_models"); !errors.Is(err, ErrRequestID) {
		t.Fatalf("wrong operation: got %v, want ErrRequestID", err)
	}

	// Valid completion succeeds once, then replay is rejected.
	if err := reg.Complete(id1, "plugin-a", "inst-1", "chat"); err != nil {
		t.Fatalf("valid completion failed: %v", err)
	}
	if err := reg.Complete(id1, "plugin-a", "inst-1", "chat"); !errors.Is(err, ErrRequestID) {
		t.Fatalf("reused ID: got %v, want ErrRequestID", err)
	}

	// Expired ID is rejected.
	now = now.Add(time.Minute)
	if err := reg.Complete(id2, "plugin-a", "inst-1", "chat"); !errors.Is(err, ErrRequestID) {
		t.Fatalf("expired ID: got %v, want ErrRequestID", err)
	}
}
