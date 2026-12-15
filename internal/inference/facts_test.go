// These tests check that a provider's own model facts outrank the public
// reference list, that gaps are filled from it, and that the stored facts
// leave with the provider instance.
package inference

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLookupPrefersProvider(t *testing.T) {
	ref := []Model{{ID: "vendor/alpha", ContextLength: 1000, PromptPrice: 1e-6, CompletionPrice: 2e-6, Params: []string{"tools"}}}
	own := []Model{{ID: "alpha", ContextLength: 5000}}

	m, ok := Lookup(own, ref, "alpha")
	if !ok || !m.FromProvider || m.Model.ContextLength != 5000 {
		t.Fatalf("provider size must win: %+v", m)
	}
	if m.Model.PromptPrice != 1e-6 || !m.Model.Has("tools") {
		t.Fatalf("gaps must come from the reference list: %+v", m.Model)
	}
	// Output types come from the reference list when the provider gives none,
	// and a list without them stays valid.
	art := []Model{{ID: "vendor/art", Outputs: []string{"image", "text"}}}
	if m, _ = Lookup([]Model{{ID: "art", ContextLength: 9}}, art, "art"); len(m.Model.Outputs) != 2 {
		t.Fatalf("outputs not carried: %+v", m.Model)
	}
	if !validFacts(art[0]) || !validFacts(ref[0]) || validFacts(Model{ID: "x", Outputs: []string{"svg"}}) {
		t.Fatal("output validation wrong")
	}
	// Without a provider entry the reference list is the default.
	m, ok = Lookup(nil, ref, "alpha")
	if !ok || m.FromProvider || m.Model.ContextLength != 1000 {
		t.Fatalf("reference default: %+v", m)
	}
	// A provider entry alone is enough.
	if m, ok = Lookup(own, nil, "alpha"); !ok || m.Model.ContextLength != 5000 {
		t.Fatalf("provider only: %+v", m)
	}
	if _, ok = Lookup(own, ref, "unrelated-model"); ok {
		t.Fatal("no match expected")
	}
}

func TestProviderFactsListedStoredAndRemovedWithInstance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"a","max_input_tokens":8000,"pricing":{"prompt":"0.000001","completion":"0.000002"},
		"supported_parameters":["tools","bogus"],"architecture":{"input_modalities":["text","image"]}},{"id":"plain"}]}`)
	}))
	defer srv.Close()
	e := newEnv(t)
	c := e.compat(t, "p1", srv.URL+"/v1", false)
	ctx := context.Background()
	models, err := c.ListModels(ctx)
	if err != nil || len(models) != 2 {
		t.Fatalf("%v %+v", err, models)
	}
	a := models[0]
	if a.ContextLength != 8000 || a.PromptPrice != 1e-6 || a.CompletionPrice != 2e-6 || len(a.Params) != 1 || !a.Has("tools") || len(a.Inputs) != 2 {
		t.Fatalf("facts not passed through: %+v", a)
	}
	if err := SaveProviderModels(ctx, e.config, "p1", models); err != nil {
		t.Fatal(err)
	}
	got := ProviderModels(ctx, e.config, "p1")
	if len(got) != 1 || got[0].ID != "a" { // entries that state nothing are not stored
		t.Fatalf("stored: %+v", got)
	}
	if err := e.store.DeleteInstance(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if left := ProviderModels(ctx, e.config, "p1"); left != nil {
		t.Fatalf("facts outlived the instance: %+v", left)
	}
}

func TestParseModelsRejectsBadFacts(t *testing.T) {
	for _, bad := range []string{
		`{"models":[{"id":"a","prompt_price":-1}]}`,
		`{"models":[{"id":"a","params":["nope"]}]}`,
		`{"models":[{"id":"a","inputs":["nope"]}]}`,
	} {
		if _, err := parseModels([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}
