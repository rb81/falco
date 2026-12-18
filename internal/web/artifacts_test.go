// Tests for the artifact endpoint: headers, unknown and malformed IDs, the
// authority checks that apply to media elements, and the listing.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"falco/internal/artifacts"
	"falco/internal/storage"
)

// artifactServer returns a server over a database holding one PNG artifact.
func artifactServer(t *testing.T) (*Server, string, []byte) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)
	prep, err := artifacts.Prepare([]artifacts.Item{{Data: png, Alt: "a cat"}})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := artifacts.Insert(ctx, tx, "w1", "r1", prep); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s := &Server{d: Deps{Artifacts: artifacts.NewStore(db)}}
	return s, prep[0].Meta.ID, png
}

// TestGetArtifactHeaders checks the stored type, nosniff, the strict policy and the body.
func TestGetArtifactHeaders(t *testing.T) {
	s, id, png := artifactServer(t)
	r := httptest.NewRequest("GET", "/api/artifacts/"+id, nil)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	s.getArtifact(w, r)
	h := w.Header()
	if w.Code != 200 || h.Get("Content-Type") != "image/png" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Content-Security-Policy") != artifactCSP || h.Get("Content-Disposition")[:6] != "inline" || w.Body.Len() != len(png) {
		t.Fatalf("%d %v", w.Code, h)
	}
}

// TestGetArtifactUnknown checks unknown, malformed and hostile IDs are 404.
func TestGetArtifactUnknown(t *testing.T) {
	s, _, _ := artifactServer(t)
	for _, id := range []string{"00000000000000000000000000000000", "x", "../etc/passwd", "' OR 1=1 --", ""} {
		r := httptest.NewRequest("GET", "/api/artifacts/x", nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		s.getArtifact(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("%q: %d", id, w.Code)
		}
	}
	empty := &Server{}
	w := httptest.NewRecorder()
	empty.getArtifact(w, httptest.NewRequest("GET", "/api/artifacts/x", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("no store: %d", w.Code)
	}
}

// TestMediaFetchAuthority checks a media element's request passes only as a
// same-origin read of an artifact, and nothing else loses the marker header rule.
func TestMediaFetchAuthority(t *testing.T) {
	s := &Server{origin: "http://falco.test"}
	mk := func(method, path, site string) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		return r
	}
	if !s.sameOriginOK(mk("GET", "/api/artifacts/abc", "same-origin")) {
		t.Error("same-origin media read refused")
	}
	if !s.sameOriginOK(mk("GET", "/api/library/abc/content", "same-origin")) {
		t.Error("same-origin library download refused")
	}
	for name, r := range map[string]*http.Request{
		"cross-site":   mk("GET", "/api/artifacts/abc", "cross-site"),
		"no metadata":  mk("GET", "/api/artifacts/abc", ""),
		"other path":   mk("GET", "/api/status", "same-origin"),
		"library list": mk("GET", "/api/library", "same-origin"),
		"nested path":  mk("GET", "/api/library/abc/other/content", "same-origin"),
		"write method": mk("POST", "/api/artifacts/abc", "same-origin"),
	} {
		if s.sameOriginOK(r) {
			t.Errorf("%s accepted", name)
		}
	}
}

// TestListConversationArtifactsBadID checks a malformed conversation ID lists nothing.
func TestListConversationArtifactsBadID(t *testing.T) {
	s, _, _ := artifactServer(t)
	r := httptest.NewRequest("GET", "/api/conversations/x/artifacts", nil)
	r.SetPathValue("id", "a b")
	w := httptest.NewRecorder()
	s.listConversationArtifacts(w, r)
	if w.Code != 200 || w.Body.String() == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
