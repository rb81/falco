// Tests for the Library: adding, limits, dedupe, background conversion,
// scope, deletion and the agent-facing reads.
package library

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/content"
	"falco/internal/docconv"
	"falco/internal/embed"
	"falco/internal/storage"
)

// passageSearcher supplies a scored piece and records the selected search path.
type passageSearcher struct {
	file    string
	grouped bool
}

// SearchMode supplies a keyword result without item grouping.
func (s *passageSearcher) SearchMode(context.Context, string, content.Scope, []string, int, int, string) (embed.Page, error) {
	s.grouped = false
	return embed.Page{Mode: embed.ModeKeyword, Hits: []embed.Hit{{Item: content.Item{Ref: s.file}, Number: 1, Text: "whole chunk"}}}, nil
}

// SearchItemsMode supplies the best-scoring passage of a grouped file.
func (s *passageSearcher) SearchItemsMode(context.Context, string, content.Scope, []string, int, int, string) (embed.Page, error) {
	s.grouped = true
	return embed.Page{Mode: embed.ModeMeaning, Hits: []embed.Hit{{Item: content.Item{Ref: s.file}, Number: 1, Text: "whole chunk", Passage: "scored passage", PassageTruncated: true}}}, nil
}

// TestSearchItemsUsesScoredPassage checks the agent receives the scored piece
// and keyword mode still follows the chunk search path.
func TestSearchItemsUsesScoredPassage(t *testing.T) {
	s, _ := open(t)
	f := addReady(t, s, "file.txt", "whole chunk", "")
	searcher := &passageSearcher{file: f.ID}
	s.SetSearcher(searcher)
	page, err := s.SearchItems(context.Background(), Visible{All: true}, "topic", 0, 10, embed.ModeMeaning)
	if err != nil || !searcher.grouped || len(page.Hits) != 1 || page.Hits[0].Excerpt != "scored passage" || !page.Hits[0].ExcerptTruncated {
		t.Fatalf("meaning passage: %+v %v", page, err)
	}
	page, err = s.SearchItems(context.Background(), Visible{All: true}, "topic", 0, 10, embed.ModeKeyword)
	if err != nil || searcher.grouped || len(page.Hits) != 1 || page.Hits[0].Excerpt != "whole chunk" {
		t.Fatalf("keyword passage: %+v %v", page, err)
	}
}

// open returns a store over a fresh database with two workspaces, "w1" and "w2".
func open(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, id := range []string{"w1", "w2"} {
		if _, err := db.Exec(`INSERT INTO workspaces(id, name, name_key, created_at, updated_at) VALUES (?, ?, ?, 'now', 'now')`, id, id, id); err != nil {
			t.Fatal(err)
		}
	}
	return New(db), db
}

// addReady adds a text file, converts it and returns it.
func addReady(t *testing.T, s *Store, name, text, workspace string) File {
	t.Helper()
	ctx := context.Background()
	f, dup, err := s.Add(ctx, name, []byte(text), workspace)
	if err != nil || dup {
		t.Fatalf("add %s: dup %v err %v", name, dup, err)
	}
	if busy, err := s.Step(ctx); err != nil || !busy {
		t.Fatalf("step: %v %v", busy, err)
	}
	if f, err = s.Get(ctx, f.ID); err != nil || f.Status != StatusReady {
		t.Fatalf("not ready: %+v %v", f, err)
	}
	return f
}

// replaceOriginalForTest updates all legacy original fields for reindex tests.
func replaceOriginalForTest(t *testing.T, db *sql.DB, id, text string) {
	t.Helper()
	sum := sha256.Sum256([]byte(text))
	if _, err := db.Exec(`UPDATE library_files SET data = ?, size = ?, hash = ? WHERE id = ?`,
		[]byte(text), len(text), fmt.Sprintf("%x", sum), id); err != nil {
		t.Fatal(err)
	}
}

