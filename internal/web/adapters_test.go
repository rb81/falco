// This file tests the adapter page table: every built-in adapter must have a
// settings page, and the page rules the browser relies on hold.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/files"
	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/redact"
	"falco/internal/storage"
	"falco/internal/toolpolicy"
)

// fileAccountStatusFake supplies a check and an independently changing tool list.
type fileAccountStatusFake struct {
	names    []string
	toolErr  error
	checkErr error
	checks   []string
	store    *plugins.Store
	record   bool
}

// Check records the account and emulates host-owned safe health persistence.
func (f *fileAccountStatusFake) Check(ctx context.Context, id string) error {
	f.checks = append(f.checks, id)
	if f.record && f.store != nil {
		switch {
		case f.checkErr == nil:
			_ = f.store.SetHealth(ctx, id, "ok", "")
		case errors.Is(f.checkErr, files.ErrTargetUnapproved), errors.Is(f.checkErr, files.ErrDisabled),
			errors.Is(f.checkErr, files.ErrToolDenied), errors.Is(f.checkErr, files.ErrToolChanged),
			errors.Is(f.checkErr, files.ErrTargetUnavailable), errors.Is(f.checkErr, files.ErrBackendUnavailable),
			errors.Is(f.checkErr, files.ErrUnsupported), errors.Is(f.checkErr, files.ErrCheckSuperseded):
		default:
			_ = f.store.SetHealth(ctx, id, "error", "the file account check failed")
		}
	}
	return f.checkErr
}

// Tools returns the currently configured test result.
func (f *fileAccountStatusFake) Tools(context.Context, string) ([]string, error) {
	return f.names, f.toolErr
}

