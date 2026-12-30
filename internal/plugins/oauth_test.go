// These tests cover the generic OAuth broker: consent URL building, code
// exchange, refresh-token storage, access-token caching and refresh, and the
// destination guard. They run a fake provider token endpoint over loopback.
package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/pluginrt"
	"falco/internal/redact"
	"falco/internal/secrets"
)

// testOAuthPlugin is a minimal plugin that declares an oauth block.
const testOAuthPlugin = `/*
---
id: oauth-test
name: OAuth Test
version: 1.0.0
adapter: calendar
purpose: Test plugin for the oauth broker.
permissions:
  helpers: [http]
  destinations:
    - from_setting: api_base
    - from_setting: accounts_url
  secret_bindings:
    - setting: refresh_token
      destination:
        from_setting: api_base
      header: authorization
  raw_secrets: []
oauth:
  authorization_url: "{accounts_url}/oauth/v2/auth"
  token_url: "{accounts_url}/oauth/v2/token"
  scope: "TestScope"
  extra_auth_params:
    access_type: "offline"
    prompt: "consent"
  client_id_setting: client_id
  client_secret_setting: client_secret
  refresh_token_setting: refresh_token
settings:
  - name: client_id
    label: Client ID
    type: string
    required: true
  - name: client_secret
    label: Client Secret
    type: secret
    required: true
  - name: refresh_token
    label: Refresh Token
    type: secret
    required: false
  - name: accounts_url
    label: Accounts URL
    type: url
    required: true
  - name: api_base
    label: API Base
    type: url
    required: true
---
*/
export default { async ping(req) { return { ok: true }; } };
`

// fakeOAuthProvider is a fake provider token endpoint. It records every grant
// and answers the authorization-code and refresh-token grants.
type fakeOAuthProvider struct {
	mu       sync.Mutex
	grants   []url.Values
	failNext bool
}

