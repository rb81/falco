// These tests exercise the web-reading API end to end at the handler level:
// the feature plugin's state and switch, its approved addresses, request
// decisions, and revoke. The bundled scraper is a feature plugin, so the
// core keeps one hidden instance for it and no account endpoints exist.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"falco/internal/bundled"
	"falco/internal/plugins"
	"falco/internal/reading"
	"falco/internal/records"
	"falco/internal/storage"
)

// readingTestServer builds a Server with a real plugin store, the bundled
// scraper installed (which auto-creates its hidden instance) and a reading
// client over the same database.
func readingTestServer(t *testing.T) (*Server, *plugins.Store, *reading.Client) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "reading.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := plugins.NewStore(db, nil, nil)
	store.SetRecords(records.New(db))
	if _, err := store.InstallBuiltIn(ctx, bundled.WebScraper); err != nil {
		t.Fatal(err)
	}
	rd := reading.New(nil, store, reading.Options{DB: db})
	return &Server{d: Deps{DB: db, Plugins: store, Reading: rd}}, store, rd
}

// callJSON runs one handler with a JSON body and decodes the reply. pathVals
// sets the route path values a direct handler call would not get from a mux.
func callJSON(t *testing.T, h http.HandlerFunc, method, target, body string, pathVals ...string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(pathVals); i += 2 {
		req.SetPathValue(pathVals[i], pathVals[i+1])
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

// insertRequest writes one pending address request row for the scraper's
// hidden instance, the way an agent fetch without a grant would record it.
func insertRequest(t *testing.T, s *Server, rawURL string) int64 {
	t.Helper()
	inst, err := s.d.Reading.DefaultInstance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	port := 443
	if p := u.Port(); p != "" {
		port, err = strconv.Atoi(p)
		if err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.d.DB.Exec(`INSERT INTO reading_requests(instance_id, url, scheme, host, port, path, query, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', 'now')`,
		inst.ID, rawURL, u.Scheme, u.Hostname(), port, u.EscapedPath(), u.RawQuery)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestReadingAPI(t *testing.T) {
	ctx := context.Background()
	s, store, rd := readingTestServer(t)

	// The feature plugin installed itself with one hidden instance.
	inst, err := rd.DefaultInstance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if inst.ID != "web-scraper" || inst.Deletable {
		t.Fatalf("hidden instance: %+v", inst)
	}
	// No account creation for a feature plugin.
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "extra", PluginID: inst.PluginID, PluginVersion: inst.PluginVersion, Name: "Extra", Enabled: true, Deletable: true,
		ApprovePermissions: true,
	}); err == nil {
		t.Fatal("feature plugin accepted a manual instance")
	}

	// The page state shows the plugin and no grants yet.
	code, state := callJSON(t, s.getReading, "GET", "/api/reading", "")
	if code != http.StatusOK {
		t.Fatalf("get: %d %v", code, state)
	}
	plugin := state["plugin"].(map[string]any)
	if plugin["id"] != "web-scraper" || plugin["enabled"] != true {
		t.Fatalf("plugin state: %v", plugin)
	}
	if grants := state["grants"].([]any); len(grants) != 0 {
		t.Fatalf("grants: %v", grants)
	}

	// The switch turns the whole plugin off and on.
	code, _ = callJSON(t, s.setReadingEnabled, "PUT", "/api/reading", `{"enabled":false}`)
	if code != http.StatusOK {
		t.Fatalf("disable: %d", code)
	}
	if on, err := store.PluginEnabled(ctx, "web-scraper"); err != nil || on {
		t.Fatalf("plugin still enabled: %v %v", on, err)
	}
	if _, err := rd.DefaultInstance(ctx); err == nil {
		t.Fatal("default instance should be unavailable while the plugin is off")
	}
	code, _ = callJSON(t, s.setReadingEnabled, "PUT", "/api/reading", `{"enabled":true}`)
	if code != http.StatusOK {
		t.Fatalf("enable: %d", code)
	}

	// A request decided with page scope writes an exact grant, shown on the
	// page; the decide endpoint settles a second one with host scope.
	pageReq := insertRequest(t, s, "https://example.com/a?x=1")
	if _, err := rd.DecideRequest(ctx, pageReq, "approved", "page"); err != nil {
		t.Fatal(err)
	}
	hostReq := insertRequest(t, s, "https://other.example/b")
	code, pending := callJSON(t, s.getReadingRequests, "GET", "/api/reading-requests", "")
	if code != http.StatusOK || len(pending["requests"].([]any)) != 1 {
		t.Fatalf("pending: %d %v", code, pending)
	}
	code, decided := callJSON(t, s.decideReadingRequest, "POST", "/api/reading-requests/"+strconv.FormatInt(hostReq, 10)+"/decide",
		`{"decision":"approved","scope":"host"}`, "id", strconv.FormatInt(hostReq, 10))
	if code != http.StatusOK || decided["status"] != "approved" {
		t.Fatalf("decide: %d %v", code, decided)
	}
	// Deciding again conflicts.
	code, _ = callJSON(t, s.decideReadingRequest, "POST", "/api/reading-requests/"+strconv.FormatInt(hostReq, 10)+"/decide",
		`{"decision":"rejected"}`, "id", strconv.FormatInt(hostReq, 10))
	if code != http.StatusConflict {
		t.Fatalf("decide twice: %d", code)
	}
	code, state = callJSON(t, s.getReading, "GET", "/api/reading", "")
	if code != http.StatusOK {
		t.Fatalf("get after decides: %d", code)
	}
	grants := state["grants"].([]any)
	if len(grants) != 2 {
		t.Fatalf("grants after decides: %v", grants)
	}

	// Revoking a grant removes it.
	body, _ := json.Marshal(grants[0])
	code, _ = callJSON(t, s.revokeReadingGrant, "DELETE", "/api/reading/grants", string(body))
	if code != http.StatusNoContent {
		t.Fatalf("revoke: %d", code)
	}
	grantsNow, err := rd.ListGrants(ctx, inst.ID)
	if err != nil || len(grantsNow) != 1 {
		t.Fatalf("grants after revoke: %v %v", grantsNow, err)
	}
}
