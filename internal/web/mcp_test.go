// These tests cover the MCP consent API's custom-configuration support: a
// pasted configuration's headers and input secrets are validated, stored and
// returned, and invalid input is refused before anything is saved.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/bundled"
	"falco/internal/plugins"
	"falco/internal/redact"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
)

// mcpFixture builds a server with the bundled mcp plugin installed and a
// session, and answers the handler, the plugin store and the session token.
func mcpFixture(t *testing.T) (*Server, *plugins.Store, http.Handler, string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("linux key storage test")
	}
	ctx := t.Context()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyDir := filepath.Join(t.TempDir(), "keys")
	if err := os.Mkdir(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	store := plugins.NewStore(db, sec, skills.New(db))
	if _, err := store.InstallBuiltIn(ctx, bundled.MCP); err != nil {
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
		d: Deps{Plugins: store, Policy: toolpolicy.NewStore(db), Auth: authStore, Redactor: func() *redact.Redactor { return red }}}
	mux := http.NewServeMux()
	s.mcpRoutes(mux)
	return s, store, s.requireSession(mux), token
}

// mcpCall runs one authenticated request against the fixture handler.
func mcpCall(t *testing.T, h http.Handler, s *Server, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Falco-Request", "1")
	req.Header.Set("Origin", s.origin)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	if method != http.MethodGet {
		req.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestMCPCreateWithCustomHeaders checks that a pasted configuration's headers
// and input secrets are stored together and returned without the values.
func TestMCPCreateWithCustomHeaders(t *testing.T) {
	s, store, h, token := mcpFixture(t)
	body := `{"id":"gh","name":"GitHub","server_url":"https://example.com/mcp","approve":true,` +
		`"headers":[{"header":"authorization","secret":"input_pat","prefix":"Bearer ","label":"Token"},{"header":"x-team","value":"blue"}],` +
		`"secrets":{"input_pat":"sekret"}}`
	rec := mcpCall(t, h, s, token, http.MethodPost, "/api/mcp/servers", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Settings          map[string]any `json:"settings"`
		ConfiguredSecrets []string       `json:"configured_secrets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	raw, _ := out.Settings["mcp_headers"].(string)
	if !strings.Contains(raw, "authorization") || !strings.Contains(raw, "input_pat") || !strings.Contains(raw, "Bearer ") {
		t.Errorf("stored headers missing from the view: %q", raw)
	}
	if strings.Contains(rec.Body.String(), "sekret") {
		t.Error("secret value leaked into the create reply")
	}
	if len(out.ConfiguredSecrets) != 1 || out.ConfiguredSecrets[0] != "input_pat" {
		t.Errorf("configured secrets: %v", out.ConfiguredSecrets)
	}
	inst, err := store.GetInstance(context.Background(), "gh")
	if err != nil {
		t.Fatal(err)
	}
	if inst.Settings["mcp_headers"] == nil || inst.Settings["mcp_headers"] == "" {
		t.Error("mcp_headers not stored on the instance")
	}
	// The secret is stored in the instance's scope and reaches the runtime.
	call, _, err := store.RuntimeConfig(context.Background(), "gh")
	if err != nil {
		t.Fatal(err)
	}
	if call.Secrets["input_pat"] != "sekret" {
		t.Error("input secret not stored")
	}
	// The static api_key binding stays; the configuration adds its own.
	found := false
	for _, b := range call.Permissions.SecretBindings {
		if b.Setting == "input_pat" && b.Header == "authorization" && b.Hostname == "example.com" {
			found = true
		}
	}
	if !found {
		t.Errorf("input binding missing: %+v", call.Permissions.SecretBindings)
	}
}

// TestMCPCustomHeaderValidation checks that invalid configurations are refused
// before anything is stored.
func TestMCPCustomHeaderValidation(t *testing.T) {
	s, store, h, token := mcpFixture(t)
	cases := []struct{ name, body, want string }{
		{"bad header name", `{"id":"a","name":"A","server_url":"https://example.com/mcp","approve":true,"headers":[{"header":"bad header","value":"x"}]}`, "invalid name"},
		{"duplicate header", `{"id":"a","name":"A","server_url":"https://example.com/mcp","approve":true,"headers":[{"header":"X-A","value":"1"},{"header":"x-a","value":"2"}]}`, "duplicate"},
		{"secret and value", `{"id":"a","name":"A","server_url":"https://example.com/mcp","approve":true,"headers":[{"header":"x-a","value":"v","secret":"input_x"}]}`, "invalid secret reference"},
		{"bad secret name", `{"id":"a","name":"A","server_url":"https://example.com/mcp","approve":true,"headers":[{"header":"x-a","secret":"Input_X"}]}`, "invalid secret reference"},
		{"bad input secret name", `{"id":"a","name":"A","server_url":"https://example.com/mcp","approve":true,"secrets":{"Bad Name":"x"}}`, "invalid secret name"},
		{"crlf in value", "{\"id\":\"a\",\"name\":\"A\",\"server_url\":\"https://example.com/mcp\",\"approve\":true,\"headers\":[{\"header\":\"x-a\",\"value\":\"a\\r\\nb\"}]}", "invalid characters"},
	}
	for _, c := range cases {
		rec := mcpCall(t, h, s, token, http.MethodPost, "/api/mcp/servers", c.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d %s", c.name, rec.Code, rec.Body.String())
			continue
		}
		if !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: expected message containing %q, got %s", c.name, c.want, rec.Body.String())
		}
	}
	// Nothing was stored by any of the refused requests.
	if _, err := store.GetInstance(context.Background(), "a"); !errors.Is(err, plugins.ErrNotFound) {
		t.Errorf("a refused request still created an instance: %v", err)
	}
}

// TestMCPUpdateCustomHeaders checks that an update stores new headers and
// secrets, that an absent headers field changes nothing, and that an empty
// list with clear_secrets removes the configuration and its secrets.
func TestMCPUpdateCustomHeaders(t *testing.T) {
	s, store, h, token := mcpFixture(t)
	create := `{"id":"gh","name":"GitHub","server_url":"https://example.com/mcp","approve":true}`
	if rec := mcpCall(t, h, s, token, http.MethodPost, "/api/mcp/servers", create); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	ctx := context.Background()
	// An update without a headers field leaves the configuration alone.
	rec := mcpCall(t, h, s, token, http.MethodPut, "/api/mcp/servers/gh", `{"name":"GitHub2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	inst, err := store.GetInstance(ctx, "gh")
	if err != nil {
		t.Fatal(err)
	}
	if inst.Settings["mcp_headers"] != nil && inst.Settings["mcp_headers"] != "" {
		t.Errorf("headers changed without being sent: %v", inst.Settings["mcp_headers"])
	}
	// Store headers and their input secret.
	update := `{"headers":[{"header":"authorization","secret":"input_pat","prefix":"Bearer "}],"secrets":{"input_pat":"sekret"}}`
	if rec := mcpCall(t, h, s, token, http.MethodPut, "/api/mcp/servers/gh", update); rec.Code != http.StatusOK {
		t.Fatalf("update headers: %d %s", rec.Code, rec.Body.String())
	}
	inst, err = store.GetInstance(ctx, "gh")
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := inst.Settings["mcp_headers"].(string); !strings.Contains(raw, "input_pat") {
		t.Errorf("headers not stored: %v", inst.Settings["mcp_headers"])
	}
	if len(inst.ConfiguredSecrets) != 1 || inst.ConfiguredSecrets[0] != "input_pat" {
		t.Errorf("configured secrets: %v", inst.ConfiguredSecrets)
	}
	// Clear the configuration and its secret.
	clear := `{"headers":[],"clear_secrets":["input_pat"]}`
	if rec := mcpCall(t, h, s, token, http.MethodPut, "/api/mcp/servers/gh", clear); rec.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
	}
	inst, err = store.GetInstance(ctx, "gh")
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := inst.Settings["mcp_headers"].(string); raw != "" {
		t.Errorf("headers not cleared: %q", raw)
	}
	if len(inst.ConfiguredSecrets) != 0 {
		t.Errorf("secrets not cleared: %v", inst.ConfiguredSecrets)
	}
}