func (f *fakeOAuthProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/oauth/v2/token" || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.grants = append(f.grants, r.Form)
	fail := f.failNext
	f.failNext = false
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if fail {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		if r.Form.Get("code") != "test-code" || r.Form.Get("client_id") != "cid" || r.Form.Get("client_secret") != "csecret" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_request"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":3600}`)
	case "refresh_token":
		if r.Form.Get("refresh_token") != "refresh-1" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"access-2","expires_in":3600}`)
	default:
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"unsupported_grant_type"}`)
	}
}

func (f *fakeOAuthProvider) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.grants)
}

func (f *fakeOAuthProvider) lastGrant() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.grants) == 0 {
		return ""
	}
	return f.grants[len(f.grants)-1].Get("grant_type")
}

// newOAuthInstance installs the test plugin and creates one instance pointed
// at the fake provider.
func newOAuthInstance(t *testing.T, store *Store, providerURL string) {
	t.Helper()
	newOAuthInstanceWithID(t, store, "oauth1", providerURL)
}

// newOAuthInstanceWithID is newOAuthInstance for a chosen instance ID.
func newOAuthInstanceWithID(t *testing.T, store *Store, instanceID, providerURL string) {
	t.Helper()
	ctx := context.Background()
	p, err := store.InstallBuiltIn(ctx, testOAuthPlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: instanceID, PluginID: p.ID, PluginVersion: p.Version, Name: "OAuth account",
		Enabled: true, Deletable: true,
		Settings: map[string]any{
			"client_id":     "cid",
			"client_secret": "csecret",
			"accounts_url":  providerURL,
			"api_base":      providerURL + "/api",
		},
		ApprovePermissions: true, ApproveHTTPInsecure: true, ApprovePrivateNet: true,
	}); err != nil {
		t.Fatal(err)
	}
}

// testRedirectURI is the callback address the web layer passes to the broker:
// the server's own origin plus the fixed callback path.
const testRedirectURI = "http://127.0.0.1:8484" + OAuthCallbackPath

// connect runs the consent flow against the fake provider.
func connect(t *testing.T, store *Store, providerURL, instanceID string) {
	t.Helper()
	ctx := context.Background()
	raw, err := store.OAuthAuthorizationURL(ctx, instanceID, testRedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	state := u.Query().Get("state")
	if state == "" {
		t.Fatalf("consent url carries no state: %s", raw)
	}
	if err := store.ExchangeOAuthCallback(ctx, "test-code", state); err != nil {
		t.Fatal(err)
	}
}

func TestOAuthConsentURL(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)

	raw, err := store.OAuthAuthorizationURL(context.Background(), "oauth1", testRedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("consent url host: %s", raw)
	}
	for k, want := range map[string]string{
		"response_type": "code", "client_id": "cid", "redirect_uri": testRedirectURI,
		"scope": "TestScope", "access_type": "offline", "prompt": "consent",
	} {
		if q.Get(k) != want {
			t.Fatalf("consent url %s=%q, want %q", k, q.Get(k), want)
		}
	}
	if q.Get("state") == "" {
		t.Fatal("consent url carries no state")
	}
}

func TestOAuthExchangeCacheAndRefresh(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()

	// Not connected yet: the runtime config fails with ErrOAuth.
	if _, _, err := store.RuntimeConfig(ctx, "oauth1"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth before connect, got %v", err)
	}

	connect(t, store, srv.URL, "oauth1")

	// The refresh token is stored and the status reflects it.
	inst, err := store.GetInstance(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	if st := store.OAuthStatusOf(inst, plugin); !st.Available || !st.Connected {
		t.Fatalf("status after connect: %+v", st)
	}

	// The exchange primed the cache: the runtime config substitutes the access
	// token under the refresh-token setting's name without a new grant.
	call, _, err := store.RuntimeConfig(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	if got := call.Secrets["refresh_token"]; got != "access-1" {
		t.Fatalf("injected secret = %q, want access-1", got)
	}
	if provider.count() != 1 {
		t.Fatalf("token endpoint saw %d grants, want 1 (exchange only)", provider.count())
	}

	// Expiring the cache forces a refresh grant on the next call.
	store.oauthMu.Lock()
	delete(store.oauthTokens, "oauth1")
	store.oauthMu.Unlock()
	call, _, err = store.RuntimeConfig(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	if got := call.Secrets["refresh_token"]; got != "access-2" {
		t.Fatalf("injected secret after refresh = %q, want access-2", got)
	}
	if provider.count() != 2 || provider.lastGrant() != "refresh_token" {
		t.Fatalf("grants: %d, last %q", provider.count(), provider.lastGrant())
	}
	// The refreshed token is cached too.
	if _, _, err := store.RuntimeConfig(ctx, "oauth1"); err != nil {
		t.Fatal(err)
	}
	if provider.count() != 2 {
		t.Fatalf("cached token caused another grant: %d", provider.count())
	}
}

func TestOAuthExchangeErrors(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()

	// Unknown state is refused.
	if err := store.ExchangeOAuthCallback(ctx, "test-code", "bogus"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth for bad state, got %v", err)
	}
	// A callback without a code or without a state is refused.
	if err := store.ExchangeOAuthCallback(ctx, "", "bogus"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid for missing code, got %v", err)
	}
	if err := store.ExchangeOAuthCallback(ctx, "test-code", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid for missing state, got %v", err)
	}
	// A cancelled consent (the provider sent an error instead of a code) is
	// dropped, so its state no longer exchanges.
	raw0, err := store.OAuthAuthorizationURL(ctx, "oauth1", testRedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	cancelled := mustState(t, raw0)
	store.CancelOAuthConsent(ctx, cancelled)
	if err := store.ExchangeOAuthCallback(ctx, "test-code", cancelled); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth for cancelled state, got %v", err)
	}
	// A state is single-use.
	raw, err := store.OAuthAuthorizationURL(ctx, "oauth1", testRedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	state := mustState(t, raw)
	if err := store.ExchangeOAuthCallback(ctx, "test-code", state); err != nil {
		t.Fatal(err)
	}
	raw2, err := store.OAuthAuthorizationURL(ctx, "oauth1", testRedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	state2 := mustState(t, raw2)
	if err := store.ExchangeOAuthCallback(ctx, "test-code", state); !errors.Is(err, ErrOAuth) {
		t.Fatalf("reused state must fail, got %v", err)
	}
	if err := store.ExchangeOAuthCallback(ctx, "test-code", state2); err != nil {
		t.Fatalf("fresh state must work: %v", err)
	}

	// A refused refresh (revoked grant) surfaces ErrOAuth and drops the cache.
	provider.mu.Lock()
	provider.failNext = true
	provider.mu.Unlock()
	store.oauthMu.Lock()
	delete(store.oauthTokens, "oauth1")
	store.oauthMu.Unlock()
	if _, _, err := store.RuntimeConfig(ctx, "oauth1"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth on refused refresh, got %v", err)
	}
}

func mustState(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("state")
}

func TestOAuthTokenEndpointMustBeApproved(t *testing.T) {
	store, _ := newPluginFixture(t)
	ctx := context.Background()
	// A plugin whose token URL points outside its declared destinations must
	// never be called by the broker.
	rogue := strings.Replace(testOAuthPlugin,
		`token_url: "{accounts_url}/oauth/v2/token"`,
		`token_url: "https://tokens.example.net/oauth/v2/token"`, 1)
	p, err := store.InstallBuiltIn(ctx, rogue)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "rogue1", PluginID: p.ID, PluginVersion: p.Version, Name: "Rogue",
		Enabled: true, Deletable: true,
		Settings: map[string]any{
			"client_id": "cid", "client_secret": "csecret",
			"accounts_url": "https://accounts.example.com", "api_base": "https://api.example.com",
			"refresh_token": "refresh-1",
		},
		ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.RuntimeConfig(ctx, "rogue1"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth for unapproved token endpoint, got %v", err)
	}
}

func TestOAuthPendingExpiry(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()

	raw, err := store.OAuthAuthorizationURL(ctx, "oauth1", testRedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	state := mustState(t, raw)
	// Age the pending consent past its TTL.
	store.oauthMu.Lock()
	p := store.oauthPending[state]
	p.expires = time.Now().Add(-time.Minute)
	store.oauthPending[state] = p
	store.oauthMu.Unlock()
	if err := store.ExchangeOAuthCallback(ctx, "test-code", state); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth for expired state, got %v", err)
	}
}

// blockingOAuthProvider is a fake token endpoint that answers every grant
// except one chosen grant type, which it pauses until the test releases it,
// so tests can hold a broker call mid-network-request.
type blockingOAuthProvider struct {
	blockGrant  string
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	releaseOnce sync.Once
}

func newBlockingOAuthProvider(blockGrant string) *blockingOAuthProvider {
	return &blockingOAuthProvider{
		blockGrant: blockGrant,
		started:    make(chan struct{}),
		release:    make(chan struct{}),
	}
}

func (p *blockingOAuthProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	grant := r.Form.Get("grant_type")
	if grant != p.blockGrant {
		p.answer(w, grant, r)
		return
	}
	p.startOnce.Do(func() { close(p.started) })
	select {
	case <-p.release:
	case <-r.Context().Done():
		return
	}
	p.answer(w, grant, r)
}

func (p *blockingOAuthProvider) answer(w http.ResponseWriter, grant string, r *http.Request) {
	if grant == "authorization_code" {
		fmt.Fprint(w, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":3600}`)
		return
	}
	fmt.Fprint(w, `{"access_token":"access-slow","expires_in":3600}`)
}

