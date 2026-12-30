// This file tests the plugin store API: the off-by-default state, the terms
// gate on enabling, the fail-closed behavior when the terms version changes,
// that no listing is fetched while the store is off, and that the listing
// entries carry the installed state of the same plugin id.
package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"falco/internal/auth"
	"falco/internal/plugins"
	"falco/internal/pluginstore"
	"falco/internal/storage"
)

// fakeListing is a StoreListing that answers scripted and records force flags.
type fakeListing struct {
	idx       *pluginstore.Index
	err       error
	forces    []bool
	pkg       []byte
	pkgErr    error
	downloads []string
	checks    int
	checkErr  error
}

func (f *fakeListing) Index(ctx context.Context, store *pluginstore.Store, force bool) (*pluginstore.Index, error) {
	f.forces = append(f.forces, force)
	return f.idx, f.err
}

func (f *fakeListing) DownloadPackage(ctx context.Context, store *pluginstore.Store, pluginID string, entry pluginstore.IndexVersion) ([]byte, error) {
	f.downloads = append(f.downloads, pluginID+"@"+entry.Version)
	return f.pkg, f.pkgErr
}

func (f *fakeListing) CheckUpdates(ctx context.Context, store *pluginstore.Store, ps *plugins.Store, load func(ctx context.Context, code string) error, loadModule func(ctx context.Context, code, kind string) error) ([]pluginstore.UpdateResult, error) {
	f.checks++
	return nil, f.checkErr
}

// storeTestServer builds a session-gated server with only the store deps.
func storeTestServer(t *testing.T) (*Server, *pluginstore.Store, *fakeListing, *sql.DB, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	ctx := t.Context()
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
	store := pluginstore.NewStore(db)
	listing := &fakeListing{idx: &pluginstore.Index{Plugins: []pluginstore.IndexPlugin{{ID: "hello-calendar", Name: "Hello", Adapter: "calendar", Author: "Tester", Latest: "1.0.0",
		Versions: []pluginstore.IndexVersion{{Version: "1.0.0", URL: "plugins/hello-calendar/versions/1.0.0/plugin.zip"}}}}}}
	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: "http://example.test", cookie: "session",
		d: Deps{Store: store, StoreClient: listing, Auth: authStore}}
	mux := http.NewServeMux()
	s.storeRoutes(mux)
	s.pluginRoutes(mux) // the purge test reads GET /api/plugins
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
	return s, store, listing, db, call
}

