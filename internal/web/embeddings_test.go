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

	"falco/internal/content"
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
func (idleEngine) SetPooling(string)                                    {}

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
	if code, _ = call(t, s, "PUT", "/api/embeddings", `{"threads":0}`); code != 400 {
		t.Fatalf("zero threads: %d", code)
	}
	if code, _ = call(t, s, "PUT", "/api/embeddings", `{"enabled":true}`); code != 200 {
		t.Fatalf("on: %d", code)
	}
	if code, st = call(t, s, "POST", "/api/embeddings/clear", ""); code != 200 || !st.Reindexing {
		t.Fatalf("clear: %d %+v", code, st)
	}
	if code, st = call(t, s, "PUT", "/api/embeddings", `{"model":"granite-embedding-english-r2-q8"}`); code != 200 || st.Dims != 768 || !st.Reindexing {
		t.Fatalf("model change must start a re-index: %d %+v", code, st)
	}
}

// TestEmbeddingsUnavailable checks the endpoints answer cleanly without a service.
func TestEmbeddingsUnavailable(t *testing.T) {
	if code, _ := call(t, &Server{}, "GET", "/api/embeddings", ""); code != 404 {
		t.Fatalf("got %d", code)
	}
}

// TestEmbeddingsPiecesByKind checks the state lists the piece counts of every
// embedding source by kind, sorted by kind, so the bundled help center shows up
// next to library and mail instead of only inside the aggregate counts.
func TestEmbeddingsPiecesByKind(t *testing.T) {
	s := embedServer(t)
	ctx := context.Background()
	store := content.New(s.d.DB)
	if _, err := store.SaveBundled(ctx, content.Item{Kind: "help", Ref: "h1", Title: "Help"}, "bundled help text"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, content.Item{Kind: "library", Ref: "l1", Title: "Lib"}, "library text"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, content.Item{Kind: "mail", Ref: "m1", Title: "Mail"}, "mail text"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.d.DB.Exec(`UPDATE content_chunks SET embed_state = 'done'
		WHERE item_id = (SELECT id FROM content_items WHERE kind = 'help')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.d.DB.Exec(`UPDATE content_chunks SET embed_state = 'failed', embed_reason = 'too long'
		WHERE item_id = (SELECT id FROM content_items WHERE kind = 'mail')`); err != nil {
		t.Fatal(err)
	}
	code, st := call(t, s, "GET", "/api/embeddings", "")
	if code != 200 {
		t.Fatalf("code %d", code)
	}
	want := []embedKindJSON{
		{Kind: "help", Total: 1, Done: 1},
		{Kind: "library", Total: 1, Pending: 1},
		{Kind: "mail", Total: 1, Failed: 1},
	}
	if len(st.PiecesByKind) != len(want) {
		t.Fatalf("pieces_by_kind %+v, want %+v", st.PiecesByKind, want)
	}
	for i, w := range want {
		got := st.PiecesByKind[i]
		if got.Kind != w.Kind || got.Total != w.Total || got.Done != w.Done || got.Pending != w.Pending || got.Skipped != w.Skipped || got.Failed != w.Failed {
			t.Fatalf("pieces_by_kind[%d] = %+v, want %+v", i, got, w)
		}
	}
}

// fakeProvider is an inference provider with one instance and two models.
type fakeProvider struct{}

func (fakeProvider) Providers(context.Context) ([]embed.ProviderInfo, error) {
	return []embed.ProviderInfo{{ID: "p1", Name: "Provider one"}}, nil
}
func (fakeProvider) Models(context.Context, string) ([]string, error) {
	return []string{"m1", "m2"}, nil
}
func (fakeProvider) Embed(_ context.Context, _, _ string, in []string) ([][]float32, error) {
	out := make([][]float32, len(in))
	for i := range in {
		out[i] = []float32{1, 0, 0, 0}
	}
	return out, nil
}

// TestEmbeddingProviderEndpoints checks the provider is off by default, that
// providers and models are listed, that saving needs consent and a passed test,
// and that the state changes once both are given.
func TestEmbeddingProviderEndpoints(t *testing.T) {
	s := embedServer(t)
	s.d.Embed.SetProvider(fakeProvider{})
	code, st := call(t, s, "GET", "/api/embeddings", "")
	if code != 200 || st.Provider != "local" || st.ProviderConsentAt != 0 || len(st.ConsentKinds) == 0 || st.ConsentText == "" {
		t.Fatalf("default: %d %+v", code, st)
	}
	raw := func(method, path, body string) (int, string) {
		mux := http.NewServeMux()
		s.embedRoutes(mux)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := raw("GET", "/api/embeddings/providers", ""); code != 200 || !strings.Contains(body, `"p1"`) {
		t.Fatalf("providers: %d %s", code, body)
	}
	if code, body := raw("GET", "/api/embeddings/providers/p1/models", ""); code != 200 || !strings.Contains(body, `"m2"`) {
		t.Fatalf("models: %d %s", code, body)
	}
	save := `{"provider":"inference","choice":{"instance":"p1","model":"m1","consent":%s}}`
	if code, _ = call(t, s, "PUT", "/api/embeddings", strings.Replace(save, "%s", "true", 1)); code != 409 {
		t.Fatalf("untested save: %d", code)
	}
	if code, _ = call(t, s, "PUT", "/api/embeddings", strings.Replace(save, "%s", "false", 1)); code != 400 {
		t.Fatalf("no consent: %d", code)
	}
	if code, body := raw("POST", "/api/embeddings/provider/test", `{"instance":"","model":""}`); code != 400 {
		t.Fatalf("empty test: %d %s", code, body)
	}
	if code, body := raw("POST", "/api/embeddings/provider/test", `{"instance":"p1","model":"m1"}`); code != 200 || !strings.Contains(body, `"dims":4`) {
		t.Fatalf("test: %d %s", code, body)
	}
	if code, st = call(t, s, "PUT", "/api/embeddings", strings.Replace(save, "%s", "true", 1)); code != 200 || st.Provider != "inference" || st.ProviderInstance != "p1" || st.ProviderDims != 4 || !st.Reindexing {
		t.Fatalf("tested save: %d %+v", code, st)
	}
	if !st.ProviderConsentValid || !strings.Contains(st.ConsentText, "Chat") {
		t.Fatalf("current consent not reported: %+v", st)
	}
	if _, err := s.d.DB.Exec(`UPDATE embed_settings SET provider_consent='earlier categories'`); err != nil {
		t.Fatal(err)
	}
	if code, st = call(t, s, "GET", "/api/embeddings", ""); code != 200 || st.ProviderConsentValid {
		t.Fatalf("stale consent not reported: %d %+v", code, st)
	}
}
