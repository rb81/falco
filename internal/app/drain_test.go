package app

import (
	"sync"
	"testing"
	"time"
)

// TestWaitDrained checks the bounded wait for background loops: it reports
// false when a loop never finishes and true once they all have. A stuck loop
// must never hold a requested restart hostage.
func TestWaitDrained(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	if waitDrained(&wg, 50*time.Millisecond) {
		t.Error("waitDrained returned true with a loop still running")
	}
	wg.Done()
	if !waitDrained(&wg, time.Second) {
		t.Error("waitDrained returned false after the loop finished")
	}
}
