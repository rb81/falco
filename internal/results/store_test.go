// Tests for durable result storage, chunking and keyword search.
package results

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestStorePersistsAndSearches checks that saved content survives reopening.
func TestStorePersistsAndSearches(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "results.db")
	limits := Limits{ChunkBytes: 16, MaxBytes: 128}
	store, err := Open(ctx, path, limits)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.Save(ctx, Input{TaskID: "worker-1", Tool: "search", Text: "first line\ncafé search\nlast line"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path, limits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	got, err := store.Info(ctx, saved.ID)
	if err != nil || got != saved {
		t.Fatalf("reopened result: %#v, %v; want %#v", got, err, saved)
	}
	chunks, err := store.Read(ctx, saved.ID, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for i, chunk := range chunks {
		if chunk.Number != i+1 || chunk.ResultID != saved.ID || !utf8.ValidString(chunk.Text) || len(chunk.Text) > limits.ChunkBytes {
			t.Fatalf("invalid chunk: %#v", chunk)
		}
		text.WriteString(chunk.Text)
	}
	if text.String() != "first line\ncafé search\nlast line" || len(chunks) != saved.ChunkCount {
		t.Fatalf("unexpected reconstructed text %q", text.String())
	}
	found, err := store.Search(ctx, "café search", 0, 10)
	if err != nil || len(found) != 1 || found[0].ResultID != saved.ID {
		t.Fatalf("search: %#v, %v", found, err)
	}
	found, err = store.Search(ctx, `" OR first`, 0, 10)
	if err != nil || len(found) != 0 {
		t.Fatalf("search must treat query syntax as text: %#v, %v", found, err)
	}
	second, err := store.Save(ctx, Input{TaskID: "worker-2", Text: "search again"})
	if err != nil {
		t.Fatal(err)
	}
	found, err = store.Search(ctx, "search", 1, 1)
	if err != nil || len(found) != 1 || found[0].ResultID != second.ID {
		t.Fatalf("second search page: %#v, %v", found, err)
	}
}

// TestTruncationAndPartialOutput verifies that limited output is marked incomplete.
func TestTruncationAndPartialOutput(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:", Limits{ChunkBytes: 4, MaxBytes: 5})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	got, err := store.Save(ctx, Input{TaskID: "task", Text: "abc😀tail"})
	if err != nil || !got.Truncated || !got.Incomplete || got.Bytes != 3 {
		t.Fatalf("truncated result: %#v, %v", got, err)
	}
	chunks, err := store.Read(ctx, got.ID, 1, 1)
	if err != nil || len(chunks) != 1 || chunks[0].Text != "abc" {
		t.Fatalf("truncated content: %#v, %v", chunks, err)
	}
	partial, err := store.Save(ctx, Input{TaskID: "task", Text: "ok", Incomplete: true})
	if err != nil || !partial.Incomplete || partial.Truncated {
		t.Fatalf("partial result: %#v, %v", partial, err)
	}
	upstream, err := store.Save(ctx, Input{TaskID: "task", Text: "ok", Truncated: true})
	if err != nil || !upstream.Incomplete || !upstream.Truncated {
		t.Fatalf("upstream truncation: %#v, %v", upstream, err)
	}
}

// TestInvalidRequests covers input limits, cancellation and missing results.
func TestInvalidRequests(t *testing.T) {
	ctx := context.Background()
	if _, err := Open(ctx, "", Limits{ChunkBytes: 4, MaxBytes: 5}); err == nil {
		t.Fatal("empty database path accepted")
	}
	if _, err := Open(ctx, ":memory:", Limits{ChunkBytes: 4, MaxBytes: maxResultBytes + 1}); err == nil {
		t.Fatal("oversized result limit accepted")
	}
	store, err := Open(ctx, ":memory:", Limits{ChunkBytes: 4, MaxBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, input := range []Input{{Text: "no task"}, {TaskID: "task", Text: "\xff"}} {
		if _, err := store.Save(ctx, input); err == nil {
			t.Fatalf("accepted invalid input %#v", input)
		}
	}
	if _, err := store.Info(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing result: %v", err)
	}
	if _, err := store.Read(ctx, "missing", 1, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing chunks: %v", err)
	}
	if _, err := store.Read(ctx, "missing", 0, 1); err == nil {
		t.Fatal("invalid chunk range accepted")
	}
	if _, err := store.Search(ctx, " ", 0, 1); err == nil {
		t.Fatal("empty search accepted")
	}
	if _, err := store.Search(ctx, "test", 0, 101); err == nil {
		t.Fatal("oversized search accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.Save(cancelled, Input{TaskID: "task", Text: "cancelled"}); err == nil {
		t.Fatal("cancelled save succeeded")
	}
}

// TestRejectNewerSchema prevents an older binary from changing a newer database.
func TestRejectNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "future.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec("PRAGMA user_version = 8"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), path, Limits{ChunkBytes: 4, MaxBytes: 10}); err == nil {
		t.Fatal("newer schema accepted")
	}
}

// TestChunkCeilingRejectsTheWholeResult avoids storing an incomplete transaction.
func TestChunkCeilingRejectsTheWholeResult(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:", Limits{ChunkBytes: 4, MaxBytes: 40000})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.Save(ctx, Input{TaskID: "task", Text: strings.Repeat("a", (maxChunks+1)*4)}); err == nil {
		t.Fatal("too many chunks accepted")
	}
	found, err := store.Search(ctx, "aaaa", 0, 1)
	if err != nil || len(found) != 0 {
		t.Fatalf("rejected output was indexed: %#v, %v", found, err)
	}
}

// TestSetChunkBytes checks that a new chunk size applies to new results only.
func TestSetChunkBytes(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "r.db"), Limits{ChunkBytes: 8, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	before, err := store.Save(ctx, Input{TaskID: "t", Text: strings.Repeat("a", 32)})
	if err != nil || before.ChunkCount != 4 {
		t.Fatalf("before: %+v, %v", before, err)
	}
	if err := store.SetChunkBytes(16); err != nil {
		t.Fatal(err)
	}
	after, err := store.Save(ctx, Input{TaskID: "t", Text: strings.Repeat("a", 32)})
	if err != nil || after.ChunkCount != 2 {
		t.Fatalf("after: %+v, %v", after, err)
	}
	if store.SetChunkBytes(2) == nil || store.SetChunkBytes(2048) == nil {
		t.Fatal("invalid sizes must be rejected")
	}
}