// TestFileAccountCheckAndTools exercises authorization, health and unknown status.
func TestFileAccountCheckAndTools(t *testing.T) {
	s, store, _, token := ownerFilesFixture(t, nil)
	mux := http.NewServeMux()
	s.fileAccountRoutes(mux)
	s.adapterRoutes(mux)
	handler := s.requireSession(mux)
	call := func(tok, method, path string, csrf bool) *httptest.ResponseRecorder {
		return ownerRequest(s, handler, tok, method, path, "", "application/json", csrf)
	}
	path := "/api/file-accounts/one/test"
	list := func() string {
		rec := call(token, "GET", "/api/file-accounts", false)
		requireOwnerStatus(t, rec, http.StatusOK)
		return rec.Body.String()
	}
	if !strings.Contains(list(), `"tools":null`) {
		t.Fatal("unavailable tool status must not appear as an empty list")
	}
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusNotImplemented)
	f := &fileAccountStatusFake{names: []string{"list_files", "read_file"}, store: store}
	s.d.FileAccountStatus = f
	pages := call(token, "GET", "/api/adapters", false)
	requireOwnerStatus(t, pages, http.StatusOK)
	if strings.Contains(pages.Body.String(), `"check_unavailable":true`) ||
		strings.Contains(pages.Body.String(), `"id":"files-unavailable"`) {
		t.Fatalf("available status incorrectly hidden: %s", pages.Body)
	}
	if got := list(); !strings.Contains(got, `"tools":["list_files","read_file"]`) {
		t.Fatalf("current tools missing: %s", got)
	}
	requireOwnerStatus(t, call("", "POST", path, false), http.StatusUnauthorized)
	requireOwnerStatus(t, call(token, "POST", path, false), http.StatusForbidden)
	if len(f.checks) != 0 {
		t.Fatal("unauthorized request reached check")
	}
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusOK)
	if len(f.checks) != 1 || f.checks[0] != "one" {
		t.Fatalf("wrong check calls: %v", f.checks)
	}
	if got := list(); !strings.Contains(got, `"state":"unchecked"`) {
		t.Fatalf("web must not persist a health result outside the callback: %s", got)
	}
	f.record = true
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusOK)
	if got := list(); !strings.Contains(got, `"state":"ok"`) || !strings.Contains(got, `"checked_at"`) {
		t.Fatalf("successful health not recorded: %s", got)
	}
	s.d.FileAccountStatus = nil
	if got := list(); !strings.Contains(got, `"state":"unchecked"`) || strings.Contains(got, `"checked_at"`) {
		t.Fatalf("health should be unchecked when status is unavailable: %s", got)
	}
	s.d.FileAccountStatus = f
	f.names = []string{"list_files"}
	if got := list(); !strings.Contains(got, `"tools":["list_files"]`) {
		t.Fatalf("changed tools not reflected: %s", got)
	}
	f.toolErr = errors.New("private tool error")
	if got := list(); !strings.Contains(got, `"tools":null`) || strings.Contains(got, "private tool error") {
		t.Fatalf("failed tool status not safely marked unavailable: %s", got)
	}
	f.checkErr = fmt.Errorf("private backend detail: %w", files.ErrTargetUnapproved)
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusConflict)
	f.checkErr = files.ErrBackendUnavailable
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusNotImplemented)
	f.checkErr = files.ErrUnsupported
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusNotImplemented)
	f.checkErr = files.ErrDisabled
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusConflict)
	f.checkErr = files.ErrToolDenied
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusConflict)
	f.checkErr = fmt.Errorf("private backend detail: %w", files.ErrCheckSuperseded)
	superseded := call(token, "POST", path, true)
	requireOwnerStatus(t, superseded, http.StatusConflict)
	if !strings.Contains(superseded.Body.String(), "superseded") || strings.Contains(superseded.Body.String(), "private backend detail") {
		t.Fatalf("unsafe or unclear superseded result: %s", superseded.Body)
	}
	if got := list(); !strings.Contains(got, `"state":"ok"`) {
		t.Fatalf("superseded check must not overwrite health: %s", got)
	}
	f.checkErr = errors.New("private backend detail")
	failed := call(token, "POST", path, true)
	requireOwnerStatus(t, failed, http.StatusBadGateway)
	if strings.Contains(failed.Body.String(), "private backend detail") {
		t.Fatal("backend error was exposed")
	}
	if got := list(); !strings.Contains(got, `"state":"error"`) || strings.Contains(got, "private backend detail") {
		t.Fatalf("failed health was not safe: %s", got)
	}
	if err := store.SetEnabled(t.Context(), "one", false); err != nil {
		t.Fatal(err)
	}
	before := len(f.checks)
	requireOwnerStatus(t, call(token, "POST", path, true), http.StatusConflict)
	if len(f.checks) != before {
		t.Fatal("disabled account reached check")
	}
	if got := list(); !strings.Contains(got, `"state":"off"`) || !strings.Contains(got, `"tools":[]`) {
		t.Fatalf("disabled account status incorrect: %s", got)
	}
	if _, err := store.CreateInstance(t.Context(), plugins.CreateInstanceInput{ID: "unapproved", PluginID: "sample-files", PluginVersion: "1.0.0",
		Name: "Unapproved", Enabled: true, Deletable: true, Access: "read"}); err != nil {
		t.Fatal(err)
	}
	requireOwnerStatus(t, call(token, "POST", "/api/file-accounts/unapproved/test", true), http.StatusConflict)
	if len(f.checks) != before {
		t.Fatal("unapproved account reached check")
	}
}

// TestEveryAdapterHasAPage fails when an adapter is added without a page, so a
// new kind of plugin cannot end up with no settings.
func TestEveryAdapterHasAPage(t *testing.T) {
	seen := map[string]bool{}
	ids := map[string]bool{}
	for _, pg := range adapterPages {
		if !pluginmeta.IsAdapter(pg.Adapter) {
			t.Errorf("page %q names an unknown adapter %q", pg.ID, pg.Adapter)
		}

		if seen[pg.Adapter] || ids[pg.ID] {
			t.Errorf("adapter %q or page id %q is listed twice", pg.Adapter, pg.ID)
		}
		seen[pg.Adapter], ids[pg.ID] = true, true
		if pg.Title == "" || pg.Icon == "" || pg.Lede == "" || pg.Raw == "" {
			t.Errorf("page %q needs a title, icon, lede and raw path", pg.ID)
		}
		switch pg.Layout {
		case layoutProviders, layoutTools, layoutVoice, layoutStorage, layoutReading:
		case layoutAccounts:
			if pg.Noun == "" || pg.RemoveNote == "" || (!pg.Grouped && (pg.Heading == "" || pg.Empty == "")) || pg.Raw != "/api/"+pg.ID {
				t.Errorf("accounts page %q is missing a noun, remove note, heading or empty text, or its raw path is not /api/%s", pg.ID, pg.ID)
			}
		default:
			t.Errorf("page %q has unknown layout %q", pg.ID, pg.Layout)
		}
	}
	for _, a := range pluginmeta.Adapters {
		if !seen[a] {
			t.Errorf("adapter %q has no settings page; add it to adapterPages", a)
		}
	}
}

