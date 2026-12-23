// This file is the optional provider for embeddings. Instead of the built-in
// engine, the user can pick one of the inference providers Falco already knows
// (a plugin instance with the inference adapter that can create embeddings) and
// one of the models it offers. Providers are managed only in the inference
// module; nothing here holds a web address or an API key.
//
// It is the only place where indexed text can leave the built-in engine, so it
// is strict:
//   - no request is made unless the user has given consent, which is stored with
//     the settings and checked right before every call (even for a provider on
//     this computer, because Falco cannot tell what that provider does with
//     the text);
//   - the provider and model must first pass a test that sends a fixed sample
//     and no user content, and the vector size is taken from that test;
//   - the call itself is made by the inference adapter, which owns the
//     permissions, limits and secrets; this package never sees a key.
//
// See docs/embeddings.md.
package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// The two sources of vectors a user can pick.
const (
	ProviderLocal     = "local"
	ProviderInference = "inference"
)

// Errors the settings page maps to plain messages.
var (
	// ErrConsent means a provider was chosen without consent.
	ErrConsent = errors.New("consent is needed before text is sent to a provider")
	// ErrNotTested means the provider has not passed the test for these exact settings.
	ErrNotTested = errors.New("test the provider with these settings first")
	// ErrNoProvider means no inference provider is available to the service.
	ErrNoProvider = errors.New("no inference provider is available")
)

// ConsentText is the statement the user agrees to. It is stored with the
// setting, so what was agreed to stays on record even if the wording changes.
const ConsentText = "Chat messages, assistant responses and review notes, text from worker results, uploaded files, plugin records, accepted mail and memories, to-do group and task names and descriptions, and every content search question, " +
	"is sent to the provider I chose so it can be turned into embeddings. It leaves the built-in engine, and the provider's own terms apply."

// ConsentKinds lists what is sent, in the words shown in the confirm dialog.
var ConsentKinds = []string{
	"Chat messages, assistant responses and review notes",
	"Worker results and fetched pages",
	"Text of files you upload",
	"Content fields of plugin records",
	"Sender, subject and text of accepted mail",
	"Memories the agent keeps, including the suggestion search run on every message",
	"To-do group and task names and descriptions",
	"Each content search question you or the agent run",
}

const (
	// testSample is the only text the test sends. It holds no user content.
	testSample = "Falco embedding test sample."
	// testFreshness is how long a passed test stays valid for saving.
	testFreshness = 15 * time.Minute
	// maxInstanceBytes and maxModelBytes bound the provider id and model name.
	maxInstanceBytes, maxModelBytes = 128, 200
	// providerInputBytes is the longest text sent to a provider; longer chunks
	// are cut (the text is still found by keyword search in full).
	providerInputBytes = 12000
	// providerBatch is how many texts go to a provider in one call. It stays
	// small because the adapter limits how long one call may take.
	providerBatch = 4
)

// ProviderInfo names one inference provider that can create embeddings.
type ProviderInfo struct {
	ID, Name string
}

// Provider is what the service needs from the inference module. The app wires
// it to the inference adapter; tests use a stand-in. Errors that mean "this
// text will never work" should wrap ErrRejected; any other error is treated as
// temporary and the chunks stay queued.
type Provider interface {
	// Providers lists the enabled inference providers that can create embeddings.
	Providers(ctx context.Context) ([]ProviderInfo, error)
	// Models lists the embedding models one provider offers.
	Models(ctx context.Context, instance string) ([]string, error)
	// Embed turns the texts into vectors, one per text, in order.
	Embed(ctx context.Context, instance, model string, inputs []string) ([][]float32, error)
}

// SetProvider gives the service its way into the inference module.
func (s *Service) SetProvider(p Provider) { s.prov = p }

// Providers lists the providers the user can pick.
func (s *Service) Providers(ctx context.Context) ([]ProviderInfo, error) {
	if s.prov == nil {
		return nil, ErrNoProvider
	}
	return s.prov.Providers(ctx)
}

// ProviderModels lists the embedding models of one provider.
func (s *Service) ProviderModels(ctx context.Context, instance string) ([]string, error) {
	if s.prov == nil {
		return nil, ErrNoProvider
	}
	if instance == "" || len(instance) > maxInstanceBytes {
		return nil, ErrInvalid
	}
	return s.prov.Models(ctx, instance)
}

// providerTag is the name stored with every vector from a provider. It changes
// with the provider or the model, so vectors from another one are never mixed.
func providerTag(instance, model string) string {
	sum := sha256.Sum256([]byte(instance + "\n" + model))
	return "inference-" + hex.EncodeToString(sum[:8])
}

