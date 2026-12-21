// This file tests switching a whole plugin on and off through the API.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/plugins"
	"falco/internal/redact"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
)

// TestPluginEnabledAPI checks the enabled field, the PUT route, the protected
// rule, the reload hook and that account switches are left alone.
func TestPluginEnabledAPI(t *testing.T) {
	ctx := t.Context()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := plugins.NewStore(db, nil, nil)
	const source = `/*
---
id: sample-files
name: Sample files
version: 1.0.0
adapter: files
purpose: Test the plugin switch.
permissions:
  helpers: [log]
settings:
  - name: location
    label: Location
    type: string
    required: true
---
*/
export default {};`
	p, err := store.InstallBuiltIn(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "one", PluginID: p.ID, PluginVersion: p.Version, Name: "One",
		Enabled: true, Deletable: true, ApprovePermissions: true, Settings: map[string]any{"location": "root"}}); err != nil {
		t.Fatal(err)
	}
	red, _ := redact.New(nil)
	authStore := auth.New(db)
	if err := authStore.Setup(ctx, "a sufficiently long test password"); err != nil {
		t.Fatal(err)
	}
	token, err := authStore.Login(ctx, "a sufficiently long test password")
	if err != nil {
		t.Fatal(err)
	}
	reloads := 0
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Plugins: store, Policy: toolpolicy.NewStore(db), Auth: authStore, Redactor: func() *redact.Redactor { return red },
			Reload: func(context.Context) { reloads++ }}}
	mux := http.NewServeMux()
	s.pluginRoutes(mux)
	handler := s.requireSession(mux)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Falco-Request", "1")
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
		req.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	enabled := func() bool {
		t.Helper()
		w := call("GET", "/api/plugins", "")
		var out struct {
			Plugins []struct {
				ID      string `json:"id"`
				Enabled bool   `json:"enabled"`
			} `json:"plugins"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Plugins) != 1 {
			t.Fatalf("list: %v %s", err, w.Body)
		}
		return out.Plugins[0].Enabled
	}
	if !enabled() {
		t.Fatal("a new plugin should be enabled")
	}
	if w := call("PUT", "/api/plugins/sample-files/enabled", `{}`); w.Code != 400 {
		t.Fatalf("missing field: %d", w.Code)
	}
	if w := call("PUT", "/api/plugins/nope/enabled", `{"enabled":false}`); w.Code != 404 {
		t.Fatalf("unknown plugin: %d", w.Code)
	}
	if w := call("PUT", "/api/plugins/sample-files/enabled", `{"enabled":false}`); w.Code != 204 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if enabled() || reloads != 1 {
		t.Fatalf("after disable: enabled=%v reloads=%d", enabled(), reloads)
	}
	if in, _ := store.GetInstance(ctx, "one"); in.Enabled {
		t.Fatal("account still enabled")
	}
	if w := call("PUT", "/api/plugins/sample-files/enabled", `{"enabled":true}`); w.Code != 204 {
		t.Fatalf("enable: %d", w.Code)
	}
	if in, _ := store.GetInstance(ctx, "one"); !in.Enabled || reloads != 2 {
		t.Fatalf("account not restored (reloads %d)", reloads)
	}
	store.Protect("sample-files")
	if w := call("PUT", "/api/plugins/sample-files/enabled", `{"enabled":false}`); w.Code != 409 {
		t.Fatalf("protected: %d", w.Code)
	}
}
