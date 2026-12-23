// Tests for the timer replacement body limits: the session gate and the
// handler must agree, so a confirmed replacement near the argument limit is
// not rejected by a tighter inner cap.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/storage"
	"falco/internal/timers"
)

// TestUploadBodyLimitTimerPaths checks the gate's per-path limits for the
// timer replacement endpoints and that other timer paths keep the default.
func TestUploadBodyLimitTimerPaths(t *testing.T) {
	if got := uploadBodyLimit("/api/timers/42/replace"); got != timers.MaxArgsBytes+4096 {
		t.Fatalf("replace limit = %d", got)
	}
	if got := uploadBodyLimit("/api/timers/42/replacement-preview"); got != replacementPreviewMaxBytes {
		t.Fatalf("preview limit = %d", got)
	}
	for _, path := range []string{"/api/timers", "/api/timers/42", "/api/timers/42/cancel"} {
		if got := uploadBodyLimit(path); got != 0 {
			t.Fatalf("%s limit = %d, want the default", path, got)
		}
	}
}

// paddedTitleBody builds a JSON body of exactly size bytes that replacementInput
// reads in full and then refuses for a missing message object, before any store
// or channel dependency is touched.
func paddedTitleBody(size int) string {
	// {"title":"..."} overhead is 12 bytes.
	return `{"title":"` + strings.Repeat("a", size-12) + `"}`
}

// TestTimerReplaceBodyLimitGoesThroughTheGate drives the real routes and the
// real replacementInput through the session gate. A body over the default
// 64 KiB but within the replacement limit must be read in full (the handler
// then refuses it for a missing message object, which proves the read
// succeeded); a body over the replacement limit is refused 413. The chain
// stops at that validation on purpose: exercising timers.Create's argument
// limit needs a wired timer and channel service and is covered by their own
// tests.
func TestTimerReplaceBodyLimitGoesThroughTheGate(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	authStore := auth.New(db)
	if err := authStore.Setup(ctx, "a sufficiently long test password"); err != nil {
		t.Fatal(err)
	}
	token, err := authStore.Login(ctx, "a sufficiently long test password")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Auth: authStore}}
	mux := http.NewServeMux()
	s.channelRoutes(mux)
	handler := s.requireSession(mux)

	call := func(path string, size int) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(paddedTitleBody(size)))
		r.Header.Set("X-Falco-Request", "1")
		r.Header.Set("Origin", s.origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
		r.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	// Over the default 64 KiB but within the replacement limit: the gate must
	// let the whole body through, and the handler reads it before refusing the
	// missing message object. A tighter inner cap would answer 413 here.
	if w := call("/api/timers/42/replace", 66000); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "a message object is required") {
		t.Fatalf("near-limit replace body: %d %s", w.Code, w.Body)
	}
	// Over the replacement limit: still refused as too large.
	if w := call("/api/timers/42/replace", int(replacementMaxBytes)+1); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized replace body: %d %s", w.Code, w.Body)
	}
	// The preview keeps its own smaller limit, enforced the same way.
	if w := call("/api/timers/42/replacement-preview", 20000); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "a message object is required") {
		t.Fatalf("preview body within its limit: %d %s", w.Code, w.Body)
	}
	if w := call("/api/timers/42/replacement-preview", 40000); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("preview body over its limit: %d %s", w.Code, w.Body)
	}
}