// unblock lets every paused request through; it is safe to call repeatedly.
func (p *blockingOAuthProvider) unblock() {
	p.releaseOnce.Do(func() { close(p.release) })
}

// rotatingOAuthProvider answers each grant with an access token derived from
// the refresh token, so a test can tell which account a token belongs to.
type rotatingOAuthProvider struct{}

func (rotatingOAuthProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		fmt.Fprint(w, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":3600}`)
	case "refresh_token":
		fmt.Fprintf(w, `{"access_token":"access-for-%s","expires_in":3600}`, r.Form.Get("refresh_token"))
	default:
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"unsupported_grant_type"}`)
	}
}

// dropOAuthCache clears the cached access token of an instance, forcing the
// next runtime config to refresh at the token endpoint.
func dropOAuthCache(store *Store, instanceID string) {
	store.oauthMu.Lock()
	delete(store.oauthTokens, instanceID)
	store.oauthMu.Unlock()
}

// TestOAuthRefreshDoesNotHoldStoreLock proves that while a token refresh
// hangs at the provider endpoint, other plugin-store operations still run,
// because the store mutex is never held across the network call.
func TestOAuthRefreshDoesNotHoldStoreLock(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newBlockingOAuthProvider("refresh_token")
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	t.Cleanup(provider.unblock)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	connect(t, store, srv.URL, "oauth1")
	dropOAuthCache(store, "oauth1")

	done := make(chan error, 1)
	go func() {
		_, _, err := store.RuntimeConfig(ctx, "oauth1")
		done <- err
	}()
	<-provider.started

	// The token endpoint is still hanging; a plain store read must not wait.
	other := make(chan error, 1)
	go func() {
		_, err := store.GetInstance(ctx, "oauth1")
		other <- err
	}()
	select {
	case err := <-other:
		if err != nil {
			t.Fatalf("GetInstance during refresh: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("store operation blocked behind a hanging token endpoint")
	}

	provider.unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RuntimeConfig: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RuntimeConfig did not finish after the endpoint answered")
	}
}

// TestOAuthRefreshIsPerInstance proves that one instance's hanging token
// endpoint does not stall another instance's refresh, so refreshes are
// serialized per instance, not store-wide.
func TestOAuthRefreshIsPerInstance(t *testing.T) {
	store, _ := newPluginFixture(t)
	slow := newBlockingOAuthProvider("refresh_token")
	slowSrv := httptest.NewServer(slow)
	t.Cleanup(slowSrv.Close)
	t.Cleanup(slow.unblock)
	fastSrv := httptest.NewServer(&fakeOAuthProvider{})
	t.Cleanup(fastSrv.Close)
	newOAuthInstanceWithID(t, store, "oauth1", slowSrv.URL)
	newOAuthInstanceWithID(t, store, "oauth2", fastSrv.URL)
	ctx := context.Background()
	connect(t, store, slowSrv.URL, "oauth1")
	connect(t, store, fastSrv.URL, "oauth2")
	dropOAuthCache(store, "oauth1")
	dropOAuthCache(store, "oauth2")

	done1 := make(chan error, 1)
	go func() {
		_, _, err := store.RuntimeConfig(ctx, "oauth1")
		done1 <- err
	}()
	<-slow.started

	// oauth2's refresh must complete while oauth1's endpoint still hangs.
	done2 := make(chan error, 1)
	go func() {
		_, _, err := store.RuntimeConfig(ctx, "oauth2")
		done2 <- err
	}()
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("oauth2 RuntimeConfig: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("one instance's hanging token endpoint blocked another instance's refresh")
	}

	slow.unblock()
	if err := <-done1; err != nil {
		t.Fatalf("oauth1 RuntimeConfig: %v", err)
	}
}

// TestOAuthCacheFollowsRefreshToken checks that a cached access token is only
// served while the refresh token it was derived from is still the stored one:
// after the account's refresh token changes, the next call refreshes instead
// of handing out the previous account's token.
func TestOAuthCacheFollowsRefreshToken(t *testing.T) {
	store, _ := newPluginFixture(t)
	srv := httptest.NewServer(rotatingOAuthProvider{})
	t.Cleanup(srv.Close)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	connect(t, store, srv.URL, "oauth1")

	call, _, err := store.RuntimeConfig(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	if got := call.Secrets["refresh_token"]; got != "access-1" {
		t.Fatalf("injected secret = %q, want access-1", got)
	}

	// The account's refresh token changes, as a reconnect or a pasted token
	// would; the settings update carries the instance's plain settings too,
	// because validation checks the complete set.
	inst, err := store.GetInstance(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	update := map[string]any{"refresh_token": "refresh-2"}
	for k, v := range inst.Settings {
		update[k] = v
	}
	if _, err := store.UpdateSettings(ctx, "oauth1", update, nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	call, _, err = store.RuntimeConfig(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	if got := call.Secrets["refresh_token"]; got != "access-for-refresh-2" {
		t.Fatalf("injected secret = %q, want access-for-refresh-2 (stale cached token served)", got)
	}
}

// TestOAuthDisableDuringRefresh checks that disabling an instance while its
// token refresh hangs takes effect immediately and is honored by the
// in-flight config build, which re-reads the instance under the store lock.
func TestOAuthDisableDuringRefresh(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newBlockingOAuthProvider("refresh_token")
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	t.Cleanup(provider.unblock)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	connect(t, store, srv.URL, "oauth1")
	dropOAuthCache(store, "oauth1")

	done := make(chan error, 1)
	go func() {
		_, _, err := store.RuntimeConfig(ctx, "oauth1")
		done <- err
	}()
	<-provider.started

	disabled := make(chan error, 1)
	go func() { disabled <- store.SetEnabled(ctx, "oauth1", false) }()
	select {
	case err := <-disabled:
		if err != nil {
			t.Fatalf("SetEnabled during refresh: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("disabling an instance blocked behind a hanging token endpoint")
	}

	provider.unblock()
	select {
	case err := <-done:
		if !errors.Is(err, ErrUnapproved) {
			t.Fatalf("RuntimeConfig after disable = %v, want ErrUnapproved", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RuntimeConfig did not finish after the endpoint answered")
	}
}

// gatedOAuthProvider is a fake token endpoint that answers the code exchange
// at once and gates every refresh grant on its own release channel, handed to
// the test through the requests channel, so a test can pause several
// refreshes one at a time. Refresh answers echo the refresh token, so a test
// can tell which account a token belongs to.
type gatedOAuthProvider struct {
	requests chan chan struct{}
}

func newGatedOAuthProvider() *gatedOAuthProvider {
	return &gatedOAuthProvider{requests: make(chan chan struct{}, 8)}
}

func (p *gatedOAuthProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Form.Get("grant_type") == "authorization_code" {
		fmt.Fprint(w, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":3600}`)
		return
	}
	rel := make(chan struct{})
	p.requests <- rel
	select {
	case <-rel:
	case <-r.Context().Done():
		return
	}
	fmt.Fprintf(w, `{"access_token":"access-for-%s","expires_in":3600}`, r.Form.Get("refresh_token"))
}