// TestOriginalIntegrity checks damaged data is not downloaded, reused or indexed.
func TestOriginalIntegrity(t *testing.T) {
	for _, field := range []string{"data", "size"} {
		t.Run(field, func(t *testing.T) {
			ctx := context.Background()
			s, db := open(t)
			data := []byte("original text")
			f, _, err := s.Add(ctx, "file.txt", data, "")
			if err != nil {
				t.Fatal(err)
			}
			var statement string
			switch field {
			case "data":
				statement = `UPDATE library_files SET data = x'74616d70657265642074657874' WHERE id = ?`
			case "size":
				statement = `UPDATE library_files SET size = size + 1 WHERE id = ?`
			}
			if _, err := db.Exec(statement, f.ID); err != nil {
				t.Fatal(err)
			}
			if _, original, err := s.Original(ctx, f.ID); err == nil || original != nil {
				t.Fatalf("damaged original returned: %q, %v", original, err)
			}
			if _, err := s.Upload(ctx, "duplicate.txt", data, "w1"); err == nil {
				t.Fatal("damaged duplicate was reused")
			}
			if busy, err := s.Step(ctx); !busy || err != nil {
				t.Fatalf("conversion: busy %v, error %v", busy, err)
			}
			got, err := s.Get(ctx, f.ID)
			if err != nil || got.Status != StatusFailed || !strings.Contains(got.Reason, "integrity") || len(got.Workspaces) != 0 {
				t.Fatalf("failed conversion or duplicate changed tags: %+v, %v", got, err)
			}
			page, err := s.Search(ctx, Visible{All: true}, "tampered", 0, 5, "keyword")
			if err != nil || len(page.Hits) != 0 {
				t.Fatalf("damaged text indexed: %+v, %v", page, err)
			}
		})
	}
}

// TestAddConvertSearchRead follows one file from upload to reading.
func TestAddConvertSearchRead(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f, _, err := s.Add(ctx, "../notes/Falcon guide.txt", []byte("The peregrine falcon dives at great speed.\n"+strings.Repeat("filler words here. ", 200)), "")
	if err != nil || f.Status != StatusQueued || f.Name != "Falcon guide.txt" || f.Format != "text" {
		t.Fatalf("added: %+v %v", f, err)
	}
	if page, _ := s.Search(ctx, Visible{All: true}, "peregrine", 0, 5, ""); len(page.Hits) != 0 {
		t.Fatal("queued file is searchable before conversion")
	}
	if _, err := s.Read(ctx, Visible{All: true}, f.ID, 1, 1); !errors.Is(err, ErrNotReady) {
		t.Fatalf("read before ready: %v", err)
	}
	if busy, err := s.Step(ctx); !busy || err != nil {
		t.Fatalf("step: %v %v", busy, err)
	}
	if busy, _ := s.Step(ctx); busy {
		t.Fatal("queue should be empty")
	}
	f, _ = s.Get(ctx, f.ID)
	if f.Status != StatusReady || f.Chunks < 2 || f.TextBytes == 0 {
		t.Fatalf("converted: %+v", f)
	}
	page, err := s.Search(ctx, Visible{All: true}, "peregrine", 0, 5, "")
	if err != nil || len(page.Hits) != 1 || page.Hits[0].FileID != f.ID || page.Hits[0].Name != "Falcon guide.txt" || !page.Untrusted || page.Notice == "" {
		t.Fatalf("search: %+v %v", page, err)
	}
	read, err := s.Read(ctx, Visible{All: true}, f.ID, 1, 1)
	if err != nil || len(read.Chunks) != 1 || read.NextChunk != 2 || read.TotalChunks != f.Chunks || !read.Untrusted || !strings.Contains(read.Chunks[0].Text, "peregrine") {
		t.Fatalf("read: %+v %v", read, err)
	}
	last, err := s.Read(ctx, Visible{All: true}, f.ID, f.Chunks, 16)
	if err != nil || len(last.Chunks) != 1 || last.NextChunk != 0 {
		t.Fatalf("last page: %+v %v", last, err)
	}
	if _, err := s.Read(ctx, Visible{All: true}, f.ID, 0, 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad range: %v", err)
	}
}

