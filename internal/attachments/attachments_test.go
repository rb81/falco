// Tests for attachment checks, PDF text extraction and linking to messages.
package attachments

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	stdpng "image/png"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/results"
	"falco/internal/storage"
)

// png is a small valid image.
var smallPNG = encodePNG(8, 8, false)

// encodePNG makes a w by h PNG; noisy fills it with random pixels, which
// compress badly and so make a large file.
func encodePNG(w, h int, noisy bool) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(1))
	for i := range img.Pix {
		if noisy {
			img.Pix[i] = byte(rng.Intn(256))
		} else if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	var b bytes.Buffer
	_ = stdpng.Encode(&b, img)
	return b.Bytes()
}

// makePDF builds a one-page PDF whose page shows text (empty text gives a
// page with no text layer).
func makePDF(text string) []byte {
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>")
	stream := ""
	if text != "" {
		stream = "BT /F1 12 Tf 20 100 Td (" + text + ") Tj ET"
	}
	obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}

// setup opens a store with one conversation.
func setup(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "falco.db")
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 1024, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rs.Close() })
	if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES('c1', 'now')`); err != nil {
		t.Fatal(err)
	}
	return NewStore(db, rs), db, "c1"
}

// TestAddKinds checks that the bytes, not the name, decide what a file is.
func TestAddKinds(t *testing.T) {
	ctx := context.Background()
	s, _, conv := setup(t)
	img, err := s.Add(ctx, conv, "../../evil.pdf", smallPNG)
	if err != nil || img.Kind != Image || img.Name != "evil.pdf" {
		t.Fatalf("image: %#v %v", img, err)
	}
	_, data, err := s.Get(ctx, img.ID)
	if err != nil || !bytes.Equal(data, smallPNG) {
		t.Fatalf("image bytes: %v", err)
	}
	doc, err := s.Add(ctx, conv, "a.png", makePDF("Hello falcon"))
	if err != nil || doc.Kind != PDF || doc.Pages != 1 || doc.ResultID == "" {
		t.Fatalf("pdf: %#v %v", doc, err)
	}
	if !strings.Contains(Note([]Attachment{doc, img}), doc.ResultID) {
		t.Fatal("note should name the text result")
	}
	for name, data := range map[string][]byte{"text": []byte("hello"), "html": []byte("<html>"), "empty": nil} {
		if _, err := s.Add(ctx, conv, name, data); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, err := s.Add(ctx, "missing", "x.png", smallPNG); err == nil {
		t.Fatal("unknown conversation accepted")
	}
}

// TestOriginalsAndHistoricalCopies checks byte fidelity and truthful old-file status.
func TestOriginalsAndHistoricalCopies(t *testing.T) {
	ctx := context.Background()
	s, db, conv := setup(t)
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"large.png", encodePNG(700, 700, true)},
		{"doc.pdf", makePDF("original text")},
	} {
		a, err := s.Add(ctx, conv, tc.name, tc.data)
		if err != nil {
			t.Fatal(err)
		}
		meta, original, err := s.Original(ctx, a.ID)
		if err != nil || meta.Provenance != "original" || !bytes.Equal(original, tc.data) || meta.Size != len(tc.data) {
			t.Fatalf("%s original: %+v %v", tc.name, meta, err)
		}
		if a.Kind == Image {
			_, model, err := s.Get(ctx, a.ID)
			if err != nil || bytes.Equal(model, tc.data) {
				t.Fatalf("model copy was not transformed: %v", err)
			}
		} else {
			if !meta.TextAvailable {
				t.Fatal("new PDF text was not reported")
			}
			if _, err := db.Exec(`DELETE FROM content_items WHERE kind = 'result' AND ref = ?`, a.ResultID); err != nil {
				t.Fatal(err)
			}
			meta, original, err = s.Original(ctx, a.ID)
			if err != nil || meta.TextAvailable || !bytes.Equal(original, tc.data) {
				t.Fatalf("missing PDF text must not hide original: %+v %v", meta, err)
			}
		}
		if _, err := db.Exec(`DELETE FROM attachment_originals WHERE attachment_id = ?`, a.ID); err != nil {
			t.Fatal(err)
		}
		meta, err = s.Meta(ctx, a.ID)
		want := "unavailable"
		if a.Kind == Image {
			want = "processed"
		}
		if err != nil || meta.Provenance != want {
			t.Fatalf("historical metadata: %+v %v", meta, err)
		}
		if _, _, err := s.Original(ctx, a.ID); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("historical original: %v", err)
		}
		if err := s.Remove(ctx, conv, a.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Original(ctx, a.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted original: %v", err)
		}
	}
}

// TestExtractPDF checks text, scans and damaged files.
func TestExtractPDF(t *testing.T) {
	ctx := context.Background()
	text, pages, err := ExtractPDF(ctx, makePDF("Hello falcon"))
	if err != nil || pages != 1 || !strings.Contains(text, "Hello falcon") || !strings.Contains(text, "--- page 1 ---") {
		t.Fatalf("text %q pages %d err %v", text, pages, err)
	}
	if _, _, err := ExtractPDF(ctx, makePDF("")); !errors.Is(err, ErrNoText) {
		t.Fatalf("scan: %v", err)
	}
	good := makePDF("x")
	for name, data := range map[string][]byte{
		"truncated": good[:len(good)/2],
		"garbage":   append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte{0xff, '<', '<', '['}, 500)...),
		"header":    []byte("%PDF-"),
	} {
		if _, _, err := ExtractPDF(ctx, data); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// TestLinkAndRemove checks that files join one message once, only in their
// own conversation, and that unsent files can be removed.
func TestLinkAndRemove(t *testing.T) {
	ctx := context.Background()
	s, db, conv := setup(t)
	a, _ := s.Add(ctx, conv, "a.png", smallPNG)
	b, _ := s.Add(ctx, conv, "b.png", smallPNG)
	if _, err := s.Describe(ctx, "other", []string{a.ID}); err == nil {
		t.Fatal("foreign conversation accepted")
	}
	if _, err := s.Describe(ctx, conv, []string{a.ID, a.ID}); err == nil {
		t.Fatal("duplicate accepted")
	}
	if _, err := db.Exec(`INSERT INTO inbox_messages(conversation_id, content, created_at) VALUES('c1', 'hi', 'now')`); err != nil {
		t.Fatal(err)
	}
	tx, _ := db.BeginTx(ctx, nil)
	if err := Link(ctx, tx, conv, []string{a.ID}, 1); err != nil {
		t.Fatal(err)
	}
	if err := Link(ctx, tx, conv, []string{a.ID}, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("relink: %v", err)
	}
	_ = tx.Commit()
	got, err := s.ForInbox(ctx, []int64{1})
	if err != nil || len(got[1]) != 1 || got[1][0].ID != a.ID {
		t.Fatalf("for inbox: %v %v", got, err)
	}
	if err := s.Remove(ctx, conv, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sent file removed: %v", err)
	}
	if err := s.Remove(ctx, conv, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Meta(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("removed file still found")
	}
}

// TestPDFTransactions checks failed saves and removals leave no partial data.
func TestPDFTransactions(t *testing.T) {
	ctx := context.Background()
	s, db, conv := setup(t)
	assertCounts := func(want int) {
		t.Helper()
		for _, table := range []string{"attachments", "results", "content_items", "content_chunks"} {
			var count int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil || count != want {
				t.Fatalf("%s count = %d, want %d: %v", table, count, want, err)
			}
		}
	}
	if _, err := s.Add(ctx, "missing", "x.pdf", makePDF("missing conversation")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing conversation: %v", err)
	}
	assertCounts(0)
	if _, err := db.Exec(`CREATE TRIGGER reject_attachment BEFORE INSERT ON attachments BEGIN SELECT RAISE(ABORT, 'rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_result_delete BEFORE DELETE ON results BEGIN SELECT RAISE(ABORT, 'rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, conv, "x.pdf", makePDF("rejected")); err == nil {
		t.Fatal("attachment insert succeeded")
	}
	assertCounts(0)
	if _, err := db.Exec(`DROP TRIGGER reject_attachment`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_result BEFORE INSERT ON results BEGIN SELECT RAISE(ABORT, 'rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, conv, "x.pdf", makePDF("rejected")); err == nil {
		t.Fatal("result insert succeeded")
	}
	assertCounts(0)
	if _, err := db.Exec(`DROP TRIGGER reject_result`); err != nil {
		t.Fatal(err)
	}
	doc, err := s.Add(ctx, conv, "x.pdf", makePDF("durable text"))
	if err != nil {
		t.Fatal(err)
	}
	assertCounts(1)
	if err := s.Remove(ctx, conv, doc.ID); err == nil {
		t.Fatal("result deletion succeeded")
	}
	assertCounts(1)
	if _, err := s.Meta(ctx, doc.ID); err != nil {
		t.Fatalf("attachment lost after failed removal: %v", err)
	}
	chunks, err := s.results.Read(ctx, doc.ResultID, 1, 1)
	if err != nil || len(chunks) != 1 || !strings.Contains(chunks[0].Text, "durable text") {
		t.Fatalf("result lost after failed removal: %v, %v", chunks, err)
	}
	if _, err := db.Exec(`DROP TRIGGER reject_result_delete`); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(ctx, conv, doc.ID); err != nil {
		t.Fatal(err)
	}
	assertCounts(0)
}

// TestImagesAreShrunk checks that a large image is scaled down to fit a model
// request, and that an image with too many pixels is refused.
func TestImagesAreShrunk(t *testing.T) {
	ctx := context.Background()
	s, _, conv := setup(t)
	big := encodePNG(1600, 1200, true)
	if len(big) <= MaxModelImageBytes {
		t.Fatal("test image should be large")
	}
	a, err := s.Add(ctx, conv, "photo.png", big)
	if err != nil || a.MIME != "image/jpeg" || a.Size > MaxModelImageBytes {
		t.Fatalf("shrunk: %#v %v", a, err)
	}
	_, data, _ := s.Get(ctx, a.ID)
	if len(data) != a.Size {
		t.Fatalf("stored %d bytes, described %d", len(data), a.Size)
	}
	if _, err := s.Add(ctx, conv, "huge.png", encodePNG(6000, 6000, false)); !errors.Is(err, ErrImageTooBig) {
		t.Fatalf("huge: %v", err)
	}
	if _, err := s.Add(ctx, conv, "bad.png", append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)); err == nil {
		t.Fatal("broken image accepted")
	}
}