// neverOAuthProvider accepts requests but never answers until its context is
// canceled or the test releases it, unless answering is enabled; a test uses
// it to prove the broker timeout bounds the call and that the refresh lock is
// released afterwards.
type neverOAuthProvider struct {
	answer  atomic.Bool
	release chan struct{}
	once    sync.Once
}

func newNeverOAuthProvider() *neverOAuthProvider {
	return &neverOAuthProvider{release: make(chan struct{})}
}

func (p *neverOAuthProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.answer.Load() {
		select {
		case <-p.release:
		case <-r.Context().Done():
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":3600}`)
}

// unblock lets a paused request through; it is safe to call repeatedly.
func (p *neverOAuthProvider) unblock() {
	p.once.Do(func() { close(p.release) })
}

// shortTTLOAuthProvider answers grants with a token whose lifetime is shorter
// than the refresh skew.
type shortTTLOAuthProvider struct{}

func (shortTTLOAuthProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Form.Get("grant_type") == "authorization_code" {
		fmt.Fprint(w, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":30}`)
		return
	}
	fmt.Fprint(w, `{"access_token":"access-short","expires_in":30}`)
}

// rotateRefreshToken stores a new refresh token value through the normal
// settings path, the way a reconnect or a pasted token would.
func rotateRefreshToken(t *testing.T, store *Store, instanceID, token string) {
	t.Helper()
	ctx := context.Background()
	inst, err := store.GetInstance(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	update := map[string]any{"refresh_token": token}
	for k, v := range inst.Settings {
		update[k] = v
	}
	if _, err := store.UpdateSettings(ctx, instanceID, update, nil, nil, nil); err != nil {
		t.Fatalf("rotate refresh token: %v", err)
	}
}

// TestRuntimeConfigDetectsRecreatedInstance regresses a phase-2 consistency
// gap: the instance was deleted and recreated under the same id, version,
// settings and secret names while its OAuth refresh was in flight, so the
// build must notice the plugin identity change and rebuild from the new
// plugin instead of combining the old plugin's code with the new instance.
func TestRuntimeConfigDetectsRecreatedInstance(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newBlockingOAuthProvider("refresh_token")
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	t.Cleanup(provider.unblock)
	ctx := context.Background()

	// Plugin B has the same schema and version as the oauth test plugin (A)
	// but a different id and different code.
	pluginB := strings.Replace(testOAuthPlugin, "id: oauth-test", "id: oauth-test-b", 1)
	pluginB = strings.Replace(pluginB, "return { ok: true }", `return { ok: "plugin-b" }`, 1)
	newOAuthInstanceWithID(t, store, "x", srv.URL)
	if _, err := store.InstallBuiltIn(ctx, pluginB); err != nil {
		t.Fatal(err)
	}
	connect(t, store, srv.URL, "x")
	dropOAuthCache(store, "x")

	done := make(chan error, 1)
	var call pluginrt.Call
	go func() {
		c, _, err := store.RuntimeConfig(ctx, "x")
		call = c
		done <- err
	}()
	<-provider.started

	// Recreate the instance under the same id with the other plugin, keeping
	// version, settings and secret names and values identical.
	if err := store.DeleteInstance(ctx, "x"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "x", PluginID: "oauth-test-b", PluginVersion: "1.0.0", Name: "Recreated",
		Enabled: true, Deletable: true,
		Settings: map[string]any{
			"client_id": "cid", "client_secret": "csecret", "refresh_token": "refresh-1",
			"accounts_url": srv.URL, "api_base": srv.URL + "/api",
		},
		ApprovePermissions: true, ApproveHTTPInsecure: true, ApprovePrivateNet: true,
	}); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	provider.unblock()
	if err := <-done; err != nil {
		t.Fatalf("RuntimeConfig: %v", err)
	}
	if call.PluginID != "oauth-test-b" {
		t.Fatalf("call carries plugin %q with the recreated instance, want oauth-test-b", call.PluginID)
	}
	if !strings.Contains(call.Code, "plugin-b") {
		t.Fatal("call carries the previous plugin's code")
	}
	if call.Secrets["client_secret"] != "csecret" {
		t.Fatalf("call secrets = %v, want the recreated instance's secrets", call.Secrets)
	}
}

// TestResolveOAuthTemplateSinglePass checks that template substitution makes
// one pass over the original template, so values containing braces — self or
// mutual references — terminate instead of spinning forever.
func TestResolveOAuthTemplateSinglePass(t *testing.T) {
	cases := []struct {
		name     string
		tmpl     string
		settings map[string]any
		want     string
	}{
		{"plain", "{a}/x", map[string]any{"a": "https://example.com"}, "https://example.com/x"},
		{"unknown placeholder", "{a}/{b}", map[string]any{"a": "v"}, "v/"},
		{"unbalanced brace", "{a/x", map[string]any{"a": "v"}, "{a/x"},
		{"self reference", "{a}/x", map[string]any{"a": "{a}"}, "{a}/x"},
		{"mutual reference", "{a}-{b}", map[string]any{"a": "{b}", "b": "{a}"}, "{b}-{a}"},
		{"value with braces", "{a}/x", map[string]any{"a": "https://x.example/{y}"}, "https://x.example/{y}/x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			done := make(chan string, 1)
			go func() { done <- resolveOAuthTemplate(c.tmpl, c.settings) }()
			select {
			case got := <-done:
				if got != c.want {
					t.Fatalf("resolveOAuthTemplate(%q) = %q, want %q", c.tmpl, got, c.want)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("resolveOAuthTemplate(%q) did not terminate", c.tmpl)
			}
		})
	}
}

// TestOAuthTemplateSelfReferenceDoesNotWedge checks end to end that a
// self-referencing setting value in an endpoint template fails the call
// promptly instead of spinning inside the token request while holding the
// per-instance refresh lock.
func TestOAuthTemplateSelfReferenceDoesNotWedge(t *testing.T) {
	store, _ := newPluginFixture(t)
	ctx := context.Background()
	// A variant of the oauth test plugin whose endpoints template a
	// string-typed setting, which may legally contain braces.
	source := strings.Replace(testOAuthPlugin, "settings:\n  - name: client_id",
		"settings:\n  - name: realm\n    label: Realm\n    type: string\n    required: true\n  - name: client_id", 1)
	source = strings.Replace(source, `authorization_url: "{accounts_url}/oauth/v2/auth"`,
		`authorization_url: "https://login.example.com/{realm}/auth"`, 1)
	source = strings.Replace(source, `token_url: "{accounts_url}/oauth/v2/token"`,
		`token_url: "https://{realm}.example.com/oauth/token"`, 1)
	p, err := store.InstallBuiltIn(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "tpl", PluginID: p.ID, PluginVersion: p.Version, Name: "Tpl",
		Enabled: true, Deletable: true,
		Settings: map[string]any{
			"realm":         "{realm}",
			"client_id":     "cid",
			"client_secret": "csecret",
			"refresh_token": "refresh-1",
			"accounts_url":  "https://accounts.example.com",
			"api_base":      "https://api.example.com",
		},
		ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Two attempts: the second proves the per-instance refresh lock was
	// released rather than wedged by the first.
	for attempt := 0; attempt < 2; attempt++ {
		done := make(chan error, 1)
		go func() {
			_, _, err := store.RuntimeConfig(ctx, "tpl")
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("expected an error for the self-referencing template value")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("runtime config wedged on a self-referencing template value")
		}
	}
}

// TestRefreshRedactorKeepsNewerSnapshot regresses the unconditional snapshot
// install: a rebuild that finishes after a concurrent commit must not
// overwrite the newer snapshot that commit installed with its older rebuild.
func TestRefreshRedactorKeepsNewerSnapshot(t *testing.T) {
	store, _ := newPluginFixture(t)
	ctx := context.Background()
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "i1", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "one",
		Enabled: true, Deletable: true, ApprovePermissions: true,
		Settings: map[string]any{"base_url": "https://api.example.com/v1", "api_key": "alpha-secret"},
	}); err != nil {
		t.Fatal(err)
	}

	orig := buildRedactorFn
	defer func() { buildRedactorFn = orig }()
	first := true
	buildRedactorFn = func(ctx context.Context, sec *secrets.Store) (*redact.Redactor, error) {
		if first {
			first = false
			// Build the older snapshot first, then simulate a concurrent
			// commit that adds a secret and installs a newer snapshot.
			older, err := orig(ctx, sec)
			if err != nil {
				return nil, err
			}
			if err := store.commitWithRedactor(ctx, func(tx *sql.Tx, sec *secrets.Store) error {
				return sec.Set(ctx, "plugin:other", "beta", []byte("beta-secret"))
			}); err != nil {
				return nil, err
			}
			return older, nil
		}
		return orig(ctx, sec)
	}
	if _, err := store.RefreshRedactor(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := store.Redactor().Snapshot().Redact("alpha-secret beta-secret")
	if err != nil || out != "[REDACTED] [REDACTED]" {
		t.Fatalf("newer snapshot was overwritten by an older rebuild: %q (%v)", out, err)
	}
}

// TestRebuildRedactorTransientErrorRetries checks that a transient build
// error does not fail the call when a newer snapshot was installed meanwhile:
// the rebuild retries against the newest state and succeeds.
func TestRebuildRedactorTransientErrorRetries(t *testing.T) {
	store, _ := newPluginFixture(t)
	ctx := context.Background()
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "i1", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "one",
		Enabled: true, Deletable: true, ApprovePermissions: true,
		Settings: map[string]any{"base_url": "https://api.example.com/v1", "api_key": "alpha-secret"},
	}); err != nil {
		t.Fatal(err)
	}

	orig := buildRedactorFn
	defer func() { buildRedactorFn = orig }()
	calls := 0
	buildRedactorFn = func(ctx context.Context, sec *secrets.Store) (*redact.Redactor, error) {
		calls++
		if calls == 1 {
			// A newer snapshot is installed while the build fails transiently.
			if err := store.commitWithRedactor(ctx, func(tx *sql.Tx, sec *secrets.Store) error {
				return sec.Set(ctx, "plugin:other", "beta", []byte("beta-secret"))
			}); err != nil {
				return nil, err
			}
			return nil, errors.New("transient read error")
		}
		return orig(ctx, sec)
	}
	if _, err := store.rebuildRedactor(ctx); err != nil {
		t.Fatalf("transient error with a newer snapshot installed must retry, got %v", err)
	}
	out, err := store.Redactor().Snapshot().Redact("alpha-secret beta-secret")
	if err != nil || out != "[REDACTED] [REDACTED]" {
		t.Fatalf("live snapshot does not cover current secrets: %q (%v)", out, err)
	}
}

// TestRebuildRedactorRealErrorClearsSnapshot preserves the fail-closed rule: a
// real build error still clears the live snapshot instead of keeping a stale
// one, when the snapshot is unchanged since the rebuild started.
func TestRebuildRedactorRealErrorClearsSnapshot(t *testing.T) {
	store, _ := newPluginFixture(t)
	ctx := context.Background()
	if _, err := store.InstallBuiltIn(ctx, testInferencePlugin); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "i1", PluginID: "openai-compatible", PluginVersion: "1.0.0", Name: "one",
		Enabled: true, Deletable: true, ApprovePermissions: true,
		Settings: map[string]any{"base_url": "https://api.example.com/v1", "api_key": "alpha-secret"},
	}); err != nil {
		t.Fatal(err)
	}
	if store.Redactor().Snapshot() == nil {
		t.Fatal("no live snapshot after create")
	}

	orig := buildRedactorFn
	defer func() { buildRedactorFn = orig }()
	buildRedactorFn = func(ctx context.Context, sec *secrets.Store) (*redact.Redactor, error) {
		return nil, errors.New("persistent read error")
	}
	if _, err := store.rebuildRedactor(ctx); err == nil {
		t.Fatal("persistent build error must fail the rebuild")
	}
	if store.Redactor().Snapshot() != nil {
		t.Fatal("live snapshot was kept after a real build error")
	}
}

