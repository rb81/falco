// These tests check renewed provider consent and complete long-text indexing.
package embed

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/content"
)

// consentProvider records what leaves the process during an embedding call.
type consentProvider struct {
	calls [][]string
	after func()
}

// Providers supplies a single test provider.
func (*consentProvider) Providers(context.Context) ([]ProviderInfo, error) {
	return []ProviderInfo{{ID: "test", Name: "Test"}}, nil
}

// Models supplies the test model.
func (*consentProvider) Models(context.Context, string) ([]string, error) {
	return []string{"model"}, nil
}

// Embed records each request and returns a valid vector per input.
func (p *consentProvider) Embed(_ context.Context, _, _ string, inputs []string) ([][]float32, error) {
	p.calls = append(p.calls, append([]string(nil), inputs...))
	if p.after != nil {
		p.after()
	}
	out := make([][]float32, len(inputs))
	for i := range out {
		out[i] = []float32{1, 0}
	}
	return out, nil
}

// TestProviderConsentRenewal blocks old consent until the same provider is
// retested and the newly listed chat category is explicitly accepted.
func TestProviderConsentRenewal(t *testing.T) {
	ctx := context.Background()
	s, store, _ := fixture(t)
	p := &consentProvider{}
	s.SetProvider(p)
	if _, err := store.Save(ctx, content.Item{Kind: "chat", Ref: "1", Thread: "chat"}, "private text"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE embed_settings SET enabled=1,provider='inference',provider_instance='test',provider_model='model',provider_dims=2,provider_consent='old consent',provider_consent_at=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.step(ctx); !errors.Is(err, ErrConsent) || len(p.calls) != 0 {
		t.Fatalf("old consent sent text: %v, %d calls", err, len(p.calls))
	}
	page, err := s.Search(ctx, "private", content.Scope{Everywhere: true}, []string{"chat"}, 0, 10)
	if err != nil || page.Mode != ModeKeyword || len(p.calls) != 0 {
		t.Fatalf("old consent search: %+v %v", page, err)
	}
	if _, err := s.Configure(ctx, Update{Choice: &ProviderChoice{Instance: "test", Model: "model", Consent: true}}); !errors.Is(err, ErrNotTested) {
		t.Fatalf("renewal without test: %v", err)
	}
	if _, err := s.TestProvider(ctx, "test", "model"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Configure(ctx, Update{Choice: &ProviderChoice{Instance: "test", Model: "model", Consent: false}}); !errors.Is(err, ErrConsent) {
		t.Fatalf("renewal without agreement: %v", err)
	}
	if _, err := s.Configure(ctx, Update{Choice: &ProviderChoice{Instance: "test", Model: "model", Consent: true}}); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	if len(p.calls) < 2 || p.calls[1][0] != "private text" {
		t.Fatalf("renewed consent did not index: %#v", p.calls)
	}
}

// TestProviderSplitsLongChunks checks that the tail is sent, and consent is
// checked again before each bounded provider request.
func TestProviderSplitsLongChunks(t *testing.T) {
	ctx := context.Background()
	s, store, _ := fixture(t)
	p := &consentProvider{}
	s.SetProvider(p)
	if _, err := store.Save(ctx, content.Item{Kind: "result", Ref: "long"}, strings.Repeat("a", 16000)+"TAIL"); err != nil {
		t.Fatal(err)
	}
	// Use a single long chunk to exercise splitting rather than content chunking.
	if _, err := s.db.Exec(`DELETE FROM content_items`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := content.SaveTx(ctx, tx, content.Item{Kind: "result", Ref: "long"}, strings.Repeat("a", 16000)+"TAIL", content.Options{ChunkBytes: 20000}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TestProvider(ctx, "test", "model"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Configure(ctx, Update{Provider: ptr(ProviderInference), Choice: &ProviderChoice{Instance: "test", Model: "model", Consent: true}}); err != nil {
		t.Fatal(err)
	}
	drain(t, s)
	var sent string
	for _, batch := range p.calls[1:] {
		sent += strings.Join(batch, "")
	}
	if !strings.Contains(sent, "TAIL") {
		t.Fatal("long text tail was not embedded")
	}
	st, _ := s.GetSettings(ctx)
	remote, err := s.providerEmbedder(st)
	if err != nil {
		t.Fatal(err)
	}
	p.after = func() {
		p.after = nil
		if _, err := s.db.Exec(`UPDATE embed_settings SET provider_consent='withdrawn'`); err != nil {
			t.Error(err)
		}
	}
	before := len(p.calls)
	if _, err := remote.Embed(ctx, []string{"a", "b", "c", "d", "e"}); !errors.Is(err, ErrConsent) || len(p.calls) != before+1 {
		t.Fatalf("withdrawn consent: %v, calls=%d", err, len(p.calls)-before)
	}
}
