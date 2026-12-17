// This file is the optional remote embedding provider: any service that speaks
// the common "POST /embeddings" JSON protocol. It is off by default and is the
// only place where indexed text can leave this device, so it is strict:
//   - no request is ever made unless the user has given consent, which is
//     stored with the settings and checked right before every call;
//   - the address, model and vector size must first pass a test that sends a
//     fixed sample and no user content;
//   - the API key lives in the secrets store, is read only here, and never
//     appears in errors, logs or the settings API;
//   - all traffic goes through the httpegress adapter (HTTPS, public hosts,
//     exact host approval, no redirects).
//
// See docs/embeddings.md.
package embed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"falco/internal/httpegress"
	"falco/internal/secrets"
)

// The providers a user can pick.
const (
	ProviderLocal  = "local"
	ProviderRemote = "remote"
)

// Errors the settings page maps to plain messages.
var (
	// ErrConsent means a remote provider was chosen without consent.
	ErrConsent = errors.New("consent is needed before text is sent to a provider")
	// ErrNotTested means the provider has not passed the test for these exact settings.
	ErrNotTested = errors.New("test the provider with these settings first")
)

// ConsentText is the statement the user agrees to. It is stored with the
// setting, so what was agreed to stays on record even if the wording changes.
const ConsentText = "Text from my chats, worker results, uploaded files, plugin records and accepted mail, and every search question, " +
	"is sent to the provider I chose so it can be turned into embeddings. It leaves this device, and the provider's own terms apply."

// ConsentKinds lists what is sent, in the words shown in the confirm dialog.
var ConsentKinds = []string{
	"Chat messages",
	"Worker results and fetched pages",
	"Text of files you upload",
	"Content fields of plugin records",
	"Sender, subject and text of accepted mail",
	"Each search question you or the agent run",
}

const (
	// keyScope and keyName say where the API key sits in the secrets store.
	keyScope, keyName = "embeddings", "remote-api-key"
	// testSample is the only text the test sends. It holds no user content.
	testSample = "Falco embedding test sample."
	// testFreshness is how long a passed test stays valid for saving.
	testFreshness = 15 * time.Minute
	// maxRemoteBytes bounds the address and model name.
	maxURLBytes, maxModelBytes = 2048, 200
	// remoteTimeout is how long one request may take.
	remoteTimeout = time.Minute
)

// KeyStore is the part of the secrets store the provider needs.
type KeyStore interface {
	Set(ctx context.Context, scope, name string, value []byte) error
	Get(ctx context.Context, scope, name string) ([]byte, error)
	Delete(ctx context.Context, scope, name string) error
}

// Doer sends one request through the egress adapter. *httpegress.Client is the
// real one; tests use a stand-in.
type Doer interface {
	Do(ctx context.Context, r httpegress.Request) (*httpegress.Response, error)
}

// SetKeys gives the service the secrets store for the provider's API key.
func (s *Service) SetKeys(k KeyStore) { s.keys = k }

// egressFor returns a client that may reach only the host of rawURL.
func (s *Service) egressFor(u *url.URL) (Doer, error) {
	if s.egress != nil {
		return s.egress(u)
	}
	port := uint16(443)
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return nil, ErrInvalid
		}
		port = uint16(n)
	}
	c, err := httpegress.NewWithOptions([]httpegress.Destination{{Hostname: u.Hostname(), Port: port}}, httpegress.Options{RequestTimeout: remoteTimeout})
	if err != nil {
		return nil, ErrInvalid
	}
	return c, nil
}

// parseRemoteURL checks the address of the provider's embeddings endpoint.
func parseRemoteURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxURLBytes || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, ErrInvalid
	}
	return u, nil
}

// remoteTag is the name stored with every vector from a provider. It changes
// with the address or the model, so vectors from another one are never mixed.
func remoteTag(rawURL, model string) string {
	sum := sha256.Sum256([]byte(rawURL + "\n" + model))
	return "remote-" + hex.EncodeToString(sum[:8])
}

// remoteEmbedder is the Embedder for a provider. It holds the key only for
// the lifetime of one batch.
type remoteEmbedder struct {
	do    Doer
	url   string
	model string
	key   string
}

// Embed sends the texts and returns one vector per text, in order. Errors say
// what failed without echoing the key or the reply body.
func (r *remoteEmbedder) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	cut := make([]string, len(inputs))
	for i, in := range inputs {
		cut[i] = cutUTF8(in, MaxInputBytes)
	}
	body, err := json.Marshal(map[string]any{"input": cut, "model": r.model, "encoding_format": "float"})
	if err != nil {
		return nil, err
	}
	headers := http.Header{"Content-Type": {"application/json"}}
	if r.key != "" {
		headers.Set("Authorization", "Bearer "+r.key)
	}
	resp, err := r.do.Do(ctx, httpegress.Request{Method: http.MethodPost, URL: r.url, Headers: headers, Body: body})
	if err != nil {
		return nil, r.scrub(fmt.Errorf("the provider could not be reached: %w", err))
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, errors.New("the provider refused the API key")
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return nil, fmt.Errorf("the provider is busy or failing (status %d)", resp.StatusCode)
	case resp.StatusCode >= 400:
		return nil, fmt.Errorf("%w (status %d)", ErrRejected, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the provider answered with status %d", resp.StatusCode)
	}
	var reply struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(bytes.NewReader(resp.Body)).Decode(&reply); err != nil {
		return nil, errors.New("the provider's reply is not a valid embeddings answer")
	}
	if len(reply.Data) != len(inputs) {
		return nil, fmt.Errorf("the provider returned %d vectors for %d texts", len(reply.Data), len(inputs))
	}
	out := make([][]float32, len(inputs))
	for _, d := range reply.Data {
		if d.Index < 0 || d.Index >= len(out) || out[d.Index] != nil || len(d.Embedding) == 0 {
			return nil, errors.New("the provider's reply has a bad index or an empty vector")
		}
		out[d.Index] = d.Embedding
	}
	return out, nil
}

