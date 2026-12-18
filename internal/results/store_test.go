// Tests for durable result storage, chunking and keyword search.
package results

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"falco/internal/artifacts"
	"falco/internal/content"
	"path/filepath"
	"reflect"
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
	if err != nil || !reflect.DeepEqual(got, saved) {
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
	if _, err := store.Save(ctx, Input{TaskID: "task", Text: strings.Repeat("a", (content.MaxChunks+1)*4)}); err == nil {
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

// TestSaveMediaAtomic checks media is stored with the result, named in its
// text, and that a rejected item saves nothing at all.
func TestSaveMediaAtomic(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "r.db"), Limits{ChunkBytes: 64, MaxBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), 9, 9)
	saved, err := store.Save(ctx, Input{TaskID: "w1", Tool: "worker", Text: "done", Media: []artifacts.Item{{Data: png, Alt: "pic"}}})
	if err != nil || len(saved.Artifacts) != 1 {
		t.Fatalf("save: %+v %v", saved, err)
	}
	meta, data, err := artifacts.NewStore(store.db).Get(ctx, saved.Artifacts[0].ID)
	if err != nil || !bytes.Equal(data, png) || meta.ResultID != saved.ID || meta.WorkerID != "w1" {
		t.Fatalf("get: %+v %v", meta, err)
	}
	text, err := store.Read(ctx, saved.ID, 1, 100)
	var all strings.Builder
	for _, c := range text {
		all.WriteString(c.Text)
	}
	if err != nil || !strings.Contains(all.String(), "artifact:"+meta.ID) {
		t.Fatalf("text: %+v %v", text, err)
	}
	var count int
	_ = store.db.QueryRowContext(ctx, `SELECT count(*) FROM results`).Scan(&count)
	if _, err := store.Save(ctx, Input{TaskID: "w2", Tool: "worker", Text: "x", Media: []artifacts.Item{{Data: png}, {Data: []byte("<svg/>")}}}); !errors.Is(err, artifacts.ErrNotAllowed) {
		t.Fatalf("svg accepted: %v", err)
	}
	var after int
	_ = store.db.QueryRowContext(ctx, `SELECT count(*) FROM results`).Scan(&after)
	if after != count {
		t.Fatalf("a rejected save left %d results", after-count)
	}
}

// TestResultLimitKeepsMediaFooter checks saved and reopened metadata against
// the exact UTF-8 content at the default and hard result size limits.
func TestResultLimitKeepsMediaFooter(t *testing.T) {
	for _, tc := range []struct {
		name      string
		maxBytes  int
		truncated bool
	}{
		{"default", DefaultMaxBytes, false},
		{"hard", maxResultBytes, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			limits := Limits{ChunkBytes: maxChunkBytes, MaxBytes: tc.maxBytes}
			path := filepath.Join(t.TempDir(), "results.db")
			store, err := Open(ctx, path, limits)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
				t.Fatal(err)
			}
			png := []byte("\x89PNG\r\n\x1a\nxx")
			prepared, err := artifacts.Prepare([]artifacts.Item{{Data: png}})
			if err != nil {
				t.Fatal(err)
			}
			footerSize := len(mediaNote(prepared))
			input := strings.Repeat("x", tc.maxBytes-4) + "😀"
			expectedText := input
			if tc.truncated {
				input = strings.Repeat("x", tc.maxBytes-footerSize-1) + "😀" + strings.Repeat("y", footerSize-3)
				expectedText = strings.Repeat("x", tc.maxBytes-footerSize-1)
			}
			saved, err := store.Save(ctx, Input{TaskID: "worker", Text: input, Media: []artifacts.Item{{Data: png}}})
			if err != nil {
				t.Fatal(err)
			}
			if len(saved.Artifacts) != 1 {
				t.Fatalf("artifacts: %+v", saved.Artifacts)
			}
			footer := mediaNote([]artifacts.Prepared{{Meta: saved.Artifacts[0]}})
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			store, err = Open(ctx, path, limits)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			var all strings.Builder
			for start := 1; start <= saved.ChunkCount; start += maxPageSize {
				chunks, err := store.Read(ctx, saved.ID, start, maxPageSize)
				if err != nil {
					t.Fatal(err)
				}
				for _, chunk := range chunks {
					all.WriteString(chunk.Text)
				}
			}
			text := all.String()
			info, err := store.Info(ctx, saved.ID)
			if err != nil {
				t.Fatal(err)
			}
			contentInfo, err := store.content.Find(ctx, Kind, saved.ID)
			if err != nil {
				t.Fatal(err)
			}
			if text != expectedText+footer || !utf8.ValidString(text) || len(text) > content.HardMaxBytes ||
				saved.Bytes != len(text) || info.Bytes != len(text) || contentInfo.Bytes != len(text) ||
				saved.ChunkCount != info.ChunkCount || info.ChunkCount != contentInfo.ChunkCount ||
				saved.Truncated != tc.truncated || info.Truncated != tc.truncated ||
				saved.Incomplete != tc.truncated || info.Incomplete != tc.truncated {
				t.Fatalf("bad result: saved=%+v info=%+v content=%+v stored bytes=%d",
					saved, info, contentInfo, len(text))
			}
		})
	}
}

// TestSearchOrigin checks that filtering happens before search pagination.
func TestSearchOrigin(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:", Limits{ChunkBytes: 64, MaxBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var uploadIDs, otherIDs []string
	for _, task := range []string{"worker1", UploadTaskPrefix + "one", "worker2", UploadTaskPrefix + "two"} {
		saved, err := store.Save(ctx, Input{TaskID: task, Text: "falcon"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(task, UploadTaskPrefix) {
			uploadIDs = append(uploadIDs, saved.ID)
		} else {
			otherIDs = append(otherIDs, saved.ID)
		}
	}
	for _, tc := range []struct {
		upload bool
		ids    []string
	}{{true, uploadIDs}, {false, otherIDs}} {
		for offset, id := range tc.ids {
			hits, err := store.SearchOrigin(ctx, "falcon", offset, 1, tc.upload)
			if err != nil || len(hits) != 1 || hits[0].ResultID != id {
				t.Fatalf("upload=%v offset=%d: %v, %v", tc.upload, offset, hits, err)
			}
		}
	}
}