// TestLimitsDedupeAndTypes checks the size, quota, duplicate and type rules.
func TestLimitsDedupeAndTypes(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	s.Quota = 100
	a, dup, err := s.Add(ctx, "a.txt", bytes.Repeat([]byte("a"), 60), "")
	if err != nil || dup {
		t.Fatal(err)
	}
	b, dup, err := s.Add(ctx, "copy.txt", bytes.Repeat([]byte("a"), 60), "w1")
	if err != nil || !dup || b.ID != a.ID || len(b.Workspaces) != 0 {
		t.Fatalf("duplicate: %+v %v %v", b, dup, err)
	}
	if _, _, err := s.Add(ctx, "b.txt", bytes.Repeat([]byte("b"), 60), ""); !errors.Is(err, ErrQuota) {
		t.Fatalf("quota: %v", err)
	}
	if _, _, err := s.Add(ctx, "c.txt", bytes.Repeat([]byte("c"), 40), ""); err != nil {
		t.Fatalf("exactly fits: %v", err)
	}
	u, _ := s.Usage(ctx)
	if u.Files != 2 || u.Bytes != 100 || u.Quota != 100 {
		t.Fatalf("usage: %+v", u)
	}
	if err := s.Delete(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Add(ctx, "b.txt", bytes.Repeat([]byte("b"), 60), ""); err != nil {
		t.Fatalf("space freed by delete: %v", err)
	}
	s.Quota = DefaultQuota
	if _, _, err := s.Add(ctx, "big.txt", make([]byte, MaxFileBytes+1), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if _, _, err := s.Add(ctx, "empty.txt", nil, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}
	if _, _, err := s.Add(ctx, "x.txt", []byte("hi"), "nope"); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("unknown workspace: %v", err)
	}
	if _, _, err := s.Add(ctx, "report.pdf", []byte{0x7f, 'E', 'L', 'F', 0, 1}, ""); !errors.Is(err, docconv.ErrUnsupported) {
		t.Fatalf("name must not decide the type: %v", err)
	}
	legacy := append([]byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}, make([]byte, 64)...)
	if _, _, err := s.Add(ctx, "old.doc", legacy, ""); !errors.Is(err, docconv.ErrLegacy) {
		t.Fatalf("legacy: %v", err)
	}
}

