// Tests attachment original serving, type checks and historical absence.
package web

import (
	"context"
	"mime"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/attachments"
	"falco/internal/storage"
)

// TestAttachmentOriginalServing checks safe headers and untrusted PDF content.
func TestAttachmentOriginalServing(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "files.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id := strings.Repeat("a", 32)
	if _, err := db.Exec(`INSERT INTO attachments(id, conversation_id, name, kind, mime, size, sha256, pages, created_at)
		VALUES (?, 'c', 'report".pdf', 'pdf', 'application/pdf', 8, ?, 1, 'now')`, id, strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO attachment_originals(attachment_id, mime, data) VALUES (?, 'application/pdf', ?)`, id, []byte("%PDF-1.4")); err != nil {
		t.Fatal(err)
	}
	s := &Server{d: Deps{Attachments: attachments.NewStore(db, nil)}}
	mux := http.NewServeMux()
	s.attachmentRoutes(mux)
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/attachments/"+id+"/content"+query, nil))
		return w
	}
	for _, tc := range []struct{ query, contentType, disposition string }{
		{"", "application/octet-stream", "attachment"},
		{"?view=1", "application/pdf", "inline"},
	} {
		w := get(tc.query)
		disp, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
		if w.Code != http.StatusOK || w.Body.String() != "%PDF-1.4" || w.Header().Get("Content-Type") != tc.contentType ||
			disp != tc.disposition || err != nil || params["filename"] != `report".pdf` ||
			w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") != artifactCSP ||
			w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("response: %d %#v %q %v", w.Code, w.Header(), w.Body.String(), err)
		}
	}
	if _, err := db.Exec(`UPDATE attachment_originals SET data = ? WHERE attachment_id = ?`, []byte("<script>%PDF-1.4"), id); err != nil {
		t.Fatal(err)
	}
	if w := get("?view=1"); w.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("active content previewed: %d %#v", w.Code, w.Header())
	}
	if _, err := db.Exec(`DELETE FROM attachment_originals WHERE attachment_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if w := get(""); w.Code != http.StatusGone {
		t.Fatalf("historical original: %d", w.Code)
	}
	if _, err := db.Exec(`DELETE FROM attachments WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if w := get(""); w.Code != http.StatusNotFound {
		t.Fatalf("deleted attachment: %d", w.Code)
	}
}
