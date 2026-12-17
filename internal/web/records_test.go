// Tests for the plugin data panel API: usage against the quota, the field
// lists, clearing data, and the replies for an unknown or record-less instance.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/pluginmeta"
	"falco/internal/plugins"
	"falco/internal/records"
	"falco/internal/storage"
)

const panelPlugin = `/*
---
id: notes
name: Notes
version: 1.0.0
adapter: channel
purpose: Keep notes.
identifiers: [email]
permissions:
  helpers: [log]
records:
  notes:
    fields:
      body: { class: content, type: string }
      secret: { class: data, type: string }
---
*/
export default {};
`

// panelServer builds a server with one instance that keeps records and one
// that does not exist, and returns the record store to fill.
func panelServer(t *testing.T) (*Server, *records.Store) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ps := plugins.NewStore(db, nil, nil)
	rs := records.New(db)
	ps.SetRecords(rs)
	if _, err := ps.InstallBuiltIn(ctx, panelPlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "n1", PluginID: "notes", PluginVersion: "1.0.0", Name: "N", Enabled: true, Deletable: true, ApprovePermissions: true}); err != nil {
		t.Fatal(err)
	}
	return &Server{d: Deps{Plugins: ps, Records: rs}}, rs
}

// callPanel runs one data panel request through the routes.
func callPanel(s *Server, method, path string) *httptest.ResponseRecorder {
	m := http.NewServeMux()
	s.recordsRoutes(m)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

// TestDataPanelUsageAndClear stores a record, reads the usage (which must show
// field names but never values), clears it and reads the usage again.
func TestDataPanelUsageAndClear(t *testing.T) {
	s, rs := panelServer(t)
	schema := mustSchema(t, s)
	b, err := rs.Bind("n1", "", schema)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Put(context.Background(), "notes", "a", map[string]any{"body": "hello world", "secret": "hunter2"}); err != nil {
		t.Fatal(err)
	}
	w := callPanel(s, "GET", "/api/instances/n1/records")
	if w.Code != 200 || strings.Contains(w.Body.String(), "hunter2") || strings.Contains(w.Body.String(), "hello world") {
		t.Fatalf("usage reply wrong or leaks values: %d %s", w.Code, w.Body)
	}
	var v recordsView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !v.Declared || v.Records != 1 || v.UsedBytes <= 0 || v.QuotaBytes != records.DefaultQuota ||
		len(v.Searchable) != 1 || v.Searchable[0] != "notes.body" || len(v.Private) != 1 || v.Private[0] != "notes.secret" {
		t.Fatalf("unexpected view: %+v", v)
	}
	if w := callPanel(s, "DELETE", "/api/instances/n1/records"); w.Code != 200 {
		t.Fatalf("clear: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(callPanel(s, "GET", "/api/instances/n1/records").Body.Bytes(), &v)
	if v.Records != 0 || v.UsedBytes != 0 {
		t.Fatalf("data left after clear: %+v", v)
	}
}

// TestDataPanelErrors checks an unknown instance is a 404 and that the panel
// is hidden (not declared) when no record store is configured.
func TestDataPanelErrors(t *testing.T) {
	s, _ := panelServer(t)
	if w := callPanel(s, "GET", "/api/instances/nope/records"); w.Code != 404 {
		t.Fatalf("unknown instance: %d", w.Code)
	}
	if w := callPanel(s, "DELETE", "/api/instances/nope/records"); w.Code != 404 {
		t.Fatalf("unknown instance clear: %d", w.Code)
	}
	s.d.Records = nil
	w := callPanel(s, "GET", "/api/instances/n1/records")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"declared":false`) {
		t.Fatalf("no store: %d %s", w.Code, w.Body)
	}
	if w := callPanel(s, "DELETE", "/api/instances/n1/records"); w.Code != 404 {
		t.Fatalf("clear without store: %d", w.Code)
	}
}

// mustSchema loads the declared records of instance n1.
func mustSchema(t *testing.T, s *Server) (schema pluginmeta.Records) {
	t.Helper()
	p, err := s.d.Plugins.GetPlugin(context.Background(), "notes", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	return p.Meta.Records
}
