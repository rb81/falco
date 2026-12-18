// This file tests that the engine child runs at a lower scheduling priority.

//go:build linux

package embed

import (
	"context"
	"syscall"
	"testing"
)

// TestEngineRunsAtLowerPriority starts the stand-in engine and reads its
// priority back from the system.
func TestEngineRunsAtLowerPriority(t *testing.T) {
	s := testServer(t)
	if _, err := s.Embed(context.Background(), []string{"hello"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	pid := s.proc.cmd.Process.Pid
	s.mu.Unlock()
	// On Linux Getpriority returns 20 minus the nice value.
	got, err := syscall.Getpriority(syscall.PRIO_PROCESS, pid)
	if err != nil {
		t.Fatal(err)
	}
	if nice := 20 - got; nice != enginePriority {
		t.Fatalf("nice value = %d, want %d", nice, enginePriority)
	}
}
