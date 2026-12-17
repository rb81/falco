// This file tests the search index endpoints: the state it reports, that
// invalid changes are refused, and that changing the model starts a re-index.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/embed"
	"falco/internal/storage"
)

// idleEngine is an engine that does nothing; these tests never embed.
type idleEngine struct{}

func (idleEngine) Embed(context.Context, []string) ([][]float32, error) { return nil, nil }
func (idleEngine) SetThreads(int)                                       {}
func (idleEngine) SetModel(string, string)                              {}
func (idleEngine) State() (string, string)                              { return "off", "" }
func (idleEngine) Stop()                                                {}
func (idleEngine) SetCPUOnly(bool)                                      {}
func (idleEngine) Note() string                                         { return "" }

// embedServer builds a bare server around a real service and database.
func embedServer(t *testing.T) *Server {
	t.Helper()
	db, err := storage.Open(context.Background(), filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Server{d: Deps{DB: db, Embed: embed.New(db, t.TempDir(), idleEngine{})}}
	return s
}

// call runs one request against the endpoints and decodes the reply.
func call(t *testing.T, s *Server, method, path, body string) (int, embedStateJSON) {
	t.Helper()
	mux := http.NewServeMux()
	s.embedRoutes(mux)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out embedStateJSON
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// TestEmbeddingsEndpoints checks the default state, a toggle, a refused value
// and that clearing starts a rebuild.
func TestEmbeddingsEndpoints(t *testing.T) {
	s := embedServer(t)
	code, st := call(t, s, "GET", "/api/embeddings", "")
	if code != 200 || !st.Enabled || len(st.Models) == 0 || st.Models[0].Host == "" || st.Models[0].Present {
		t.Fatalf("default: %d %+v", code, st)
	}
	if code, st = call(t, s, "PUT", "/api/embeddings", `{"enabled":false}`); code != 200 || st.Enabled {
		t.Fatalf("toggle: %d %+v", code, st)
	}
	if code, _ = call(t, s, "PUT", "/api/embeddings", `{"model":"nope"}`); code != 400 {
		t.Fatalf("unknown model: %d", code)
	}
	if code, _ = call(t, s, "PUT", "/api/embeddings", `{"accelerator":"quantum"}`); code != 400 {
		t.Fatalf("unknown accelerator: %d", code)
	}
	if code, st = call(t, s, "PUT", "/api/embeddings", `{"accelerator":"cpu"}`); code != 200 || st.Accelerator != "cpu" {
		t.Fatalf("cpu only: %d %+v", code, st)
	}
	if code, _ = call(t, s, "PUT", "/api/embeddings", `{"threads":0}`); code != 400 {
		t.Fatalf("zero threads: %d", code)
	}
	if code, _ = call(t, s, "PUT", "/api/embeddings", `{"enabled":true}`); code != 200 {
		t.Fatalf("on: %d", code)
	}
	if code, st = call(t, s, "POST", "/api/embeddings/clear", ""); code != 200 || !st.Reindexing {
		t.Fatalf("clear: %d %+v", code, st)
	}
	if code, st = call(t, s, "PUT", "/api/embeddings", `{"dims":256}`); code != 200 || st.Dims != 256 || !st.Reindexing {
		t.Fatalf("dims change must start a re-index: %d %+v", code, st)
	}
}

// TestEmbeddingsUnavailable checks the endpoints answer cleanly without a service.
func TestEmbeddingsUnavailable(t *testing.T) {
	if code, _ := call(t, &Server{}, "GET", "/api/embeddings", ""); code != 404 {
		t.Fatalf("got %d", code)
	}
}

// TestEmbeddingProviderEndpoints checks the provider is off by default, that
// saving it needs a passed test and consent, and that a bad address is refused
// before any request. The state never carries a key.
func TestEmbeddingProviderEndpoints(t *testing.T) {
	s := embedServer(t)
	code, st := call(t, s, "GET", "/api/embeddings", "")
	if code != 200 || st.Provider != "local" || st.RemoteConsentAt != 0 || st.RemoteHasKey || len(st.ConsentKinds) == 0 || st.ConsentText == "" {
		t.Fatalf("default: %d %+v", code, st)
	}
	save := `{"provider":"remote","remote":{"url":"https://embed.example.test/v1/embeddings","model":"m","api_key":"sk-secret-1","consent":%s}}`
	if code, _ = call(t, s, "PUT", "/api/embeddings", strings.Replace(save, "%s", "true", 1)); code != 409 {
		t.Fatalf("untested save: %d", code)
	}
	if code, _ = call(t, s, "PUT", "/api/embeddings", strings.Replace(save, "%s", "false", 1)); code != 400 {
		t.Fatalf("no consent: %d", code)
	}
	if code, _ = call(t, s, "POST", "/api/embeddings/remote/test", `{"url":"http://embed.example.test/e","model":"m"}`); code != 400 {
		t.Fatalf("plain http test: %d", code)
	}
	if code, st = call(t, s, "GET", "/api/embeddings", ""); st.Provider != "local" || st.RemoteHasKey {
		t.Fatalf("state changed by refused saves: %d %+v", code, st)
	}
}
