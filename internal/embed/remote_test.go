// This file tests the optional remote provider with a stand-in for the egress
// adapter: consent is enforced before any request, the key never leaks, sizes
// are never mixed, and going back to local withdraws consent.
package embed

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"

	"falco/internal/content"
	"falco/internal/httpegress"
	"falco/internal/secrets"
)

// fakeProvider records every request and answers with vectors of a set size.
type fakeProvider struct {
	mu     sync.Mutex
	reqs   []httpegress.Request
	dims   int
	status int
}

// Do answers like an embeddings endpoint.
func (f *fakeProvider) Do(_ context.Context, r httpegress.Request) (*httpegress.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r)
	if f.status != 0 {
		return &httpegress.Response{StatusCode: f.status, Body: []byte(`{"error":"secret-detail"}`)}, nil
	}
	var in struct{ Input []string }
	_ = json.Unmarshal(r.Body, &in)
	type item struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	var data []item
	for i := range in.Input {
		v := make([]float32, f.dims)
		for j := range v {
			v[j] = 0.5
		}
		data = append(data, item{i, v})
	}
	body, _ := json.Marshal(map[string]any{"data": data})
	return &httpegress.Response{StatusCode: 200, Body: body}, nil
}

func (f *fakeProvider) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.reqs) }

// memKeys is an in-memory key store.
type memKeys struct{ m map[string][]byte }

func (k *memKeys) Set(_ context.Context, scope, name string, v []byte) error {
	k.m[scope+"/"+name] = v
	return nil
}
func (k *memKeys) Get(_ context.Context, scope, name string) ([]byte, error) {
	if v, ok := k.m[scope+"/"+name]; ok {
		return v, nil
	}
	return nil, secrets.ErrNotFound
}
func (k *memKeys) Delete(_ context.Context, scope, name string) error {
	delete(k.m, scope+"/"+name)
	return nil
}

const testEndpoint = "https://embed.example.test/v1/embeddings"

// remoteFixture is the usual fixture with the stand-in provider and keys.
func remoteFixture(t *testing.T, dims int) (*Service, *fakeProvider, *memKeys) {
	t.Helper()
	s, _, _ := fixture(t)
	fp := &fakeProvider{dims: dims}
	keys := &memKeys{m: map[string][]byte{}}
	s.SetKeys(keys)
	s.egress = func(*url.URL) (Doer, error) { return fp, nil }
	return s, fp, keys
}

// useRemote tests and saves the provider with consent.
func useRemote(t *testing.T, s *Service) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.TestRemote(ctx, TestRequest{URL: testEndpoint, Model: "m", APIKey: "sk-test-123"}); err != nil {
		t.Fatal(err)
	}
	p := ProviderRemote
	if _, err := s.Configure(ctx, Update{Provider: &p, Remote: &RemoteUpdate{URL: testEndpoint, Model: "m", APIKey: ptr("sk-test-123"), Consent: true}}); err != nil {
		t.Fatal(err)
	}
}