// getState decodes a GET /api/store answer.
func getState(t *testing.T, w *httptest.ResponseRecorder) storeState {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/store: %d %s", w.Code, w.Body)
	}
	var st storeState
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestStoreAPI covers the whole opt-in flow through the API.
func TestStoreAPI(t *testing.T) {
	_, _, listing, db, call := storeTestServer(t)

	// Off by default, and no listing fetch while off.
	st := getState(t, call("GET", "/api/store", ""))
	if st.Active || st.Enabled || st.TermsAccepted {
		t.Fatalf("fresh store should be off: %+v", st)
	}
	if st.CurrentTermsVersion != pluginstore.CurrentTermsVersion || st.TermsText == "" {
		t.Fatalf("terms metadata missing: %+v", st)
	}
	if len(listing.forces) != 0 {
		t.Fatalf("listing fetched while off: %v", listing.forces)
	}

	// Enabling with a stale terms version is refused.
	if w := call("POST", "/api/store/enable", `{"terms_version":"1999-01-01"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("stale terms: %d %s", w.Code, w.Body)
	}

	// Refresh while off is refused.
	if w := call("POST", "/api/store/refresh", `{}`); w.Code != http.StatusConflict {
		t.Fatalf("refresh while off: %d %s", w.Code, w.Body)
	}

	// Enabling with the current terms turns the store on and lists plugins.
	st = getState(t, call("POST", "/api/store/enable", `{"terms_version":"`+pluginstore.CurrentTermsVersion+`"}`))
	if !st.Active || !st.Enabled || !st.TermsAccepted {
		t.Fatalf("store not active after enable: %+v", st)
	}
	if len(st.Plugins) != 1 || st.Plugins[0].ID != "hello-calendar" {
		t.Fatalf("listing missing after enable: %+v", st.Plugins)
	}

	// The browser reads lowercase field names (p.name, p.latest, p.adapter);
	// assert them on the raw body, because decoding into storeState above
	// would round-trip capitalized Go field names without noticing.
	raw := call("GET", "/api/store", "").Body.String()
	for _, field := range []string{`"id"`, `"name"`, `"adapter"`, `"latest"`, `"author"`, `"versions"`, `"version"`, `"url"`} {
		if !strings.Contains(raw, field) {
			t.Errorf("store listing JSON missing %s: %s", field, raw)
		}
	}
	for _, field := range []string{`"ID"`, `"Name"`, `"Adapter"`, `"Latest"`, `"Versions"`} {
		if strings.Contains(raw, field) {
			t.Errorf("store listing JSON leaks capitalized Go field %s: %s", field, raw)
		}
	}

	// Refresh while on forces a refetch (the answer then re-reads the state,
	// which is a separate non-forced cache read).
	before := len(listing.forces)
	st = getState(t, call("POST", "/api/store/refresh", `{}`))
	if !st.Active || len(listing.forces) <= before || !listing.forces[before] {
		t.Fatalf("refresh did not force a refetch: %v", listing.forces)
	}

	// Disabling turns it off and stops listing fetches.
	beforeDisable := len(listing.forces)
	st = getState(t, call("POST", "/api/store/disable", `{}`))
	if st.Active || st.Enabled {
		t.Fatalf("store still on after disable: %+v", st)
	}
	if st.TermsAccepted != true {
		t.Fatalf("disable cleared the accepted terms: %+v", st)
	}
	st = getState(t, call("GET", "/api/store", ""))
	if len(listing.forces) != beforeDisable {
		t.Fatalf("listing fetched while disabled")
	}

	// A terms version bump counts as off until re-accepted (fail-closed):
	// the row keeps enabled=1 with the old accepted version, as it would
	// after the binary ships newer terms.
	if _, err := db.Exec(`UPDATE plugin_store_state SET enabled = 1, terms_version = '2000-01-01' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	st = getState(t, call("GET", "/api/store", ""))
	if st.Active || st.TermsAccepted || !st.Enabled {
		t.Fatalf("terms bump should count as off: %+v", st)
	}
}

// viewPluginSource is a minimal valid plugin source at the given id and version.
func viewPluginSource(id, version string) string {
	return `/*
---
id: ` + id + `
name: View Test
version: ` + version + `
author: Test Author
published: "2026-01-01"
adapter: calendar
purpose: A test plugin.
permissions:
  helpers: [log]
---
*/
export function list_events() { return []; }
`
}

// TestStorePluginViews checks that the listing entries carry the installed
// state of the same plugin id: an installed plugin is recognized with its
// version and origin, a newer listing flags an update, and an unknown id
// stays not installed.
func TestStorePluginViews(t *testing.T) {
	ctx := t.Context()
	s, _, listing, db, call := storeTestServer(t)
	ps := plugins.NewStore(db, nil, nil)
	s.d.Plugins = ps

	// hello-calendar is installed as bundled at the listing's latest version;
	// hello-voice is a registry install the listing has moved past.
	if _, err := ps.InstallBuiltIn(ctx, viewPluginSource("hello-calendar", "1.0.0")); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.InstallRegistry(ctx, plugins.ThirdPartyInput{Source: viewPluginSource("hello-voice", "1.0.0")}); err != nil {
		t.Fatal(err)
	}
	listing.idx = &pluginstore.Index{Plugins: []pluginstore.IndexPlugin{
		{ID: "hello-calendar", Name: "Hello", Adapter: "calendar", Author: "Tester", Latest: "1.0.0"},
		{ID: "hello-voice", Name: "Voice", Adapter: "voice", Author: "Tester", Latest: "1.1.0"},
		{ID: "hello-new", Name: "New", Adapter: "files", Author: "Tester", Latest: "0.1.0"},
	}}

	st := getState(t, call("POST", "/api/store/enable", `{"terms_version":"`+pluginstore.CurrentTermsVersion+`"}`))
	if len(st.Plugins) != 3 {
		t.Fatalf("listing rows: %d", len(st.Plugins))
	}
	byID := map[string]storePluginView{}
	for _, v := range st.Plugins {
		byID[v.ID] = v
	}
	cal := byID["hello-calendar"]
	if !cal.Installed || cal.InstalledVersion != "1.0.0" || cal.InstalledOrigin != plugins.OriginBundled || cal.Update {
		t.Errorf("installed current plugin: %+v", cal)
	}
	voice := byID["hello-voice"]
	if !voice.Installed || voice.InstalledVersion != "1.0.0" || voice.InstalledOrigin != plugins.OriginRegistry || !voice.Update {
		t.Errorf("outdated plugin should flag an update: %+v", voice)
	}
	newp := byID["hello-new"]
	if newp.Installed || newp.Update || newp.InstalledVersion != "" || newp.InstalledOrigin != "" {
		t.Errorf("unknown plugin should stay not installed: %+v", newp)
	}

	// The browser reads the joined fields by their lowercase JSON names.
	raw := call("GET", "/api/store", "").Body.String()
	for _, field := range []string{`"installed"`, `"installed_version"`, `"installed_origin"`, `"update"`} {
		if !strings.Contains(raw, field) {
			t.Errorf("store listing JSON missing %s: %s", field, raw)
		}
	}
}

// TestStoreUnavailable checks the 501 answer when the app wired no store.
func TestStoreUnavailable(t *testing.T) {
	ctx := t.Context()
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
	s.storeRoutes(mux)
	handler := s.requireSession(mux)
	req := httptest.NewRequest("GET", "/api/store", nil)
	req.Header.Set("X-Falco-Request", "1")
	req.Header.Set("Origin", s.origin)
	req.AddCookie(&http.Cookie{Name: s.cookie, Value: token})
	req.Header.Set("X-Falco-CSRF", auth.CSRFToken(token))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("GET /api/store without store deps: %d %s", w.Code, w.Body)
	}
}
