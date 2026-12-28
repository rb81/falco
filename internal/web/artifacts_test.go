// Tests for the artifact endpoint: headers, unknown and malformed IDs, the
// authority checks that apply to media elements, and the listing.
package web

import (
	"context"
	"encoding/json"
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
	s := &Server{d: Deps{DB: db, Artifacts: artifacts.NewStore(db)}}
	return s, prep[0].Meta.ID, png
}

// TestDeliveredBackOfficeArtifacts checks that a message can show its direct
// origin's media without opening up unrelated or indirectly linked chats.
func TestDeliveredBackOfficeArtifacts(t *testing.T) {
	s, artifactID, _ := artifactServer(t)
	origin := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	delivered := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	other := "cccccccccccccccccccccccccccccccc"
	indirect := "dddddddddddddddddddddddddddddddd"
	for _, args := range [][]any{{origin, nil, ""}, {delivered, origin, "back_office"}, {other, nil, ""}, {indirect, delivered, "back_office"}} {
		if _, err := s.d.DB.Exec(`INSERT INTO conversations(id, created_at, origin_chat_id, automated_source) VALUES (?, 'now', ?, ?)`, args...); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := s.d.DB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), `PRAGMA foreign_keys = OFF`); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	_, err = conn.ExecContext(context.Background(), `INSERT INTO worker_origins(worker_id, conversation_id) VALUES ('w1', ?)`, origin)
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	for chat, want := range map[string]int{origin: 1, delivered: 1, other: 0, indirect: 0} {
		r := httptest.NewRequest("GET", "/api/conversations/"+chat+"/artifacts", nil)
		r.SetPathValue("id", chat)
		w := httptest.NewRecorder()
		s.listConversationArtifacts(w, r)
		var got struct{ Artifacts []artifactJSON }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || len(got.Artifacts) != want ||
			(want == 1 && got.Artifacts[0].ID != artifactID) {
			t.Errorf("list for %s: %d %s (wanted %d artifacts)", chat, w.Code, w.Body, want)
		}
	}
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
	// The served name carries an extension, so a saved file opens in the right app.
	if want := `inline; filename="falco-` + id[:8] + `.png"`; h.Get("Content-Disposition") != want {
		t.Fatalf("Content-Disposition = %q, want %q", h.Get("Content-Disposition"), want)
	}
}

// TestArtifactFileName checks the download name: short ID, mapped extension,
// and no characters that could leave the quoted filename.
func TestArtifactFileName(t *testing.T) {
	for _, tc := range []struct{ id, mime, want string }{
		{"a4012bfd55227c30d1dce5d285ef7eff", "audio/mpeg", "falco-a4012bfd.mp3"},
		{"a4012bfd55227c30d1dce5d285ef7eff", "audio/wav", "falco-a4012bfd.wav"},
		{"a4012bfd55227c30d1dce5d285ef7eff", "image/jpeg", "falco-a4012bfd.jpg"},
		{"a4012bfd55227c30d1dce5d285ef7eff", "image/png", "falco-a4012bfd.png"},
		{"a4012bfd55227c30d1dce5d285ef7eff", "audio/x-weird;evil=\"x", "falco-a4012bfd.bin"},
		{"short", "audio/ogg", "falco-short.ogg"},
	} {
		if got := artifacts.FileName(tc.id, tc.mime); got != tc.want {
			t.Errorf("FileName(%q, %q) = %q, want %q", tc.id, tc.mime, got, tc.want)
		}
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