// TestNoRequestWithoutConsent checks that saving without consent or without a
// passed test fails, and that nothing was sent by the failed attempts.
func TestNoRequestWithoutConsent(t *testing.T) {
	ctx := context.Background()
	s, fp, keys := remoteFixture(t, 4)
	p := ProviderRemote
	// Not tested yet.
	if _, err := s.Configure(ctx, Update{Provider: &p, Remote: &RemoteUpdate{URL: testEndpoint, Model: "m", Consent: true}}); !errors.Is(err, ErrNotTested) {
		t.Fatalf("untested: %v", err)
	}
	if _, err := s.TestRemote(ctx, TestRequest{URL: testEndpoint, Model: "m"}); err != nil {
		t.Fatal(err)
	}
	tests := fp.count()
	// Tested but no consent, with or without a key.
	for _, u := range []Update{
		{Provider: &p, Remote: &RemoteUpdate{URL: testEndpoint, Model: "m"}},
		{Provider: &p, Remote: &RemoteUpdate{URL: testEndpoint, Model: "m", APIKey: ptr("k")}},
		{Provider: &p},
	} {
		if _, err := s.Configure(ctx, u); !errors.Is(err, ErrConsent) {
			t.Fatalf("no consent: %v", err)
		}
	}
	if len(keys.m) != 0 {
		t.Fatal("a key was stored without consent")
	}
	// A different model than the one tested is not covered by the test.
	if _, err := s.Configure(ctx, Update{Provider: &p, Remote: &RemoteUpdate{URL: testEndpoint, Model: "other", Consent: true}}); !errors.Is(err, ErrNotTested) {
		t.Fatalf("other model: %v", err)
	}
	st, _ := s.GetSettings(ctx)
	if st.Remote() || st.RemoteConsentAt != 0 {
		t.Fatal("settings changed by a refused save")
	}
	// Even a stored provider without consent (damaged row) sends nothing.
	if _, err := s.db.Exec(`UPDATE embed_settings SET provider = 'remote', remote_url = ?, remote_model = 'm', remote_dims = 4`, testEndpoint); err != nil {
		t.Fatal(err)
	}
	if _, err := s.content.Save(ctx, content.Item{Kind: "result", Ref: "r1", Title: "T"}, "some text to embed"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.step(ctx); !errors.Is(err, ErrConsent) {
		t.Fatalf("step: %v", err)
	}
	if _, err := s.SearchMode(ctx, "text", content.Scope{Everywhere: true}, []string{"result"}, 0, 5, ModeHybrid); err != nil {
		t.Fatal(err)
	}
	if fp.count() != tests {
		t.Fatalf("%d requests were made without consent", fp.count()-tests)
	}
}

// TestRemoteEmbedsAndKeepsKeyPrivate saves a provider, embeds through it and
// checks the vectors, the consent record and that the key is only sent as a
// header and never appears in errors or status.
func TestRemoteEmbedsAndKeepsKeyPrivate(t *testing.T) {
	ctx := context.Background()
	s, fp, _ := remoteFixture(t, 4)
	if _, err := s.content.Save(ctx, content.Item{Kind: "result", Ref: "r1", Title: "Title"}, "hello world"); err != nil {
		t.Fatal(err)
	}
	useRemote(t, s)
	st, _ := s.GetSettings(ctx)
	if !st.Remote() || st.RemoteDims != 4 || st.RemoteConsentAt == 0 || st.RemoteConsent != ConsentText {
		t.Fatalf("settings: %+v", st)
	}
	drain(t, s)
	tag, dims := st.Active()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM content_vectors WHERE model = ? AND dims = ?`, tag, dims).Scan(&n); err != nil || n != 1 {
		t.Fatalf("vectors %d, %v", n, err)
	}
	last := fp.reqs[len(fp.reqs)-1]
	if last.Headers.Get("Authorization") != "Bearer sk-test-123" || strings.Contains(string(last.Body), "sk-test-123") {
		t.Fatalf("key handling: %v %s", last.Headers, last.Body)
	}
	status, err := s.Status(ctx)
	if err != nil || !status.RemoteHasKey {
		t.Fatalf("status: %+v %v", status, err)
	}
	if blob, _ := json.Marshal(status); strings.Contains(string(blob), "sk-test") {
		t.Fatal("key in status")
	}
	// A provider failure never echoes the key or the reply body.
	fp.status = 401
	_, err = (&remoteEmbedder{do: fp, url: testEndpoint, model: "m", key: "sk-test-123"}).Embed(ctx, []string{"x"})
	if err == nil || strings.Contains(err.Error(), "sk-test") || strings.Contains(err.Error(), "secret-detail") {
		t.Fatalf("error leaks: %v", err)
	}
	fp.status = 400
	if _, err = (&remoteEmbedder{do: fp, url: testEndpoint, model: "m"}).Embed(ctx, []string{"x"}); !errors.Is(err, ErrRejected) {
		t.Fatalf("400 should be a rejection: %v", err)
	}
}

// TestRemoteDimensionMismatch checks a provider that changes its vector size
// fails the chunk instead of storing a mixed-size vector.
func TestRemoteDimensionMismatch(t *testing.T) {
	ctx := context.Background()
	s, fp, _ := remoteFixture(t, 4)
	if _, err := s.content.Save(ctx, content.Item{Kind: "result", Ref: "r1", Title: "T"}, "hello world"); err != nil {
		t.Fatal(err)
	}
	useRemote(t, s)
	fp.dims = 6
	drain(t, s)
	c, _ := s.Counts(ctx)
	reasons, _ := s.FailureReasons(ctx)
	if c.Failed != 1 || c.Done != 0 || len(reasons) != 1 {
		t.Fatalf("counts %+v %v", c, reasons)
	}
	var n int
	_ = s.db.QueryRow(`SELECT count(*) FROM content_vectors`).Scan(&n)
	if n != 0 {
		t.Fatal("a mismatched vector was stored")
	}
}

// TestSwitchBackToLocalWithdrawsConsent checks that going back to local clears
// the consent and the key, drops the provider's vectors and queues a local
// rebuild, and that the provider cannot be reused without consent again.
func TestSwitchBackToLocalWithdrawsConsent(t *testing.T) {
	ctx := context.Background()
	s, fp, keys := remoteFixture(t, 4)
	if _, err := s.content.Save(ctx, content.Item{Kind: "result", Ref: "r1", Title: "T"}, "hello world"); err != nil {
		t.Fatal(err)
	}
	useRemote(t, s)
	drain(t, s)
	local := ProviderLocal
	st, err := s.Configure(ctx, Update{Provider: &local})
	if err != nil {
		t.Fatal(err)
	}
	if st.Remote() || st.RemoteConsentAt != 0 || st.RemoteConsent != "" || st.RemoteDims != 0 || !st.Reindexing {
		t.Fatalf("after switch: %+v", st)
	}
	if len(keys.m) != 0 {
		t.Fatal("key kept after consent was withdrawn")
	}
	var n int
	_ = s.db.QueryRow(`SELECT count(*) FROM content_vectors`).Scan(&n)
	if n != 0 {
		t.Fatal("provider vectors kept as if local")
	}
	before := fp.count()
	drain(t, s)
	if fp.count() != before {
		t.Fatal("provider was used after switching to local")
	}
	// Choosing the provider again needs consent again.
	remote := ProviderRemote
	if _, err := s.Configure(ctx, Update{Provider: &remote}); !errors.Is(err, ErrConsent) {
		t.Fatalf("re-enable: %v", err)
	}
}

// TestChangingProviderModelClearsVectors checks a new model re-embeds.
func TestChangingProviderModelClearsVectors(t *testing.T) {
	ctx := context.Background()
	s, _, _ := remoteFixture(t, 4)
	if _, err := s.content.Save(ctx, content.Item{Kind: "result", Ref: "r1", Title: "T"}, "hello world"); err != nil {
		t.Fatal(err)
	}
	useRemote(t, s)
	drain(t, s)
	if _, err := s.TestRemote(ctx, TestRequest{URL: testEndpoint, Model: "m2"}); err != nil {
		t.Fatal(err)
	}
	st, err := s.Configure(ctx, Update{Remote: &RemoteUpdate{URL: testEndpoint, Model: "m2", Consent: true}})
	if err != nil || !st.Reindexing {
		t.Fatalf("%+v %v", st, err)
	}
	c, _ := s.Counts(ctx)
	if c.Pending != 1 || c.Done != 0 {
		t.Fatalf("counts %+v", c)
	}
}

// TestTestRemoteSendsNoUserContent checks the test sends only the fixed
// sample and reports size, latency and an estimate; bad input is refused.
func TestTestRemoteSendsNoUserContent(t *testing.T) {
	ctx := context.Background()
	s, fp, _ := remoteFixture(t, 4)
	if _, err := s.content.Save(ctx, content.Item{Kind: "result", Ref: "r1", Title: "T"}, strings.Repeat("private words ", 100)); err != nil {
		t.Fatal(err)
	}
	res, err := s.TestRemote(ctx, TestRequest{URL: testEndpoint, Model: "m", PricePerMillion: 0.1})
	if err != nil || res.Dims != 4 || res.Chunks < 1 || res.Tokens == 0 || res.Cost == nil || *res.Cost <= 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if body := string(fp.reqs[0].Body); strings.Contains(body, "private") || !strings.Contains(body, testSample) {
		t.Fatalf("body: %s", body)
	}
	for _, bad := range []TestRequest{{URL: "http://x.example.test/e", Model: "m"}, {URL: "https://u:p@x.example.test/e", Model: "m"}, {URL: testEndpoint}, {URL: testEndpoint, Model: "m", PricePerMillion: -1}} {
		if _, err := s.TestRemote(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %+v: %v", bad, err)
		}
	}
	if fp.count() != 1 {
		t.Fatal("invalid tests sent requests")
	}
}
