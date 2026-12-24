// Tests for the provider endpoints: creating, renaming, retargeting and
// removing an inference provider instance.
package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/plugins"
	"falco/internal/redact"
	"falco/internal/storage"
)

// providerFixture prepares an inference plugin with one provider instance and
// a real session gate, so the provider endpoints can be exercised end to end.
func providerFixture(t *testing.T) (*Server, *plugins.Store, http.Handler, string) {
	t.Helper()
	ctx := t.Context()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := plugins.NewStore(db, nil, nil)
	const source = `/*
---
id: sample-inference
name: Sample inference
version: 1.0.0
adapter: inference
purpose: Test provider.
permissions:
  helpers: [http, log]
  destinations:
    - from_setting: base_url
  raw_secrets: [api_key]
settings:
  - name: base_url
    label: Base URL
    type: url
    required: true
  - name: api_key
    label: API key
    type: secret
---
*/
export default {};`
	if _, err := store.InstallBuiltIn(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "p1", PluginID: "sample-inference", PluginVersion: "1.0.0",
		Name: "Main", Enabled: true, Deletable: true, Settings: map[string]any{"base_url": "https://api.example.com/v1"},
		ApprovePermissions: true}); err != nil {
		t.Fatal(err)
	}
	authStore := auth.New(db)
	if err := authStore.Setup(ctx, "a sufficiently long test password"); err != nil {
		t.Fatal(err)
	}
	token, err := authStore.Login(ctx, "a sufficiently long test password")
	if err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Plugins: store, Auth: authStore, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.modelRoutes(mux)
	return s, store, s.requireSession(mux), token
}

// TestUpdateProviderName checks that PUT /api/providers/{id} renames the
// provider's display name inline — the change the provider's own page makes —
// while the id, which roles and worker presets are keyed by, and the saved
// settings stay untouched. An empty name changes nothing, and the rename needs
// the session and the CSRF token like every other change.
func TestUpdateProviderName(t *testing.T) {
	s, store, handler, token := providerFixture(t)
	call := func(method, path, body string, csrf bool) *httptest.ResponseRecorder {
		return ownerRequest(s, handler, token, method, path, body, "application/json", csrf)
	}
	renamed := call("PUT", "/api/providers/p1", `{"name": "Renamed"}`, true)
	if renamed.Code != http.StatusOK {
		t.Fatalf("rename: got %d: %s", renamed.Code, renamed.Body)
	}
	if !strings.Contains(renamed.Body.String(), `"name":"Renamed"`) {
		t.Fatalf("rename reply does not carry the new name: %s", renamed.Body)
	}
	inst, err := store.GetInstance(t.Context(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if inst.Name != "Renamed" {
		t.Fatalf("name not saved: %+v", inst.Name)
	}
	if inst.Settings["base_url"] != "https://api.example.com/v1" {
		t.Fatalf("rename touched the settings: %+v", inst.Settings)
	}
	// An empty name keeps the stored one, and the id never changes.
	if rec := call("PUT", "/api/providers/p1", `{"name": ""}`, true); rec.Code != http.StatusOK {
		t.Fatalf("empty name: got %d: %s", rec.Code, rec.Body)
	}
	inst, _ = store.GetInstance(t.Context(), "p1")
	if inst.Name != "Renamed" || inst.ID != "p1" {
		t.Fatalf("empty name changed the instance: %+v", inst)
	}
	// The rename is a state change: it needs the session and the CSRF token.
	if rec := ownerRequest(s, handler, "", "PUT", "/api/providers/p1", `{"name": "Sneaky"}`, "application/json", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("rename without a session: got %d", rec.Code)
	}
	if rec := call("PUT", "/api/providers/p1", `{"name": "Sneaky"}`, false); rec.Code != http.StatusForbidden {
		t.Fatalf("rename without CSRF: got %d", rec.Code)
	}
	inst, _ = store.GetInstance(t.Context(), "p1")
	if inst.Name != "Renamed" {
		t.Fatalf("an unauthorised rename went through: %+v", inst.Name)
	}
	// An over-long name is refused, not truncated into a different name.
	if rec := call("PUT", "/api/providers/p1", `{"name": "`+strings.Repeat("x", 101)+`"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("over-long name: got %d: %s", rec.Code, rec.Body)
	}
}
