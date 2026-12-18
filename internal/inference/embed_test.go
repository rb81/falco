// These tests run the real bundled plugin against a local HTTP server to check
// the adapter's embedding calls: the request that is sent, the answer checks,
// the model filter and error handling.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestEmbedSendsAndChecksAnswer checks the request body, the key header, the
// order of the vectors and that a short or ragged answer is refused.
func TestEmbedSendsAndChecksAnswer(t *testing.T) {
	var got map[string]any
	var auth string
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		switch mode {
		case "ok": // returned out of order on purpose
			_, _ = io.WriteString(w, `{"data":[{"index":1,"embedding":[0,1,0]},{"index":0,"embedding":[1,0,0]}]}`)
		case "short":
			_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[1,0,0]}]}`)
		case "ragged":
			_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[1,0,0]},{"index":1,"embedding":[1,0]}]}`)
		case "limit":
			w.WriteHeader(429)
		}
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL+"/v1", true)
	ctx := context.Background()

	vecs, err := c.Embed(ctx, "emb-1", []string{"first", "second"})
	if err != nil || len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("vectors %v err %v", vecs, err)
	}
	if got["model"] != "emb-1" || len(got["input"].([]any)) != 2 || got["encoding_format"] != "float" {
		t.Fatalf("request %v", got)
	}
	if auth != "Bearer "+testAPIKey {
		t.Fatalf("the key was not attached: %q", auth)
	}
	for _, m := range []string{"short", "ragged"} {
		mode = m
		if _, err := c.Embed(ctx, "emb-1", []string{"first", "second"}); err == nil {
			t.Fatalf("%s answer accepted", m)
		}
	}
	mode = "limit"
	var perr *Error
	if _, err := c.Embed(ctx, "emb-1", []string{"x"}); !errors.As(err, &perr) || perr.Code != "rate_limit" || !perr.Retryable {
		t.Fatalf("want a retryable rate_limit error, got %v", err)
	}
}

// TestEmbedRejectsBadInput checks the adapter refuses a request before sending it.
func TestEmbedRejectsBadInput(t *testing.T) {
	c := newEnv(t).compat(t, "p1", "http://127.0.0.1:1/v1", false)
	ctx := context.Background()
	many := make([]string, MaxEmbedInputs+1)
	for i := range many {
		many[i] = "x"
	}
	for name, in := range map[string][]string{
		"none":     nil,
		"too many": many,
		"empty":    {""},
		"huge":     {strings.Repeat("a", MaxEmbedInputBytes+1)},
		"not utf8": {"\xff\xfe"},
	} {
		if _, err := c.Embed(ctx, "m", in); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: want ErrInvalidRequest, got %v", name, err)
		}
	}
	if _, err := c.Embed(ctx, "", []string{"x"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("empty model accepted: %v", err)
	}
}

// TestListEmbeddingModelsFilters checks that names that look like embedding
// models are kept, and that a list with none of them is returned whole.
func TestListEmbeddingModelsFilters(t *testing.T) {
	list := `{"data":[{"id":"llama3"},{"id":"nomic-embed-text"},{"id":"BAAI/bge-m3"},{"id":"qwen3:8b"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, list)
	}))
	defer srv.Close()
	c := newEnv(t).compat(t, "p1", srv.URL+"/v1", false)
	ctx := context.Background()
	models, err := c.ListEmbeddingModels(ctx)
	if err != nil || len(models) != 2 || models[0].ID != "nomic-embed-text" || models[1].ID != "BAAI/bge-m3" {
		t.Fatalf("models %+v err %v", models, err)
	}
	list = `{"data":[{"id":"alpha"},{"id":"beta"}]}`
	if models, err = c.ListEmbeddingModels(ctx); err != nil || len(models) != 2 {
		t.Fatalf("fallback models %+v err %v", models, err)
	}
	if !c.HasEmbeddings(ctx) {
		t.Fatal("the bundled plugin must declare embeddings")
	}
}

// TestParseEmbeddingsLimits checks the answer rules directly.
func TestParseEmbeddingsLimits(t *testing.T) {
	big := make([]float64, MaxEmbedDims+1)
	raw, _ := json.Marshal(map[string]any{"vectors": [][]float64{big}})
	if _, err := parseEmbeddings(raw, 1); err == nil {
		t.Error("oversized vector accepted")
	}
	if _, err := parseEmbeddings([]byte(`{"vectors":[[1e999]]}`), 1); err == nil {
		t.Error("non-finite number accepted")
	}
	if _, err := parseEmbeddings([]byte(`{"vectors":[[1]],"error":{"code":"x","message":"m"}}`), 1); err == nil {
		t.Error("error mixed with a result accepted")
	}
	if v, err := parseEmbeddings([]byte(`{"vectors":[[0.5,0.5]]}`), 1); err != nil || len(v) != 1 || len(v[0]) != 2 {
		t.Errorf("valid answer refused: %v", err)
	}
}
