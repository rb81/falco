// These tests verify durable worker call logs and pagination.
package workers

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkerCallLogs checks insertion, paging and validation for worker_call_logs.
func TestWorkerCallLogs(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "workers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	w, err := store.Create(ctx, Definition{
		Goal: "research", Model: "m", Tools: []string{"search"}, MaxToolCalls: 5, MaxSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCallLog(ctx, w.ID, LogToolCall, "search", `{"q":"falco"}`); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCallLog(ctx, w.ID, LogToolResult, "search", `{"result_id":"r1"}`); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendCallLog(ctx, w.ID, LogReasoning, "", "thinking"); err != nil {
		t.Fatal(err)
	}

	page1, err := store.CallLogs(ctx, w.ID, 0, 2)
	if err != nil || len(page1) != 2 || page1[0].Kind != LogToolCall || page1[1].Kind != LogToolResult {
		t.Fatalf("unexpected page1: %+v (%v)", page1, err)
	}
	page2, err := store.CallLogs(ctx, w.ID, page1[1].ID, 2)
	if err != nil || len(page2) != 1 || page2[0].Kind != LogReasoning {
		t.Fatalf("unexpected page2: %+v (%v)", page2, err)
	}

	if n, last, err := store.CallStats(ctx, w.ID); err != nil || n != 1 || last != "search" {
		t.Fatalf("call stats: %d %q %v", n, last, err)
	}
	if n, last, err := store.CallStats(ctx, "none"); err != nil || n != 0 || last != "" {
		t.Fatalf("empty call stats: %d %q %v", n, last, err)
	}

	if err := store.AppendCallLog(ctx, "missing", LogModelError, "", "oops"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := store.AppendCallLog(ctx, w.ID, LogKind("bad"), "", "x"); err == nil {
		t.Fatal("accepted invalid log kind")
	}
	if err := store.AppendCallLog(ctx, w.ID, LogToolError, "search", strings.Repeat("x", MaxCallLogDetailBytes+1)); err == nil {
		t.Fatal("accepted oversized detail")
	}
}