// TestFileAccountSettings exercises account settings through the session gate.
func TestFileAccountSettings(t *testing.T) {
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
purpose: Test account settings.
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
	if _, err := store.InstallBuiltIn(ctx, source); err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(nil)
	if err != nil {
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
	connector := &fakeFileConnector{}
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Plugins: store, Policy: toolpolicy.NewStore(db), Auth: authStore, Redactor: func() *redact.Redactor { return red },
			FileConnector: connector}}
	mux := http.NewServeMux()
	s.fileAccountRoutes(mux)
	s.adapterRoutes(mux)
	handler := s.requireSession(mux)
	call := func(method, path, body string, session, csrf bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Falco-Request", "1")
		req.Header.Set("Origin", s.origin)
		req.Header.Set("Content-Type", "application/json")
		if session {
			req.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
		}
		if csrf {
			req.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	check := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("got %d, want %d: %s", w.Code, status, w.Body)
		}
	}
	check(call("GET", "/api/file-accounts", "", false, false), 401)
	check(call("POST", "/api/file-accounts", `{}`, true, false), 403)
	wrongOrigin := httptest.NewRequest("GET", "/api/file-accounts", nil)
	wrongOrigin.Header.Set("X-Falco-Request", "1")
	wrongOrigin.Header.Set("Origin", "http://evil.example")
	wrongOrigin.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	wrongOriginRecorder := httptest.NewRecorder()
	handler.ServeHTTP(wrongOriginRecorder, wrongOrigin)
	check(wrongOriginRecorder, 403)
	pages := call("GET", "/api/adapters", "", true, false)
	check(pages, 200)
	if !strings.Contains(pages.Body.String(), `"id":"file-accounts"`) ||
		!strings.Contains(pages.Body.String(), `"check_unavailable":true`) ||
		!strings.Contains(pages.Body.String(), `"id":"files-unavailable"`) {
		t.Fatalf("file settings page or notice missing: %s", pages.Body)
	}
	check(call("POST", "/api/file-accounts", `{"id":"one","name":"One","settings":{}}`, true, true), 400)
	check(call("POST", "/api/file-accounts", `{"id":"one","name":"One","access":"send","settings":{"location":"root"}}`, true, true), 400)
	// A failed connection test saves nothing and says what to fix.
	connector.testErr = files.ErrPeerAuthFailed
	failed := call("POST", "/api/file-accounts", `{"id":"one","name":"One","settings":{"location":"root"}}`, true, true)
	check(failed, 502)
	if !strings.Contains(failed.Body.String(), "login") {
		t.Fatalf("failure message not specific: %s", failed.Body)
	}
	if _, err := store.GetInstance(ctx, "one"); err == nil {
		t.Fatal("an account was saved although the test failed")
	}
	// An unconfirmed server fingerprint is asked for, not saved.
	connector.testErr = &files.IdentityRequiredError{Endpoint: "files.example:22", Identity: "SHA256:AAAA", NonAtomicMutations: true}
	ask := call("POST", "/api/file-accounts/test-connection", `{"plugin_id":"sample-files","settings":{"location":"root"}}`, true, true)
	check(ask, 409)
	if !strings.Contains(ask.Body.String(), `"identity_required":true`) || !strings.Contains(ask.Body.String(), `"port":22`) {
		t.Fatalf("fingerprint request missing: %s", ask.Body)
	}
	connector.testErr = nil
	check(call("POST", "/api/file-accounts/test-connection", `{"plugin_id":"sample-files","settings":{"location":"root"}}`, true, true), 200)
	connector.connectErr = files.ErrPeerUnreachable
	check(call("POST", "/api/file-accounts", `{"id":"one","name":"One","settings":{"location":"root"}}`, true, true), 502)
	if _, err := store.GetInstance(ctx, "one"); err == nil {
		t.Fatal("an account was kept although connecting failed")
	}
	connector.connectErr = nil
	check(call("POST", "/api/file-accounts", `{"id":"one","name":"One","plugin_id":"sample-files","settings":{"location":"root"}}`, true, true), 201)
	check(call("POST", "/api/file-accounts", `{"id":"one","name":"One","plugin_id":"sample-files","settings":{"location":"root"}}`, true, true), 409)
	w := call("GET", "/api/file-accounts", "", true, false)
	check(w, 200)
	var listing struct {
		Accounts []struct {
			Access               string   `json:"access"`
			Tools                []string `json:"tools"`
			OwnerUploadAvailable bool     `json:"owner_upload_available"`
		} `json:"file-accounts"`
		Default string       `json:"default_access"`
		Levels  []accessView `json:"access_levels"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Accounts) != 1 || listing.Accounts[0].Access != "read" || listing.Default != "read" ||
		len(listing.Accounts[0].Tools) != 0 || listing.Accounts[0].OwnerUploadAvailable || len(listing.Levels) != 3 {
		t.Fatalf("unexpected account list: %+v", listing)
	}
	for _, level := range []string{"read_write", "full", "read"} {
		w := call("PUT", "/api/file-accounts/one", `{"access":"`+level+`"}`, true, true)
		check(w, 200)
		in, err := store.GetInstance(ctx, "one")
		if err != nil || in.Access != level {
			t.Fatalf("access not saved: %+v %v", in, err)
		}
	}
	check(call("PUT", "/api/file-accounts/one", `{"access":"invalid"}`, true, true), 400)
	// A typed host-key pin is refused on create and edit. A pin saved by approval is stored outside the
	// schema: it survives an edit and is never sent back as input.
	const typedPin = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	check(call("POST", "/api/file-accounts", `{"id":"two","name":"Two","plugin_id":"sample-files","settings":{"location":"root","host_key_sha256":"`+typedPin+`"}}`, true, true), 400)
	check(call("PUT", "/api/file-accounts/one", `{"settings":{"host_key_sha256":"`+typedPin+`"}}`, true, true), 400)
	const savedPin = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	if _, err := db.ExecContext(ctx, `UPDATE plugin_instances SET settings_json = json_set(settings_json, '$.host_key_sha256', ?) WHERE id = ?`, savedPin, "one"); err != nil {
		t.Fatal(err)
	}
	check(call("PUT", "/api/file-accounts/one", `{"settings":{"location":"moved"}}`, true, true), 200)
	kept, err := store.GetInstance(ctx, "one")
	if err != nil || kept.Settings["location"] != "moved" || kept.Settings["host_key_sha256"] != savedPin {
		t.Fatalf("saved pin not kept across an edit: %+v %v", kept.Settings, err)
	}
	check(call("POST", "/api/file-accounts/one/test", "", true, true), 501)
	check(call("PUT", "/api/file-accounts/one", `{"enabled":false}`, true, true), 200)
	check(call("POST", "/api/file-accounts/one/test", "", true, true), 409)
	check(call("DELETE", "/api/file-accounts/one", "", true, true), 204)
	check(call("POST", "/api/file-accounts/one/test", "", true, true), 404)
	if err := store.Uninstall(ctx, "sample-files"); err != nil {
		t.Fatal(err)
	}
	pages = call("GET", "/api/adapters", "", true, false)
	check(pages, 200)
	if strings.Contains(pages.Body.String(), `"id":"file-accounts"`) {
		t.Fatalf("page remains without a plugin: %s", pages.Body)
	}
}

// fakeFileConnector stands in for the host connector so handlers can be tested without a server.
type fakeFileConnector struct{ testErr, connectErr error }

// Test returns the configured result.
func (f *fakeFileConnector) Test(context.Context, files.ConnectionTest) error { return f.testErr }

// Connect returns the configured result.
func (f *fakeFileConnector) Connect(context.Context, string, string) error { return f.connectErr }

// ForgetIdentity does nothing.
func (f *fakeFileConnector) ForgetIdentity(context.Context, string) error { return nil }

// TestAddHTTPSCompletesBareAddress checks a typed address without a scheme gets https:// and that
// other settings and addresses with a scheme are left alone.
func TestAddHTTPSCompletesBareAddress(t *testing.T) {
	meta := pluginmeta.Metadata{Settings: []pluginmeta.Setting{{Name: "addr", Type: "url"}, {Name: "name", Type: "string"}}}
	settings := map[string]any{"addr": " webdav.example.com/Files ", "name": "x"}
	addHTTPS(meta, settings)
	if settings["addr"] != "https://webdav.example.com/Files" || settings["name"] != "x" {
		t.Fatalf("got %v", settings)
	}
	settings = map[string]any{"addr": "http://a.example.com"}
	addHTTPS(meta, settings)
	if settings["addr"] != "http://a.example.com" {
		t.Fatalf("scheme must be kept: %v", settings)
	}
}