// providerEmbedder is the Embedder for a provider.
type providerEmbedder struct {
	prov       Provider
	instance   string
	model      string
	service    *Service
	generation int64
}

// Embed sends the texts in small groups and returns one vector per text, in
// order. Long texts are cut so one huge chunk cannot make a call too slow.
func (p *providerEmbedder) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	out := make([][]float32, 0, len(inputs))
	for start := 0; start < len(inputs); start += providerBatch {
		st, err := readSettings(ctx, p.service.db)
		if err != nil {
			return nil, err
		}
		if !st.Enabled || !st.UsesProvider() || st.ProviderInstance != p.instance || st.ProviderModel != p.model ||
			st.Generation != p.generation || st.ProviderConsentAt == 0 || st.ProviderConsent != ConsentText {
			return nil, ErrConsent
		}
		end := min(len(inputs), start+providerBatch)
		cut := make([]string, 0, end-start)
		for _, in := range inputs[start:end] {
			cut = append(cut, cutUTF8(in, providerInputBytes))
		}
		vecs, err := p.prov.Embed(ctx, p.instance, p.model, cut)
		if err != nil {
			return nil, err
		}
		if len(vecs) != len(cut) {
			return nil, fmt.Errorf("the provider returned %d vectors for %d texts", len(vecs), len(cut))
		}
		out = append(out, vecs...)
	}
	return out, nil
}

// providerEmbedder builds the embedder for the saved provider settings. It is
// the single gate: without stored consent it fails before any request is made.
func (s *Service) providerEmbedder(st Settings) (*providerEmbedder, error) {
	if !st.UsesProvider() {
		return nil, errors.New("no provider is selected")
	}
	if st.ProviderConsentAt == 0 || st.ProviderConsent != ConsentText || st.ProviderDims == 0 {
		return nil, ErrConsent
	}
	if s.prov == nil {
		return nil, ErrNoProvider
	}
	return &providerEmbedder{prov: s.prov, instance: st.ProviderInstance, model: st.ProviderModel, service: s, generation: st.Generation}, nil
}

// prepareProviderDocument is the text sent for a stored chunk: the title, if
// any, then the text. A provider's model has no prefix Falco could know.
func prepareProviderDocument(title, text string) string {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return text
	}
	return cutUTF8(title, maxTitleBytes) + "\n\n" + text
}

// TestResult is what the provider test learned and what indexing may take.
type TestResult struct {
	Provider  string
	Model     string
	Dims      int
	LatencyMS int64
	// Chunks is how many stored chunks would be indexed; Seconds is a rough
	// time for them, from the measured latency.
	Chunks  int
	Seconds int
}

// testedProvider remembers the last passed test so saving can insist on it and
// take the vector size from the provider instead of from the browser.
type testedProvider struct {
	instance, model string
	dims            int
	at              time.Time
}

// TestProvider sends one fixed sample to the provider and reports latency, the
// vector size and an estimate for the current chunks. It sends no user
// content, so it needs no consent.
func (s *Service) TestProvider(ctx context.Context, instance, model string) (TestResult, error) {
	model = strings.TrimSpace(model)
	if instance == "" || len(instance) > maxInstanceBytes || model == "" || len(model) > maxModelBytes {
		return TestResult{}, ErrInvalid
	}
	if s.prov == nil {
		return TestResult{}, ErrNoProvider
	}
	start := time.Now()
	vecs, err := s.prov.Embed(ctx, instance, model, []string{testSample})
	latency := time.Since(start)
	if err != nil {
		return TestResult{}, err
	}
	if len(vecs) != 1 || len(vecs[0]) < 1 || len(vecs[0]) > 4096 {
		return TestResult{}, errors.New("the provider's vector size is not supported (1 to 4096 numbers)")
	}
	if _, err := Shorten(vecs[0], len(vecs[0])); err != nil {
		return TestResult{}, err
	}
	res := TestResult{Provider: instance, Model: model, Dims: len(vecs[0]), LatencyMS: latency.Milliseconds()}
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM content_chunks WHERE embed_state != 'skipped'`).Scan(&res.Chunks); err != nil {
		return TestResult{}, fmt.Errorf("count chunks: %w", err)
	}
	res.Seconds = int(math.Ceil(float64(res.Chunks)/providerBatch) * latency.Seconds())
	s.mu.Lock()
	s.tested = testedProvider{instance: instance, model: model, dims: res.Dims, at: time.Now()}
	s.mu.Unlock()
	return res, nil
}

// passedTest returns the vector size from a fresh passed test for exactly
// this provider and model.
func (s *Service) passedTest(instance, model string) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tested
	if t.dims == 0 || t.instance != instance || t.model != model || time.Since(t.at) > testFreshness {
		return 0, false
	}
	return t.dims, true
}