// scrub removes the key from an error text, in case a lower layer echoed it.
func (r *remoteEmbedder) scrub(err error) error {
	if r.key == "" || !strings.Contains(err.Error(), r.key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), r.key, "[key]"))
}

// remoteEmbedder builds the embedder for the saved provider settings. It is
// the single gate: without stored consent it fails before any key is read or
// any request is made.
func (s *Service) remoteEmbedder(ctx context.Context, st Settings) (*remoteEmbedder, error) {
	if st.Provider != ProviderRemote {
		return nil, errors.New("no remote provider is selected")
	}
	if st.RemoteConsentAt == 0 || st.RemoteDims == 0 {
		return nil, ErrConsent
	}
	u, err := parseRemoteURL(st.RemoteURL)
	if err != nil {
		return nil, ErrInvalid
	}
	do, err := s.egressFor(u)
	if err != nil {
		return nil, err
	}
	key, err := s.apiKey(ctx)
	if err != nil {
		return nil, err
	}
	return &remoteEmbedder{do: do, url: st.RemoteURL, model: st.RemoteModel, key: key}, nil
}

// apiKey reads the stored key, or "" when none is stored.
func (s *Service) apiKey(ctx context.Context) (string, error) {
	if s.keys == nil {
		return "", nil
	}
	v, err := s.keys.Get(ctx, keyScope, keyName)
	if errors.Is(err, secrets.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("the API key could not be read")
	}
	return string(v), nil
}

// hasKey says whether a key is stored, without returning it.
func (s *Service) hasKey(ctx context.Context) bool {
	k, err := s.apiKey(ctx)
	return err == nil && k != ""
}

// prepareRemoteDocument is the text sent for a stored chunk: the title, if
// any, then the text. Provider models have no special prefix to follow.
func prepareRemoteDocument(title, text string) string {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return text
	}
	return cutUTF8(title, maxTitleBytes) + "\n\n" + text
}

// TestRequest is what the settings page sends to try a provider.
type TestRequest struct {
	URL, Model string
	// APIKey is optional; when empty the stored key is used.
	APIKey string
	// PricePerMillion is the provider's price per million tokens, in any
	// currency, used only for the estimate. Zero means unknown.
	PricePerMillion float64
}

// TestResult is what the test learned and what indexing would cost.
type TestResult struct {
	Host      string
	Dims      int
	LatencyMS int64
	// Chunks, Tokens, Seconds and Cost estimate indexing every stored chunk:
	// tokens are about a quarter of the bytes, time is the batches times the
	// measured latency. Cost is nil when no price was given.
	Chunks  int
	Tokens  int64
	Seconds int
	Cost    *float64
}

// testedProvider remembers the last passed test so saving can insist on it and
// take the vector size from the provider instead of from the browser.
type testedProvider struct {
	url, model string
	dims       int
	at         time.Time
}

// TestRemote sends one fixed sample to the provider and reports latency, the
// vector size and an estimate for the current chunks. It sends no user
// content, so it needs no consent; the key typed for it goes only to that host.
func (s *Service) TestRemote(ctx context.Context, req TestRequest) (TestResult, error) {
	u, err := parseRemoteURL(req.URL)
	model := strings.TrimSpace(req.Model)
	if err != nil || model == "" || len(model) > maxModelBytes || req.PricePerMillion < 0 || math.IsNaN(req.PricePerMillion) || math.IsInf(req.PricePerMillion, 0) {
		return TestResult{}, ErrInvalid
	}
	do, err := s.egressFor(u)
	if err != nil {
		return TestResult{}, err
	}
	key := req.APIKey
	if key == "" {
		if key, err = s.apiKey(ctx); err != nil {
			return TestResult{}, err
		}
	}
	emb := &remoteEmbedder{do: do, url: req.URL, model: model, key: key}
	start := time.Now()
	vecs, err := emb.Embed(ctx, []string{testSample})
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
	res := TestResult{Host: u.Host, Dims: len(vecs[0]), LatencyMS: latency.Milliseconds()}
	var bytesTotal int64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(length(text)), 0) FROM content_chunks WHERE embed_state != 'skipped'`).Scan(&res.Chunks, &bytesTotal); err != nil {
		return TestResult{}, fmt.Errorf("count chunks: %w", err)
	}
	res.Tokens = bytesTotal / 4
	res.Seconds = int(math.Ceil(float64(res.Chunks)/batchSize) * latency.Seconds())
	if req.PricePerMillion > 0 {
		cost := float64(res.Tokens) / 1e6 * req.PricePerMillion
		res.Cost = &cost
	}
	s.mu.Lock()
	s.tested = testedProvider{url: req.URL, model: model, dims: res.Dims, at: time.Now()}
	s.mu.Unlock()
	return res, nil
}

// passedTest returns the vector size from a fresh passed test for exactly
// these settings.
func (s *Service) passedTest(rawURL, model string) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tested
	if t.dims == 0 || t.url != rawURL || t.model != model || time.Since(t.at) > testFreshness {
		return 0, false
	}
	return t.dims, true
}