// TestOAuthExchangeKeepsConcurrentSettingsEdit regresses the stale-settings
// write: the code exchange used to store the refresh token through a full
// settings update built from pre-network state, reverting edits made while
// the exchange was in flight.
func TestOAuthExchangeKeepsConcurrentSettingsEdit(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newBlockingOAuthProvider("authorization_code")
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	t.Cleanup(provider.unblock)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()

	raw, err := store.OAuthAuthorizationURL(ctx, "oauth1", testRedirectURI)
	if err != nil {
		t.Fatal(err)
	}
	state := mustState(t, raw)

	done := make(chan error, 1)
	go func() { done <- store.ExchangeOAuthCallback(ctx, "test-code", state) }()
	<-provider.started

	// Edit a non-secret setting while the code exchange is in flight.
	edited := srv.URL + "/edited-api"
	if _, err := store.UpdateSettings(ctx, "oauth1", map[string]any{
		"client_id": "cid", "accounts_url": srv.URL, "api_base": edited,
	}, nil, nil, nil); err != nil {
		t.Fatalf("concurrent settings edit: %v", err)
	}
	provider.unblock()
	if err := <-done; err != nil {
		t.Fatalf("exchange: %v", err)
	}

	inst, err := store.GetInstance(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	if inst.Settings["api_base"] != edited {
		t.Fatalf("exchange reverted the concurrent edit: api_base = %q, want %q",
			inst.Settings["api_base"], edited)
	}
	plugin, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	if st := store.OAuthStatusOf(inst, plugin); !st.Connected {
		t.Fatal("refresh token was not stored")
	}
}

// TestOAuthCacheShortTTL regresses the expiry floor: a token whose lifetime is
// shorter than the refresh skew must be cached only until its real expiry,
// never extended to a fixed minute past it.
func TestOAuthCacheShortTTL(t *testing.T) {
	store, _ := newPluginFixture(t)
	srv := httptest.NewServer(shortTTLOAuthProvider{})
	t.Cleanup(srv.Close)
	newOAuthInstance(t, store, srv.URL)
	connect(t, store, srv.URL, "oauth1")

	store.oauthMu.Lock()
	tok, ok := store.oauthTokens["oauth1"]
	store.oauthMu.Unlock()
	if !ok {
		t.Fatal("exchange did not prime the cache")
	}
	if remaining := time.Until(tok.expiry); remaining > 30*time.Second || remaining <= 0 {
		t.Fatalf("cached token expiry is %v away, want within its real 30s lifetime", remaining)
	}
}

// TestRuntimeConfigRetriesOnSettingsChange checks that a settings edit made
// while the OAuth refresh is in flight is noticed under the store lock and
// the config is rebuilt once with the fresh state.
func TestRuntimeConfigRetriesOnSettingsChange(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newBlockingOAuthProvider("refresh_token")
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	t.Cleanup(provider.unblock)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	connect(t, store, srv.URL, "oauth1")
	dropOAuthCache(store, "oauth1")

	done := make(chan error, 1)
	var js map[string]any
	go func() {
		_, j, err := store.RuntimeConfig(ctx, "oauth1")
		js = j
		done <- err
	}()
	<-provider.started

	edited := srv.URL + "/edited-api"
	if _, err := store.UpdateSettings(ctx, "oauth1", map[string]any{
		"client_id": "cid", "accounts_url": srv.URL, "api_base": edited,
	}, nil, nil, nil); err != nil {
		t.Fatalf("settings change during refresh: %v", err)
	}
	provider.unblock()
	if err := <-done; err != nil {
		t.Fatalf("RuntimeConfig: %v", err)
	}
	if js["api_base"] != edited {
		t.Fatalf("call built from stale settings: api_base = %q, want %q", js["api_base"], edited)
	}
}

// TestRuntimeConfigRetriesOnApprovalFlagChange checks that an approval flag
// change made while the refresh is in flight is noticed and rebuilt with.
func TestRuntimeConfigRetriesOnApprovalFlagChange(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newBlockingOAuthProvider("refresh_token")
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	t.Cleanup(provider.unblock)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	connect(t, store, srv.URL, "oauth1")
	dropOAuthCache(store, "oauth1")

	done := make(chan error, 1)
	var call pluginrt.Call
	go func() {
		c, _, err := store.RuntimeConfig(ctx, "oauth1")
		call = c
		done <- err
	}()
	<-provider.started

	noPrivate := false
	if _, err := store.UpdateSettings(ctx, "oauth1", map[string]any{
		"client_id": "cid", "accounts_url": srv.URL, "api_base": srv.URL + "/api",
	}, nil, nil, &noPrivate); err != nil {
		t.Fatalf("flag change during refresh: %v", err)
	}
	provider.unblock()
	if err := <-done; err != nil {
		t.Fatalf("RuntimeConfig: %v", err)
	}
	for _, d := range call.Permissions.Destinations {
		if d.AllowPrivate {
			t.Fatal("call built with stale approval flags")
		}
	}
}

// TestRuntimeConfigConflictAfterRepeatedChurn checks that when the instance
// keeps changing across both build attempts, the call fails with ErrConflict
// instead of returning a config assembled from mixed states.
func TestRuntimeConfigConflictAfterRepeatedChurn(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newGatedOAuthProvider()
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	connect(t, store, srv.URL, "oauth1")
	dropOAuthCache(store, "oauth1")

	done := make(chan error, 1)
	go func() {
		_, _, err := store.RuntimeConfig(ctx, "oauth1")
		done <- err
	}()

	rel1 := <-provider.requests // first refresh in flight
	rotateRefreshToken(t, store, "oauth1", "refresh-2")
	close(rel1) // attempt 1 finishes; phase 2 sees the rotation and retries

	rel2 := <-provider.requests // attempt 2 refreshes with the new token
	rotateRefreshToken(t, store, "oauth1", "refresh-3")
	close(rel2) // attempt 2 also sees a change

	select {
	case err := <-done:
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("RuntimeConfig after repeated churn = %v, want ErrConflict", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RuntimeConfig did not finish")
	}
}

// TestOAuthRotationDuringInflightRefresh checks that rotating the refresh
// token while a refresh grant is in flight never serves the token derived
// from the previous one: the build retries and refreshes with the new token.
func TestOAuthRotationDuringInflightRefresh(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newGatedOAuthProvider()
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	connect(t, store, srv.URL, "oauth1")
	dropOAuthCache(store, "oauth1")

	done := make(chan error, 1)
	var call pluginrt.Call
	go func() {
		c, _, err := store.RuntimeConfig(ctx, "oauth1")
		call = c
		done <- err
	}()

	rel1 := <-provider.requests
	rotateRefreshToken(t, store, "oauth1", "refresh-2")
	close(rel1)

	rel2 := <-provider.requests // the retry refreshes with the new token
	close(rel2)

	if err := <-done; err != nil {
		t.Fatalf("RuntimeConfig: %v", err)
	}
	if got := call.Secrets["refresh_token"]; got != "access-for-refresh-2" {
		t.Fatalf("injected secret = %q, want access-for-refresh-2 (token from before the rotation)", got)
	}
}

// TestOAuthTimeoutBoundsRuntimeConfig checks that a provider that never
// answers is bounded by the dedicated broker timeout and that the per-instance
// refresh lock is released afterwards.
func TestOAuthTimeoutBoundsRuntimeConfig(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := newNeverOAuthProvider()
	srv := httptest.NewServer(provider)
	t.Cleanup(srv.Close)
	t.Cleanup(provider.unblock)
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	provider.answer.Store(true)
	connect(t, store, srv.URL, "oauth1")
	provider.answer.Store(false)
	dropOAuthCache(store, "oauth1")

	// Shorten the broker timeout for the test; production uses 10s.
	orig := oauthTokenTimeout
	oauthTokenTimeout = 300 * time.Millisecond
	defer func() { oauthTokenTimeout = orig }()

	start := time.Now()
	_, _, err := store.RuntimeConfig(ctx, "oauth1")
	if !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth from the hanging endpoint, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("runtime config took %v; the broker timeout did not bound it", elapsed)
	}

	// The refresh lock must be released: with the endpoint answering again,
	// the next call succeeds promptly.
	provider.answer.Store(true)
	done := make(chan error, 1)
	go func() {
		_, _, err := store.RuntimeConfig(ctx, "oauth1")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RuntimeConfig after the endpoint recovered: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("refresh lock still wedged after the timed-out call")
	}
}

// TestOAuthAccessTokenIsRedacted checks that the per-call redactor knows the
// refreshed access token: the token is not a stored secret, so the shared
// snapshot cannot know it, and an echo of it in plugin output must still be
// scrubbed. The stored refresh token stays redacted too.
func TestOAuthAccessTokenIsRedacted(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()
	connect(t, store, srv.URL, "oauth1")

	call, _, err := store.RuntimeConfig(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	if call.Redactor == nil {
		t.Fatal("runtime config carries no redactor")
	}
	for _, secret := range []string{"access-1", "refresh-1", "csecret"} {
		out, err := call.Redactor.Redact("leaked " + secret + " here")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, secret) {
			t.Errorf("%q not redacted: %q", secret, out)
		}
	}
}