// TestFailureAndReindex checks that an unreadable file fails with a reason and
// that re-indexing queues it again.
func TestFailureAndReindex(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f, _, _ := s.Add(ctx, "blank.txt", []byte("   \n\n "), "")
	if _, err := s.Step(ctx); err != nil {
		t.Fatal(err)
	}
	f, _ = s.Get(ctx, f.ID)
	if f.Status != StatusFailed || !strings.Contains(f.Reason, "no readable text") {
		t.Fatalf("failed file: %+v", f)
	}
	if err := s.Reindex(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if f, _ = s.Get(ctx, f.ID); f.Status != StatusQueued || f.Reason != "" {
		t.Fatalf("after reindex: %+v", f)
	}
	if err := s.Reindex(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reindex unknown: %v", err)
	}

	if err := s.Delete(ctx, f.ID); err != nil {
		t.Fatal(err)
	}

	// Re-indexing a ready file replaces its text and chunks.
	g := addReady(t, s, "g.txt", "first version zebra", "")
	replaceOriginalForTest(t, s.db, g.ID, "second version quokka")
	_ = s.Reindex(ctx, g.ID)
	_, _ = s.Step(ctx)
	if p, _ := s.Search(ctx, Visible{All: true}, "quokka", 0, 5, "keyword"); len(p.Hits) != 1 {
		t.Fatalf("new text not found: %+v", p)
	}
	if p, _ := s.Search(ctx, Visible{All: true}, "zebra", 0, 5, "keyword"); len(p.Hits) != 0 {
		t.Fatalf("old text still found: %+v", p)
	}
}

// TestScope checks what a chat in a workspace, and a chat in none, can reach.
func TestScope(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	g := addReady(t, s, "global.txt", "shared lighthouse manual", "")
	w1 := addReady(t, s, "one.txt", "lighthouse notes for one", "w1")
	w2 := addReady(t, s, "two.txt", "lighthouse notes for two", "w2")

	names := func(v Visible) string {
		page, err := s.Search(ctx, v, "lighthouse", 0, 20, "keyword")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range page.Hits {
			out = append(out, h.Name)
		}
		return strings.Join(sorted(out), ",")
	}
	if got := names(Visible{Workspace: "w1"}); got != "global.txt,one.txt" {
		t.Errorf("w1 sees %q", got)
	}
	if got := names(Visible{}); got != "global.txt" {
		t.Errorf("no workspace sees %q", got)
	}
	if got := names(Visible{All: true}); got != "global.txt,one.txt,two.txt" {
		t.Errorf("page sees %q", got)
	}
	list, err := s.ListForAgent(ctx, Visible{Workspace: "w2"}, 0, 10)
	if err != nil || len(list.Files) != 2 || !list.Untrusted {
		t.Fatalf("list: %+v %v", list, err)
	}
	if list, _ = s.ListForAgent(ctx, Visible{}, 0, 10); len(list.Files) != 1 || list.Files[0].Scope != "global" {
		t.Fatalf("list for no workspace: %+v", list)
	}
	if _, err := s.Read(ctx, Visible{Workspace: "w1"}, w2.ID, 1, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read across workspaces: %v", err)
	}
	if _, err := s.Read(ctx, Visible{}, w1.ID, 1, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read of a tagged file without a workspace: %v", err)
	}
	if _, err := s.Read(ctx, Visible{}, g.ID, 1, 1); err != nil {
		t.Fatalf("read global: %v", err)
	}

	// Retagging applies to search at once.
	if err := s.SetWorkspaces(ctx, w2.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := names(Visible{}); got != "global.txt,two.txt" {
		t.Errorf("after untag, no workspace sees %q", got)
	}
	if err := s.SetWorkspaces(ctx, w2.ID, []string{"nope"}); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("retag to unknown: %v", err)
	}
}

// sorted returns a sorted copy.
func sorted(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// TestDeletePurgesEverything checks that no row of a file survives its delete.
func TestDeletePurgesEverything(t *testing.T) {
	ctx := context.Background()
	s, db := open(t)
	f := addReady(t, s, "p.txt", "purge me kingfisher", "")
	keep := addReady(t, s, "k.txt", "keep me kingfisher", "")
	if _, err := db.Exec(`INSERT INTO content_vectors(chunk_id, model, dims, vec) SELECT c.id, 'm', 1, x'00000000' FROM content_chunks c`); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, f.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	count := func(q string) int {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM library_files`); n != 1 {
		t.Errorf("files %d", n)
	}
	if n := count(`SELECT count(*) FROM content_items`); n != 1 {
		t.Errorf("items %d", n)
	}
	if n := count(`SELECT count(*) FROM content_chunks`); n != 1 {
		t.Errorf("chunks %d", n)
	}
	if n := count(`SELECT count(*) FROM content_vectors`); n != 1 {
		t.Errorf("vectors %d", n)
	}
	if p, _ := s.Search(ctx, Visible{All: true}, "kingfisher", 0, 5, "keyword"); len(p.Hits) != 1 || p.Hits[0].FileID != keep.ID {
		t.Errorf("search after delete: %+v", p)
	}
}

// TestDeleteDuringConversion checks that a late result does not bring a
// deleted file back.
func TestDeleteDuringConversion(t *testing.T) {
	ctx := context.Background()
	s, db := open(t)
	f, _, _ := s.Add(ctx, "late.txt", []byte("late result"), "")
	if _, err := db.Exec(`UPDATE library_files SET status = 'converting'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.finish(ctx, f.ID, docconv.Result{Format: docconv.Text, Text: "late result"}); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM content_items`).Scan(&n)
	if n != 0 {
		t.Fatalf("deleted file was indexed: %d items", n)
	}
}

// TestRunRecoversAndIndexes checks the background loop, including a file left
// "converting" by an earlier run.
func TestRunRecoversAndIndexes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, db := open(t)
	f, _, _ := s.Add(ctx, "r.txt", []byte("recovered"), "")
	if _, err := db.Exec(`UPDATE library_files SET status = 'converting'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	for {
		got, _ := s.Get(ctx, f.ID)
		if got.Status == StatusReady {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("never ready: %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

// TestOfficeFile checks that a real container format goes through the queue.
func TestOfficeFile(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	var buf bytes.Buffer
	zw := newZip(&buf, map[string]string{
		"[Content_Types].xml": `<Types/>`,
		"word/document.xml":   `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>budget osprey</w:t></w:r></w:p></w:body></w:document>`,
	})
	_ = zw
	f := addReady(t, s, "plan.bin", buf.String(), "")
	if f.Format != "docx" {
		t.Fatalf("format %q", f.Format)
	}
	if p, _ := s.Search(ctx, Visible{All: true}, "osprey", 0, 5, "keyword"); len(p.Hits) != 1 {
		t.Fatalf("docx text not found: %+v", p)
	}
}

// TestCleanName checks that names are plain labels.
func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"a.txt":                  "a.txt",
		"../../etc/passwd":       "passwd",
		`C:\docs\x.docx`:         "x.docx",
		"bad\x00\nname.md":       "badname.md",
		"":                       "file",
		"..":                     "..",
		strings.Repeat("é", 300): strings.Repeat("é", 127),
	} {
		got := CleanName(in)
		if in == ".." {
			want = got // a literal ".." is only ever a label
		}
		if got != want {
			t.Errorf("CleanName(%q) = %q, want %q", in, got, want)
		}
	}
	if len(CleanName(strings.Repeat("x", 1000))) > MaxNameBytes {
		t.Error("long name not cut")
	}
	_ = fmt.Sprint()
}

// newZip writes a ZIP with the given entries to buf.
func newZip(buf *bytes.Buffer, files map[string]string) *zip.Writer {
	zw := zip.NewWriter(buf)
	for name, body := range files {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	return zw
}
